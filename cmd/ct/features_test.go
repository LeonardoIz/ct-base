package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (f *fixture) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func TestTimeout(t *testing.T) {
	// The process exits 0 on SIGTERM: it still counts as a timeout.
	f := newFixture(t, map[string]string{
		"slow": "type: oneshot\ntimeout: 200ms\nexec: [sh, -c, 'trap \"touch $D/term; exit 0\" TERM; while :; do sleep 0.05; done']\n",
	})
	n, se := f.run(nil, "true")
	expect(t, n, 124, se)
	if _, err := os.Stat(filepath.Join(f.dir, "term")); err != nil || !strings.Contains(se, "timed out after 200ms") {
		t.Fatalf("no SIGTERM before the timeout: %s", se)
	}

	// One that ignores SIGTERM is killed after stop_timeout, and the next run still happens.
	g := newFixture(t, map[string]string{
		"job": "type: cron\nschedule: '@every 1s'\ntimeout: 100ms\nstop_timeout: 100ms\nexec: [sh, -c, 'trap \"\" TERM; echo x >> $D/runs; while :; do sleep 0.05; done']\n",
	})
	c, se2 := g.startMain()
	waitFor(t, "second cron run after a hung one", func() bool { return lines(filepath.Join(g.dir, "runs")) >= 2 })
	g.finish(c, se2)
}

func TestSecrets(t *testing.T) {
	show := func(out string) string {
		return "exec: [sh, -c, 'echo \"$DB-$KEY-$OPEN\" > $D/" + out + "']\ntype: oneshot\n"
	}
	f := newFixture(t, map[string]string{
		"a": show("a") + "secrets: [DB, KEY]\n",
		"b": show("b") + "secrets: [DB]\nno_new_privs: true\n",
		"c": show("c"),
	})
	f.write("key", "k\n")
	env := []string{"DB=d", "FILE__KEY=" + filepath.Join(f.dir, "key"), "OPEN=o"}
	n, se := f.run(env, "sh", "-c", `echo "$DB-$KEY-$OPEN" > $D/main`)
	expect(t, n, 0, se)
	for name, want := range map[string]string{"a": "d-k-o\n", "b": "d--o\n", "c": "--o\n", "main": "d-k-o\n"} {
		if got := f.read(name); got != want {
			t.Errorf("%s got %q, want %q", name, got, want)
		}
	}
	if n, se := f.run(env[:1], "true"); n != 1 || !strings.Contains(se, "secret KEY is not set") {
		t.Fatalf("missing secret: %d %s", n, se)
	}
	if n, se := f.run(nil, "check"); n != 0 {
		t.Fatalf("check needs the secrets: %s", se)
	}

	// NAME? may be missing, and is as reserved as the others when it is set.
	g := newFixture(t, map[string]string{"a": show("a") + "secrets: [DB, 'KEY?']\n", "b": show("b")})
	for _, tc := range []struct{ key, a string }{{"", "d--\n"}, {"KEY=k", "d-k-\n"}} {
		n, se := g.run([]string{"DB=d", tc.key}, "true")
		expect(t, n, 0, se)
		if a, b := g.read("a"), g.read("b"); a != tc.a || b != "--\n" {
			t.Errorf("with %q: a got %q, b got %q", tc.key, a, b)
		}
	}
}

func TestReadyNotify(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web": "ready: {notify: true}\nrestart: always\nrestart_delay: 100ms\nexec: [sh, -c, 'echo $NOTIFY_SOCKET >> $D/socks; exec sleep 30']\n",
		"dep": "depends: [web]\nexec: [sh, -c, 'touch $D/dep; exec sleep 30']\n",
	})
	c, se := f.startMain()
	waitFor(t, "web started", func() bool { return lines(filepath.Join(f.dir, "socks")) == 1 })
	first := strings.Fields(f.read("socks"))[0]
	send := func(path, msg string) {
		t.Helper()
		conn, err := net.Dial("unixgram", path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	if fi, err := os.Stat(first); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("notify socket: %v %v", fi, err)
	}
	send(first, "STATUS=READY=1 soon")
	time.Sleep(400 * time.Millisecond)
	if st := f.state("web"); st != "starting" || f.state("dep") != "waiting" {
		t.Fatalf("web %s before READY=1\n%s", st, se)
	}
	send(first, "STATUS=up\nREADY=1")
	waitFile(t, filepath.Join(f.dir, "dep"))
	for range 50 { // more than the kernel queues: ct must keep reading
		send(first, "WATCHDOG=1")
	}

	// The next instance has its own socket and has to report again.
	f.ctl("ctl", "signal", "web", "KILL")
	waitFor(t, "second instance", func() bool { return lines(filepath.Join(f.dir, "socks")) == 2 })
	second := strings.Fields(f.read("socks"))[1]
	if _, err := os.Stat(first); err == nil || second == first {
		t.Fatalf("socket reused or left behind: %s %s", first, second)
	}
	waitFor(t, "web starting", func() bool { return f.state("web") == "starting" })
	send(second, "READY=1")
	waitFor(t, "web ready again", func() bool { return f.state("web") == "ready" })
	f.finish(c, se)
	if _, err := os.Stat(second); err == nil {
		t.Fatal("notify socket left after shutdown")
	}
}

