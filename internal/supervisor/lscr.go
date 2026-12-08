package supervisor

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// ApplyUserEnv applies linuxserver.io-style UMASK, PUID and PGID before anything starts.
// PUID/PGID renumber the "app" user and group and chown its home directory.
func ApplyUserEnv() error {
	if err := ApplyUmask(); err != nil {
		return err
	}
	puid, pgid := os.Getenv("PUID"), os.Getenv("PGID")
	if puid == "" && pgid == "" {
		return nil
	}
	if os.Getuid() != 0 {
		fmt.Fprintln(os.Stderr, "ct-init: PUID/PGID ignored: not running as root")
		return nil
	}
	return remapUser("/etc/passwd", "/etc/group", "app", puid, pgid)
}

// ApplyUmask sets the process umask from $UMASK (octal), if set.
func ApplyUmask() error {
	v := os.Getenv("UMASK")
	if v == "" {
		return nil
	}
	m, err := strconv.ParseUint(v, 8, 32)
	if err != nil || m > 0o777 {
		return fmt.Errorf("UMASK %q: must be octal, like 022", v)
	}
	syscall.Umask(int(m))
	return nil
}

func remapUser(passwdPath, groupPath, name, puid, pgid string) error {
	for k, v := range map[string]string{"PUID": puid, "PGID": pgid} {
		if v == "" {
			continue
		}
		if n, err := strconv.ParseUint(v, 10, 32); err != nil || n > 1<<31-1 {
			return fmt.Errorf("%s %q: must be a number", k, v)
		}
	}
	var home string
	var uid, gid int
	err := editFields(passwdPath, name, func(f []string) {
		if puid != "" {
			f[2] = puid
		}
		if pgid != "" {
			f[3] = pgid
		}
		uid, _ = strconv.Atoi(f[2])
		gid, _ = strconv.Atoi(f[3])
		home = f[5]
	}, 7)
	if err != nil {
		return err
	}
	if pgid != "" {
		if err := editFields(groupPath, name, func(f []string) { f[2] = pgid }, 4); err != nil {
			return err
		}
	}
	if home != "" {
		if err := os.Lchown(home, uid, gid); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("chown %s: %w", home, err)
		}
	}
	return nil
}

// editFields rewrites the colon-separated line for name in path with fn.
func editFields(path, name string, fn func([]string), nfields int) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	found := false
	for i, l := range lines {
		f := strings.Split(l, ":")
		if len(f) == nfields && f[0] == name {
			fn(f)
			lines[i] = strings.Join(f, ":")
			found = true
		}
	}
	if !found {
		return fmt.Errorf("%s: no entry for %q", path, name)
	}
	// Write in place: rename would fail on bind-mounted /etc files.
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return fmt.Errorf("PUID/PGID need a writable %s: %w", path, err)
	}
	return nil
}
