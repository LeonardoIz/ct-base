package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMissingDir(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope"))
	if err != nil || len(c.Services) != 0 {
		t.Fatalf("got %v, %v", c, err)
	}
}

func TestLoadDefaultsAndOrder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ct.yaml", "shutdown_timeout: 3s\n")
	write(t, dir, "services.d/app.yaml", "exec: [/app]\ndepends: [migrate]\nready: {tcp: ':80'}\n")
	write(t, dir, "services.d/migrate.yml", "type: oneshot\nexec: [/migrate]\n")
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := c.Order()
	if o[0].Name != "migrate" || o[1].Name != "app" {
		t.Fatalf("order: %s, %s", o[0].Name, o[1].Name)
	}
	app := o[1]
	if app.Restart != "never" || app.StopTimeout != 3*time.Second || app.Ready.Timeout != 30*time.Second || app.StopSignal != "SIGTERM" {
		t.Fatalf("defaults: %+v", app)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string][]string{
		"field typo":    {"services.d/a.yaml", "exec: [/a]\nrestar: always\n", "restar"},
		"no exec":       {"services.d/a.yaml", "type: oneshot\n", "exec is required"},
		"bad restart":   {"services.d/a.yaml", "exec: [/a]\nrestart: sometimes\n", "restart must be"},
		"unknown dep":   {"services.d/a.yaml", "exec: [/a]\ndepends: [b]\n", "unknown service"},
		"self cycle":    {"services.d/a.yaml", "exec: [/a]\ndepends: [a]\n", "cycle"},
		"two probes":    {"services.d/a.yaml", "exec: [/a]\nready: {tcp: ':1', file: /x}\n", "exactly one"},
		"bad signal":    {"services.d/a.yaml", "exec: [/a]\nstop_signal: SIGFOO\n", "stop_signal"},
		"oneshot ready": {"services.d/a.yaml", "type: oneshot\nexec: [/a]\nready: {file: /x}\n", "oneshot"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc[0], tc[1])
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc[2]) {
				t.Fatalf("want error containing %q, got %v", tc[2], err)
			}
		})
	}
}

func TestExamplesLoad(t *testing.T) {
	dirs, _ := filepath.Glob("../../examples/*/services.d")
	more, _ := filepath.Glob("../../examples/*/rootfs/etc/ct/services.d")
	dirs = append(dirs, more...)
	if len(dirs) == 0 {
		t.Fatal("no examples found")
	}
	for _, d := range dirs {
		if _, err := Load(filepath.Dir(d)); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
}

func TestCycle(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "services.d/a.yaml", "exec: [/a]\ndepends: [b]\n")
	write(t, dir, "services.d/b.yaml", "exec: [/b]\ndepends: [a]\n")
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("want cycle error, got %v", err)
	}
}

func TestValidateTwiceAndNewFields(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ct.yaml", "log_format: json\n")
	write(t, dir, "services.d/web.yaml", "exec: [/w]\nready: {tcp: ':80'}\nlive: {exec: [/check]}\ncaps: []\nno_new_privs: true\nrlimits: {nofile: '1024:2048'}\n")
	write(t, dir, "services.d/backup.yaml", "type: cron\nschedule: '@daily'\nexec: [/b]\n")
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("second Validate: %v", err)
	}
	var web, backup *Service
	for _, s := range c.Services {
		if s.Name == "web" {
			web = s
		} else {
			backup = s
		}
	}
	if !web.Hardened() || web.Live.Interval != 10*time.Second || web.Live.Failures != 3 || web.Live.Timeout != 5*time.Second || web.Ready.Interval != 0 {
		t.Fatalf("web: %+v live=%+v ready=%+v", web, web.Live, web.Ready)
	}
	if backup.Cron == nil || backup.Hardened() {
		t.Fatalf("backup: %+v", backup)
	}
}

