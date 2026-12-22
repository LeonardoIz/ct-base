// Package supervisor is ct's PID 1 core: it reaps zombies, starts services in
// dependency order, restarts them, runs scheduled jobs, forwards signals and shuts
// everything down in reverse.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
)

const prSetChildSubreaper = 36

var errStopping = errors.New("shutting down")

type Supervisor struct {
	cfg     *config.Config
	verbose bool
	log     *logger
	devnull uintptr

	mu    sync.Mutex // guards procs and socks, and serialises spawn against reap/stop
	procs map[int]chan syscall.WaitStatus
	socks map[string]*socket // listen address -> socket; lives as long as the container

	smu      sync.RWMutex // guards order and byName, which ctl reload replaces
	order    []*svc
	byName   map[string]*svc
	reloadMu sync.Mutex // serialises reload, the initial start and shutdown
	started  bool       // services launched; guarded by reloadMu
	main     *svc
	ctx      context.Context
	cancel   context.CancelFunc
	sigs     chan os.Signal
	fatal    chan int
	idle     chan struct{} // every non-cron service has finished
	active   atomic.Int32  // non-cron services not finished yet
	lastCode atomic.Int32
	rings    sync.Map // source name -> *ring, for ctl logs

	ctlPath   string // control socket, "" if disabled
	notifySeq atomic.Int64

	events    chan event // for hooks/event.d, see events.go
	evPending atomic.Int32
	evMu      sync.Mutex
	alerts    map[string]int // service name -> severity of its last event; guarded by evMu
}

type svc struct {
	*config.Service
	ctx        context.Context // cancelled on shutdown or when ctl reload removes it
	cancel     context.CancelFunc
	ready      chan struct{} // closed once ready (oneshot: exited 0)
	failed     chan struct{} // closed if it failed before becoming ready
	settle     sync.Once
	done       chan struct{} // closed when its goroutine returns
	startCh    chan struct{} // `ctl start`
	pid        atomic.Int64
	code       atomic.Int32
	runs       atomic.Int32  // instances started; only the first oneshot failure is fatal
	state      atomic.Value  // string; see okStates
	restartReq atomic.Bool   // restart without backoff (ctl restart, liveness)
	downReq    atomic.Bool   // ctl stop: stay down until ctl start
	wake       chan struct{} // cuts a restart backoff short (ctl stop/restart)
	counted    atomic.Bool   // counted in Supervisor.active

	replace  chan chan error // overlapping restarts, see overlap.go
	retiring sync.WaitGroup  // processes on their way out next to the current one

	// For status --json. Unix seconds, 0 if it never happened.
	startedAt, finishedAt, succeededAt atomic.Int64
	failures                           atomic.Int32
}

func (s *svc) setState(st string) { s.state.Store(st) }
func (s *svc) getState() string   { return s.state.Load().(string) }

// healthy: states that do not make `ct health` fail.
func (s *svc) healthy() bool {
	st := s.getState()
	return slices.Contains([]string{"ready", "done", "scheduled", "down"}, st) || (s.Type == "cron" && st == "running")
}

func (s *svc) setReady(ok bool) {
	s.settle.Do(func() {
		if ok {
			s.setState("ready")
			close(s.ready)
		} else {
			s.setState("failed")
			close(s.failed)
		}
	})
}

func (s *svc) settled() bool {
	select {
	case <-s.ready:
		return true
	case <-s.failed:
		return true
	default:
		return false
	}
}

