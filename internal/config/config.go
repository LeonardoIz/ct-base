// Package config loads ct's YAML configuration:
// <dir>/ct.yaml (optional, global) and <dir>/services.d/*.yaml (one service per file).
package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/cron"
	"github.com/LeonardoIz/ct-base/internal/priv"
	"github.com/LeonardoIz/ct-base/internal/tmpl"
)

const DefaultDir = "/etc/ct"

type Config struct {
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	LogPrefix       bool          `yaml:"log_prefix"` // prefix service output with [name]
	LogFormat       string        `yaml:"log_format"` // text | json
	Dir             string        `yaml:"-"`
	Services        []*Service    `yaml:"-"`
	Unresolved      error         `yaml:"-"` // LoadForCheck: ct.yaml needs a variable that is not set
}

type Service struct {
	Name        string            `yaml:"name"`
	Type        string            `yaml:"type"` // longrun | oneshot | cron
	Exec        []string          `yaml:"exec"`
	Env         map[string]string `yaml:"env"`
	Dir         string            `yaml:"dir"`
	User        string            `yaml:"user"`
	Depends     []string          `yaml:"depends"`
	Ready       *Probe            `yaml:"ready"`
	Live        *Probe            `yaml:"live"`
	Schedule    string            `yaml:"schedule"`
	Restart     string            `yaml:"restart"` // never | on-failure | always
	Critical    bool              `yaml:"critical"`
	StopSignal  string            `yaml:"stop_signal"`
	StopTimeout time.Duration     `yaml:"stop_timeout"`
	Caps        *[]string         `yaml:"caps"` // nil: unchanged; []: drop all
	NoNewPrivs  bool              `yaml:"no_new_privs"`
	Rlimits     map[string]string `yaml:"rlimits"`

	Enabled      string        `yaml:"enabled"`  // bool; empty = true
	Replicas     int           `yaml:"replicas"` // longrun only: runs as name-0..name-N-1
	Wait         []string      `yaml:"wait"`     // tcp:host:port | http(s)://... | file:/path
	WaitTimeout  time.Duration `yaml:"wait_timeout"`
	Dirs         []Dir         `yaml:"dirs"`
	Templates    []Template    `yaml:"templates"`
	RestartLimit string        `yaml:"restart_limit"` // N/duration, e.g. 5/1m
	PreStop      []string      `yaml:"pre_stop"`
	Watch        []string      `yaml:"watch"`
	OnChange     string        `yaml:"on_change"` // restart | SIG...
	Logs         []string      `yaml:"logs"`      // globs of log files to follow
	Sockets      []Socket      `yaml:"sockets"`
	RestartDelay time.Duration `yaml:"restart_delay"` // first restart wait; doubles up to 30s
	Timeout      time.Duration `yaml:"timeout"`       // oneshot and cron: longest run; 0 = unlimited
	Secrets      []string      `yaml:"secrets"`       // variables only the services listing them get

	RestartMode string `yaml:"restart_mode"` // stop | overlap: what ctl restart does first

	Optional []string `yaml:"-"` // secrets listed as NAME?, which may be missing
	Hidden   []string `yaml:"-"` // secrets of other services, removed from this one's environment

	Cron        *cron.Schedule `yaml:"-"`
	WaitProbes  []*Probe       `yaml:"-"`
	LimitBurst  int            `yaml:"-"`
	LimitWindow time.Duration  `yaml:"-"`

	// Unresolved is the missing variable that kept LoadForCheck from reading the service;
	// only Name and Depends are meaningful then.
	Unresolved error `yaml:"-"`

	// Main is the implicit service built from the container CMD: it keeps the
	// caller's process group so interactive TTYs work, like tini.
	Main bool `yaml:"-"`
}

// Dir is created (with parents) and chowned before the service first starts.
type Dir struct {
	Path      string      `yaml:"path"`
	Owner     string      `yaml:"owner"` // user[:group]; default the service user
	Mode      string      `yaml:"mode"`  // octal, e.g. "0750"
	Recursive bool        `yaml:"recursive"`
	ModeBits  os.FileMode `yaml:"-"`
}

// Socket is a listening socket that ct opens once and passes to every instance of the
// service, systemd style (LISTEN_FDS, LISTEN_FDNAMES, LISTEN_PID).
type Socket struct {
	Name      string      `yaml:"name"`
	Listen    string      `yaml:"listen"`    // tcp:host:port | udp:host:port | unix:/path
	ReusePort bool        `yaml:"reuseport"` // SO_REUSEPORT, to share the port with another process
	Mode      string      `yaml:"mode"`      // unix only; octal, default 0666
	ModeBits  os.FileMode `yaml:"-"`
}

