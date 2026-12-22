// ct-notify sends ct's events to ntfy, Discord, Telegram or a webhook; see the mod's README.
//
// It is installed as two hooks. As hooks/init.d/50-notify (CT_PHASE=init) it checks the
// settings, so that a mistake shows when the container starts and not the day something
// fails. As hooks/event.d/50-notify it sends the event in CT_EVENT, CT_SERVICE...
//
//	ct-notify test    send a test message
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// limit is for all attempts together; ct kills hooks after shutdown_timeout, 10s by default.
var limit = 9 * time.Second

type event struct {
	Name     string `json:"name"` // of the container
	Event    string `json:"event"`
	Service  string `json:"service"`
	ExitCode *int   `json:"exit_code"`
	Message  string `json:"message"`
	Time     string `json:"time"`
	Text     string `json:"text"` // all of the above for people; Slack and Mattermost show it
}

// kinds are the events ct sends (plus test), with how to show them.
var kinds = map[string]struct {
	icon, tag, verb string
	priority        int // of ntfy: 3 is normal, 4 is high
}{
	"failed":     {"🔴", "red_circle", "failed", 4},
	"unhealthy":  {"🟠", "orange_circle", "is unhealthy", 4},
	"restarting": {"🟡", "yellow_circle", "is restarting", 3},
	"recovered":  {"🟢", "green_circle", "recovered", 3},
	"test":       {"🔵", "blue_circle", "test", 3},
}

// target builds the request that delivers an event to one destination.
type target func(event) (*http.Request, error)

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 1 && args[0] == "test":
	case len(args) == 0 && os.Getenv("CT_PHASE") != "":
	default:
		fmt.Println("usage: ct-notify test   (otherwise it runs as a ct hook)")
		if len(args) == 1 && args[0] == "help" {
			return
		}
		os.Exit(2)
	}
	if err := run(len(args) == 1, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "ct-notify:", err)
		os.Exit(1)
	}
}

func run(test bool, env func(string) string) error {
	if v := env("NOTIFY_ENABLED"); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("NOTIFY_ENABLED: %q is not a boolean", v)
		}
		if !on {
			return nil
		}
	}
	urls := env("NOTIFY_URL")
	if f := env("NOTIFY_URL_FILE"); urls == "" && f != "" { // under docker exec, which skips ct's loading
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		urls = string(b)
	}
	targets, err := parseTargets(urls)
	if err != nil {
		return err
	}
	wanted, err := parseEvents(env("NOTIFY_EVENTS"))
	if err != nil {
		return err
	}
	if env("CT_PHASE") == "init" && !test {
		return nil
	}
	e := newEvent(env)
	if test {
		e = newEvent(func(k string) string {
			return map[string]string{"NOTIFY_NAME": env("NOTIFY_NAME"), "CT_EVENT": "test", "CT_SERVICE": "ct-notify", "CT_MESSAGE": "notifications work"}[k]
		})
	} else if !slices.Contains(wanted, e.Event) {
		return nil
	}
	return sendAll(targets, e)
}

func newEvent(env func(string) string) event {
	e := event{Name: env("NOTIFY_NAME"), Event: env("CT_EVENT"), Service: env("CT_SERVICE"),
		Message: env("CT_MESSAGE"), Time: time.Now().UTC().Format(time.RFC3339)}
	if e.Name == "" {
		e.Name, _ = os.Hostname()
	}
	if n, err := strconv.Atoi(env("CT_EXIT_CODE")); err == nil {
		e.ExitCode = &n
	}
	e.Text = kinds[e.Event].icon + " " + e.title()
	if e.Message != "" {
		e.Text += ": " + e.Message
	}
	return e
}

func (e event) title() string {
	verb := kinds[e.Event].verb
	if verb == "" {
		verb = e.Event // from a newer ct
	}
	return e.Name + ": " + e.Service + " " + verb
}

func parseEvents(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return []string{"failed", "unhealthy", "restarting", "recovered"}, nil
	}
	out := strings.Fields(s)
	for _, k := range out {
		if _, ok := kinds[k]; !ok || k == "test" {
			return nil, fmt.Errorf("NOTIFY_EVENTS: unknown event %q (failed, unhealthy, restarting, recovered)", k)
		}
	}
	return out, nil
}