// Run supervises cfg until shutdown and returns the container's exit code.
func Run(cfg *config.Config, verbose bool) int {
	sv := &Supervisor{
		cfg:     cfg,
		verbose: verbose,
		log:     &logger{json: cfg.LogFormat == "json", prefix: cfg.LogPrefix},
		procs:   map[int]chan syscall.WaitStatus{},
		socks:   map[string]*socket{},
		byName:  map[string]*svc{},
		fatal:   make(chan int, len(cfg.Services)+1),
		idle:    make(chan struct{}, 1),
		events:  make(chan event, 64),
		alerts:  map[string]int{},
	}
	sv.ctx, sv.cancel = context.WithCancel(context.Background())

	if os.Getpid() != 1 {
		// Orphans of our services get reparented to us instead of the host's init.
		syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
	}
	sv.devnull = openDevNull()

	// Signal handlers go in before any child exists, so no SIGCHLD is missed.
	chld := make(chan os.Signal, 1)
	signal.Notify(chld, syscall.SIGCHLD)
	sv.sigs = make(chan os.Signal, 8)
	signal.Notify(sv.sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT,
		syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGWINCH)
	// A closed stdout/stderr pipe must not kill PID 1 (Go exits on SIGPIPE for fds 1 and 2
	// unless notified). Notify, not Ignore: children would inherit SIG_IGN.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	go func() {
		for range chld {
			sv.reap()
		}
	}()

	ordered, _ := cfg.Order() // validated by config.Load
	for _, c := range ordered {
		s := sv.newSvc(c)
		sv.byName[c.Name] = s
		sv.order = append(sv.order, s)
		if c.Main {
			sv.main = s
		}
	}
	sv.listen()
	go sv.runEvents()

	code := 0
	if err := sv.openSockets(cfg.Services); err != nil {
		sv.errf("%v", err)
		code = 1
	}
	if code == 0 {
		code = sv.runHooks("init", sv.sigs, 0)
	}
	if code == 0 {
		code = sv.loop()
	} else {
		sv.cancel()
	}
	sv.runHooks("finish", nil, code)
	return code
}

func (sv *Supervisor) newSvc(c *config.Service) *svc {
	s := &svc{Service: c, ready: make(chan struct{}), failed: make(chan struct{}),
		done: make(chan struct{}), startCh: make(chan struct{}, 1), wake: make(chan struct{}, 1), replace: make(chan chan error)}
	s.ctx, s.cancel = context.WithCancel(sv.ctx)
	s.setState("waiting")
	return s
}

// waitDeps blocks until every dependency of s is ready. Dependencies are looked up by name
// each time, so a dependency replaced by ctl reload is followed to its new instance.
func (sv *Supervisor) waitDeps(s *svc) bool {
	for _, name := range s.Depends {
		for ready := false; !ready; {
			d, err := sv.lookup(name)
			if err != nil {
				break // removed by ctl reload: nothing left to wait for
			}
			select {
			case <-d.ready:
				ready = true
			case <-d.failed:
				sv.errf("%s: dependency %s failed, aborting", s.Name, d.Name)
				s.setReady(false)
				sv.die(1)
				return false
			case <-d.ctx.Done(): // being replaced: look it up again once the swap is done
				select {
				case <-time.After(50 * time.Millisecond):
				case <-s.ctx.Done():
					return false
				}
			case <-s.ctx.Done():
				return false
			}
		}
	}
	return true
}

// setActive counts s in active while it is running or due to run; reaching zero means idle.
func (sv *Supervisor) setActive(s *svc, on bool) {
	if s.Type == "cron" || s.counted.Swap(on) == on {
		return
	}
	if on {
		sv.active.Add(1)
	} else {
		sv.release()
	}
}

// release drops one count from active and signals idle when none is left.
func (sv *Supervisor) release() {
	if sv.active.Add(-1) == 0 {
		select {
		case sv.idle <- struct{}{}:
		default:
		}
	}
}

// services returns a snapshot of the services in dependency order.
func (sv *Supervisor) services() []*svc {
	sv.smu.RLock()
	defer sv.smu.RUnlock()
	return slices.Clone(sv.order)
}

// loop starts the services and blocks until the container should stop.
func (sv *Supervisor) loop() int {
	sv.reloadMu.Lock() // ctl reload is refused until the services have been launched
	for _, s := range sv.order {
		sv.setActive(s, true)
	}
	for _, s := range sv.order {
		go sv.run(s)
	}
	sv.started = true
	sv.reloadMu.Unlock()
	for {
		select {
		case sig := <-sv.sigs:
			switch sig {
			case syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT:
				sv.logf("received %v, shutting down", sig)
				sv.shutdown(sig.(syscall.Signal))
				if sv.main != nil {
					return int(sv.main.code.Load())
				}
				return 0
			default:
				sv.forward(sig.(syscall.Signal))
			}
		case code := <-sv.fatal:
			sv.shutdown(0)
			return code
		case <-sv.idle:
			sv.shutdown(0)
			return int(sv.lastCode.Load())
		}
	}
}

