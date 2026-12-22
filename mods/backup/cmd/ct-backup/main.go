// ct-backup runs restic for the backup mod. It is configured with the BACKUP_* variables in
// the mod's README; restic itself reads RESTIC_* and the credentials of its backend.
//
//	ct-backup run     create the repository if needed, run BACKUP_PRE, back up, apply retention
//	ct-backup check   verify the repository and a sample of its data
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

const (
	exitNoRepo = 10 // restic: the repository does not exist
	tag        = "ct-backup"
)

// retry waits for a lock held by another run (the check, or another container).
var retry = []string{"--retry-lock", "30m"}

var stopping atomic.Bool

func main() {
	// ct signals the whole process group, so restic gets the signal too and removes its lock.
	// Wait for it instead of dying first, which would make ct kill it.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for range sigs {
			stopping.Store(true)
		}
	}()

	if len(os.Args) != 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = backup(os.Getenv)
	case "check":
		err = check(os.Getenv)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ct-backup:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: ct-backup run|check")
	os.Exit(2)
}

func backup(env func(string) string) error {
	name := env("BACKUP_NAME")
	if name == "" {
		return errors.New("BACKUP_NAME is not set")
	}
	forget, err := forgetArgs(env)
	if err != nil {
		return err
	}
	if err := ensureRepo(); err != nil {
		return err
	}
	if pre := env("BACKUP_PRE"); pre != "" {
		_, shErr := os.Stat("/bin/sh")
		// Without its dump the backup would look fine and be useless, so stop here.
		if err := run(preArgs(pre, shErr == nil)...); err != nil {
			return fmt.Errorf("BACKUP_PRE failed, nothing was backed up: %w", err)
		}
	}
	// Exit code 3 means a snapshot without some files: reported as a failure too.
	if err := restic(backupArgs(env)...); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if forget == nil {
		return nil
	}
	if err := restic(forget...); err != nil {
		return fmt.Errorf("the backup is done, but applying the retention failed: %w", err)
	}
	return nil
}

func check(env func(string) string) error {
	subset := env("BACKUP_CHECK_SUBSET")
	if subset == "" {
		subset = "5%"
	}
	if err := restic("check", "--read-data-subset", subset); err != nil {
		return fmt.Errorf("check: %w", err)
	}
	return nil
}

// ensureRepo creates the repository the first time. Any other problem (wrong password,
// network) is an error: only a repository that is certainly missing is created.
func ensureRepo() error {
	c := exec.Command("restic", append([]string{"cat", "config", "--quiet"}, retry...)...)
	out, err := c.CombinedOutput()
	if err == nil {
		// Locks left by a container that was killed; restic only removes stale ones.
		return restic("unlock", "--quiet")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != exitNoRepo || stopping.Load() {
		return fmt.Errorf("cannot open the repository: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	fmt.Println("ct-backup: creating the repository")
	if err := restic("init"); err != nil {
		return fmt.Errorf("init: %w", err)
	}
	return nil
}

// preArgs runs the command with the shell if the image has one, or split on spaces.
func preArgs(cmd string, shell bool) []string {
	if shell {
		return []string{"/bin/sh", "-c", cmd}
	}
	return strings.Fields(cmd)
}

func backupArgs(env func(string) string) []string {
	args := []string{"backup", "--host", env("BACKUP_NAME"), "--tag", tag}
	for _, p := range list(env("BACKUP_EXCLUDE")) {
		args = append(args, "--exclude", p)
	}
	paths := list(env("BACKUP_PATHS"))
	if len(paths) == 0 {
		paths = []string{"/data"}
	}
	return append(append(args, "--"), paths...)
}

// forgetArgs returns the retention command, or nil to keep everything. It only touches
// snapshots made by this mod under this BACKUP_NAME.
func forgetArgs(env func(string) string) ([]string, error) {
	args := []string{"forget", "--prune", "--host", env("BACKUP_NAME"), "--tag", tag, "--group-by", "host"}
	keep := env("BACKUP_KEEP")
	switch keep {
	case "all":
		return nil, nil
	case "":
		keep = "daily=7 weekly=4 monthly=6"
	}
	for _, f := range strings.Fields(keep) {
		period, n, _ := strings.Cut(f, "=")
		k, err := strconv.Atoi(n)
		switch period {
		case "last", "hourly", "daily", "weekly", "monthly", "yearly":
		default:
			err = errors.New("unknown period")
		}
		if err != nil || k < 1 {
			return nil, fmt.Errorf("BACKUP_KEEP: %q must look like daily=7 (last, hourly, daily, weekly, monthly, yearly), or be all", f)
		}
		args = append(args, "--keep-"+period, n)
	}
	if len(args) == 8 {
		return nil, errors.New("BACKUP_KEEP is blank")
	}
	return args, nil
}

// list splits a colon-separated variable, like PATH.
func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ":") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func restic(args ...string) error {
	return run(append(append([]string{"restic", args[0]}, retry...), args[1:]...)...)
}

func run(argv ...string) error {
	if stopping.Load() {
		return errors.New("stopped")
	}
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	err := c.Run()
	if err == nil && stopping.Load() {
		return errors.New("stopped")
	}
	return err
}
