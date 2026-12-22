package supervisor

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/priv"
)

// LoadFileEnv expands FILE__NAME=/path (linuxserver.io convention) and NAME_FILE=/run/secrets/...
// (official images' convention) into NAME=<file contents>. NAME_FILE only counts when it
// points into /run/secrets, so ordinary path variables such as SSL_CERT_FILE stay untouched.
// Services inherit the result.
var secretsDir = "/run/secrets/"

func LoadFileEnv() error {
	for _, kv := range os.Environ() {
		k, path, _ := strings.Cut(kv, "=")
		name, ok := strings.CutPrefix(k, "FILE__")
		if !ok {
			name, ok = strings.CutSuffix(k, "_FILE")
			ok = ok && strings.HasPrefix(filepath.Clean(path), secretsDir)
		}
		if !ok || name == "" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
		os.Setenv(name, strings.TrimRight(string(b), "\r\n"))
		os.Unsetenv(k)
	}
	return nil
}

// serviceEnv builds the environment and credentials for one service:
// inherited env, then HOME/USER of the target user, then the service's own env.
func serviceEnv(s *config.Service) ([]string, *syscall.Credential, error) {
	env := map[string]string{}
	var keys []string
	set := func(k, v string) {
		if _, ok := env[k]; !ok {
			keys = append(keys, k)
		}
		env[k] = v
	}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "LISTEN_FDS", "LISTEN_FDNAMES", "LISTEN_PID":
			// Sockets passed to ct itself (podman, systemd) are not this service's; its own
			// come from socketEnv. Main keeps them, as it would without ct.
			if !s.Main {
				continue
			}
		}
		if slices.Contains(s.Hidden, k) {
			continue
		}
		set(k, v)
	}
	var cred *syscall.Credential
	if s.User != "" {
		c, u, err := priv.ResolveUser(s.User)
		if err != nil {
			return nil, nil, fmt.Errorf("user %q: %w", s.User, err)
		}
		cred = c
		if u != nil {
			set("HOME", u.HomeDir)
			set("USER", u.Username)
		}
	}
	for k, v := range s.Env {
		set(k, v)
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + env[k]
	}
	return out, cred, nil
}

// ServiceCommand resolves argv as service s would run it: s's environment (inherited env,
// HOME/USER of its user, its env) and argv[0] looked up on that environment's PATH.
func ServiceCommand(s *config.Service, argv []string) (path string, env []string, err error) {
	if env, _, err = serviceEnv(s); err != nil {
		return "", nil, err
	}
	path, err = lookPath(argv[0], envLookup(env, "PATH"))
	return path, env, err
}

func envLookup(env []string, key string) string {
	v, _ := envGet(env, key)
	return v
}

// lookPath resolves name against the service's own PATH (exec.LookPath only sees ours).
func lookPath(name, path string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	if path == "" {
		path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errors.New(name + ": executable not found in PATH")
}

// Check runs one tcp, http or file probe attempt (exec probes need the supervisor).
func Check(r *config.Probe) bool {
	switch {
	case r.TCP != "":
		c, err := net.DialTimeout("tcp", r.TCP, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	case r.HTTP != "":
		return httpOK(r.HTTP)
	default:
		_, err := os.Stat(r.File)
		return err == nil
	}
}

// Dialer opens a probe connection to addr (host:port); serverName is the URL's host.
type Dialer func(addr, serverName string, timeout time.Duration) (net.Conn, error)

type scheme struct {
	port string
	dial Dialer
}

// schemes are the URL schemes http probes accept; modules add more (https, see modules/https).
var schemes = map[string]scheme{
	"http": {"80", func(addr, _ string, timeout time.Duration) (net.Conn, error) {
		return net.DialTimeout("tcp", addr, timeout)
	}},
}

// AddScheme registers a probe URL scheme. Call it from init() only.
func AddScheme(name, defaultPort string, dial Dialer) { schemes[name] = scheme{defaultPort, dial} }

// CheckURL reports an http probe URL whose scheme this build cannot handle.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if _, ok := schemes[u.Scheme]; !ok {
		return fmt.Errorf("%s: %s probes need a module compiled in (see modules/https)", raw, u.Scheme)
	}
	return nil
}

// CheckSchemes runs CheckURL on every http probe and wait target in cfg.
func CheckSchemes(cfg *config.Config) error {
	for _, s := range cfg.Services {
		for _, p := range append([]*config.Probe{s.Ready, s.Live}, s.WaitProbes...) {
			if p != nil && p.HTTP != "" {
				if err := CheckURL(p.HTTP); err != nil {
					return fmt.Errorf("service %q: %w", s.Name, err)
				}
			}
		}
	}
	return nil
}

// CheckSecrets reports a secret that a service lists and the container does not have.
func CheckSecrets(cfg *config.Config) error {
	for _, s := range cfg.Services {
		for _, k := range s.Secrets {
			if _, ok := os.LookupEnv(k); !ok && !slices.Contains(s.Optional, k) {
				return fmt.Errorf("service %q: secret %s is not set (as %s, %s_FILE=%s… or FILE__%s)", s.Name, k, k, k, secretsDir, k)
			}
		}
	}
	return nil
}

// httpOK does a plain HTTP/1.0 GET and accepts any status below 400.
// shortcut: no redirects; net/http would add ~3 MB to the binary for a local probe.
func httpOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	sc, ok := schemes[u.Scheme]
	if !ok {
		return false
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), sc.port)
	}
	c, err := sc.dial(host, u.Hostname(), time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	fmt.Fprintf(c, "GET %s HTTP/1.0\r\nHost: %s\r\n\r\n", u.RequestURI(), u.Host)
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false
	}
	var code int
	_, err = fmt.Sscanf(line, "HTTP/%s %d", new(string), &code)
	return err == nil && code > 0 && code < 400
}

// CheckService reports problems `ct check` can find before runtime: an unknown
// user or an executable missing from the service's PATH.
func CheckService(s *config.Service) error {
	env, _, err := serviceEnv(s)
	if err != nil {
		return err
	}
	for _, argv := range [][]string{s.Exec, probeExec(s.Ready), probeExec(s.Live), s.PreStop} {
		if len(argv) == 0 {
			continue
		}
		if _, err := lookPath(argv[0], envLookup(env, "PATH")); err != nil {
			return err
		}
	}
	for _, t := range s.Templates {
		if _, err := os.Stat(t.Src); err != nil {
			return fmt.Errorf("template: %w", err)
		}
	}
	for _, d := range s.Dirs {
		if d.Owner != "" {
			if _, _, err := priv.ResolveUser(d.Owner); err != nil {
				return fmt.Errorf("dirs: owner %q: %w", d.Owner, err)
			}
		}
	}
	return nil
}

func probeExec(p *config.Probe) []string {
	if p == nil {
		return nil
	}
	return p.Exec
}

// CheckHooks reports hook files that would be skipped because they are not executable.
func CheckHooks(dir string) error {
	for _, phase := range []string{"init", "event", "finish"} {
		files, _ := filepath.Glob(filepath.Join(dir, "hooks", phase+".d", "*"))
		for _, f := range files {
			if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 == 0 {
				return fmt.Errorf("hook %s is not executable", f)
			}
		}
	}
	return nil
}