// openDevNull returns a raw fd for /dev/null that lives as long as the process. (An
// *os.File's fd would be closed by its finalizer once the File is garbage collected.)
func openDevNull() uintptr {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		panic("ct: open /dev/null: " + err.Error())
	}
	return uintptr(fd)
}

func (sv *Supervisor) logf(format string, a ...any) {
	if sv.verbose {
		sv.log.write(os.Stderr, "ct", "info", fmt.Sprintf(format, a...))
	}
}

func (sv *Supervisor) errf(format string, a ...any) {
	sv.log.write(os.Stderr, "ct", "error", fmt.Sprintf(format, a...))
}

func (sv *Supervisor) die(code int) {
	select {
	case sv.fatal <- code:
	default:
	}
}

// reap collects every exited child: services get their status, orphans are just reaped.
func (sv *Supervisor) reap() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if err == syscall.EINTR {
			continue
		}
		if pid <= 0 || err != nil {
			return
		}
		sv.mu.Lock()
		ch := sv.procs[pid]
		delete(sv.procs, pid)
		sv.mu.Unlock()
		if ch != nil {
			ch <- ws
		}
	}
}

// spawnLocked starts a process and registers it for reaping. Caller holds sv.mu.
func (sv *Supervisor) spawnLocked(argv0 string, argv []string, attr *syscall.ProcAttr) (int, chan syscall.WaitStatus, error) {
	pid, err := syscall.ForkExec(argv0, argv, attr)
	if err != nil {
		return 0, nil, err
	}
	ch := make(chan syscall.WaitStatus, 1)
	sv.procs[pid] = ch
	return pid, ch, nil
}

func (sv *Supervisor) spawn(argv0 string, argv []string, attr *syscall.ProcAttr) (int, chan syscall.WaitStatus, error) {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	return sv.spawnLocked(argv0, argv, attr)
}

// run owns one service for the container's lifetime. After a service finishes it
// waits for `ctl start`, so stopped and finished services can be started again.
func (sv *Supervisor) run(s *svc) {
	defer close(s.done)
	defer s.retiring.Wait()
	defer sv.setActive(s, false)

	if !sv.waitDeps(s) {
		return
	}
	if err := sv.prepare(s); err != nil {
		if s.ctx.Err() == nil {
			sv.errf("%s: %v, aborting", s.Name, err)
			s.setReady(false)
			sv.alert(evFailed, s.Name, -1, err.Error())
			sv.die(1)
		}
		return
	}
	if len(s.Logs) > 0 {
		go sv.tail(s)
	}
	if len(s.Watch) > 0 {
		go sv.watch(s)
	}
	if s.Type == "cron" {
		sv.cron(s)
		return
	}
	for {
		sv.instance(s)
		if s.ctx.Err() != nil {
			return
		}
		sv.setActive(s, false)
		select {
		case <-s.startCh:
			sv.setActive(s, true)
			sv.logf("%s: starting on request", s.Name)
		case <-s.ctx.Done():
			return
		}
	}
}

