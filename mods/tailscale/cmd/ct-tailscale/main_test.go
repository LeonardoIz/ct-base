package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func env(kv ...string) func(string) string {
	m := map[string]string{"TS_HOSTNAME": "app"}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestArgs(t *testing.T) {
	if got := strings.Join(upArgs(env("TS_AUTHKEY", "SECRET", "TS_EXTRA_ARGS", " --advertise-tags=tag:x  --ssh"), "/run/key"), " "); got !=
		"up --reset --accept-dns=false --hostname=app --auth-key=file:/run/key --advertise-tags=tag:x --ssh" {
		t.Errorf("up: %s", got)
	}
	if got := strings.Join(daemonArgs(env()), " "); strings.Contains(got, "socks5") || !strings.Contains(got, "--tun=userspace-networking") {
		t.Errorf("tailscaled: %s", got)
	}
	if got := strings.Join(daemonArgs(env("TS_PROXY", "localhost:1055")), " "); !strings.HasSuffix(got, "--socks5-server=localhost:1055 --outbound-http-proxy-listen=localhost:1055") {
		t.Errorf("tailscaled with a proxy: %s", got)
	}
}

func TestPublishArgs(t *testing.T) {
	for _, tc := range []struct{ port, funnel, want string }{
		{"", "", ""},
		{"", "false", ""},
		{"8080", "", "serve --bg http://127.0.0.1:8080"},
		{"8080", "false", "serve --bg http://127.0.0.1:8080"},
		{"8080", "true", "funnel --bg http://127.0.0.1:8080"},
	} {
		got, err := publishArgs(env("TS_SERVE_PORT", tc.port, "TS_FUNNEL", tc.funnel))
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%+v: %q, %v", tc, got, err)
		}
	}
	for _, e := range []func(string) string{
		env("TS_FUNNEL", "true"),
		env("TS_SERVE_PORT", "8080", "TS_FUNNEL", "yes please"),
		env("TS_SERVE_PORT", "http"),
		env("TS_SERVE_PORT", "0"),
	} {
		if got, err := publishArgs(e); err == nil {
			t.Errorf("accepted: %q", got)
		}
	}
}

func TestConnected(t *testing.T) {
	for in, ok := range map[string]bool{
		`{"BackendState":"Running","Self":{"Online":true}}`:  true,
		`{"BackendState":"Running","Self":{"Online":false}}`: false,
		`{"BackendState":"NeedsLogin","Self":null}`:          false,
	} {
		var st nodeStatus
		if err := json.Unmarshal([]byte(in), &st); err != nil {
			t.Fatal(err)
		}
		if err := st.connected(); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
}