const recordEvent = `echo "$CT_PHASE $CT_EVENT $CT_SERVICE $CT_EXIT_CODE [$CT_MESSAGE]" >> $D/events`

func TestEventHooks(t *testing.T) {
	// A crash loop reports once, plus once more when ct gives up.
	f := newFixture(t, map[string]string{
		"loop": "exec: [sh, -c, 'exit 3']\nrestart: always\nrestart_delay: 20ms\nrestart_limit: 3/1m\n",
	})
	f.hook("event", "10-record", recordEvent)
	c, se := f.startMain()
	waitFor(t, "gave up", func() bool { return strings.Contains(f.read("events"), "failed") })
	want := "event restarting loop 3 [exited with code 3, restarting]\n" +
		"event failed loop 3 [exited with code 3 after 3 restarts in 1m0s, giving up]\n"
	if got := f.read("events"); got != want {
		t.Fatalf("events:\n%swant:\n%s", got, want)
	}
	f.finish(c, se)

	// The failure that stops the container is reported before it exits, even by a slow hook.
	g := newFixture(t, map[string]string{"init": "type: oneshot\nexec: [sh, -c, 'exit 4']\n"})
	g.hook("event", "10-record", "sleep 0.5; "+recordEvent)
	n, out := g.run(nil, "true")
	expect(t, n, 4, out)
	if got := g.read("events"); got != "event failed init 4 [oneshot failed with code 4]\n" {
		t.Fatalf("events %q\n%s", got, out)
	}

	// A cron job that fails several times reports once, and once when it works again.
	h := newFixture(t, map[string]string{
		"job": "type: cron\nschedule: '@every 1h'\nexec: [sh, -c, 'echo x >> $D/runs; test -f $D/fixed']\n",
	})
	h.hook("event", "10-record", recordEvent)
	hc, hse := h.startMain()
	run := func(n int) {
		t.Helper()
		waitFor(t, "job scheduled", func() bool { return h.state("job") == "scheduled" })
		h.ctl("ctl", "start", "job")
		waitFor(t, fmt.Sprintf("run %d", n), func() bool { return lines(filepath.Join(h.dir, "runs")) == n })
	}
	run(1)
	run(2)
	waitFor(t, "job idle", func() bool { return h.state("job") == "scheduled" })
	h.write("fixed", "")
	run(3)
	run(4)
	h.finish(hc, hse)
	if got := h.read("events"); got != "event failed job 1 [run failed with code 1]\nevent recovered job 0 [run done]\n" {
		t.Fatalf("cron events:\n%s", got)
	}
}

func TestEventRecovered(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web": "exec: [sh, -c, 'echo x >> $D/runs; exec sleep 30']\nrestart: always\nrestart_delay: 20ms\n",
		// Up, but its liveness checks fail until the file exists.
		"sick": "exec: [sleep, '30']\nrestart: always\nrestart_delay: 20ms\nlive: {exec: [sh, -c, 'test -f $D/ok'], interval: 300ms, failures: 1000}\n",
	})
	f.hook("event", "10-record", recordEvent)
	c, se := f.startMain()
	waitFor(t, "services up", func() bool { return f.state("web") == "ready" && f.state("sick") == "ready" })
	f.ctl("ctl", "signal", "sick", "KILL")
	waitFor(t, "sick event", func() bool { return strings.Contains(f.read("events"), "restarting sick 137") })
	f.ctl("ctl", "signal", "web", "KILL")
	waitFor(t, "restarting event", func() bool { return strings.Contains(f.read("events"), "restarting web 137") })
	if strings.Contains(f.read("events"), "recovered") {
		t.Fatal("recovered right after the restart")
	}
	time.Sleep(10 * time.Second) // stableAfter
	waitFor(t, "recovered event", func() bool { return strings.Contains(f.read("events"), "event recovered web  [running again]") })
	if strings.Contains(f.read("events"), "recovered sick") {
		t.Fatal("recovered while its liveness checks fail")
	}
	f.write("ok", "")
	waitFor(t, "sick recovered", func() bool { return strings.Contains(f.read("events"), "event recovered sick  [live again]") })
	c.Process.Signal(syscall.SIGTERM)
	c.Wait()
	if n := lines(filepath.Join(f.dir, "events")); n != 4 {
		t.Fatalf("%d events, want 4 (a normal stop sends none)\n%s\n%s", n, f.read("events"), se)
	}
}

func TestOverrideFile(t *testing.T) {
	f := newFixture(t, map[string]string{"web": "exec: [sh, -c, 'echo $MODE >> $D/mode; exec sleep 30']\nenv: {MODE: base}\n"})
	c, se := f.startMain()
	waitFor(t, "web up", func() bool { return f.read("mode") == "base\n" })
	os.MkdirAll(filepath.Join(f.dir, "services.d", "web.d"), 0o755)
	f.write("services.d/web.d/local.yaml", "env: {MODE: local}\n")
	if n, out := f.ctl("ctl", "reload"); n != 0 || !strings.Contains(out, "changed: web") {
		t.Fatalf("reload: %d %q", n, out)
	}
	waitFor(t, "override applied", func() bool { return f.read("mode") == "base\nlocal\n" })
	f.finish(c, se)
}
