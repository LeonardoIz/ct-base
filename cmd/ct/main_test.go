package main

// End-to-end tests: build the real binary and run it as a subreaper (not PID 1),
// using /bin/sh as the workload.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var bin string

func TestMain(m *testing.M) {
	if os.Getenv("CT_TEST_SERVER") != "" {
		testServer()
		return
	}
	dir, err := os.MkdirTemp("", "ct-test")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "ct")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type fixture struct {
	t   *testing.T
	dir string // used as CT_DIR and scratch space ($D in scripts)
}

var parallel sync.Map // tests already marked parallel (several fixtures per test are fine)

func newFixture(t *testing.T, services map[string]string) *fixture {
	if _, done := parallel.LoadOrStore(t, true); !done {
		t.Parallel()
	}
	f := &fixture{t: t, dir: t.TempDir()}
	os.MkdirAll(filepath.Join(f.dir, "services.d"), 0o755)
	for name, body := range services {
		if err := os.WriteFile(filepath.Join(f.dir, "services.d", name+".yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fixture) cmd(env []string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	f.t.Cleanup(cancel)
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = append(os.Environ(), append([]string{"CT_DIR=" + f.dir, "D=" + f.dir, "CT_SOCKET=" + filepath.Join(f.dir, "ctl.sock")}, env...)...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	return c, &stderr
}

func code(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func (f *fixture) run(env []string, args ...string) (int, string) {
	c, stderr := f.cmd(env, args...)
	err := c.Run()
	return code(err), stderr.String()
}

func expect(t *testing.T, got, want int, stderr string) {
	t.Helper()
	if got != want {
		t.Fatalf("exit code %d, want %d\nstderr:\n%s", got, want, stderr)
	}
}

func TestExitCode(t *testing.T) {
	got, se := newFixture(t, nil).run(nil, "--", "sh", "-c", "exit 3")
	expect(t, got, 3, se)
}

func TestNothingToRun(t *testing.T) {
	got, se := newFixture(t, nil).run(nil)
	expect(t, got, 1, se)
}

func TestSignalForwardedToMain(t *testing.T) {
	f := newFixture(t, nil)
	c, se := f.cmd(nil, "sh", "-c", `trap "exit 7" TERM; touch $D/up; while :; do sleep 0.1; done`)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(f.dir, "up"))
	c.Process.Signal(syscall.SIGTERM)
	expect(t, code(c.Wait()), 7, se.String())
}

func TestOneshotRunsBeforeMain(t *testing.T) {
	f := newFixture(t, map[string]string{
		"init": "type: oneshot\nexec: [sh, -c, 'touch $D/init']\n",
	})
	got, se := f.run(nil, "test", "-f", filepath.Join(f.dir, "init"))
	expect(t, got, 0, se)
}

func TestOneshotFailureAborts(t *testing.T) {
	f := newFixture(t, map[string]string{"init": "type: oneshot\nexec: [sh, -c, 'exit 4']\n"})
	got, se := f.run(nil, "touch", filepath.Join(f.dir, "main-ran"))
	expect(t, got, 4, se)
	if _, err := os.Stat(filepath.Join(f.dir, "main-ran")); err == nil {
		t.Fatal("main ran after a failed oneshot")
	}
}

func TestReadyFileGatesDependents(t *testing.T) {
	f := newFixture(t, nil)
	// ready.file is a literal path (no $D expansion), so write the config after knowing dir.
	os.WriteFile(filepath.Join(f.dir, "services.d", "db.yaml"),
		[]byte(fmt.Sprintf("exec: [sh, -c, 'sleep 0.3; touch $D/ready; exec sleep 30']\nready: {file: %s/ready}\n", f.dir)), 0o644)
	start := time.Now()
	got, se := f.run(nil, "test", "-f", filepath.Join(f.dir, "ready"))
	expect(t, got, 0, se)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("shutdown of db took too long: %v", time.Since(start))
	}
}

func TestReadyTimeoutAborts(t *testing.T) {
	f := newFixture(t, map[string]string{
		"db": "exec: [sleep, '30']\nready: {tcp: '127.0.0.1:1', timeout: 500ms}\n",
	})
	got, se := f.run(nil, "true")
	expect(t, got, 1, se)
}

func TestRestartOnFailure(t *testing.T) {
	f := newFixture(t, map[string]string{
		"flaky": "exec: [sh, -c, 'echo x >> $D/runs; exit 1']\nrestart: on-failure\n",
	})
	// backoff 1s then 2s: by 1.5s it has run twice.
	got, se := f.run(nil, "sh", "-c", `sleep 1.5; test $(wc -l < $D/runs) -ge 2`)
	expect(t, got, 0, se)
}

func TestCriticalExitStopsContainer(t *testing.T) {
	f := newFixture(t, map[string]string{
		"bg":   "exec: [sleep, '30']\n",
		"main": "exec: [sh, -c, 'sleep 0.2; exit 5']\ncritical: true\n",
	})
	got, se := f.run(nil)
	expect(t, got, 5, se)
}

func TestFileEnv(t *testing.T) {
	f := newFixture(t, nil)
	secret := filepath.Join(f.dir, "secret")
	os.WriteFile(secret, []byte("hunter2\n"), 0o600)
	got, se := f.run([]string{"FILE__PASSWORD=" + secret}, "sh", "-c", `test "$PASSWORD" = hunter2 && test -z "$FILE__PASSWORD"`)
	expect(t, got, 0, se)
}

func TestReapsOrphans(t *testing.T) {
	f := newFixture(t, nil)
	// The subshell exits at once, so its background sleep is reparented to ct.
	c, se := f.cmd(nil, "sh", "-c", "(sleep 0.2 &); sleep 1.5")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(800 * time.Millisecond)
	if z := zombies(c.Process.Pid); len(z) > 0 {
		t.Errorf("unreaped zombies: %v", z)
	}
	expect(t, code(c.Wait()), 0, se.String())
}

func zombies(ppid int) []string {
	var out []string
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range stats {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		// fields after "(comm) ": state ppid ...
		rest := string(b[bytes.LastIndexByte(b, ')')+2:])
		fs := strings.Fields(rest)
		if len(fs) > 1 && fs[0] == "Z" && fs[1] == fmt.Sprint(ppid) {
			out = append(out, p)
		}
	}
	return out
}

func waitFile(t *testing.T, p string) {
	t.Helper()
	for range 100 {
		if _, err := os.Stat(p); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", p)
}

func (f *fixture) hook(phase, name, script string) {
	p := filepath.Join(f.dir, "hooks", phase+".d", name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) ctl(args ...string) (int, string) {
	c, _ := f.cmd(nil, args...)
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return code(err), out.String()
}

func TestLogPrefix(t *testing.T) {
	f := newFixture(t, map[string]string{"bg": "exec: [sh, -c, 'echo hi >&2; exec sleep 30']\n"})
	got, se := f.run(nil, "sleep", "0.3")
	expect(t, got, 0, se)
	if !strings.Contains(se, "[bg] hi\n") {
		t.Fatalf("missing prefixed line:\n%s", se)
	}
}

func TestLogPrefixDisabled(t *testing.T) {
	f := newFixture(t, map[string]string{"bg": "exec: [sh, -c, 'echo hi >&2; exec sleep 30']\n"})
	os.WriteFile(filepath.Join(f.dir, "ct.yaml"), []byte("log_prefix: false\n"), 0o644)
	got, se := f.run(nil, "sleep", "0.3")
	expect(t, got, 0, se)
	if strings.Contains(se, "[bg]") || !strings.Contains(se, "hi\n") {
		t.Fatalf("want unprefixed output:\n%s", se)
	}
}

func TestHealthStatusRestart(t *testing.T) {
	f := newFixture(t, map[string]string{"web": "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\n"})
	c, se := f.cmd(nil, "sh", "-c", `until [ -f $D/stop ]; do sleep 0.05; done`)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	waitOK := func() {
		for range 100 {
			if n, _ := f.ctl("health"); n == 0 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		_, out := f.ctl("health")
		t.Fatalf("never healthy: %s\n%s", out, se)
	}
	waitOK()
	if n, out := f.ctl("ctl", "status"); n != 0 || !strings.Contains(out, "web\tready\t") || !strings.Contains(out, "main\tready\t") {
		t.Fatalf("status %d: %q", n, out)
	}
	if n, out := f.ctl("ctl", "restart", "web"); n != 0 || out != "ok\n" {
		t.Fatalf("restart %d: %q", n, out)
	}
	for i := 0; ; i++ {
		b, _ := os.ReadFile(filepath.Join(f.dir, "pids"))
		if strings.Count(string(b), "\n") == 2 {
			break
		}
		if i > 100 {
			t.Fatalf("web not restarted: %q", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitOK()
	if n, out := f.ctl("ctl", "restart", "nope"); n != 1 || !strings.HasPrefix(out, "error") {
		t.Fatalf("restart unknown %d: %q", n, out)
	}
	os.WriteFile(filepath.Join(f.dir, "stop"), nil, 0o644)
	expect(t, code(c.Wait()), 0, se.String())
}

func TestHealthWithoutCtInit(t *testing.T) {
	f := newFixture(t, nil)
	if n, _ := f.ctl("health"); n != 1 {
		t.Fatalf("health without a running ct exited %d", n)
	}
}

func TestHooks(t *testing.T) {
	f := newFixture(t, nil)
	f.hook("init", "10-a", `echo $CT_PHASE > $D/init`)
	f.hook("finish", "10-a", `echo $CT_EXIT_CODE > $D/finish`)
	got, se := f.run(nil, "sh", "-c", "test -f $D/init && exit 3")
	expect(t, got, 3, se)
	if b, _ := os.ReadFile(filepath.Join(f.dir, "finish")); string(b) != "3\n" {
		t.Fatalf("finish hook got %q", b)
	}
}

func TestInitHookFailureAborts(t *testing.T) {
	f := newFixture(t, nil)
	f.hook("init", "10-fail", `exit 5`)
	f.hook("finish", "10-a", `echo $CT_EXIT_CODE > $D/finish`)
	got, se := f.run(nil, "touch", filepath.Join(f.dir, "main-ran"))
	expect(t, got, 5, se)
	if _, err := os.Stat(filepath.Join(f.dir, "main-ran")); err == nil {
		t.Fatal("main ran after a failed init hook")
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, "finish")); string(b) != "5\n" {
		t.Fatalf("finish hook got %q", b)
	}
}

func TestUmask(t *testing.T) {
	got, se := newFixture(t, nil).run([]string{"UMASK=077"}, "sh", "-c", `test "$(umask)" = 0077`)
	expect(t, got, 0, se)
}

func TestBadUmask(t *testing.T) {
	got, se := newFixture(t, nil).run([]string{"UMASK=9"}, "true")
	expect(t, got, 1, se)
}

func TestNestedCtInitOnlyExecs(t *testing.T) {
	f := newFixture(t, map[string]string{"bg": "type: oneshot\nexec: [sh, -c, 'echo x >> $D/runs']\n"})
	got, se := f.run(nil, bin, "--", "sh", "-c", "exit 4")
	expect(t, got, 4, se)
	if b, _ := os.ReadFile(filepath.Join(f.dir, "runs")); string(b) != "x\n" {
		t.Fatalf("services ran %q times", b)
	}
}

func TestSecondCtRefused(t *testing.T) {
	f := newFixture(t, map[string]string{"bg": "type: oneshot\nexec: [sh, -c, 'echo x >> $D/runs']\n"})
	sock := filepath.Join(f.dir, "ctl.sock")
	// A socket file that nobody serves (left over from a killed ct) does not count.
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	c, se := f.startMain()
	waitFor(t, "main", func() bool { return f.state("main") == "ready" })
	for _, args := range [][]string{{"typo"}, {"--", "true"}, nil} {
		got, out := f.run(nil, args...)
		expect(t, got, 1, out)
		if !strings.Contains(out, "already running") {
			t.Fatalf("ct %v: %s", args, out)
		}
	}
	if got, out := f.run(nil, "version"); got != 0 {
		t.Fatalf("ct version: %d %s", got, out)
	}
	if n, out := f.ctl("health"); n != 0 {
		t.Fatalf("health after a refused ct: %s", out)
	}
	if n := lines(filepath.Join(f.dir, "runs")); n != 1 {
		t.Fatalf("services ran %d times", n)
	}
	f.finish(c, se)
}

// waitFor polls cond every 50ms for up to 5s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 200 {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func lines(path string) int {
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

// startMain starts ct with a main that runs until $D/stop exists.
func (f *fixture) startMain(env ...string) (*exec.Cmd, *bytes.Buffer) {
	c, se := f.cmd(env, "sh", "-c", `until [ -f $D/stop ]; do sleep 0.05; done`)
	if err := c.Start(); err != nil {
		f.t.Fatal(err)
	}
	return c, se
}

func (f *fixture) finish(c *exec.Cmd, se *bytes.Buffer) {
	f.t.Helper()
	os.WriteFile(filepath.Join(f.dir, "stop"), nil, 0o644)
	expect(f.t, code(c.Wait()), 0, se.String())
}

func (f *fixture) state(svc string) string {
	_, out := f.ctl("ctl", "status")
	for _, l := range strings.Split(out, "\n") {
		if fs := strings.Split(l, "\t"); len(fs) >= 3 && fs[0] == svc {
			return fs[1]
		}
	}
	return ""
}

func TestStopStart(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web":  "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\n",
		"init": "type: oneshot\nexec: [sh, -c, 'echo x >> $D/init']\n",
	})
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	if n, out := f.ctl("ctl", "stop", "web"); n != 0 {
		t.Fatalf("stop: %q", out)
	}
	waitFor(t, "web down", func() bool { return f.state("web") == "down" })
	if n, out := f.ctl("health"); n != 0 {
		t.Fatalf("a stopped service must not make health fail: %q", out)
	}
	if n, _ := f.ctl("ctl", "start", "web"); n != 0 {
		t.Fatal("start failed")
	}
	waitFor(t, "web restarted", func() bool { return lines(filepath.Join(f.dir, "pids")) == 2 && f.state("web") == "ready" })
	if n, _ := f.ctl("ctl", "start", "web"); n != 1 {
		t.Fatal("start of a running service should fail")
	}
	if n, _ := f.ctl("ctl", "stop", "init"); n != 1 {
		t.Fatal("stop of a oneshot should fail")
	}
	if n, _ := f.ctl("ctl", "start", "init"); n != 0 {
		t.Fatal("rerun of a finished oneshot failed")
	}
	waitFor(t, "oneshot rerun", func() bool { return lines(filepath.Join(f.dir, "init")) == 2 })
	f.finish(c, se)
}

func TestCtlSignal(t *testing.T) {
	f := newFixture(t, map[string]string{
		"svc": "exec: [sh, -c, 'trap \"touch $D/usr1\" USR1; touch $D/up; while :; do sleep 0.05; done']\n",
	})
	c, se := f.startMain()
	waitFile(t, filepath.Join(f.dir, "up"))
	if n, out := f.ctl("ctl", "signal", "svc", "usr1"); n != 0 {
		t.Fatalf("signal: %q", out)
	}
	waitFile(t, filepath.Join(f.dir, "usr1"))
	if n, _ := f.ctl("ctl", "signal", "svc", "SIGFOO"); n != 1 {
		t.Fatal("unknown signal accepted")
	}
	f.finish(c, se)
}

func TestCron(t *testing.T) {
	f := newFixture(t, map[string]string{
		"tick":   "type: cron\nschedule: '@every 1s'\nexec: [sh, -c, 'echo x >> $D/ticks']\n",
		"yearly": "type: cron\nschedule: '0 0 1 1 *'\nexec: [sh, -c, 'echo x >> $D/yearly']\n",
	})
	c, se := f.startMain()
	waitFor(t, "two ticks", func() bool { return lines(filepath.Join(f.dir, "ticks")) >= 2 })
	if n, out := f.ctl("health"); n != 0 {
		t.Fatalf("health with cron jobs: %q", out)
	}
	if n, _ := f.ctl("ctl", "start", "yearly"); n != 0 {
		t.Fatal("manual cron run failed")
	}
	waitFor(t, "manual run", func() bool { return lines(filepath.Join(f.dir, "yearly")) == 1 })
	f.finish(c, se)
}

func TestCronOnlyKeepsRunning(t *testing.T) {
	f := newFixture(t, map[string]string{"tick": "type: cron\nschedule: '@every 1s'\nexec: [sh, -c, 'echo x >> $D/ticks']\n"})
	c, se := f.cmd(nil)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two ticks", func() bool { return lines(filepath.Join(f.dir, "ticks")) >= 2 })
	c.Process.Signal(syscall.SIGTERM)
	expect(t, code(c.Wait()), 0, se.String())
}

func TestLiveness(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web": "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\nlive: {exec: [test, -f, alive], interval: 100ms, failures: 2, timeout: 1s}\n",
	})
	os.WriteFile(filepath.Join(f.dir, "services.d", "web.yaml"), []byte(fmt.Sprintf(
		"exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\nlive: {exec: [test, -f, %s/alive], interval: 100ms, failures: 2, timeout: 1s}\n", f.dir)), 0o644)
	c, se := f.startMain()
	waitFor(t, "liveness restart", func() bool { return lines(filepath.Join(f.dir, "pids")) >= 2 })
	os.WriteFile(filepath.Join(f.dir, "alive"), nil, 0o644)
	f.finish(c, se)
	if !strings.Contains(se.String(), "not live, restarting") {
		t.Errorf("missing liveness log:\n%s", se)
	}
}

func TestReprobeAfterRestart(t *testing.T) {
	f := newFixture(t, nil)
	os.WriteFile(filepath.Join(f.dir, "services.d", "web.yaml"), []byte(fmt.Sprintf(
		"exec: [sh, -c, 'echo $$ >> $D/pids; sleep 0.6; touch $D/ready; exec sleep 30']\nready: {file: %s/ready}\n", f.dir)), 0o644)
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	os.Remove(filepath.Join(f.dir, "ready"))
	f.ctl("ctl", "restart", "web")
	waitFor(t, "new instance", func() bool { return lines(filepath.Join(f.dir, "pids")) == 2 })
	if st := f.state("web"); st != "starting" {
		t.Fatalf("restarted instance should be re-probed, state %q", st)
	}
	if n, _ := f.ctl("health"); n != 1 {
		t.Fatal("health should fail while re-probing")
	}
	waitFor(t, "web ready again", func() bool { return f.state("web") == "ready" })
	f.finish(c, se)
}

func TestJSONLogs(t *testing.T) {
	f := newFixture(t, map[string]string{"bg": "exec: [sh, -c, 'echo hi >&2; exec sleep 30']\n"})
	os.WriteFile(filepath.Join(f.dir, "ct.yaml"), []byte("log_format: json\n"), 0o644)
	c, se := f.cmd(nil, "sh", "-c", "echo from-main; sleep 0.3")
	var stdout bytes.Buffer
	c.Stdout = &stdout
	expect(t, code(c.Run()), 0, se.String())
	type entry struct{ Time, Level, Source, Msg string }
	var got []entry
	for _, l := range strings.Split(strings.TrimSpace(se.String()+stdout.String()), "\n") {
		var e entry
		if err := json.Unmarshal([]byte(l), &e); err != nil || e.Time == "" {
			t.Fatalf("not a JSON log line: %q (%v)", l, err)
		}
		got = append(got, e)
	}
	want := map[entry]bool{{Level: "error", Source: "bg", Msg: "hi"}: false, {Level: "info", Source: "main", Msg: "from-main"}: false}
	for _, e := range got {
		if e.Source == "ct" && e.Level == "" {
			t.Errorf("ct entry without level: %+v", e)
		}
		e.Time = ""
		if _, ok := want[e]; ok {
			want[e] = true
		}
	}
	for e, seen := range want {
		if !seen {
			t.Errorf("missing %+v in %+v", e, got)
		}
	}
}

func TestInitHookInterruptible(t *testing.T) {
	f := newFixture(t, nil)
	f.hook("init", "10-slow", `touch $D/hook; exec sleep 30`)
	f.hook("finish", "10-a", `echo $CT_EXIT_CODE > $D/finish`)
	c, se := f.cmd(nil, "true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(f.dir, "hook"))
	start := time.Now()
	c.Process.Signal(syscall.SIGTERM)
	expect(t, code(c.Wait()), 143, se.String())
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v to stop during an init hook", d)
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, "finish")); string(b) != "143\n" {
		t.Fatalf("finish hook got %q", b)
	}
}

func TestCheckCommand(t *testing.T) {
	f := newFixture(t, map[string]string{"ok": "exec: [sh, -c, 'true']\n"})
	if n, out := f.ctl("check", "true"); n != 0 || !strings.Contains(out, "ok: 2 services") {
		t.Fatalf("check: %d %q", n, out)
	}
	g := newFixture(t, map[string]string{"bad": "exec: [no-such-binary-xyz]\n"})
	if n, _ := g.ctl("check"); n != 1 {
		t.Fatal("missing executable passed check")
	}
	h := newFixture(t, map[string]string{"bad": "exec: [true]\nrestar: always\n"})
	if n, _ := h.ctl("check"); n != 1 {
		t.Fatal("bad YAML passed check")
	}

	// A variable that only exists at run time is a warning for check and an error at startup.
	v := newFixture(t, map[string]string{"late": "type: oneshot\nexec: [sh, -c, 'X=in; echo \"${LATE_VAR} $${X}\" > $D/late']\n"})
	if n, out := v.run(nil, "check"); n != 0 || !strings.Contains(out, `"late" not checked`) || !strings.Contains(out, "LATE_VAR") {
		t.Fatalf("check with a missing variable: %d %q", n, out)
	}
	if n, se := v.run(nil, "true"); n != 1 || !strings.Contains(se, "LATE_VAR is not set") {
		t.Fatalf("start with a missing variable: %d %q", n, se)
	}
	n, se := v.run([]string{"LATE_VAR=out"}, "true")
	expect(t, n, 0, se)
	if b, _ := os.ReadFile(filepath.Join(v.dir, "late")); string(b) != "out in\n" {
		t.Fatalf("expanded exec wrote %q", b)
	}
}

func TestWaitCommand(t *testing.T) {
	f := newFixture(t, nil)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	os.WriteFile(filepath.Join(f.dir, "x"), nil, 0o644)
	if n, _ := f.ctl("wait", "-t", "2s", "tcp:"+l.Addr().String(), "file:"+filepath.Join(f.dir, "x")); n != 0 {
		t.Fatal("wait on available targets failed")
	}
	start := time.Now()
	if n, _ := f.ctl("wait", "-t", "300ms", "file:"+filepath.Join(f.dir, "nope")); n != 1 || time.Since(start) > 2*time.Second {
		t.Fatal("wait should time out with code 1")
	}
	if n, _ := f.ctl("wait", "bogus"); n != 2 {
		t.Fatal("bad target should be a usage error")
	}
}

func TestTmplCommand(t *testing.T) {
	f := newFixture(t, nil)
	in, out := filepath.Join(f.dir, "in"), filepath.Join(f.dir, "out")
	os.WriteFile(in, []byte("host ${DB_HOST}; port ${DB_PORT:-5432}; $remote_addr\n"), 0o644)
	c, se := f.cmd([]string{"DB_HOST=db"}, "tmpl", in, out)
	expect(t, code(c.Run()), 0, se.String())
	if b, _ := os.ReadFile(out); string(b) != "host db; port 5432; $remote_addr\n" {
		t.Fatalf("got %q", b)
	}
	c, se = f.cmd(nil, "tmpl", in, out)
	if code(c.Run()) != 1 || !strings.Contains(se.String(), "DB_HOST is not set") {
		t.Fatalf("missing variable should fail: %s", se)
	}
}

func TestSetprivAndHardenedService(t *testing.T) {
	f := newFixture(t, nil)
	c, se := f.cmd(nil, "setpriv", "--no-new-privs", "--rlimit", "nofile=100:200", "--",
		"sh", "-c", `test "$(ulimit -n)" = 100 && test "$(ulimit -Hn)" = 200 && grep -q "NoNewPrivs:[[:space:]]*1" /proc/self/status`)
	expect(t, code(c.Run()), 0, se.String())

	g := newFixture(t, map[string]string{
		"hard": "type: oneshot\nno_new_privs: true\nrlimits: {nofile: '64'}\nexec: [sh, -c, 'ulimit -n > $D/nofile; grep NoNewPrivs /proc/self/status > $D/nnp']\n",
	})
	got, se2 := g.run(nil, "true")
	expect(t, got, 0, se2)
	nofile, _ := os.ReadFile(filepath.Join(g.dir, "nofile"))
	nnp, _ := os.ReadFile(filepath.Join(g.dir, "nnp"))
	if string(nofile) != "64\n" || !strings.Contains(string(nnp), "1") {
		t.Fatalf("nofile=%q nnp=%q", nofile, nnp)
	}
}

func TestCompiledModule(t *testing.T) {
	f := newFixture(t, nil)
	mod := filepath.Join(f.dir, "ct-hello")
	if out, err := exec.Command("go", "build", "-o", mod, "../../examples/module/ct-hello").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	out, err := exec.Command(mod, "hello", "ct").Output()
	if err != nil || string(out) != "hello, ct\n" {
		t.Fatalf("hello command: %q %v", out, err)
	}
	c := exec.Command(mod, "true")
	c.Env = append(os.Environ(), "CT_DIR="+f.dir, "CT_SOCKET="+filepath.Join(f.dir, "s"))
	if b, err := c.CombinedOutput(); err != nil || !strings.Contains(string(b), "hello module: init hook") {
		t.Fatalf("module hook: %q %v", b, err)
	}
}

func TestOneshotMissingBinaryAborts(t *testing.T) {
	f := newFixture(t, map[string]string{"init": "type: oneshot\nexec: [no-such-binary-xyz]\n"})
	got, se := f.run(nil)
	expect(t, got, 127, se)
}

func (f *fixture) write(name, body string) {
	p := filepath.Join(f.dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(body, "$DIR", f.dir)), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestPrepareDirsTemplatesWait(t *testing.T) {
	f := newFixture(t, nil)
	f.write("app.conf.tmpl", "name=${NAME} port=${PORT:-80} $literal\n")
	f.write("services.d/app.yaml", `type: oneshot
env: {NAME: demo}
dirs: [{path: $DIR/data/sub, mode: "0700"}]
templates: [{src: $DIR/app.conf.tmpl, dst: $DIR/conf/app.conf, mode: "0600"}]
wait: ["file:$DIR/flag"]
exec: [sh, -c, 'cat $D/conf/app.conf > $D/out; stat -c %a $D/data/sub $D/conf/app.conf >> $D/out']
`)
	c, se := f.cmd(nil, "true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(f.dir, "out")); err == nil {
		t.Fatal("service started before its wait target existed")
	}
	f.write("flag", "")
	expect(t, code(c.Wait()), 0, se.String())
	if b, _ := os.ReadFile(filepath.Join(f.dir, "out")); string(b) != "name=demo port=80 $literal\n700\n600\n" {
		t.Fatalf("out: %q", b)
	}
}

func TestWaitTimeoutAborts(t *testing.T) {
	f := newFixture(t, nil)
	f.write("services.d/app.yaml", "wait: [\"file:$DIR/never\"]\nwait_timeout: 300ms\nexec: [sleep, '30']\n")
	got, se := f.run(nil, "sleep", "30")
	expect(t, got, 1, se)
	if !strings.Contains(se, "not available after 300ms") {
		t.Fatalf("stderr: %s", se)
	}
}

func TestRestartLimit(t *testing.T) {
	f := newFixture(t, map[string]string{
		"crash": "exec: [sh, -c, 'echo x >> $D/runs; exit 3']\nrestart: on-failure\nrestart_limit: 1/1m\ncritical: true\n",
	})
	got, se := f.run(nil, "sleep", "30")
	expect(t, got, 3, se)
	if n := lines(filepath.Join(f.dir, "runs")); n != 2 || !strings.Contains(se, "giving up") {
		t.Fatalf("runs=%d\n%s", n, se)
	}
}

func TestReplicasAndDisable(t *testing.T) {
	f := newFixture(t, map[string]string{
		"worker": "replicas: 3\nexec: [sh, -c, 'echo $CT_INSTANCE >> $D/workers; exec sleep 30']\n",
		"extra":  "exec: [sh, -c, 'touch $D/extra; exec sleep 30']\n",
		"opt":    "enabled: ${WITH_OPT:-false}\nexec: [sh, -c, 'touch $D/opt; exec sleep 30']\n",
	})
	c, se := f.startMain("CT_DISABLE=extra")
	waitFor(t, "3 workers", func() bool { return lines(filepath.Join(f.dir, "workers")) == 3 })
	_, out := f.ctl("ctl", "status")
	for _, n := range []string{"worker-0\t", "worker-1\t", "worker-2\t"} {
		if !strings.Contains(out, n) {
			t.Errorf("status lacks %s:\n%s", n, out)
		}
	}
	if strings.Contains(out, "extra") || strings.Contains(out, "opt") {
		t.Errorf("disabled services in status:\n%s", out)
	}
	f.finish(c, se)
}

func TestPreStop(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web": "exec: [sh, -c, 'trap \"test -f $D/drained && touch $D/ok; exit 0\" TERM; touch $D/up; while :; do sleep 0.05; done']\npre_stop: [sh, -c, 'echo draining >&2; touch $D/drained']\n",
	})
	c, se := f.startMain()
	waitFile(t, filepath.Join(f.dir, "up"))
	f.finish(c, se)
	if _, err := os.Stat(filepath.Join(f.dir, "ok")); err != nil || !strings.Contains(se.String(), "[web:pre_stop] draining") {
		t.Fatalf("pre_stop did not run before SIGTERM:\n%s", se)
	}
}

func TestWatchRestarts(t *testing.T) {
	f := newFixture(t, nil)
	f.write("cert.pem", "a")
	f.write("services.d/web.yaml", "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\nwatch: [$DIR/cert.pem]\n")
	f.write("services.d/hup.yaml", "exec: [sh, -c, 'trap \"echo x >> $D/hups\" HUP; while :; do sleep 0.05; done']\nwatch: [$DIR/*.pem]\non_change: SIGHUP\n")
	c, se := f.startMain()
	waitFor(t, "web up", func() bool { return lines(filepath.Join(f.dir, "pids")) == 1 })
	time.Sleep(2500 * time.Millisecond) // first poll takes the baseline
	f.write("cert.pem", "bb")
	for i := 0; lines(filepath.Join(f.dir, "pids")) < 2 || lines(filepath.Join(f.dir, "hups")) < 1; i++ {
		if i > 160 {
			t.Fatalf("no reaction to change:\n%s", se)
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.finish(c, se)
}

func TestCtlLogsStatusJSON(t *testing.T) {
	f := newFixture(t, map[string]string{"svc": "exec: [sh, -c, 'echo one; echo two; echo three; exec sleep 30']\n"})
	os.WriteFile(filepath.Join(f.dir, "ct.yaml"), []byte("log_prefix: false\n"), 0o644)
	c, se := f.startMain()
	waitFor(t, "three lines", func() bool { _, out := f.ctl("ctl", "logs", "svc"); return strings.Count(out, "\n") == 3 })
	if n, out := f.ctl("ctl", "logs", "svc", "2"); n != 0 || out != "two\nthree\n" {
		t.Fatalf("logs: %d %q", n, out)
	}
	if n, _ := f.ctl("ctl", "logs", "nope"); n != 1 {
		t.Fatal("logs of unknown service should fail")
	}
	n, out := f.ctl("ctl", "status", "--json")
	var st []struct {
		Name, Type, State string
		Healthy           bool
		Pid, Runs         int
	}
	if err := json.Unmarshal([]byte(out), &st); n != 0 || err != nil || len(st) != 2 || st[0].Name != "svc" || st[0].Pid == 0 || st[0].Runs != 1 || !st[0].Healthy {
		t.Fatalf("status --json: %d %q %v", n, out, err)
	}
	f.finish(c, se)
}

// The history in status --json, for monitoring.
func TestStatusJSONHistory(t *testing.T) {
	f := newFixture(t, map[string]string{
		"job":  "type: cron\nschedule: '@every 1h'\nexec: [sh, -c, 'test -f $D/fixed']\n",
		"loop": "exec: [sh, -c, 'test -f $D/fixed && exec sleep 30; exit 1']\nrestart: always\nrestart_delay: 10ms\n",
	})
	type service struct {
		Name                                  string
		Runs, Failures                        int
		Started_at, Finished_at, Succeeded_at int64
	}
	get := func(name string) (s service) {
		t.Helper()
		var all []service
		_, out := f.ctl("ctl", "status", "--json")
		if err := json.Unmarshal([]byte(out), &all); err != nil {
			t.Fatalf("%v: %q", err, out)
		}
		for _, x := range all {
			if x.Name == name {
				s = x
			}
		}
		return s
	}
	t0 := time.Now().Unix()
	c, se := f.startMain()
	waitFor(t, "job scheduled", func() bool { return f.state("job") == "scheduled" })
	if s := get("job"); s != (service{Name: "job"}) {
		t.Fatalf("before the first run: %+v", s)
	}
	f.ctl("ctl", "start", "job")
	waitFor(t, "failed run", func() bool { return get("job").Failures == 1 })
	if s := get("job"); s.Runs != 1 || s.Started_at < t0 || s.Finished_at < s.Started_at || s.Succeeded_at != 0 {
		t.Fatalf("after a failure: %+v", s)
	}
	waitFor(t, "crashes counted", func() bool { return get("loop").Failures >= 2 })
	f.write("fixed", "")
	waitFor(t, "loop up", func() bool { return f.state("loop") == "ready" })
	waitFor(t, "job idle", func() bool { return f.state("job") == "scheduled" })
	f.ctl("ctl", "start", "job")
	waitFor(t, "good run", func() bool { return get("job").Succeeded_at >= t0 })
	before := get("loop")
	f.ctl("ctl", "restart", "loop") // on request: not a failure
	waitFor(t, "loop restarted", func() bool { return get("loop").Runs > before.Runs })
	if s := get("loop"); s.Failures != before.Failures || get("job").Failures != 1 {
		t.Fatalf("restart counted as a failure: %+v -> %+v", before, s)
	}
	f.finish(c, se)
}

func TestTailLogs(t *testing.T) {
	f := newFixture(t, nil)
	f.write("old.log", "before start\n")
	f.write("services.d/app.yaml", "logs: [$DIR/*.log]\nexec: [sh, -c, 'sleep 0.3; echo hello >> $D/old.log; echo new >> $D/new.log; exec sleep 30']\n")
	c, se := f.startMain()
	waitFor(t, "tailed lines", func() bool {
		_, out := f.ctl("ctl", "logs", "app")
		return strings.Contains(out, "hello") && strings.Contains(out, "new")
	})
	if _, out := f.ctl("ctl", "logs", "app"); strings.Contains(out, "before start") {
		t.Fatalf("pre-existing content was replayed:\n%s", out)
	}
	f.finish(c, se)
}

func TestReload(t *testing.T) {
	f := newFixture(t, map[string]string{
		"keep":   "exec: [sh, -c, 'echo $$ >> $D/keep; exec sleep 30']\n",
		"change": "exec: [sh, -c, 'echo $$ >> $D/change; exec sleep 30']\n",
		"gone":   "exec: [sh, -c, 'exec sleep 30']\n",
	})
	c, se := f.startMain()
	waitFor(t, "all ready", func() bool { n, _ := f.ctl("health"); return n == 0 })
	f.write("services.d/change.yaml", "exec: [sh, -c, 'echo $$ >> $D/change; exec sleep 31']\n")
	f.write("services.d/new.yaml", "exec: [sh, -c, 'touch $D/new; exec sleep 30']\n")
	os.Remove(filepath.Join(f.dir, "services.d", "gone.yaml"))
	n, out := f.ctl("ctl", "reload")
	if n != 0 || out != "added: new\nchanged: change\nremoved: gone\n" {
		t.Fatalf("reload: %d %q\n%s", n, out, se)
	}
	waitFile(t, filepath.Join(f.dir, "new"))
	waitFor(t, "change replaced", func() bool { return lines(filepath.Join(f.dir, "change")) == 2 })
	if lines(filepath.Join(f.dir, "keep")) != 1 || f.state("gone") != "" {
		t.Fatalf("keep restarted or gone still listed\n%s", se)
	}
	f.write("services.d/bad.yaml", "exec: [true]\nrestar: x\n")
	if n, _ := f.ctl("ctl", "reload"); n != 1 {
		t.Fatal("bad config accepted on reload")
	}
	f.finish(c, se)
}

func TestHTTPSNeedsModule(t *testing.T) {
	f := newFixture(t, map[string]string{"web": "exec: [sleep, '1']\nready: {http: 'https://127.0.0.1/'}\n"})
	if n, _ := f.ctl("check"); n != 1 {
		t.Fatal("https probe accepted without the module")
	}
	if n, _ := f.ctl("wait", "https://127.0.0.1/"); n != 2 {
		t.Fatal("wait https:// accepted without the module")
	}
}

func TestRunAsService(t *testing.T) {
	f := newFixture(t, nil)
	f.write("services.d/web.yaml", "exec: [sleep, '30']\nenv: {GREETING: hola}\ndir: $DIR\nrlimits: {nofile: '77'}\n")
	c, se := f.cmd([]string{"UMASK=027"}, "run", "web", "--", "sh", "-c", `echo "$GREETING $(pwd) $(ulimit -n) $(umask)"`)
	var out bytes.Buffer
	c.Stdout = &out
	expect(t, code(c.Run()), 0, se.String())
	if want := "hola " + f.dir + " 77 0027\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	if n, _ := f.ctl("run", "nope", "true"); n != 2 {
		t.Fatal("unknown service should be a usage error")
	}
	if n, _ := f.ctl("run", "web", "no-such-binary-xyz"); n != 127 {
		t.Fatal("missing command should exit 127")
	}
}

func TestCtlLogsFollow(t *testing.T) {
	f := newFixture(t, map[string]string{
		"svc": "exec: [sh, -c, 'echo first; until [ -f $D/go ]; do sleep 0.05; done; echo second; exec sleep 30']\n",
	})
	c, se := f.startMain()
	waitFor(t, "first line", func() bool { _, out := f.ctl("ctl", "logs", "svc"); return out == "first\n" })
	fc, _ := f.cmd(nil, "ctl", "logs", "-f", "svc")
	pr, pw, _ := os.Pipe()
	fc.Stdout = pw
	if err := fc.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	br := bufio.NewReader(pr)
	if l, _ := br.ReadString('\n'); l != "first\n" {
		t.Fatalf("backlog line %q", l)
	}
	f.write("go", "")
	if l, _ := br.ReadString('\n'); l != "second\n" {
		t.Fatalf("followed line %q", l)
	}
	fc.Process.Kill()
	fc.Wait()
	f.finish(c, se)
}

func TestReloadWhileDependentWaits(t *testing.T) {
	f := newFixture(t, nil)
	f.write("services.d/db.yaml", "exec: [sleep, '30']\nready: {file: $DIR/never}\n")
	f.write("services.d/app.yaml", "depends: [db]\nexec: [sh, -c, 'touch $D/app; exec sleep 30']\n")
	c, se := f.startMain()
	waitFor(t, "db starting", func() bool { return f.state("db") == "starting" })
	f.write("services.d/db.yaml", "exec: [sleep, '31']\n") // replaced; no ready probe now
	if n, out := f.ctl("ctl", "reload"); n != 0 || !strings.Contains(out, "changed: db\n") {
		t.Fatalf("reload: %d %q", n, out)
	}
	waitFile(t, filepath.Join(f.dir, "app")) // app followed db to its new instance
	f.finish(c, se)
}

func TestReloadRefusedDuringInitHooks(t *testing.T) {
	f := newFixture(t, map[string]string{"web": "exec: [sleep, '30']\n"})
	f.hook("init", "10-slow", `touch $D/hook; until [ -f $D/go ]; do sleep 0.05; done`)
	c, se := f.startMain()
	waitFile(t, filepath.Join(f.dir, "hook"))
	if n, out := f.ctl("ctl", "reload"); n != 1 || !strings.Contains(out, "not been started") {
		t.Fatalf("reload during init hooks: %d %q", n, out)
	}
	f.write("go", "")
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	f.finish(c, se)
}

func TestReloadOnlyServiceKeepsContainer(t *testing.T) {
	f := newFixture(t, map[string]string{"web": "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 30']\n"})
	c, se := f.cmd(nil) // no main: the container lives as long as web
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "web up", func() bool { return lines(filepath.Join(f.dir, "pids")) == 1 })
	f.write("services.d/web.yaml", "exec: [sh, -c, 'echo $$ >> $D/pids; exec sleep 31']\n")
	if n, out := f.ctl("ctl", "reload"); n != 0 {
		t.Fatalf("reload: %q\n%s", out, se)
	}
	waitFor(t, "web replaced", func() bool { return lines(filepath.Join(f.dir, "pids")) == 2 && f.state("web") == "ready" })
	c.Process.Signal(syscall.SIGTERM)
	expect(t, code(c.Wait()), 0, se.String())
}

func TestStopDuringCrashLoop(t *testing.T) {
	f := newFixture(t, map[string]string{"crash": "exec: [sh, -c, 'echo x >> $D/runs; exit 1']\nrestart: always\n"})
	c, se := f.startMain()
	waitFor(t, "restarting", func() bool { return f.state("crash") == "restarting" })
	if n, out := f.ctl("ctl", "stop", "crash"); n != 0 {
		t.Fatalf("stop during backoff: %q", out)
	}
	waitFor(t, "down", func() bool { return f.state("crash") == "down" })
	runs := lines(filepath.Join(f.dir, "runs"))
	if n, _ := f.ctl("ctl", "restart", "crash"); n != 1 {
		t.Fatal("restart of a stopped service should fail; use start")
	}
	time.Sleep(1500 * time.Millisecond)
	if lines(filepath.Join(f.dir, "runs")) != runs {
		t.Fatal("a stopped service was restarted")
	}
	f.finish(c, se)
}

func TestLeftoverProcessesKilled(t *testing.T) {
	f := newFixture(t, map[string]string{"svc": "type: oneshot\nexec: [sh, -c, 'sleep 30 & echo $! > $D/bg']\n"})
	got, se := f.run(nil, "sh", "-c", `sleep 0.3; ! kill -0 "$(cat $D/bg)" 2>/dev/null`)
	expect(t, got, 0, se)
}

func TestLongLinesSplit(t *testing.T) {
	f := newFixture(t, map[string]string{"svc": "exec: [sh, -c, 'head -c 150000 /dev/zero | tr \"\\\\0\" a; echo; exec sleep 30']\n"})
	c, se := f.startMain()
	var out string
	waitFor(t, "output", func() bool { _, out = f.ctl("ctl", "logs", "svc"); return len(out) >= 150000 })
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if len(l) > 64<<10 {
			t.Fatalf("line of %d bytes kept whole", len(l))
		}
	}
	f.finish(c, se)
}

func TestHardenedProbesAndPreStop(t *testing.T) {
	f := newFixture(t, map[string]string{
		"web": "exec: [sleep, '30']\nno_new_privs: true\n" +
			"ready: {exec: [sh, -c, 'grep NoNewPrivs /proc/self/status > $D/probe']}\n" +
			"pre_stop: [sh, -c, 'grep NoNewPrivs /proc/self/status > $D/prestop']\n",
	})
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	f.finish(c, se)
	for _, name := range []string{"probe", "prestop"} {
		if b, _ := os.ReadFile(filepath.Join(f.dir, name)); !strings.Contains(string(b), "1") {
			t.Errorf("%s ran without no_new_privs: %q", name, b)
		}
	}
}

func TestParallelShutdown(t *testing.T) {
	slow := "exec: [sh, -c, 'trap \"sleep 1; exit 0\" TERM; touch $D/%s; while :; do sleep 0.05; done']\n"
	f := newFixture(t, map[string]string{"a": fmt.Sprintf(slow, "a"), "b": fmt.Sprintf(slow, "b"), "c": fmt.Sprintf(slow, "c")})
	c, se := f.startMain()
	for _, n := range []string{"a", "b", "c"} {
		waitFile(t, filepath.Join(f.dir, n))
	}
	start := time.Now()
	f.finish(c, se)
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Fatalf("independent services stopped one after another: %v", d)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestSockets(t *testing.T) {
	port := freePort(t)
	f := newFixture(t, nil)
	sock := filepath.Join(f.dir, "web.sock")
	svc := fmt.Sprintf(`exec: [sh, -c, 'test -S /proc/$$/fd/3 && test -S /proc/$$/fd/4 && test -S /proc/$$/fd/5 && echo "$LISTEN_FDS $LISTEN_FDNAMES $LISTEN_PID $$" >> %s/env; exec sleep 30']
restart: always
restart_delay: 100ms
sockets:
  - {name: http, listen: 'tcp:127.0.0.1:%d'}
  - {name: h3, listen: 'udp:127.0.0.1:%d'}
  - {name: admin, listen: 'unix:%s', mode: '0600'}
`, f.dir, port, port, sock)
	f.write("services.d/web.yaml", svc)
	envFile := filepath.Join(f.dir, "env")
	c, se := f.startMain()
	waitFile(t, envFile)
	b, _ := os.ReadFile(envFile)
	if fs := strings.Fields(string(b)); len(fs) != 4 || fs[0] != "3" || fs[1] != "http:h3:admin" || fs[2] != fs[3] {
		t.Fatalf("socket env: %q\n%s", b, se)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("unix socket: %v %v", fi, err)
	}
	if _, out := f.ctl("ctl", "status"); !strings.Contains(out, fmt.Sprintf("web\tready\t%s\thttp=tcp:127.0.0.1:%d,", strings.Fields(string(b))[3], port)) {
		t.Fatalf("status: %q", out)
	}

	// Stopped, the service's port still accepts connections: they wait in the kernel queue.
	f.ctl("ctl", "stop", "web")
	waitFor(t, "web down", func() bool { return f.state("web") == "down" })
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("dial while down: %v", err)
	}
	conn.Close()
	f.ctl("ctl", "start", "web")
	waitFor(t, "second instance", func() bool { return lines(envFile) == 2 })

	// restart_delay: a crash comes back well before the default 1s.
	t0 := time.Now()
	f.ctl("ctl", "signal", "web", "KILL")
	waitFor(t, "restart after kill", func() bool { return lines(envFile) == 3 })
	if d := time.Since(t0); d > 900*time.Millisecond {
		t.Fatalf("restart took %v with restart_delay 100ms", d)
	}

	// Reload: an unchanged address stays open, a removed one closes.
	f.write("services.d/web.yaml", fmt.Sprintf("exec: [sleep, '30']\nsockets: [{name: http, listen: 'tcp:127.0.0.1:%d'}]\n", port))
	if n, out := f.ctl("ctl", "reload"); n != 0 || !strings.Contains(out, "changed: web") {
		t.Fatalf("reload: %d %q", n, out)
	}
	if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		l.Close()
		t.Fatal("tcp socket closed by reload")
	}
	if pc, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
		t.Fatalf("udp socket still open after reload: %v", err)
	} else {
		pc.Close()
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("unix socket file left after reload")
	}
	f.finish(c, se)
}

