package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var sampleServices = []service{
	{Name: "web", Type: "longrun", State: "ready", Healthy: true, Pid: 10, Runs: 2, Failures: 1, ExitCode: 137, StartedAt: 1766400000, FinishedAt: 1766399999},
	{Name: "job", Type: "cron", State: "scheduled", Healthy: true},
}

func sampleMetrics() ([]metric, error) {
	return build(sampleServices, map[int]process{
		1: {parent: 0, cpu: 9, rss: 9}, 10: {parent: 1, cpu: 1.5, rss: 4096}, 11: {parent: 10, cpu: 0.25, rss: 4096}, 12: {parent: 11, rss: 1}, 20: {parent: 1, cpu: 7},
	}), nil
}

func TestRender(t *testing.T) {
	ms, _ := sampleMetrics()
	text, open := string(render(ms, false)), string(render(ms, true))
	for _, want := range []string{
		"# TYPE ct_service_healthy gauge\nct_service_healthy{service=\"web\",type=\"longrun\"} 1\n",
		"ct_service_state{service=\"web\",state=\"ready\"} 1\n",
		"ct_service_state{service=\"web\",state=\"failed\"} 0\n",
		"ct_service_last_exit_code{service=\"web\"} 137\n",
		"ct_service_last_start_timestamp_seconds{service=\"web\"} 1766400000\n",
		"ct_service_cpu_seconds_total{service=\"web\"} 1.75\n", // with children, without ct's other ones
		"ct_service_memory_bytes{service=\"web\"} 8193\n",
		"ct_service_processes{service=\"web\"} 3\n",
	} {
		if !strings.Contains(text, want) || !strings.Contains(open, want[strings.Index(want, "ct_service"):]) && !strings.HasPrefix(want, "#") {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	for _, no := range []string{"last_success", `last_exit_code{service="job"}`, `cpu_seconds_total{service="job"}`} {
		if strings.Contains(text, no) {
			t.Errorf("%s has no value yet, but is there", no)
		}
	}
	if !strings.Contains(text, "# TYPE ct_service_starts_total counter\n") || strings.Contains(text, "# EOF") {
		t.Errorf("text format:\n%s", text)
	}
	if !strings.Contains(open, "# TYPE ct_service_cpu_seconds counter\n# UNIT ct_service_cpu_seconds seconds\nct_service_cpu_seconds_total{") || !strings.HasSuffix(open, "\n# EOF\n") {
		t.Errorf("OpenMetrics:\n%s", open)
	}
}

func TestHandler(t *testing.T) {
	get := func(h http.Handler, header, value string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.Header.Set(header, value)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	h := handler("s3cret", sampleMetrics)
	for value, want := range map[string]int{"": 401, "Bearer nope": 401, "s3cret": 401, "Bearer s3cret": 200} {
		if w := get(h, "Authorization", value); w.Code != want {
			t.Errorf("Authorization %q: %d, want %d", value, w.Code, want)
		}
	}
	h = handler("", sampleMetrics)
	if ct := get(h, "Accept", "text/plain").Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("content type %q", ct)
	}
	if ct := get(h, "Accept", "application/openmetrics-text;version=1.0.0;q=0.6,text/plain;q=0.3").Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/openmetrics-text; version=1.0.0") {
		t.Errorf("content type %q", ct)
	}
	h = handler("", func() ([]metric, error) { return nil, errors.New("ct is gone") })
	if w := get(h, "Accept", "*/*"); w.Code != 503 {
		t.Errorf("without ct: %d, want 503", w.Code)
	}
}

func TestPush(t *testing.T) {
	type request struct {
		path, auth, contentType string
		body                    []byte
	}
	got := make(chan request, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- request{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), b}
	}))
	defer srv.Close()
	s, err := load(func(k string) string {
		return map[string]string{"METRICS_OTLP_ENDPOINT": srv.URL + "/api/otlp/", "METRICS_OTLP_HEADERS": "Authorization=Basic%20YTpi, X-Org=1", "METRICS_NAME": "app"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go push(ctx, s, sampleMetrics)
	var r request
	select {
	case r = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing sent")
	}
	if r.path != "/api/otlp/v1/metrics" || r.auth != "Basic YTpi" || r.contentType != "application/json" {
		t.Fatalf("request %+v", r)
	}
	var body struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name, Unit string
					Sum        *struct {
						AggregationTemporality int
						IsMonotonic            bool
						DataPoints             []struct{ TimeUnixNano string }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	for _, m := range body.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		if m.Name == "ct.service.cpu" {
			if m.Unit != "s" || m.Sum == nil || !m.Sum.IsMonotonic || m.Sum.AggregationTemporality != 2 || len(m.Sum.DataPoints[0].TimeUnixNano) != 19 {
				t.Fatalf("cpu: %+v", m)
			}
			return
		}
	}
	t.Fatalf("no ct.service.cpu in %s", r.body)
}

func TestSettings(t *testing.T) {
	for _, tc := range []struct{ key, value, want string }{
		{"METRICS_LISTEN", "9465", "must look like"},
		{"METRICS_LISTEN", "off", "needs METRICS_OTLP_ENDPOINT"},
		{"METRICS_OTLP_ENDPOINT", "SECRET@host:4318", "must be an http"},
		{"METRICS_OTLP_HEADERS", "SECRET", "entry 1 must look like"},
		{"METRICS_OTLP_HEADERS", "A=SECRET\nX: y", "entry 1 must look like"},
		{"METRICS_OTLP_INTERVAL", "60", "duration"},
	} {
		_, err := load(func(k string) string {
			if k == tc.key {
				return tc.value
			}
			return ""
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s=%q: %v, want %q", tc.key, tc.value, err, tc.want)
		}
	}
}

func TestParseStat(t *testing.T) {
	p, ok := parseStat("42 (a) b (c) S 7 42 42 0 -1 4194560 100 0 0 0 150 50 20 30 20 0 1 0 100 1000 3 18446744073709551615 1")
	if !ok || p.parent != 7 || p.cpu != 2.5 || p.rss == 0 {
		t.Fatalf("%+v %t", p, ok)
	}
	if _, ok := parseStat("42 (x) S 7"); ok {
		t.Fatal("short line accepted")
	}
}
