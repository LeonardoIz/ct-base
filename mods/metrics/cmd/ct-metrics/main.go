// ct-metrics publishes the state and resource usage of ct's services: to be scraped, in the
// Prometheus and OpenMetrics formats, and pushed with OTLP/HTTP. See the mod's README.
//
//	ct-metrics run      serve and push
//	ct-metrics check    exit 0 if /metrics answers (liveness probe)
//	ct-metrics print    print the metrics once
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type settings struct {
	listen   string // "" if off
	token    string
	name     string
	otlpURL  string // "" if off
	headers  http.Header
	interval time.Duration
}

func main() {
	cmd := ""
	if len(os.Args) == 2 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "run", "check":
		var s settings
		if s, err = load(os.Getenv); err != nil {
			break
		}
		if cmd == "check" {
			err = check(s)
		} else {
			err = run(s)
		}
	case "print":
		var ms []metric
		if ms, err = collect(); err == nil {
			os.Stdout.Write(render(ms, false))
		}
	default:
		fmt.Println("usage: ct-metrics run | check | print")
		if cmd != "help" {
			os.Exit(2)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ct-metrics:", err)
		os.Exit(1)
	}
}

func load(env func(string) string) (settings, error) {
	s := settings{listen: env("METRICS_LISTEN"), token: env("METRICS_TOKEN"), name: env("METRICS_NAME"), interval: time.Minute}
	switch s.listen {
	case "":
		s.listen = ":9465"
	case "off":
		s.listen = ""
	default:
		if _, _, err := net.SplitHostPort(s.listen); err != nil {
			return s, errors.New("METRICS_LISTEN must look like :9465 or 127.0.0.1:9465, or be off")
		}
	}
	if s.name == "" {
		s.name, _ = os.Hostname()
	}
	if v := env("METRICS_OTLP_ENDPOINT"); v != "" {
		u, err := url.Parse(v)
		// The value is not shown: it may have credentials.
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return s, errors.New("METRICS_OTLP_ENDPOINT must be an http:// or https:// URL")
		}
		s.otlpURL = u.JoinPath("v1/metrics").String()
	}
	if s.listen == "" && s.otlpURL == "" {
		return s, errors.New("METRICS_LISTEN=off needs METRICS_OTLP_ENDPOINT")
	}
	if v := env("METRICS_OTLP_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return s, fmt.Errorf("METRICS_OTLP_INTERVAL: %q must be a duration of at least 1s", v)
		}
		s.interval = d
	}
	var err error
	s.headers, err = parseHeaders(env("METRICS_OTLP_HEADERS"))
	return s, err
}

// parseHeaders reads the format of OTEL_EXPORTER_OTLP_HEADERS: name=value,name=value with
// percent-encoded values.
func parseHeaders(v string) (http.Header, error) {
	h := http.Header{}
	for i, kv := range strings.Split(v, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, val, ok := strings.Cut(kv, "=")
		val, err := url.PathUnescape(strings.TrimSpace(val))
		if k = strings.TrimSpace(k); !ok || err != nil || k == "" || strings.ContainsAny(k, " :\r\n") || strings.ContainsAny(val, "\r\n") {
			return nil, fmt.Errorf("METRICS_OTLP_HEADERS: entry %d must look like Name=value", i+1)
		}
		h.Set(k, val)
	}
	return h, nil
}

func run(s settings) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if s.otlpURL != "" {
		go push(ctx, s, collect)
	}
	if s.listen == "" {
		<-ctx.Done()
		return nil
	}
	l, err := net.Listen("tcp", s.listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler(s.token, collect), ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(l); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func handler(token string, collect func() ([]metric, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "a bearer token is required", http.StatusUnauthorized)
			return
		}
		ms, err := collect()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ct-metrics:", err)
			http.Error(w, "cannot read the state of ct", http.StatusServiceUnavailable)
			return
		}
		open := strings.Contains(r.Header.Get("Accept"), "application/openmetrics-text")
		if open {
			w.Header().Set("Content-Type", "application/openmetrics-text; version=1.0.0; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		}
		w.Write(render(ms, open))
	})
	return mux
}

func check(s settings) error {
	if s.listen == "" {
		return nil
	}
	host, port, _ := net.SplitHostPort(s.listen)
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	req, err := http.NewRequest("GET", "http://"+net.JoinHostPort(host, port)+"/metrics", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	r, err := c.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return errors.New(r.Status)
	}
	return nil
}

// render writes ms in the Prometheus text format or, if open, in OpenMetrics 1.0.
func render(ms []metric, open bool) []byte {
	var b strings.Builder
	for _, m := range ms {
		family, name, kind := m.promName(), m.promName(), "gauge"
		if m.counter {
			name, kind = family+"_total", "counter"
			if !open { // there the name of a counter includes _total
				family = name
			}
		}
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", family, m.help, family, kind)
		if u := units[m.unit]; open && u != "" {
			fmt.Fprintf(&b, "# UNIT %s %s\n", family, u)
		}
		for _, s := range m.samples {
			b.WriteString(name + "{")
			for i, l := range s.labels {
				if i > 0 {
					b.WriteByte(',')
				}
				fmt.Fprintf(&b, "%s=%q", l[0], l[1])
			}
			b.WriteString("} " + strconv.FormatFloat(s.value, 'f', -1, 64) + "\n")
		}
	}
	if open {
		b.WriteString("# EOF\n")
	}
	return []byte(b.String())
}

// push sends the metrics every interval until ctx ends. It logs when it starts failing and
// when it works again, not every time.
func push(ctx context.Context, s settings, collect func() ([]metric, error)) {
	c := &http.Client{Timeout: min(s.interval, 30*time.Second)}
	last := ""
	send := func() error {
		ms, err := collect()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", s.otlpURL, strings.NewReader(string(otlp(ms, s.name, time.Now()))))
		if err != nil {
			return errors.New("bad METRICS_OTLP_ENDPOINT")
		}
		req.Header = s.headers.Clone()
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "ct-metrics")
		r, err := c.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // without the URL, which may have credentials
			}
			return err
		}
		defer r.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		if r.StatusCode/100 != 2 {
			return fmt.Errorf("%s: %s", r.Status, strings.TrimSpace(string(body)))
		}
		return nil
	}
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		msg := ""
		if err := send(); err != nil {
			msg = err.Error()
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case msg != "" && last == "":
			fmt.Fprintln(os.Stderr, "ct-metrics: OTLP:", msg)
		case msg == "" && last != "":
			fmt.Println("OTLP: working again")
		}
		last = msg
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}