// A reload applies changed socket settings to the open socket, keeping its queue.
func TestReloadSocketSettings(t *testing.T) {
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	f := newFixture(t, nil)
	sock := filepath.Join(f.dir, "web.sock")
	write := func(reuse bool, mode string) {
		f.write("services.d/web.yaml", fmt.Sprintf(`exec: [sleep, '30']
sockets:
  - {name: http, listen: 'tcp:%s', reuseport: %t}
  - {name: admin, listen: 'unix:%s', mode: '%s'}
`, addr, reuse, sock, mode))
	}
	perm := func() os.FileMode {
		fi, err := os.Lstat(sock)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	other := newFixture(t, map[string]string{
		"web": fmt.Sprintf("exec: [sleep, '30']\nsockets: [{name: http, listen: 'tcp:%s', reuseport: true}]\n", addr),
	})

	write(false, "0600")
	c, se := f.startMain("UMASK=027")
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	if perm() != 0o600 {
		t.Fatalf("mode %o, want 600", perm())
	}
	if n, out := other.run(nil, "true"); n != 1 || !strings.Contains(out, "address already in use") {
		t.Fatalf("port shared without reuseport: %d %q", n, out)
	}
	queued, err := net.Dial("unix", sock) // nobody accepts it
	if err != nil {
		t.Fatal(err)
	}
	defer queued.Close()

	write(true, "0666") // wider than the umask allows
	if n, out := f.ctl("ctl", "reload"); n != 0 || !strings.Contains(out, "changed: web") {
		t.Fatalf("reload: %d %q\n%s", n, out, se)
	}
	if perm() != 0o666 {
		t.Fatalf("mode after reload %o, want 666", perm())
	}
	n, out := other.run(nil, "true")
	expect(t, n, 0, out)
	queued.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := queued.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("queued connection dropped by reload: %v", err)
	}
	f.finish(c, se)
}