// instance runs s, restarting it per policy, until it finishes for good.
func (sv *Supervisor) instance(s *svc) {
	backoff := s.RestartDelay
	var restarts []time.Time // for restart_limit
	for {
		started := time.Now()
		code, err := sv.exec(s)
		if err == errStopping {
			return
		}
		s.code.Store(int32(code))
		if s.ctx.Err() != nil {
			return
		}
		if err != nil {
			sv.errf("%s: %v", s.Name, err)
		}
		if s.restartReq.Swap(false) {
			sv.logf("%s: restarting", s.Name)
			continue
		}
		if s.downReq.Load() {
			if !sv.parkDown(s) {
				return
			}
			continue
		}
		if code != 0 {
			s.failures.Add(1)
		}

		if s.Type == "oneshot" {
			if code == 0 {
				sv.logf("%s: done", s.Name)
				s.setReady(true)
				s.setState("done")
				sv.alert(evRecovered, s.Name, 0, "done")
				return
			}
			sv.errf("%s: oneshot failed with code %d", s.Name, code)
			sv.alert(evFailed, s.Name, code, fmt.Sprintf("oneshot failed with code %d", code))
			s.setReady(false)
			s.setState("failed")
			if s.runs.Load() <= 1 { // first run (0 if it could not even start)
				sv.die(code)
			}
			return
		}

		if !shouldRestart(s.Restart, code) {
			s.setReady(false)
			s.setState("exited")
			sv.lastCode.Store(int32(code))
			if code != 0 {
				sv.alert(evFailed, s.Name, code, fmt.Sprintf("exited with code %d", code))
			}
			if s.Critical {
				sv.logf("%s: exited with code %d, stopping container", s.Name, code)
				sv.die(code)
			} else {
				sv.errf("%s: exited with code %d", s.Name, code)
			}
			return
		}
		if s.LimitBurst > 0 {
			now := time.Now()
			restarts = append(slices.DeleteFunc(restarts, func(t time.Time) bool { return now.Sub(t) > s.LimitWindow }), now)
			if len(restarts) > s.LimitBurst {
				sv.errf("%s: exited with code %d after %d restarts in %v, giving up", s.Name, code, s.LimitBurst, s.LimitWindow)
				s.setReady(false)
				s.setState("failed")
				sv.lastCode.Store(int32(code))
				sv.alert(evFailed, s.Name, code, fmt.Sprintf("exited with code %d after %d restarts in %v, giving up", code, s.LimitBurst, s.LimitWindow))
				if s.Critical {
					sv.die(code)
				}
				return
			}
		}
		if time.Since(started) > stableAfter {
			backoff = s.RestartDelay
		}
		s.setState("restarting")
		sv.errf("%s: exited with code %d, restarting in %v", s.Name, code, backoff)
		sv.alert(evRestarting, s.Name, code, fmt.Sprintf("exited with code %d, restarting", code))
		select {
		case <-time.After(backoff):
		case <-s.wake: // ctl restart skips the backoff; ctl stop parks the service
			if s.downReq.Load() && !sv.parkDown(s) {
				return
			}
		case <-s.ctx.Done():
			return
		}
		backoff = min(backoff*2, max(30*time.Second, s.RestartDelay))
	}
}

// parkDown keeps s in state down until ctl start. It returns false if s is going away.
func (sv *Supervisor) parkDown(s *svc) bool {
	s.setState("down")
	sv.logf("%s: stopped on request", s.Name)
	select {
	case <-s.startCh:
		s.downReq.Store(false)
		sv.logf("%s: starting on request", s.Name)
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *svc) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// cron runs s at each activation of its schedule, or now on `ctl start`.
// A run that is still going when the next activation comes makes it skip that one.
func (sv *Supervisor) cron(s *svc) {
	s.setReady(true)
	s.setState("scheduled")
	for {
		wait := time.Duration(1<<63 - 1) // impossible schedule: only `ctl start` runs it
		if next := s.Cron.Next(time.Now()); !next.IsZero() {
			wait = time.Until(next)
		}
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-s.startCh:
		case <-s.ctx.Done():
			t.Stop()
			return
		}
		t.Stop()
		code, err := sv.exec(s)
		if err == errStopping || s.ctx.Err() != nil {
			return
		}
		s.code.Store(int32(code))
		if err != nil || code != 0 {
			s.failures.Add(1)
			sv.errf("%s: run failed with code %d %v", s.Name, code, errOrEmpty(err))
			sv.alert(evFailed, s.Name, code, fmt.Sprintf("run failed with code %d", code))
		} else {
			sv.logf("%s: run done", s.Name)
			sv.alert(evRecovered, s.Name, 0, "run done")
		}
		s.setState("scheduled")
	}
}

func errOrEmpty(err error) any {
	if err == nil {
		return ""
	}
	return err
}

func shouldRestart(policy string, code int) bool {
	return policy == "always" || (policy == "on-failure" && code != 0)
}

