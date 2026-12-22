package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func env(kv ...string) func(string) string {
	m := map[string]string{"NOTIFY_NAME": "app", "CT_PHASE": "event", "CT_EVENT": "failed", "CT_SERVICE": "backup",
		"CT_EXIT_CODE": "3", "CT_MESSAGE": "run failed with code 3"}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// request builds the request raw would send, with its decoded body.
func request(t *testing.T, raw string) (*http.Request, map[string]any) {
	t.Helper()
	tg, err := parseTarget(raw)
	if err != nil {
		t.Fatal(err)
	}
	r, err := tg(newEvent(env()))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return r, m
}

func TestTargets(t *testing.T) {
	const text = "🔴 app: backup failed: run failed with code 3"

	r, m := request(t, "ntfy://tk_abc@ntfy.example.com/sub/alerts")
	if r.URL.String() != "https://ntfy.example.com/sub/" || r.Header.Get("Authorization") != "Bearer tk_abc" ||
		m["topic"] != "alerts" || m["title"] != "app: backup failed" || m["message"] != "run failed with code 3" || m["priority"] != 4.0 {
		t.Errorf("ntfy: %s %v %v", r.URL, r.Header, m)
	}
	r, _ = request(t, "ntfy+http://me:pw@ntfy:8080/alerts")
	if u, p, _ := r.BasicAuth(); r.URL.String() != "http://ntfy:8080/" || u != "me" || p != "pw" {
		t.Errorf("ntfy+http: %s %v", r.URL, r.Header)
	}

	r, m = request(t, "telegram://123:AbC-d_e@-100987")
	if r.URL.String() != "https://api.telegram.org/bot123:AbC-d_e/sendMessage" || m["chat_id"] != "-100987" || m["text"] != text {
		t.Errorf("telegram: %s %v", r.URL, m)
	}
	if _, m = request(t, "telegram://123:AbC@mychannel"); m["chat_id"] != "@mychannel" {
		t.Errorf("telegram channel: %v", m)
	}

	r, m = request(t, "https://discord.com/api/webhooks/1/tok")
	if r.URL.String() != "https://discord.com/api/webhooks/1/tok" || m["content"] != text || m["allowed_mentions"] == nil {
		t.Errorf("discord: %s %v", r.URL, m)
	}

	r, m = request(t, "https://hooks.example.com/x?key=1")
	if r.URL.String() != "https://hooks.example.com/x?key=1" || m["name"] != "app" || m["event"] != "failed" || m["service"] != "backup" ||
		m["exit_code"] != 3.0 || m["text"] != text || m["time"] == "" {
		t.Errorf("webhook: %s %v", r.URL, m)
	}
}

func TestBadSettings(t *testing.T) {
	for name, e := range map[string]func(string) string{
		"no url":         env(),
		"no topic":       env("NOTIFY_URL", "ntfy://SECRET@host/"),
		"no token":       env("NOTIFY_URL", "telegram://SECRET@1"),
		"no scheme":      env("NOTIFY_URL", "example.com/SECRET"),
		"unknown scheme": env("NOTIFY_URL", "slack://SECRET@host"),
		"unparsable":     env("NOTIFY_URL", "https://SECRET:x y"),
		"second is bad":  env("NOTIFY_URL", "https://ok.example.com foo://SECRET"),
		"events":         env("NOTIFY_URL", "https://x.example.com/SECRET", "NOTIFY_EVENTS", "failed,recovered"),
		"enabled":        env("NOTIFY_ENABLED", "maybe"),
	} {
		get := e
		err := run(false, func(k string) string {
			if k == "CT_PHASE" {
				return "init"
			}
			return get(k)
		})
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := run(false, env("NOTIFY_ENABLED", "false")); err != nil {
		t.Errorf("disabled: %v", err)
	}
}

func TestSend(t *testing.T) {
	var calls, status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := calls.Add(1); n == 1 {
			w.WriteHeader(int(status.Load()))
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		name         string
		first, calls int32
		ok           bool
		env          []string
	}{
		{"retries a server error", 503, 2, true, nil},
		{"retries when rate limited", 429, 2, true, nil},
		{"gives up when rejected", 403, 1, false, nil},
		{"does not follow a redirect", 302, 1, false, nil},
		{"init sends nothing", 200, 0, true, []string{"CT_PHASE", "init"}},
		{"filtered event", 200, 0, true, []string{"NOTIFY_EVENTS", "recovered"}},
		{"unknown event from a newer ct", 200, 0, true, []string{"CT_EVENT", "new"}},
	} {
		calls.Store(0)
		status.Store(tc.first)
		err := run(false, env(append([]string{"NOTIFY_URL", srv.URL + "/SECRET"}, tc.env...)...))
		if (err == nil) != tc.ok || calls.Load() != tc.calls {
			t.Errorf("%s: %v after %d calls", tc.name, err, calls.Load())
		}
	}

	// One target down: the other still gets it, and the error does not show the URL.
	calls.Store(1)
	defer func(d time.Duration) { limit = d }(limit)
	limit = time.Second
	err := run(true, env("NOTIFY_URL", "http://127.0.0.1:1/SECRET "+srv.URL))
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "URL 1") || calls.Load() != 2 {
		t.Errorf("partial failure: %v, %d calls", err, calls.Load())
	}
}