// LISTEN_* describing sockets passed to ct itself must not reach services.
func TestInheritedListenEnv(t *testing.T) {
	f := newFixture(t, map[string]string{
		"init": "type: oneshot\nexec: [sh, -c, 'echo \"[$LISTEN_FDS$LISTEN_FDNAMES$LISTEN_PID]\" > $D/plain']\n",
		"priv": "type: oneshot\nno_new_privs: true\nexec: [sh, -c, 'echo \"[$LISTEN_FDS$LISTEN_FDNAMES$LISTEN_PID]\" > $D/hardened']\n",
	})
	n, se := f.run([]string{"LISTEN_FDS=1", "LISTEN_FDNAMES=x", "LISTEN_PID=1"}, "sh", "-c", `test "$LISTEN_FDS" = 1`)
	expect(t, n, 0, se)
	for _, name := range []string{"plain", "hardened"} {
		if b, _ := os.ReadFile(filepath.Join(f.dir, name)); string(b) != "[]\n" {
			t.Errorf("%s service inherited LISTEN_*: %q", name, b)
		}
	}
}

func TestReusePort(t *testing.T) {
	port := freePort(t)
	svc := func(reuse bool) map[string]string {
		return map[string]string{"web": fmt.Sprintf("exec: [sleep, '30']\nsockets: [{name: http, listen: 'tcp:127.0.0.1:%d', reuseport: %t}]\n", port, reuse)}
	}
	a, b := newFixture(t, svc(true)), newFixture(t, svc(true))
	ca, sa := a.startMain()
	waitFor(t, "first ct", func() bool { n, _ := a.ctl("health"); return n == 0 })
	cb, sb := b.startMain()
	waitFor(t, "second ct on the same port", func() bool { n, _ := b.ctl("health"); return n == 0 })
	b.finish(cb, sb)
	a.finish(ca, sa)

	first := newFixture(t, svc(false))
	c, se := first.startMain()
	waitFor(t, "first ct without reuseport", func() bool { n, _ := first.ctl("health"); return n == 0 })
	n, se2 := newFixture(t, svc(false)).run(nil, "true")
	if n != 1 || !strings.Contains(se2, "address already in use") || !strings.Contains(se2, "reuseport: true") {
		t.Fatalf("second ct without reuseport: exit %d\n%s", n, se2)
	}
	first.finish(c, se)
}