// launch starts a process of s; as its current instance, unless there is one to overlap
// with. On error it also returns the exit code to report.
func (sv *Supervisor) launch(s *svc, current bool) (*proc, int, error) {
	env, cred, err := serviceEnv(s.Service)
	if err != nil {
		return nil, 126, err
	}
	env = socketEnv(s.Service, env)
	argv0, argv := "", s.Exec
	if s.Hardened() || len(s.Sockets) > 0 {
		// ct re-executes itself as `setpriv`, which drops privileges, sets LISTEN_PID to
		// its own pid (exec keeps it) and execs the service.
		argv0, argv, cred = "/proc/self/exe", setprivArgv(s.Service, s.Exec), nil
	} else if argv0, err = lookPath(s.Exec[0], envLookup(env, "PATH")); err != nil {
		return nil, 127, err
	}

	p := &proc{}
	started := false
	defer func() {
		if !started {
			p.ended()
		}
	}()
	if s.Ready != nil && s.Ready.Notify {
		if p.notify, err = sv.openNotify(s.User); err != nil {
			return nil, 126, fmt.Errorf("notify socket: %w", err)
		}
		env = slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "NOTIFY_SOCKET=") })
		env = append(env, "NOTIFY_SOCKET="+p.notify.path)
	}

	stdin := sv.devnull
	if s.Main {
		stdin = 0
	}
	// Services go through the logger (prefix, ctl logs); main stays direct unless json and no TTY.
	wrap := !s.Main
	if sv.log.json {
		wrap = !(s.Main && isTerminal(1))
	}
	out, release, err := sv.childOutput(s.Name, wrap)
	if err != nil {
		return nil, 126, err
	}
	attr := &syscall.ProcAttr{
		Dir:   s.Dir,
		Env:   env,
		Files: []uintptr{stdin, out[0], out[1]},
		// Main keeps our process group so `docker run -it` job control works.
		Sys: &syscall.SysProcAttr{Setpgid: !s.Main, Credential: cred},
	}

	sv.mu.Lock()
	if s.ctx.Err() != nil {
		err = errStopping
	}
	if err == nil {
		attr.Files, err = sv.socketFilesLocked(s, attr.Files)
	}
	if err == nil {
		p.pid, p.ch, err = sv.spawnLocked(argv0, argv, attr)
	}
	if err == nil && current {
		s.pid.Store(int64(p.pid))
	}
	sv.mu.Unlock()
	release(err == nil)
	if err == errStopping {
		return nil, 0, err
	}
	if err != nil {
		return nil, 126, fmt.Errorf("start: %w", err)
	}
	started = true
	s.runs.Add(1)
	sv.logf("%s: started (pid %d)", s.Name, p.pid)
	return p, 0, nil
}

// exec runs s and blocks until its process exits, returning its exit code.
func (sv *Supervisor) exec(s *svc) (int, error) {
	p, code, err := sv.launch(s, true)
	if err != nil {
		return code, err
	}
	s.startedAt.Store(time.Now().Unix())
	if s.Type == "longrun" {
		if s.Ready == nil {
			s.setReady(true)
			s.setState("ready")
			sv.startLive(s, p.pid)
			sv.recoverLater(s, p.pid)
		} else {
			s.setState("starting")
			go sv.probeReady(s, p.pid, p.ready())
		}
	} else {
		s.setState("running")
	}

	var ws syscall.WaitStatus
	timedOut := false
	if s.RestartMode == "overlap" {
		p, ws = sv.waitOverlap(s, p)
	} else {
		ws, timedOut = sv.waitExit(s, p.pid, p.ch)
	}
	if !s.Main {
		// Like systemd's control-group kill mode: whatever the service left behind in its
		// process group (workers, a stuck child holding the port) goes with it.
		syscall.Kill(-p.pid, syscall.SIGKILL)
	}
	s.pid.Store(0)
	p.ended()
	now := time.Now().Unix()
	s.finishedAt.Store(now)
	if timedOut {
		return 124, nil // like timeout(1), whatever the process made of the signal
	}
	if code = exitCode(ws); code == 0 {
		s.succeededAt.Store(now)
	}
	return code, nil
}

