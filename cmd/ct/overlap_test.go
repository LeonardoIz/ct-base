package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// testServer is the workload of these tests: the test binary run with CT_TEST_SERVER set. It
// serves the socket ct passes and answers with its pid. $D/mode says how it starts: "crash",
// "hang" (never ready), "wait" (until $D/go exists), or empty.
func testServer() {
	dir := os.Getenv("D")
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	f, _ := os.OpenFile(filepath.Join(dir, "pids"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, os.Getpid()) // the mode can change from here on
	switch string(mode) {
	case "crash":
		os.Exit(3)
	case "hang":
		<-term
		return
	case "wait":
		for {
			if _, err := os.Stat(filepath.Join(dir, "go")); err == nil {
				break
			}
			select {
			case <-time.After(20 * time.Millisecond):
			case <-term:
				return
			}
		}
	}
	l, err := net.FileListener(os.NewFile(3, "http"))
	if err != nil {
		panic(err)
	}
	// Not http.Server: its Shutdown drops connections it has just accepted, and these tests
	// count every lost request.
	var conns sync.WaitGroup
	accepting := make(chan struct{})
	go func() {
		defer close(accepting)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			conns.Go(func() {
				defer c.Close()
				r, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				if r.URL.Path == "/slow" {
					os.WriteFile(filepath.Join(dir, "slow"), nil, 0o644)
					time.Sleep(time.Second)
				}
				fmt.Fprintf(c, "HTTP/1.0 200 OK\r\n\r\n%d", os.Getpid())
			})
		}
	}()
	c, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET"))
	if err != nil {
		panic(err)
	}
	c.Write([]byte("READY=1"))
	<-term
	l.(*net.TCPListener).SetDeadline(time.Now()) // unlike Close, never loses an accepted one
	<-accepting
	conns.Wait()
}