// Template is rendered with the service environment before the service first starts.
type Template struct {
	Src      string      `yaml:"src"`
	Dst      string      `yaml:"dst"`
	Mode     string      `yaml:"mode"` // octal; default 0644. Owner is the service user.
	ModeBits os.FileMode `yaml:"-"`
}

// Probe is one check: exactly one of tcp, http, file, exec or, for ready, notify.
// For ready, timeout is the total wait; for live, it bounds each check.
type Probe struct {
	TCP      string        `yaml:"tcp"`
	HTTP     string        `yaml:"http"` // http:// (https:// needs a probe module)
	File     string        `yaml:"file"`
	Exec     []string      `yaml:"exec"`
	Notify   bool          `yaml:"notify"` // ready only: the service sends READY=1 (sd_notify)
	Timeout  time.Duration `yaml:"timeout"`
	Interval time.Duration `yaml:"interval"` // live only
	Failures int           `yaml:"failures"` // live only
}

// Hardened reports whether the service needs `ct setpriv` to start.
func (s *Service) Hardened() bool { return s.Caps != nil || s.NoNewPrivs || len(s.Rlimits) > 0 }

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	envRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Signals are the names accepted in stop_signal and `ctl signal`.
var Signals = map[string]syscall.Signal{
	"SIGTERM": syscall.SIGTERM, "SIGINT": syscall.SIGINT, "SIGQUIT": syscall.SIGQUIT,
	"SIGHUP": syscall.SIGHUP, "SIGUSR1": syscall.SIGUSR1, "SIGUSR2": syscall.SIGUSR2,
	"SIGKILL": syscall.SIGKILL, "SIGWINCH": syscall.SIGWINCH,
}

// Signal returns the configured stop signal (validated by Load).
func (s *Service) Signal() syscall.Signal { return Signals[s.StopSignal] }

// Load reads dir. A missing dir yields an empty config (plain tini-like mode).
func Load(dir string) (*Config, error) { return load(dir, false) }

// LoadForCheck is Load for an image build, where variables that are only set at run time
// are missing: what needs one is not validated and has Unresolved set.
func LoadForCheck(dir string) (*Config, error) { return load(dir, true) }

func load(dir string, check bool) (*Config, error) {
	c := &Config{ShutdownTimeout: 10 * time.Second, LogPrefix: true, LogFormat: "text", Dir: dir}
	if err := decodeFile(filepath.Join(dir, "ct.yaml"), c); err != nil && !errors.Is(err, os.ErrNotExist) {
		var missing *tmpl.MissingError
		if !check || !errors.As(err, &missing) {
			return nil, err
		}
		c.Unresolved = err
	}
	files := yamlFiles(filepath.Join(dir, "services.d"))
	overrides, _ := filepath.Glob(filepath.Join(dir, "services.d", "*.d"))
	for _, o := range overrides {
		stem := strings.TrimSuffix(o, ".d")
		if len(yamlFiles(o)) > 0 && !slices.Contains(files, stem+".yaml") && !slices.Contains(files, stem+".yml") {
			return nil, fmt.Errorf("%s: overrides a service that does not exist (no %s.yaml)", o, filepath.Base(stem))
		}
	}
	claimed := map[string]bool{} // secrets listed by some service
	// $CT_DISABLE=a,b turns services off, like enabled: false in their file.
	off := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("CT_DISABLE"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			off[n] = true
		}
	}
	for _, f := range files {
		s, err := loadService(f, off, claimed, check)
		if err != nil {
			if dir := strings.TrimSuffix(strings.TrimSuffix(f, ".yaml"), ".yml") + ".d"; len(yamlFiles(dir)) > 0 {
				f += " (with " + filepath.Base(dir) + ")" // the line may be in an override
			}
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if s != nil {
			c.Services = append(c.Services, s)
		}
	}
	// A dependency on a disabled service is dropped: turning it off was the point.
	for _, s := range c.Services {
		s.Depends = slices.DeleteFunc(s.Depends, func(d string) bool { return off[d] })
		for _, k := range slices.Sorted(maps.Keys(claimed)) {
			if !slices.Contains(s.Secrets, k) {
				s.Hidden = append(s.Hidden, k)
			}
		}
	}
	if err := c.expandReplicas(); err != nil {
		return nil, err
	}
	return c, c.Validate()
}

