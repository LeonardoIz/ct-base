package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOverrides(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "services.d/a.yaml", `exec: [/a, "${X_UNSET}"]
user: app
env: {A: "1", B: "2", C: "3"}
live: {tcp: ":1"}
restart: always
stop_timeout: 5s
`)
	write(t, dir, "services.d/a.d/20-b.yml", "env: {B: later}\n")
	write(t, dir, "services.d/a.d/10-a.yaml", "exec: [/b]\nuser: null\nenv: {B: over, C: null, D: \"${X_D:-4}\"}\nlive: null\nstop_timeout: 7s\n")
	write(t, dir, "services.d/a.d/empty.yaml", "# nothing\n")
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := c.Services[0]
	if len(c.Services) != 1 || !slices.Equal(s.Exec, []string{"/b"}) || s.User != "" || s.Live != nil || s.Restart != "always" || s.StopTimeout != 7*time.Second {
		t.Fatalf("got %+v", s)
	}
	if len(s.Env) != 3 || s.Env["A"] != "1" || s.Env["B"] != "later" || s.Env["D"] != "4" {
		t.Fatalf("env %v", s.Env)
	}

	write(t, dir, "services.d/a.d/30-off.yaml", "enabled: false\n")
	if c, err := Load(dir); err != nil || len(c.Services) != 0 {
		t.Fatalf("not disabled by an override: %v", err)
	}
}

func TestOverrideErrors(t *testing.T) {
	for name, tc := range map[string]struct{ file, body, want string }{
		"typo":       {"services.d/a.d/x.yaml", "usr: app\n", "x.yaml: "},
		"no service": {"services.d/b.d/x.yaml", "user: app\n", "does not exist"},
		"not a map":  {"services.d/a.d/x.yaml", "[1]\n", "x.yaml"},
		"bad value":  {"services.d/a.d/x.yaml", "restart: sometimes\n", "restart must be"},
		"bad type":   {"services.d/a.d/x.yaml", "replicas: many\n", "a.yaml (with a.d)"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "services.d/a.yaml", "exec: [/a]\n")
			write(t, dir, tc.file, tc.body)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSecretsHiddenFromOthers(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "services.d/a.yaml", "exec: [/a]\nsecrets: [DB, KEY]\n")
	write(t, dir, "services.d/b.yaml", "exec: [/b]\nsecrets: [DB]\n")
	write(t, dir, "services.d/c.yaml", "exec: [/c]\n")
	write(t, dir, "services.d/off.yaml", "exec: [/d]\nenabled: false\nsecrets: [OFF]\n")
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"OFF", "KEY OFF", "DB KEY OFF"} {
		if got := strings.Join(c.Services[i].Hidden, " "); got != want {
			t.Errorf("%s: hidden %q, want %q", c.Services[i].Name, got, want)
		}
	}
}

func TestTimeoutAndNotifyValidation(t *testing.T) {
	for body, ok := range map[string]bool{
		"exec: [/a]\ntype: oneshot\ntimeout: 5s\n":      true,
		"exec: [/a]\ntimeout: 5s\n":                     false,
		"exec: [/a]\ntype: oneshot\ntimeout: -5s\n":     false,
		"exec: [/a]\nready: {notify: true}\n":           true,
		"exec: [/a]\nready: {notify: true, file: /x}\n": false,
		"exec: [/a]\nlive: {notify: true}\n":            false,
		"exec: [/a]\nsecrets: [not-a-name]\n":           false,
	} {
		dir := t.TempDir()
		write(t, dir, "services.d/a.yaml", body)
		if _, err := Load(dir); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}
