package supervisor

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// stableAfter is how long an instance must run to count as recovered, and to reset the
// restart backoff.
const stableAfter = 10 * time.Second

// Events passed to hooks/event.d. An event is only sent if it is worse than the last one of
// its service, so a crash loop sends one "restarting" and, if ct gives up, one "failed".
const (
	evRecovered  = "recovered"
	evRestarting = "restarting"
	evUnhealthy  = "unhealthy"
	evFailed     = "failed"
)

var severity = map[string]int{evRestarting: 1, evUnhealthy: 1, evFailed: 2}

type event struct{ name, service, code, message string }

// alert queues an event for the hooks; it never blocks. code is -1 if there is none.
func (sv *Supervisor) alert(name, service string, code int, message string) {
	sv.evMu.Lock()
	defer sv.evMu.Unlock()
	if name == evRecovered {
		if sv.alerts[service] == 0 {
			return
		}
	} else if severity[name] <= sv.alerts[service] {
		return
	}
	e := event{name: name, service: service, message: message}
	if code >= 0 {
		e.code = strconv.Itoa(code)
	}
	if sv.send(e) {
		sv.alerts[service] = severity[name] // 0 for recovered
	}
}

// send queues e whatever was sent before, and reports whether there was room.
func (sv *Supervisor) send(e event) bool {
	sv.evPending.Add(1)
	select {
	case sv.events <- e:
		return true
	default:
		sv.evPending.Add(-1)
		sv.errf("event %s of %s dropped: too many are waiting", e.name, e.service)
		return false
	}
}

// recoverLater sends "recovered" if instance pid of s stays up for a while. For a service
// with a live probe, being up is not enough: live sends it once a check passes.
func (sv *Supervisor) recoverLater(s *svc, pid int) {
	if s.Live != nil {
		return
	}
	sv.evMu.Lock()
	alert := sv.alerts[s.Name]
	sv.evMu.Unlock()
	if alert == 0 {
		return
	}
	go func() {
		select {
		case <-time.After(stableAfter):
			if int(s.pid.Load()) == pid {
				sv.alert(evRecovered, s.Name, -1, "running again")
			}
		case <-s.ctx.Done():
		}
	}()
}

// runEvents runs the hooks of each event, one at a time, for the life of the container.
func (sv *Supervisor) runEvents() {
	for e := range sv.events {
		env := []string{"CT_PHASE=event", "CT_EVENT=" + e.name, "CT_SERVICE=" + e.service,
			"CT_EXIT_CODE=" + e.code, "CT_MESSAGE=" + e.message}
		files, _ := filepath.Glob(filepath.Join(sv.cfg.Dir, "hooks", "event.d", "*"))
		for _, f := range files {
			fi, err := os.Stat(f)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			if fi.Mode()&0o111 == 0 {
				sv.errf("hook %s: not executable, skipped", f)
				continue
			}
			if code, err := sv.runHook(f, env, sv.cfg.ShutdownTimeout, nil); err != nil || code != 0 {
				sv.errf("hook %s: failed (code %d) %v", f, code, errOrEmpty(err))
			}
		}
		sv.evPending.Add(-1)
	}
}

// drainEvents waits for the queued events, at most shutdown_timeout: the failure that
// stops the container is the one most worth reporting.
func (sv *Supervisor) drainEvents() {
	for deadline := time.Now().Add(sv.cfg.ShutdownTimeout); sv.evPending.Load() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			sv.errf("event hooks did not finish after %v", sv.cfg.ShutdownTimeout)
			return
		}
	}
}