// expandReplicas turns a service with replicas: N into name-0..name-N-1, and
// dependencies on it into dependencies on every replica.
func (c *Config) expandReplicas() error {
	reps := map[string][]string{}
	var out []*Service
	for _, s := range c.Services {
		if s.Replicas < 0 || (s.Replicas > 1 && s.Type != "" && s.Type != "longrun") {
			return fmt.Errorf("service %q: replicas must be >= 1 and only for longrun", s.Name)
		}
		if s.Replicas <= 1 {
			out = append(out, s)
			continue
		}
		for i := range s.Replicas {
			r := *s
			r.Name, r.Replicas = fmt.Sprintf("%s-%d", s.Name, i), 0
			r.Env = maps.Clone(s.Env)
			if r.Env == nil {
				r.Env = map[string]string{}
			}
			r.Env["CT_INSTANCE"] = strconv.Itoa(i)
			reps[s.Name] = append(reps[s.Name], r.Name)
			out = append(out, &r)
		}
	}
	for _, s := range out {
		var deps []string
		for _, d := range s.Depends {
			if r, ok := reps[d]; ok {
				deps = append(deps, r...)
			} else {
				deps = append(deps, d)
			}
		}
		s.Depends = deps
	}
	c.Services = out
	return nil
}

// Validate applies defaults and checks the whole config, including dependency cycles.
func (c *Config) Validate() error {
	if c.LogFormat != "text" && c.LogFormat != "json" {
		return fmt.Errorf("log_format must be text or json")
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown_timeout must be positive")
	}
	byName := map[string]*Service{}
	for _, s := range c.Services {
		if !nameRe.MatchString(s.Name) {
			return fmt.Errorf("service %q: invalid name", s.Name)
		}
		if byName[s.Name] != nil {
			return fmt.Errorf("service %q: defined twice", s.Name)
		}
		byName[s.Name] = s
		if len(s.Exec) == 0 {
			return fmt.Errorf("service %q: exec is required", s.Name)
		}
		if s.Type == "" {
			s.Type = "longrun"
		}
		if !slices.Contains([]string{"longrun", "oneshot", "cron"}, s.Type) {
			return fmt.Errorf("service %q: type must be longrun, oneshot or cron", s.Name)
		}
		if (s.Type == "cron") != (s.Schedule != "") {
			return fmt.Errorf("service %q: schedule is required for type cron and only valid there", s.Name)
		}
		if s.Type == "cron" {
			sched, err := cron.Parse(s.Schedule)
			if err != nil {
				return fmt.Errorf("service %q: %w", s.Name, err)
			}
			s.Cron = sched
		}
		if s.Restart == "" {
			s.Restart = "never"
		}
		if !slices.Contains([]string{"never", "on-failure", "always"}, s.Restart) {
			return fmt.Errorf("service %q: restart must be never, on-failure or always", s.Name)
		}
		if s.Type != "longrun" && (s.Restart != "never" || s.Ready != nil || s.Live != nil) {
			return fmt.Errorf("service %q: %s services take no restart, ready or live", s.Name, s.Type)
		}
		if s.Caps != nil {
			if _, err := priv.ParseCaps(*s.Caps); err != nil {
				return fmt.Errorf("service %q: %w", s.Name, err)
			}
		}
		for k, v := range s.Rlimits {
			if _, _, err := priv.ParseRlimit(k, v); err != nil {
				return fmt.Errorf("service %q: %w", s.Name, err)
			}
		}
		if s.StopSignal == "" {
			s.StopSignal = "SIGTERM"
		}
		if _, ok := Signals[s.StopSignal]; !ok {
			return fmt.Errorf("service %q: unknown stop_signal %q", s.Name, s.StopSignal)
		}
		if s.StopTimeout < 0 || s.WaitTimeout < 0 {
			return fmt.Errorf("service %q: stop_timeout and wait_timeout cannot be negative", s.Name)
		}
		if s.StopTimeout == 0 {
			s.StopTimeout = c.ShutdownTimeout
		}
		if err := s.validateExtras(); err != nil {
			return fmt.Errorf("service %q: %w", s.Name, err)
		}
		if err := s.Ready.validate(false); err != nil {
			return fmt.Errorf("service %q: ready: %w", s.Name, err)
		}
		if err := s.Live.validate(true); err != nil {
			return fmt.Errorf("service %q: live: %w", s.Name, err)
		}
	}
	for _, s := range c.Services {
		for _, d := range s.Depends {
			if byName[d] == nil {
				return fmt.Errorf("service %q: depends on unknown service %q", s.Name, d)
			}
		}
	}
	_, err := c.Order()
	return err
}

