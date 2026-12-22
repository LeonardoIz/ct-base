package supervisor

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

// proc is one process of a service.
type proc struct {
	pid    int
	ch     <-chan syscall.WaitStatus
	notify *notifier // nil without ready.notify
}

// ended cleans up after p, which has exited.
func (p *proc) ended() {
	if p.notify != nil {
		p.notify.close()
	}
}

// ready is closed when p reports itself ready; nil without ready.notify.
func (p *proc) ready() <-chan struct{} {
	if p.notify == nil {
		return nil
	}
	return p.notify.ready
}

var errRestarting = errors.New("already restarting")

// restartOverlap asks the goroutine that runs s to replace its instance, and waits for the
// outcome. It reports false if s has no working instance to overlap with.
func (sv *Supervisor) restartOverlap(s *svc) (bool, error) {
	if s.RestartMode != "overlap" || s.getState() != "ready" {
		return false, nil
	}
	res := make(chan error, 1)
	select {
	case s.replace <- res:
		return true, <-res
	case <-s.ctx.Done():
		return true, errStopping
	case <-time.After(time.Second):
		return true, fmt.Errorf("%s: %w", s.Name, errRestarting)
	}
}

// waitOverlap is waitExit for a service with restart_mode: overlap. Meanwhile it replaces
// the instance on request, so the process that exits may not be p.
func (sv *Supervisor) waitOverlap(s *svc, p *proc) (*proc, syscall.WaitStatus) {
	for {
		select {
		case ws := <-p.ch:
			return p, ws
		case res := <-s.replace:
			next, ws, err := sv.replaceProc(s, p)
			res <- err
			if ws != nil {
				return p, *ws
			}
			p = next
		}
	}
}

// replaceProc starts a second instance of s and, once it is ready, stops old. If the new one
// fails, old stays. It returns the current process, or the status of old if that one exited
// and s has to stop.
func (sv *Supervisor) replaceProc(s *svc, old *proc) (*proc, *syscall.WaitStatus, error) {
	keep := func(reason string) (*proc, *syscall.WaitStatus, error) {
		err := fmt.Errorf("the new instance %s; pid %d keeps running", reason, old.pid)
		sv.errf("%s: restart failed: %v", s.Name, err)
		sv.send(event{name: evFailed, service: s.Name, message: "restart failed: " + err.Error()})
		return old, nil, fmt.Errorf("%s: %w", s.Name, err)
	}
	next, _, err := sv.launch(s, false)
	if err == errStopping {
		return old, nil, err
	}
	if err != nil {
		return keep(fmt.Sprintf("did not start (%v)", err))
	}
	timeout := time.NewTimer(s.Ready.Timeout)
	defer timeout.Stop()
	select {
	case <-next.ready():
		if !sv.promote(s, next) {
			sv.retire(s, next)
			return old, nil, errStopping
		}
		sv.logf("%s: ready, pid %d replaces pid %d", s.Name, next.pid, old.pid)
		sv.startLive(s, next.pid)
		sv.recoverLater(s, next.pid)
		sv.retire(s, old)
		if s.downReq.Load() { // a ctl stop that was aimed at old
			sv.kill(s, false)
		}
		return next, nil, nil
	case ws := <-next.ch:
		syscall.Kill(-next.pid, syscall.SIGKILL)
		next.ended()
		return keep(fmt.Sprintf("exited with code %d before it was ready", exitCode(ws)))
	case <-timeout.C:
		sv.retire(s, next)
		return keep(fmt.Sprintf("was not ready after %v", s.Ready.Timeout))
	case ws := <-old.ch:
		if s.downReq.Load() || !sv.promote(s, next) {
			sv.retire(s, next)
			return old, &ws, errors.New("stopped during the restart")
		}
		// Nothing left to overlap with: go on as in a normal restart.
		sv.errf("%s: pid %d exited with code %d before pid %d was ready", s.Name, old.pid, exitCode(ws), next.pid)
		syscall.Kill(-old.pid, syscall.SIGKILL)
		old.ended()
		s.setState("starting")
		go sv.probeReady(s, next.pid, next.ready())
		return next, nil, nil
	case <-s.ctx.Done():
		sv.retire(s, next)
		return old, nil, errStopping
	}
}

// promote makes p the instance that status, signals and probes refer to. It returns false if
// s is being stopped: whoever stops it has to find a pid that does not change.
func (sv *Supervisor) promote(s *svc, p *proc) bool {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if s.ctx.Err() != nil {
		return false
	}
	s.pid.Store(int64(p.pid))
	s.startedAt.Store(time.Now().Unix())
	s.restartReq.Store(false) // it was about the previous instance
	return true
}

// retire stops p, which is not the current instance of s (any more), in the background:
// stop_signal, then SIGKILL after stop_timeout. s is not done until it has exited.
func (sv *Supervisor) retire(s *svc, p *proc) {
	s.retiring.Add(1)
	go func() {
		defer s.retiring.Done()
		syscall.Kill(-p.pid, s.Signal())
		select {
		case <-p.ch:
		case <-time.After(s.StopTimeout):
			sv.errf("%s: pid %d did not stop after %v, killing", s.Name, p.pid, s.StopTimeout)
			syscall.Kill(-p.pid, syscall.SIGKILL)
			<-p.ch
		}
		syscall.Kill(-p.pid, syscall.SIGKILL) // what it left in its process group
		p.ended()
		sv.logf("%s: pid %d stopped", s.Name, p.pid)
	}()
}
