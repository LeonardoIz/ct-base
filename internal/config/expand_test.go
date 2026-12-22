package config

import (
	"strings"
	"testing"
	"time"
)

func TestExpandVariables(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("X_NUM", "030")
	t.Setenv("X_NULL", "null")
	t.Setenv("X_YAML", "a, restart: always]\nuser: root")
	t.Setenv("X_LIMIT", "3s")
	write(t, dir, "ct.yaml", "shutdown_timeout: ${X_LIMIT}\nlog_prefix: ${X_PREFIX:-false}\n")
	write(t, dir, "services.d/a.yaml", `exec: [/a, "${X_NUM}", "${X_NULL}", "${X_YAML}", "$${HOME} $HOME"]
env: {N: "${X_NUM}", D: "${X_DATE:-2026-01-02}"}
critical: "${X_CRIT:-true}"
stop_timeout: ${X_STOP:-7s}
live: {tcp: "127.0.0.1:${X_PORT:-80}", failures: "${X_FAIL:-5}"}
`)
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.ShutdownTimeout != 3*time.Second || c.LogPrefix {
		t.Errorf("ct.yaml: %+v", c)
	}
	s := c.Services[0]
	want := []string{"/a", "030", "null", "a, restart: always]\nuser: root", "${HOME} $HOME"}
	if strings.Join(s.Exec, "|") != strings.Join(want, "|") {
		t.Errorf("exec %q, want %q", s.Exec, want)
	}
	if s.User != "" || s.Restart != "never" {
		t.Errorf("a variable added keys: %+v", s)
	}
	if s.Env["N"] != "030" || s.Env["D"] != "2026-01-02" || !s.Critical || s.StopTimeout != 7*time.Second || s.Live.Failures != 5 || s.Live.TCP != "127.0.0.1:80" {
		t.Errorf("values: %+v live %+v", s, s.Live)
	}
}

func TestExpandErrors(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"unset":       {"exec: [/a, \"${X_UNSET}\"]\n", "a.yaml: line 1: exec[1]: X_UNSET is not set"},
		"message":     {"exec: [/a]\nready:\n  http: ${X_UNSET:?set the URL}\n", "line 3: ready.http: X_UNSET: set the URL"},
		"wrong type":  {"exec: [/a]\nreplicas: ${X_UNSET:-many}\n", "line 2: cannot unmarshal"},
		"shell":       {"exec: [sh, -c, 'echo ${#A}']\n", "$${"},
		"unknown key": {"exec: [/a]\nreplicas: ${X_UNSET:-1}\nrestar: x\n", "restar"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "services.d/a.yaml", tc.body)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDisabledServiceNeedsNoVariables(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "services.d/a.yaml", "enabled: ${X_ON:-false}\nexec: [/a, \"${X_UNSET:?required}\"]\n")
	if c, err := Load(dir); err != nil || len(c.Services) != 0 {
		t.Fatalf("got %+v, %v", c, err)
	}
	t.Setenv("X_ON", "true")
	if _, err := Load(dir); err == nil {
		t.Fatal("missing variable accepted once enabled")
	}
}

func TestLoadForCheck(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ct.yaml", "log_format: ${X_UNSET}\n")
	write(t, dir, "services.d/a.yaml", "exec: [/a]\nschedule: ${X_UNSET}\ntype: cron\ndepends: [b]\n")
	write(t, dir, "services.d/b.yaml", "exec: [/b]\n")
	c, err := LoadForCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Unresolved == nil || c.Services[0].Unresolved == nil || c.Services[1].Unresolved != nil || c.Services[0].Depends[0] != "b" {
		t.Fatalf("got %+v", c)
	}
	write(t, dir, "services.d/a.yaml", "exec: [/a, \"${X_UNSET}\"]\ndepends: [nope]\n")
	if _, err := LoadForCheck(dir); err == nil {
		t.Fatal("unknown dependency accepted")
	}
}
