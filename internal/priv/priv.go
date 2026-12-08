// Package priv drops privileges before exec: user and groups, capabilities,
// no_new_privs and resource limits. It backs `ct-init setpriv`, which the supervisor
// also re-executes for services that use caps, no_new_privs or rlimits.
package priv

import (
	"fmt"
	"os"
	"os/user"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// ResolveUser accepts "name", "uid", "name:group" or "uid:gid". A bare numeric uid that
// is not in /etc/passwd uses the same number as gid (works on read-only/scratch rootfs).
func ResolveUser(spec string) (*syscall.Credential, *user.User, error) {
	name, group, _ := strings.Cut(spec, ":")
	c := &syscall.Credential{NoSetGroups: os.Getuid() != 0}
	u, err := user.Lookup(name)
	if err != nil {
		u, err = user.LookupId(name)
	}
	if err == nil {
		uid, _ := strconv.ParseUint(u.Uid, 10, 32)
		gid, _ := strconv.ParseUint(u.Gid, 10, 32)
		c.Uid, c.Gid = uint32(uid), uint32(gid)
		if gids, err := u.GroupIds(); err == nil {
			for _, g := range gids {
				if n, err := strconv.ParseUint(g, 10, 32); err == nil {
					c.Groups = append(c.Groups, uint32(n))
				}
			}
		}
	} else if n, perr := strconv.ParseUint(name, 10, 32); perr == nil {
		c.Uid, c.Gid, u = uint32(n), uint32(n), nil
	} else {
		return nil, nil, err
	}
	if group != "" {
		if g, err := user.LookupGroup(group); err == nil {
			n, _ := strconv.ParseUint(g.Gid, 10, 32)
			c.Gid = uint32(n)
		} else if n, perr := strconv.ParseUint(group, 10, 32); perr == nil {
			c.Gid = uint32(n)
		} else {
			return nil, nil, err
		}
	}
	return c, u, nil
}

var capNames = []string{
	"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH", "FOWNER", "FSETID", "KILL", "SETGID", "SETUID",
	"SETPCAP", "LINUX_IMMUTABLE", "NET_BIND_SERVICE", "NET_BROADCAST", "NET_ADMIN", "NET_RAW",
	"IPC_LOCK", "IPC_OWNER", "SYS_MODULE", "SYS_RAWIO", "SYS_CHROOT", "SYS_PTRACE", "SYS_PACCT",
	"SYS_ADMIN", "SYS_BOOT", "SYS_NICE", "SYS_RESOURCE", "SYS_TIME", "SYS_TTY_CONFIG", "MKNOD",
	"LEASE", "AUDIT_WRITE", "AUDIT_CONTROL", "SETFCAP", "MAC_OVERRIDE", "MAC_ADMIN", "SYSLOG",
	"WAKE_ALARM", "BLOCK_SUSPEND", "AUDIT_READ", "PERFMON", "BPF", "CHECKPOINT_RESTORE",
}

// ParseCaps turns names like "NET_BIND_SERVICE" or "cap_chown" into capability numbers.
func ParseCaps(names []string) ([]int, error) {
	var out []int
	for _, n := range names {
		i := slices.Index(capNames, strings.TrimPrefix(strings.ToUpper(n), "CAP_"))
		if i < 0 {
			return nil, fmt.Errorf("unknown capability %q", n)
		}
		out = append(out, i)
	}
	return out, nil
}

var rlimitNames = map[string]int{
	"cpu": 0, "fsize": 1, "data": 2, "stack": 3, "core": 4, "rss": 5, "nproc": 6, "nofile": 7,
	"memlock": 8, "as": 9, "locks": 10, "sigpending": 11, "msgqueue": 12, "nice": 13, "rtprio": 14,
}

// ParseRlimit parses name and "soft[:hard]" (numbers or "unlimited"; hard defaults to soft).
func ParseRlimit(name, value string) (int, syscall.Rlimit, error) {
	res, ok := rlimitNames[name]
	if !ok {
		return 0, syscall.Rlimit{}, fmt.Errorf("unknown rlimit %q", name)
	}
	num := func(s string) (uint64, error) {
		if s == "unlimited" {
			return ^uint64(0), nil
		}
		return strconv.ParseUint(s, 10, 64)
	}
	soft, hard, hasHard := strings.Cut(value, ":")
	var l syscall.Rlimit
	var err error
	if l.Cur, err = num(soft); err != nil {
		return 0, l, fmt.Errorf("rlimit %s: bad value %q", name, value)
	}
	l.Max = l.Cur
	if hasHard {
		if l.Max, err = num(hard); err != nil || l.Max < l.Cur {
			return 0, l, fmt.Errorf("rlimit %s: bad value %q", name, value)
		}
	}
	return res, l, nil
}

// Spec is what to drop before exec. Caps == nil leaves capabilities alone;
// an empty, non-nil Caps drops them all.
type Spec struct {
	User       string
	Caps       []string
	NoNewPrivs bool
	Rlimits    map[string]string
}

const (
	prSetKeepCaps     = 8
	prCapBSetDrop     = 24
	prSetNoNewPrivs   = 38
	prCapAmbient      = 47
	prCapAmbientRaise = 2
	linuxCapVersion3  = 0x20080522
)

func prctl(op, a, b uintptr) error {
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, op, a, b, 0, 0, 0); e != 0 {
		return e
	}
	return nil
}