func TestNewFieldErrors(t *testing.T) {
	cases := map[string][]string{
		"cron no schedule":  {"type: cron\nexec: [/a]\n", "schedule is required"},
		"schedule longrun":  {"exec: [/a]\nschedule: '@daily'\n", "schedule is required"},
		"bad schedule":      {"type: cron\nschedule: 'x'\nexec: [/a]\n", "cron"},
		"cron restart":      {"type: cron\nschedule: '@daily'\nexec: [/a]\nrestart: always\n", "cron services"},
		"bad cap":           {"exec: [/a]\ncaps: [FLY]\n", "unknown capability"},
		"bad rlimit":        {"exec: [/a]\nrlimits: {nofile: abc}\n", "rlimit"},
		"interval in ready": {"exec: [/a]\nready: {tcp: ':1', interval: 1s}\n", "only for live"},
		"live two probes":   {"exec: [/a]\nlive: {tcp: ':1', exec: [/c]}\n", "exactly one"},
		"bad wait":          {"exec: [/a]\nwait: [db:5432]\n", "bad target"},
		"relative dir":      {"exec: [/a]\ndirs: [{path: data}]\n", "absolute"},
		"bad dir mode":      {"exec: [/a]\ndirs: [{path: /d, mode: '4755'}]\n", "octal"},
		"template no dst":   {"exec: [/a]\ntemplates: [{src: /t}]\n", "dst"},
		"bad restart_limit": {"exec: [/a]\nrestart: always\nrestart_limit: lots\n", "restart_limit"},
		"oneshot pre_stop":  {"type: oneshot\nexec: [/a]\npre_stop: [/b]\n", "only for longrun"},
		"on_change alone":   {"exec: [/a]\non_change: SIGHUP\n", "needs watch"},
		"bad on_change":     {"exec: [/a]\nwatch: [/c]\non_change: SIGFOO\n", "on_change"},
		"relative logs":     {"exec: [/a]\nlogs: ['*.log']\n", "bad path"},
		"overlap no socket": {"exec: [/a]\nrestart_mode: overlap\nready: {notify: true}\n", "needs a longrun service with sockets"},
		"overlap no notify": {"exec: [/a]\nrestart_mode: overlap\nready: {tcp: ':1'}\nsockets: [{name: a, listen: 'tcp::1'}]\n", "ready: {notify: true}"},
		"overlap pre_stop":  {"exec: [/a]\nrestart_mode: overlap\nready: {notify: true}\nsockets: [{name: a, listen: 'tcp::1'}]\npre_stop: [/b]\n", "no pre_stop"},
		"bad restart_mode":  {"exec: [/a]\nrestart_mode: fast\n", "stop or overlap"},
		"oneshot replicas":  {"type: oneshot\nexec: [/a]\nreplicas: 2\n", "replicas"},
		"bad enabled":       {"exec: [/a]\nenabled: maybe\n", "not a boolean"},
		"negative stop":     {"exec: [/a]\nstop_timeout: -1s\n", "negative"},
		"negative interval": {"exec: [/a]\nlive: {tcp: ':1', interval: -1s}\n", "negative"},
		"socket no name":    {"exec: [/a]\nsockets: [{listen: 'tcp::80'}]\n", "name"},
		"socket twice":      {"exec: [/a]\nsockets: [{name: x, listen: 'tcp::80'}, {name: x, listen: 'tcp::81'}]\n", "repeated"},
		"socket colon name": {"exec: [/a]\nsockets: [{name: 'a:b', listen: 'tcp::80'}]\n", "invalid"},
		"socket bad scheme": {"exec: [/a]\nsockets: [{name: x, listen: 'sctp::80'}]\n", "must be tcp:"},
		"socket no port":    {"exec: [/a]\nsockets: [{name: x, listen: 'tcp:0.0.0.0'}]\n", "must look like"},
		"socket port 0":     {"exec: [/a]\nsockets: [{name: x, listen: 'udp:[::]:0'}]\n", "must look like"},
		"unix relative":     {"exec: [/a]\nsockets: [{name: x, listen: 'unix:a.sock'}]\n", "absolute"},
		"unix reuseport":    {"exec: [/a]\nsockets: [{name: x, listen: 'unix:/a.sock', reuseport: true}]\n", "reuseport"},
		"tcp mode":          {"exec: [/a]\nsockets: [{name: x, listen: 'tcp::80', mode: '0600'}]\n", "only for unix"},
		"negative delay":    {"exec: [/a]\nrestart_delay: -1s\n", "negative"},
		"oneshot delay":     {"type: oneshot\nexec: [/a]\nrestart_delay: 1s\n", "only for longrun"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "services.d/a.yaml", tc[0])
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc[1]) {
				t.Fatalf("want error containing %q, got %v", tc[1], err)
			}
		})
	}
	dir := t.TempDir()
	write(t, dir, "ct.yaml", "log_format: xml\n")
	if _, err := Load(dir); err == nil {
		t.Fatal("bad log_format accepted")
	}
}

func TestEnabledDisableReplicas(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "services.d/web.yaml", "exec: [/w]\ndepends: [migrate, worker, cache]\nwatch: [/etc/x]\nrestart: always\nrestart_limit: 3/30s\n")
	write(t, dir, "services.d/migrate.yaml", "type: oneshot\nexec: [/m]\nenabled: ${RUN_MIGRATIONS:-false}\n")
	write(t, dir, "services.d/worker.yaml", "exec: [/wk]\nreplicas: 3\nenv: {A: b}\n")
	write(t, dir, "services.d/cache.yaml", "exec: [/c]\n")
	t.Setenv("CT_DISABLE", "cache, other")
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var web *Service
	for _, s := range c.Services {
		names = append(names, s.Name)
		if s.Name == "web" {
			web = s
		}
		if strings.HasPrefix(s.Name, "worker-") && (s.Env["CT_INSTANCE"] != s.Name[7:] || s.Env["A"] != "b") {
			t.Errorf("%s env %v", s.Name, s.Env)
		}
	}
	if strings.Join(names, " ") != "web worker-0 worker-1 worker-2" {
		t.Fatalf("services: %v", names)
	}
	if strings.Join(web.Depends, " ") != "worker-0 worker-1 worker-2" || web.OnChange != "restart" || web.LimitBurst != 3 || web.LimitWindow != 30*time.Second {
		t.Fatalf("web: %+v", web)
	}
	t.Setenv("RUN_MIGRATIONS", "true")
	if c, _ = Load(dir); len(c.Services) != 5 {
		t.Fatalf("migrate should be enabled: %d services", len(c.Services))
	}
}