// waitExit waits for process pid of s. Past the service's timeout it sends stop_signal and,
// after stop_timeout, SIGKILL.
func (sv *Supervisor) waitExit(s *svc, pid int, ch <-chan syscall.WaitStatus) (ws syscall.WaitStatus, timedOut bool) {
	if s.Timeout == 0 {
		return <-ch, false
	}
	t := time.NewTimer(s.Timeout)
	defer t.Stop()
	select {
	case ws = <-ch:
		return ws, false
	case <-t.C:
	}
	sv.errf("%s: timed out after %v, stopping", s.Name, s.Timeout)
	syscall.Kill(-pid, s.Signal())
	select {
	case ws = <-ch:
	case <-time.After(s.StopTimeout):
		sv.errf("%s: did not stop after %v, killing", s.Name, s.StopTimeout)
		syscall.Kill(-pid, syscall.SIGKILL)
		ws = <-ch
	}
	return ws, true
}

// setprivArgv returns the `ct setpriv` command that runs argv with s's hardening.
func setprivArgv(s *config.Service, argv []string) []string {
	out := []string{"ct", "setpriv"}
	if s.User != "" {
		out = append(out, "--user", s.User)
	}
	if s.Caps != nil {
		out = append(out, "--caps", strings.Join(*s.Caps, ","))
	}
	if s.NoNewPrivs {
		out = append(out, "--no-new-privs")
	}
	for k, v := range s.Rlimits {
		out = append(out, "--rlimit", k+"="+v)
	}
	return append(append(out, "--"), argv...)
}