// Exec applies spec and replaces the process with argv. It only returns on error.
// Credentials and capabilities are per thread in the kernel, so everything runs with
// raw syscalls on one locked thread, which then calls execve.
func Exec(spec Spec, argv0 string, argv, env []string) error {
	runtime.LockOSThread()

	for name, v := range spec.Rlimits {
		res, l, err := ParseRlimit(name, v)
		if err != nil {
			return err
		}
		if err := syscall.Setrlimit(res, &l); err != nil {
			return fmt.Errorf("rlimit %s: %w", name, err)
		}
	}

	var keep []int
	if spec.Caps != nil {
		var err error
		if keep, err = ParseCaps(spec.Caps); err != nil {
			return err
		}
		for c := 0; c <= lastCap(); c++ {
			if !slices.Contains(keep, c) {
				if err := prctl(prCapBSetDrop, uintptr(c), 0); err != nil {
					return fmt.Errorf("drop capability %s: %w (caps need ct-init to run as root)", capName(c), err)
				}
			}
		}
	}

	if spec.User != "" {
		cred, _, err := ResolveUser(spec.User)
		if err != nil {
			return fmt.Errorf("user %q: %w", spec.User, err)
		}
		if len(keep) > 0 {
			if err := prctl(prSetKeepCaps, 1, 0); err != nil {
				return fmt.Errorf("keepcaps: %w", err)
			}
		}
		if !cred.NoSetGroups {
			groups := cred.Groups
			if len(groups) == 0 {
				groups = []uint32{cred.Gid}
			}
			if _, _, e := syscall.RawSyscall(syscall.SYS_SETGROUPS, uintptr(len(groups)), uintptr(unsafe.Pointer(&groups[0])), 0); e != 0 {
				return fmt.Errorf("setgroups: %w", e)
			}
		}
		if _, _, e := syscall.RawSyscall(syscall.SYS_SETRESGID, uintptr(cred.Gid), uintptr(cred.Gid), uintptr(cred.Gid)); e != 0 {
			return fmt.Errorf("setgid: %w", e)
		}
		if _, _, e := syscall.RawSyscall(syscall.SYS_SETRESUID, uintptr(cred.Uid), uintptr(cred.Uid), uintptr(cred.Uid)); e != 0 {
			return fmt.Errorf("setuid: %w", e)
		}
	}

	if spec.Caps != nil {
		// permitted = effective = inheritable = keep, then raise them as ambient so a
		// non-root exec keeps them too.
		var lo, hi uint32
		for _, c := range keep {
			if c < 32 {
				lo |= 1 << c
			} else {
				hi |= 1 << (c - 32)
			}
		}
		hdr := struct {
			version uint32
			pid     int32
		}{linuxCapVersion3, 0}
		data := [2]struct{ eff, perm, inh uint32 }{{lo, lo, lo}, {hi, hi, hi}}
		if _, _, e := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
			return fmt.Errorf("capset: %w", e)
		}
		for _, c := range keep {
			if err := prctl(prCapAmbient, prCapAmbientRaise, uintptr(c)); err != nil {
				return fmt.Errorf("ambient %s: %w", capNames[c], err)
			}
		}
	}

	if spec.NoNewPrivs {
		if err := prctl(prSetNoNewPrivs, 1, 0); err != nil {
			return fmt.Errorf("no_new_privs: %w", err)
		}
	}
	return syscall.Exec(argv0, argv, env)
}

// lastCap is the kernel's highest capability, so capabilities newer than capNames are
// dropped from the bounding set too.
func lastCap() int {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if n, perr := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && perr == nil && n < 64 {
		return n
	}
	return len(capNames) - 1
}

func capName(c int) string {
	if c < len(capNames) {
		return capNames[c]
	}
	return strconv.Itoa(c)
}