// validateExtras checks wait, dirs, templates, restart_limit, pre_stop, watch and logs.
func (s *Service) validateExtras() error {
	s.WaitProbes = nil
	for _, t := range s.Wait {
		p, err := ParseTarget(t)
		if err != nil {
			return fmt.Errorf("wait: %w", err)
		}
		s.WaitProbes = append(s.WaitProbes, p)
	}
	if s.WaitTimeout == 0 {
		s.WaitTimeout = time.Minute
	}
	for i := range s.Dirs {
		d := &s.Dirs[i]
		if !filepath.IsAbs(d.Path) {
			return fmt.Errorf("dirs: path %q must be absolute", d.Path)
		}
		var err error
		if d.ModeBits, err = parseMode(d.Mode, 0o755); err != nil {
			return fmt.Errorf("dirs: %s: %w", d.Path, err)
		}
	}
	for i := range s.Templates {
		t := &s.Templates[i]
		if t.Src == "" || !filepath.IsAbs(t.Dst) {
			return fmt.Errorf("templates: src and an absolute dst are required")
		}
		var err error
		if t.ModeBits, err = parseMode(t.Mode, 0o644); err != nil {
			return fmt.Errorf("templates: %s: %w", t.Dst, err)
		}
	}
	if err := s.validateSockets(); err != nil {
		return err
	}
	longrunOnly := map[string]bool{"restart_limit": s.RestartLimit != "", "pre_stop": len(s.PreStop) > 0, "watch": len(s.Watch) > 0, "restart_delay": s.RestartDelay != 0}
	for k, set := range longrunOnly {
		if set && s.Type != "longrun" {
			return fmt.Errorf("%s is only for longrun services", k)
		}
	}
	if s.Timeout < 0 || (s.Timeout > 0 && s.Type == "longrun") {
		return fmt.Errorf("timeout must be positive and is only for oneshot and cron services")
	}
	for _, k := range s.Secrets {
		if !envRe.MatchString(k) {
			return fmt.Errorf("secrets: %q is not a variable name", k)
		}
	}
	if s.RestartMode == "" {
		s.RestartMode = "stop"
	}
	switch s.RestartMode {
	case "stop":
	case "overlap":
		// Two instances share the port, so a probe of the port could be answered by the old one.
		if s.Type != "longrun" || len(s.Sockets) == 0 || s.Ready == nil || !s.Ready.Notify {
			return fmt.Errorf("restart_mode: overlap needs a longrun service with sockets and ready: {notify: true}")
		}
		if len(s.PreStop) > 0 {
			return fmt.Errorf("restart_mode: overlap takes no pre_stop: it could not tell the two instances apart")
		}
	default:
		return fmt.Errorf("restart_mode must be stop or overlap")
	}
	if s.RestartDelay < 0 {
		return fmt.Errorf("restart_delay cannot be negative")
	}
	if s.RestartDelay == 0 && s.Type == "longrun" {
		s.RestartDelay = time.Second
	}
	if s.RestartLimit != "" {
		n, d, ok := strings.Cut(s.RestartLimit, "/")
		burst, err1 := strconv.Atoi(n)
		window, err2 := time.ParseDuration(d)
		if !ok || err1 != nil || err2 != nil || burst < 1 || window <= 0 {
			return fmt.Errorf("restart_limit must look like 5/1m")
		}
		s.LimitBurst, s.LimitWindow = burst, window
	}
	if len(s.Watch) == 0 && s.OnChange != "" {
		return fmt.Errorf("on_change needs watch")
	}
	if len(s.Watch) > 0 && s.OnChange == "" {
		s.OnChange = "restart"
	}
	if _, ok := Signals[s.OnChange]; s.OnChange != "" && s.OnChange != "restart" && !ok {
		return fmt.Errorf("on_change must be restart or a signal name, got %q", s.OnChange)
	}
	for _, g := range append(slices.Clone(s.Logs), s.Watch...) {
		if _, err := filepath.Match(g, ""); err != nil || !filepath.IsAbs(g) {
			return fmt.Errorf("bad path or pattern %q", g)
		}
	}
	return nil
}

