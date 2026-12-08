package supervisor

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// goHooks are registered by compiled-in modules (see package ctinit).
var goHooks = map[string][]func(exitCode int) error{}

// AddHook registers fn for phase "init" or "finish". Call it from init() only.
// ct-init reaps every child process, so a hook that runs commands with os/exec gets
// ECHILD from Wait; use cmd.Run's error only for start failures, or check side effects.
func AddHook(phase string, fn func(exitCode int) error) {
	if phase != "init" && phase != "finish" {
		panic("ct-init: unknown hook phase " + phase)
	}
	goHooks[phase] = append(goHooks[phase], fn)
}

// runHooks runs the Go hooks, then $dir/hooks/<phase>.d/* in lexical order, as the current
// user. An init hook failure aborts startup with its code; SIGTERM/SIGINT/SIGQUIT during
// init stop the hook and abort too. Finish hooks only log, each limited to shutdown_timeout.
func (sv *Supervisor) runHooks(phase string, sigs <-chan os.Signal, exitCode int) int {
	for i, fn := range goHooks[phase] {
		if err := fn(exitCode); err != nil {
			sv.errf("%s hook (module #%d): %v", phase, i+1, err)
			if phase == "init" {
				return 1
			}
		}
	}
	var timeout time.Duration
	env := []string{"CT_INIT_PHASE=" + phase}
	if phase == "finish" {
		timeout = sv.cfg.ShutdownTimeout
		env = append(env, "CT_INIT_EXIT_CODE="+strconv.Itoa(exitCode))
	}
	files, _ := filepath.Glob(filepath.Join(sv.cfg.Dir, "hooks", phase+".d", "*"))
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Mode()&0o111 == 0 {
			sv.errf("hook %s: not executable, skipped", f)
			continue
		}
		sv.logf("hook %s", f)
		code, err := sv.runHook(f, env, timeout, sigs)
		if err != nil || code != 0 {
			sv.errf("hook %s: failed (code %d) %v", f, code, errOrEmpty(err))
			if phase == "init" {
				return max(code, 1)
			}
		}
	}
	return 0
}

func (sv *Supervisor) runHook(path string, env []string, timeout time.Duration, sigs <-chan os.Signal) (int, error) {
	out, release, err := sv.childOutput("hook:"+filepath.Base(path), sv.log.json)
	if err != nil {
		return 126, err
	}
	pid, ch, err := sv.spawn(path, []string{path}, &syscall.ProcAttr{
		Env:   append(os.Environ(), env...),
		Files: []uintptr{sv.devnull, out[0], out[1]},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	release(err == nil)
	if err != nil {
		return 126, err
	}
	var expire <-chan time.Time
	if timeout > 0 {
		expire = time.After(timeout)
	}
	for {
		select {
		case ws := <-ch:
			return exitCode(ws), nil
		case <-expire:
			syscall.Kill(-pid, syscall.SIGKILL)
			<-ch
			return 124, fmt.Errorf("timed out after %v", timeout)
		case s := <-sigs:
			sig := s.(syscall.Signal)
			syscall.Kill(-pid, sig)
			if sig != syscall.SIGTERM && sig != syscall.SIGINT && sig != syscall.SIGQUIT {
				continue
			}
			sv.errf("received %v during hook %s, aborting", sig, path)
			select {
			case <-ch:
			case <-time.After(sv.cfg.ShutdownTimeout):
				syscall.Kill(-pid, syscall.SIGKILL)
				<-ch
			}
			return 128 + int(sig), nil
		}
	}
}