func exitCode(ws syscall.WaitStatus) int {
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// check runs one probe attempt for s; exec probes run as the service's user and env.
func (sv *Supervisor) check(s *svc, p *config.Probe, timeout time.Duration) bool {
	if len(p.Exec) == 0 {
		return Check(p)
	}
	return sv.runExec(s, p.Exec, timeout, "") == nil
}

// runExec runs argv as s's user and env, killing it after timeout. Output goes to
// the logger as source logAs, or nowhere if logAs is empty.
func (sv *Supervisor) runExec(s *svc, argv []string, timeout time.Duration, logAs string) error {
	env, cred, err := serviceEnv(s.Service)
	if err != nil {
		return err
	}
	argv0, err := lookPath(argv[0], envLookup(env, "PATH"))
	if err != nil {
		return err
	}
	if s.Hardened() { // probes and pre_stop get the same restrictions as the service
		argv0, argv, cred = "/proc/self/exe", setprivArgv(s.Service, argv), nil
	}
	out, release := [2]uintptr{sv.devnull, sv.devnull}, func(bool) {}
	if logAs != "" {
		if out, release, err = sv.childOutput(logAs, true); err != nil {
			return err
		}
	}
	pid, ch, err := sv.spawn(argv0, argv, &syscall.ProcAttr{
		Dir: s.Dir, Env: env, Files: []uintptr{sv.devnull, out[0], out[1]},
		Sys: &syscall.SysProcAttr{Setpgid: true, Credential: cred},
	})
	release(err == nil)
	if err != nil {
		return err
	}
	select {
	case ws := <-ch:
		if c := exitCode(ws); c != 0 {
			return fmt.Errorf("exit code %d", c)
		}
		return nil
	case <-time.After(timeout):
		syscall.Kill(-pid, syscall.SIGKILL)
		<-ch
		return fmt.Errorf("timed out after %v", timeout)
	}
}

// probeReady waits for instance pid of s to pass its ready probe. The first instance
// settles dependents; later ones (restarts) only update the state. notified is closed when
// the instance reports itself ready; only for ready.notify, nil otherwise.
func (sv *Supervisor) probeReady(s *svc, pid int, notified <-chan struct{}) {
	passed := func() bool { return sv.check(s, s.Ready, min(5*time.Second, s.Ready.Timeout)) }
	if s.Ready.Notify {
		passed = func() bool {
			select {
			case <-notified:
				return true
			default:
				return false
			}
		}
	}
	first := !s.settled()
	deadline := time.Now().Add(s.Ready.Timeout)
	for {
		if int(s.pid.Load()) != pid || s.ctx.Err() != nil {
			return
		}
		if passed() {
			if int(s.pid.Load()) != pid {
				return
			}
			sv.logf("%s: ready", s.Name)
			s.setReady(true)
			s.setState("ready")
			sv.startLive(s, pid)
			sv.recoverLater(s, pid)
			return
		}
		if time.Now().After(deadline) {
			sv.errf("%s: not ready after %v", s.Name, s.Ready.Timeout)
			name := evUnhealthy
			if first {
				name = evFailed
			}
			sv.alert(name, s.Name, -1, fmt.Sprintf("not ready after %v", s.Ready.Timeout))
			if first {
				s.setReady(false)
				if s.Critical {
					sv.die(1)
				}
			} else {
				s.setState("unready")
			}
			return
		}
		select {
		case <-time.After(250 * time.Millisecond):
		case <-notified:
		case <-s.ctx.Done():
			return
		}
	}
}

func (sv *Supervisor) startLive(s *svc, pid int) {
	if s.Live != nil {
		go sv.live(s, pid)
	}
}

// live checks a ready instance periodically and restarts it after enough failures in a row.
func (sv *Supervisor) live(s *svc, pid int) {
	fails := 0
	started := time.Now()
	for {
		select {
		case <-time.After(s.Live.Interval):
		case <-s.ctx.Done():
			return
		}
		if int(s.pid.Load()) != pid {
			return
		}
		if sv.check(s, s.Live, s.Live.Timeout) {
			fails = 0
			if time.Since(started) > stableAfter {
				sv.alert(evRecovered, s.Name, -1, "live again")
			}
			continue
		}
		fails++
		sv.errf("%s: liveness check failed (%d/%d)", s.Name, fails, s.Live.Failures)
		if fails >= s.Live.Failures {
			sv.errf("%s: not live, restarting", s.Name)
			s.failures.Add(1)
			sv.alert(evUnhealthy, s.Name, -1, fmt.Sprintf("%d liveness checks failed, restarting", fails))
			sv.kill(s, true)
			return
		}
	}
}

func (s *svc) target() int {
	pid := int(s.pid.Load())
	if pid == 0 || s.Main {
		return pid
	}
	return -pid // whole process group
}

// kill stops the current instance of s; with restart it comes back at once.
func (sv *Supervisor) kill(s *svc, restart bool) {
	t := s.target()
	if t == 0 {
		return
	}
	if restart {
		s.restartReq.Store(true)
	}
	go func() {
		sv.preStop(s)
		if s.target() == t {
			syscall.Kill(t, s.Signal())
		}
		time.Sleep(s.StopTimeout)
		if s.target() == t {
			syscall.Kill(t, syscall.SIGKILL)
		}
	}()
}

// preStop runs the service's pre_stop command, if any, bounded by stop_timeout.
func (sv *Supervisor) preStop(s *svc) {
	if len(s.PreStop) == 0 || s.target() == 0 {
		return
	}
	sv.logf("%s: running pre_stop", s.Name)
	if err := sv.runExec(s, s.PreStop, s.StopTimeout, s.Name+":pre_stop"); err != nil {
		sv.errf("%s: pre_stop: %v", s.Name, err)
	}
}

func (sv *Supervisor) forward(sig syscall.Signal) {
	for _, s := range sv.services() {
		if sv.main != nil && s != sv.main {
			continue
		}
		if t := s.target(); t != 0 {
			syscall.Kill(t, sig)
		}
	}
}

func (sv *Supervisor) lookup(name string) (*svc, error) {
	sv.smu.RLock()
	s := sv.byName[name]
	sv.smu.RUnlock()
	if s != nil {
		return s, nil
	}
	return nil, fmt.Errorf("unknown service %q", name)
}

// restart stops a running longrun service, which starts again at once. With restart_mode:
// overlap it starts the new instance first, and returns once that one is ready or has failed.
func (sv *Supervisor) restart(name string) error {
	s, err := sv.lookup(name)
	if err != nil {
		return err
	}
	if s.Type != "longrun" {
		return fmt.Errorf("%s is a %s; use ctl start", name, s.Type)
	}
	s.downReq.Store(false) // a restart overrides an earlier ctl stop
	if s.getState() == "restarting" {
		s.poke() // skip the backoff
		return nil
	}
	if s.target() == 0 {
		return fmt.Errorf("%s is not running", name)
	}
	if ok, err := sv.restartOverlap(s); ok {
		return err
	}
	sv.kill(s, true)
	return nil
}

// stop takes a longrun service down until `ctl start`; it does not count as a failure.
func (sv *Supervisor) stop(name string) error {
	s, err := sv.lookup(name)
	if err != nil {
		return err
	}
	if s.Type != "longrun" {
		return fmt.Errorf("%s is a %s; only longrun services can be stopped", name, s.Type)
	}
	switch s.getState() {
	case "down":
		return nil
	case "restarting": // crash loop: park it instead of waiting for the next attempt
		s.downReq.Store(true)
		s.poke()
		return nil
	}
	if s.target() == 0 {
		return fmt.Errorf("%s is not running", name)
	}
	s.downReq.Store(true)
	sv.kill(s, false)
	return nil
}

// start starts a stopped or finished service, or runs a cron job now.
func (sv *Supervisor) start(name string) error {
	s, err := sv.lookup(name)
	if err != nil {
		return err
	}
	st := s.getState()
	if s.pid.Load() != 0 || !slices.Contains([]string{"down", "exited", "failed", "done", "scheduled"}, st) {
		return fmt.Errorf("%s is %s", name, st)
	}
	select {
	case s.startCh <- struct{}{}:
	default:
	}
	return nil
}

func (sv *Supervisor) signal(name, sig string) error {
	s, err := sv.lookup(name)
	if err != nil {
		return err
	}
	n, ok := config.Signals[sig]
	if !ok {
		n, ok = config.Signals["SIG"+sig]
	}
	if !ok {
		return fmt.Errorf("unknown signal %q", sig)
	}
	t := s.target()
	if t == 0 {
		return fmt.Errorf("%s is not running", name)
	}
	return syscall.Kill(t, n)
}

// stopSvc ends s for good: its goroutine is cancelled and its process stopped
// (pre_stop, then sig, then SIGKILL after stop_timeout).
func (sv *Supervisor) stopSvc(s *svc, sig syscall.Signal) {
	s.cancel()
	sv.mu.Lock()
	sv.mu.Unlock() //lint:ignore SA2001 a process being started is registered, or never starts
	sv.preStop(s)
	if t := s.target(); t != 0 {
		syscall.Kill(t, sig)
	}
	select {
	case <-s.done:
	case <-time.After(s.StopTimeout):
		sv.errf("%s: did not stop after %v, killing", s.Name, s.StopTimeout)
		if t := s.target(); t != 0 {
			syscall.Kill(t, syscall.SIGKILL)
		}
		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
		}
	}
	s.setState("stopped")
}