func (s *Service) validateSockets() error {
	seen := map[string]bool{}
	for i := range s.Sockets {
		k := &s.Sockets[i]
		if !nameRe.MatchString(k.Name) || seen[k.Name] {
			return fmt.Errorf("sockets: name %q is missing, invalid or repeated", k.Name)
		}
		seen[k.Name] = true
		network, addr, _ := strings.Cut(k.Listen, ":")
		switch network {
		case "tcp", "udp":
			_, port, err := net.SplitHostPort(addr)
			if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
				return fmt.Errorf("sockets: %s: listen %q must look like %s:[::]:443 or %s:0.0.0.0:80", k.Name, k.Listen, network, network)
			}
			if k.Mode != "" {
				return fmt.Errorf("sockets: %s: mode is only for unix sockets", k.Name)
			}
		case "unix":
			if !filepath.IsAbs(addr) || k.ReusePort {
				return fmt.Errorf("sockets: %s: unix needs an absolute path and takes no reuseport", k.Name)
			}
			var err error
			if k.ModeBits, err = parseMode(k.Mode, 0o666); err != nil {
				return fmt.Errorf("sockets: %s: %w", k.Name, err)
			}
		default:
			return fmt.Errorf("sockets: %s: listen %q must be tcp:host:port, udp:host:port or unix:/path", k.Name, k.Listen)
		}
	}
	return nil
}

func parseMode(s string, def os.FileMode) (os.FileMode, error) {
	if s == "" {
		return def, nil
	}
	m, err := strconv.ParseUint(s, 8, 32)
	if err != nil || m > 0o777 {
		return 0, fmt.Errorf("mode %q must be octal like 0750 (no setuid bits)", s)
	}
	return os.FileMode(m), nil
}

// ParseTarget parses a wait target: tcp:host:port, http(s)://... or file:/path.
func ParseTarget(t string) (*Probe, error) {
	var p Probe
	switch {
	case strings.HasPrefix(t, "tcp:"):
		p.TCP = t[4:]
	case strings.HasPrefix(t, "http://"), strings.HasPrefix(t, "https://"):
		p.HTTP = t
	case strings.HasPrefix(t, "file:"):
		p.File = t[5:]
	default:
		return nil, fmt.Errorf("bad target %q (tcp:host:port, http://..., file:/path)", t)
	}
	return &p, nil
}

func (p *Probe) validate(live bool) error {
	if p == nil {
		return nil
	}
	n := 0
	for _, set := range []bool{p.TCP != "", p.HTTP != "", p.File != "", len(p.Exec) > 0, p.Notify} {
		if set {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("needs exactly one of tcp, http, file, exec, notify")
	}
	if live && p.Notify {
		return fmt.Errorf("notify is only for ready")
	}
	if p.HTTP != "" && !strings.HasPrefix(p.HTTP, "http://") && !strings.HasPrefix(p.HTTP, "https://") {
		return fmt.Errorf("http must be an http:// or https:// URL")
	}
	if p.Timeout < 0 || p.Interval < 0 || p.Failures < 0 {
		return fmt.Errorf("timeout, interval and failures cannot be negative")
	}
	if !live && (p.Interval != 0 || p.Failures != 0) {
		return fmt.Errorf("interval and failures are only for live")
	}
	if p.Timeout == 0 {
		p.Timeout = 30 * time.Second
		if live {
			p.Timeout = 5 * time.Second
		}
	}
	if live && p.Interval == 0 {
		p.Interval = 10 * time.Second
	}
	if live && p.Failures == 0 {
		p.Failures = 3
	}
	return nil
}

// Order returns services sorted so dependencies come first.
func (c *Config) Order() ([]*Service, error) {
	byName := map[string]*Service{}
	for _, s := range c.Services {
		byName[s.Name] = s
	}
	state := map[string]int{} // 1 visiting, 2 done
	var out []*Service
	var visit func(s *Service, path []string) error
	visit = func(s *Service, path []string) error {
		switch state[s.Name] {
		case 1:
			return fmt.Errorf("dependency cycle: %s -> %s", strings.Join(path, " -> "), s.Name)
		case 2:
			return nil
		}
		state[s.Name] = 1
		for _, d := range s.Depends {
			if err := visit(byName[d], append(path, s.Name)); err != nil {
				return err
			}
		}
		state[s.Name] = 2
		out = append(out, s)
		return nil
	}
	for _, s := range c.Services {
		if err := visit(s, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}