// parseTargets reads the space-separated URLs in NOTIFY_URL. They hold credentials, so
// errors give their position and never their text.
func parseTargets(s string) ([]target, error) {
	var out []target
	for i, raw := range strings.Fields(s) {
		t, err := parseTarget(raw)
		if err != nil {
			return nil, fmt.Errorf("NOTIFY_URL: URL %d: %w", i+1, err)
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, errors.New("NOTIFY_URL is not set (NOTIFY_ENABLED=false turns notifications off)")
	}
	return out, nil
}

func parseTarget(raw string) (target, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("not a valid URL")
	}
	if u.Host == "" {
		return nil, errors.New("must look like ntfy://host/topic, telegram://TOKEN@CHAT, https://discord.com/api/webhooks/… or https://…")
	}
	switch u.Scheme {
	case "ntfy", "ntfy+http":
		return ntfy(u)
	case "telegram":
		return telegram(u)
	case "http", "https":
		if (u.Hostname() == "discord.com" || u.Hostname() == "discordapp.com") && strings.HasPrefix(u.Path, "/api/webhooks/") {
			return discord(raw), nil
		}
		return func(e event) (*http.Request, error) { return post(raw, e) }, nil
	}
	return nil, fmt.Errorf("unknown scheme %q (ntfy, ntfy+http, telegram, http, https)", u.Scheme)
}

// ntfy: ntfy://[TOKEN@|USER:PASSWORD@]host[/path]/topic; ntfy+http for a server without TLS.
func ntfy(u *url.URL) (target, error) {
	dir, topic := path.Split(strings.TrimSuffix(u.Path, "/"))
	if topic == "" {
		return nil, errors.New("ntfy needs a topic: ntfy://host/topic")
	}
	base := url.URL{Scheme: "https", Host: u.Host, Path: dir}
	if u.Scheme == "ntfy+http" {
		base.Scheme = "http"
	}
	return func(e event) (*http.Request, error) {
		k := kinds[e.Event]
		body := map[string]any{"topic": topic, "title": e.title(), "message": e.Message}
		if k.tag != "" {
			body["tags"], body["priority"] = []string{k.tag}, k.priority
		}
		r, err := post(base.String(), body)
		if err != nil {
			return nil, err
		}
		if pw, ok := u.User.Password(); ok {
			r.SetBasicAuth(u.User.Username(), pw)
		} else if u.User != nil {
			r.Header.Set("Authorization", "Bearer "+u.User.Username())
		}
		return r, nil
	}, nil
}

var telegramAPI = "https://api.telegram.org" // replaced in tests

// telegram: telegram://BOT_TOKEN@CHAT, where the token has the form 123:ABC and the chat is a
// number (negative for groups) or the name of a public channel.
func telegram(u *url.URL) (target, error) {
	pw, ok := u.User.Password()
	if !ok || pw == "" || u.User.Username() == "" {
		return nil, errors.New("telegram must look like telegram://123456:TOKEN@CHAT_ID")
	}
	chat := u.Host
	if _, err := strconv.ParseInt(chat, 10, 64); err != nil {
		chat = "@" + chat
	}
	api := telegramAPI + "/bot" + u.User.Username() + ":" + pw + "/sendMessage"
	return func(e event) (*http.Request, error) {
		return post(api, map[string]any{"chat_id": chat, "text": e.Text})
	}, nil
}

func discord(hook string) target {
	return func(e event) (*http.Request, error) {
		text := []rune(e.Text)
		if len(text) > 2000 { // Discord's limit
			text = text[:2000]
		}
		return post(hook, map[string]any{"content": string(text), "allowed_mentions": map[string]any{"parse": []string{}}})
	}
}

func post(url string, body any) (*http.Request, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequest("POST", url, bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("bad URL")
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "ct-notify")
	return r, nil
}

// sendAll delivers e to every target at once; one that fails does not affect the others.
func sendAll(targets []target, e event) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			if err := send(ctx, t, e); err != nil {
				errs[i] = fmt.Errorf("URL %d: %w", i+1, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// client does not follow redirects: a POST would become a GET and look delivered.
var client = &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// send tries until ctx ends, unless the server rejects the request for good.
func send(ctx context.Context, t target, e event) error {
	for wait := 500 * time.Millisecond; ; wait *= 2 {
		r, err := t(e)
		if err != nil {
			return err
		}
		final := false
		resp, err := client.Do(r.WithContext(ctx))
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // without the URL, which has the credentials
			}
		} else {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return nil
			}
			err = fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
			final = resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests
		}
		if final {
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return err
		}
	}
}