// shutdown stops every service, dependents first. sig, if set, is sent to main.
func (sv *Supervisor) shutdown(sig syscall.Signal) {
	sv.cancel()
	// Barrier: a spawn in flight finishes registering its pid; later ones see the cancelled context.
	sv.mu.Lock()
	sv.mu.Unlock()     //lint:ignore SA2001 intentional barrier, see above
	sv.reloadMu.Lock() // no reload half-way through
	defer sv.reloadMu.Unlock()
	// Each service stops once everything that depends on it has stopped; independent
	// services stop in parallel, so shutdown takes the longest chain, not the sum.
	order := sv.services()
	stopped := map[string]chan struct{}{}
	for _, s := range order {
		stopped[s.Name] = make(chan struct{})
	}
	var wg sync.WaitGroup
	for _, s := range order {
		var dependents []chan struct{}
		for _, d := range order {
			if slices.Contains(d.Depends, s.Name) {
				dependents = append(dependents, stopped[d.Name])
			}
		}
		stopSig := s.Signal()
		if s.Main && sig != 0 {
			stopSig = sig
		}
		wg.Go(func() {
			for _, ch := range dependents {
				<-ch
			}
			sv.stopSvc(s, stopSig)
			close(stopped[s.Name])
		})
	}
	wg.Wait()
	sv.drainEvents() // before the stray processes, which include a running event hook
	if os.Getpid() == 1 {
		// Anything left in the container (daemonised strays) gets a last chance, then SIGKILL.
		syscall.Kill(-1, syscall.SIGTERM)
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if syscall.Kill(-1, 0) == syscall.ESRCH {
				return
			}
		}
		syscall.Kill(-1, syscall.SIGKILL)
	}
}
