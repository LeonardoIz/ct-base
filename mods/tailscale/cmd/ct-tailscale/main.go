// ct-tailscale runs tailscaled for the tailscale mod; see its README for the TS_* settings.
//
//	ct-tailscale run     run tailscaled, log in and publish the app; exits when tailscaled does
//	ct-tailscale check   succeed if this node is connected to the tailnet
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	stateDir = "/var/lib/tailscale"
	socket   = "/var/run/tailscale/tailscaled.sock" // the CLI's default
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "run":
		err = run(os.Getenv)
	case len(os.Args) == 2 && os.Args[1] == "check":
		err = check()
	default:
		fmt.Fprintln(os.Stderr, "usage: ct-tailscale run|check")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ct-tailscale:", err)
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() > 0 {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
}

func run(env func(string) string) error {
	publish, err := publishArgs(env)
	if err != nil {
		return err
	}
	// ct signals the whole process group, so tailscaled gets the signal too: wait for it.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM, syscall.SIGINT)

	os.Remove(socket) // left by a killed tailscaled; configure waits for the new one
	d := exec.Command("tailscaled", daemonArgs(env)...)
	d.Stdout, d.Stderr = os.Stdout, os.Stderr
	d.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TS_AUTHKEY=") })
	if err := d.Start(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// Never fatal: the app has to work without Tailscale. The liveness check reports it.
		for wait := 5 * time.Second; ; wait = min(wait*2, 5*time.Minute) {
			err := configure(ctx, env, publish)
			if err == nil {
				fmt.Println("ct-tailscale: connected")
				return
			}
			if ctx.Err() != nil {
				return
			}
			fmt.Fprintf(os.Stderr, "ct-tailscale: %v; trying again in %v\n", err, wait)
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
		}
	}()
	if err := d.Wait(); err != nil {
		return fmt.Errorf("tailscaled: %w", err)
	}
	return nil
}

func daemonArgs(env func(string) string) []string {
	args := []string{"--tun=userspace-networking", "--statedir=" + stateDir, "--socket=" + socket}
	if p := env("TS_PROXY"); p != "" { // one port serves both
		args = append(args, "--socks5-server="+p, "--outbound-http-proxy-listen="+p)
	}
	return args
}

// configure logs in and applies the settings. tailscaled resumes a saved identity by itself,
// and "tailscale up" only edits settings if that is done and it gets no key; otherwise it
// registers a new identity. So wait for it, and use the key only when a login is needed.
func configure(ctx context.Context, env func(string) string, publish []string) error {
	state := ""
	for state == "" || state == "NoState" || state == "Starting" {
		if st, err := status(ctx); err == nil {
			state = st.BackendState
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	keyFile := ""
	if key := env("TS_AUTHKEY"); key != "" && state == "NeedsLogin" {
		// Through a file: command lines are readable by every user in the container.
		f, err := os.CreateTemp(filepath.Dir(socket), "key") // mode 0600
		if err != nil {
			return err
		}
		keyFile = f.Name()
		defer os.Remove(keyFile)
		_, err = f.WriteString(key)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	if err := tailscale(ctx, 2*time.Minute, upArgs(env, keyFile)...); err != nil {
		return err
	}
	// The saved state may still publish what an earlier configuration asked for.
	if err := tailscale(ctx, 30*time.Second, "serve", "reset"); err != nil {
		return err
	}
	if publish == nil {
		return nil
	}
	return tailscale(ctx, time.Minute, publish...)
}

func upArgs(env func(string) string, keyFile string) []string {
	// --reset: settings dropped from the environment go back to their default.
	args := []string{"up", "--reset", "--accept-dns=false", "--hostname=" + env("TS_HOSTNAME")}
	if keyFile != "" {
		args = append(args, "--auth-key=file:"+keyFile)
	}
	return append(args, strings.Fields(env("TS_EXTRA_ARGS"))...)
}

// publishArgs returns the command that publishes the app over HTTPS, or nil.
func publishArgs(env func(string) string) ([]string, error) {
	funnel := false
	if v := env("TS_FUNNEL"); v != "" {
		var err error
		if funnel, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("TS_FUNNEL: %q is not a boolean", v)
		}
	}
	port := env("TS_SERVE_PORT")
	if port == "" {
		if funnel {
			return nil, errors.New("TS_FUNNEL needs TS_SERVE_PORT")
		}
		return nil, nil
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("TS_SERVE_PORT: %q is not a port", port)
	}
	cmd := "serve"
	if funnel {
		cmd = "funnel"
	}
	return []string{cmd, "--bg", "http://127.0.0.1:" + port}, nil
}

func tailscale(ctx context.Context, timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, "tailscale", args...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr // may ask to open a URL to enable a feature
	if err := c.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("no answer after %v", timeout)
		}
		return fmt.Errorf("tailscale %s: %w", args[0], err)
	}
	return nil
}

type nodeStatus struct {
	BackendState string
	Self         struct{ Online bool }
}

func status(ctx context.Context) (st nodeStatus, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "tailscale", "status", "--json", "--peers=false").Output()
	if err != nil {
		return st, fmt.Errorf("tailscale status: %w", err)
	}
	return st, json.Unmarshal(b, &st)
}

func check() error {
	st, err := status(context.Background())
	if err != nil {
		return err
	}
	return st.connected()
}

func (st nodeStatus) connected() error {
	if st.BackendState != "Running" || !st.Self.Online {
		return fmt.Errorf("not connected (state %s)", st.BackendState)
	}
	return nil
}