func overlapFixture(t *testing.T, extra string) (f *fixture, url string) {
	port := freePort(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f = newFixture(t, map[string]string{"web": fmt.Sprintf(`exec: ['%s']
env: {CT_TEST_SERVER: "1"}
restart: always
restart_delay: 100ms
restart_mode: overlap
sockets: [{name: http, listen: 'tcp:127.0.0.1:%d'}]
%s`, self, port, extra)})
	f.hook("event", "10-record", recordEvent)
	t.Cleanup(func() { // a failed test kills ct, not its services
		for _, p := range strings.Fields(f.read("pids")) {
			if n, _ := strconv.Atoi(p); n > 0 && alive(p) {
				syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	return f, fmt.Sprintf("http://127.0.0.1:%d", port)
}

func get(url string) (string, error) {
	cl := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	r, err := cl.Get(url)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	return string(b), err
}

func (f *fixture) pid(svc string) string {
	_, out := f.ctl("ctl", "status")
	for _, l := range strings.Split(out, "\n") {
		if fs := strings.Fields(l); len(fs) > 2 && fs[0] == svc {
			return fs[2]
		}
	}
	return ""
}

func alive(pid string) bool {
	n, _ := strconv.Atoi(pid)
	return n > 0 && syscall.Kill(n, 0) == nil
}

func TestOverlapRestart(t *testing.T) {
	f, url := overlapFixture(t, "ready: {notify: true}\n")
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	old := f.pid("web")
	f.write("mode", "wait")

	// Load during the whole restart: no request may fail, and old has to keep answering while
	// the new instance starts.
	stop := make(chan struct{})
	var mu sync.Mutex
	var errs []error
	seen := map[string]int{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				who, err := get(url)
				mu.Lock()
				seen[who]++
				if err != nil {
					errs = append(errs, err)
				}
				mu.Unlock()
			}
		})
	}
	answers := func(pid string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[pid]
	}
	restarted := make(chan string, 1)
	go func() {
		n, out := f.ctl("ctl", "restart", "web")
		restarted <- fmt.Sprintf("%d %s", n, out)
	}()
	waitFor(t, "second instance", func() bool { return lines(filepath.Join(f.dir, "pids")) == 2 })
	n := answers(old)
	waitFor(t, "answers from the old instance", func() bool { return answers(old) > n+20 })
	inFlight := make(chan string, 1) // a request that old is still serving when it has to stop
	go func() {
		who, err := get(url + "/slow")
		inFlight <- fmt.Sprint(who, err)
	}()
	waitFile(t, filepath.Join(f.dir, "slow"))
	select {
	case out := <-restarted:
		t.Fatalf("restart returned before the new instance was ready: %s", out)
	default:
	}
	f.write("go", "")
	out := <-restarted
	cur := f.pid("web")
	if out != "0 ok\n" || cur == old || f.state("web") != "ready" {
		t.Fatalf("restart: %q, pid %s -> %s\n%s", out, old, cur, se)
	}
	if got := <-inFlight; got != old+"<nil>" {
		t.Fatalf("request in flight: %q, want an answer from %s", got, old)
	}
	waitFor(t, "old instance gone", func() bool { return !alive(old) })
	waitFor(t, "answers from the new instance", func() bool { return answers(cur) > 0 })
	close(stop)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("%d errors %v, answers %v", len(errs), errs, seen)
	}

	// The new one is supervised like any other.
	f.write("mode", "")
	f.ctl("ctl", "signal", "web", "KILL")
	waitFor(t, "restart after a crash", func() bool { return f.state("web") == "ready" && f.pid("web") != cur })
	f.finish(c, se)
	if ev := f.read("events"); strings.Count(ev, "\n") != 1 || !strings.Contains(ev, "restarting web 137") {
		t.Fatalf("events: %q", ev)
	}
	for _, p := range strings.Fields(f.read("pids")) {
		if alive(p) {
			t.Fatalf("pid %s left behind", p)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(f.dir, "ct-notify-*")); len(left) > 0 {
		t.Fatalf("notify sockets left behind: %v", left)
	}
}

func TestOverlapFailure(t *testing.T) {
	f, url := overlapFixture(t, "ready: {notify: true, timeout: 3s}\nwatch: ['${D}/conf']\n")
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	old := f.pid("web")
	kept := func(want string) {
		t.Helper()
		n, out := f.ctl("ctl", "restart", "web")
		if n != 1 || !strings.Contains(out, want) || !strings.Contains(out, "pid "+old+" keeps running") {
			t.Fatalf("restart: %d %q, want %q\n%s", n, out, want, se)
		}
		if who, err := get(url); who != old || err != nil || f.state("web") != "ready" || f.pid("web") != old {
			t.Fatalf("answer %q %v, state %s", who, err, f.state("web"))
		}
	}
	f.write("mode", "crash")
	kept("exited with code 3 before it was ready")
	f.write("mode", "hang")
	kept("was not ready after 3s")
	waitFor(t, "events", func() bool { return strings.Count(f.read("events"), "event failed web  [restart failed: ") == 2 })

	// A changed file restarts it the same way.
	f.write("mode", "")
	f.write("conf", "x")
	waitFor(t, "restart by watch", func() bool { return f.pid("web") != old && f.state("web") == "ready" })
	waitFor(t, "old instance gone", func() bool { return !alive(old) })

	f.finish(c, se)
	if !strings.Contains(se.String(), "replaces pid "+old) {
		t.Fatalf("watch did not overlap\n%s", se)
	}
}

// A file that changes while a restart is under way causes another one: the instance being
// started may have read the old contents.
func TestOverlapWatchBusy(t *testing.T) {
	f, _ := overlapFixture(t, "ready: {notify: true}\nwatch: ['${D}/conf']\n")
	started := func(n int) func() bool {
		return func() bool { return lines(filepath.Join(f.dir, "pids")) == n }
	}
	c, se := f.startMain()
	waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
	f.write("mode", "wait")
	go f.ctl("ctl", "restart", "web")
	waitFor(t, "second instance", started(2))
	f.write("mode", "")
	f.write("conf", "x")
	time.Sleep(6 * time.Second) // watch looks every 2s and waits 2s more before it acts
	f.write("go", "")
	waitFor(t, "third instance", started(3))
	f.finish(c, se)
	if out := se.String(); strings.Index(out, "watched files changed") > strings.Index(out, "replaces pid") {
		t.Fatalf("the change was noticed too late to test anything\n%s", out)
	}
}

func TestOverlapInterrupted(t *testing.T) {
	start := func(mode string) (*fixture, func() []string, chan string, func()) {
		f, _ := overlapFixture(t, "ready: {notify: true}\n")
		c, se := f.startMain()
		waitFor(t, "web ready", func() bool { return f.state("web") == "ready" })
		f.write("mode", mode)
		pids := func() []string { return strings.Fields(f.read("pids")) }
		res := make(chan string, 1)
		go func() { _, out := f.ctl("ctl", "restart", "web"); res <- out }()
		waitFor(t, "second instance", func() bool { return len(pids()) == 2 })
		return f, pids, res, func() { f.finish(c, se) }
	}

	// The old one dies halfway: the new one takes over as in a normal restart.
	f, pids, res, finish := start("wait")
	if _, out := f.ctl("ctl", "restart", "web"); !strings.Contains(out, "already restarting") {
		t.Errorf("second restart: %q", out)
	}
	n, _ := strconv.Atoi(pids()[0])
	syscall.Kill(n, syscall.SIGKILL)
	if out := <-res; out != "ok\n" {
		t.Errorf("restart: %q", out)
	}
	f.write("go", "")
	waitFor(t, "new instance ready", func() bool { return f.state("web") == "ready" && f.pid("web") == pids()[1] })
	if len(pids()) != 2 {
		t.Errorf("instances: %v", pids())
	}
	finish()

	// ctl stop halfway stops both.
	f, pids, res, finish = start("hang")
	f.ctl("ctl", "stop", "web")
	if out := <-res; !strings.Contains(out, "stopped during the restart") {
		t.Errorf("restart: %q", out)
	}
	waitFor(t, "web down", func() bool { return f.state("web") == "down" && !alive(pids()[0]) && !alive(pids()[1]) })
	f.write("mode", "")
	f.ctl("ctl", "start", "web")
	waitFor(t, "web started", func() bool { return f.state("web") == "ready" })
	finish()

	// So does stopping the container.
	_, pids, _, finish = start("hang")
	t0 := time.Now()
	finish()
	if d := time.Since(t0); d > 3*time.Second || alive(pids()[0]) || alive(pids()[1]) {
		t.Errorf("shutdown took %v; alive: %t %t", d, alive(pids()[0]), alive(pids()[1]))
	}
}
