package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/priv"
)

// Linux constants (amd64 and arm64) that package syscall lacks.
const (
	soReusePort = 0xf      // SO_REUSEPORT
	oPath       = 0x200000 // O_PATH
)

// socket is an open listening socket, with the settings last applied to it.
type socket struct {
	f         *os.File
	reusePort bool
	mode      os.FileMode // unix only, like user
	user      string
}

// openSockets opens the sockets that services declare and are not open yet, and applies
// changed settings to those that are. Sockets are keyed by listen address, so replicas
// (and services declaring the same address) share one; the first declaration sets its
// options. On error nothing new stays open.
func (sv *Supervisor) openSockets(services []*config.Service) error {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	var opened []string
	fail := func(s *config.Service, k config.Socket, err error) error {
		for _, l := range opened {
			sv.closeSocketLocked(l)
		}
		return fmt.Errorf("service %q: socket %s (%s): %w", s.Name, k.Name, k.Listen, err)
	}
	for _, s := range services {
		for _, k := range s.Sockets {
			if sv.socks[k.Listen] != nil {
				continue
			}
			f, err := openSocket(k, s.User)
			if err != nil {
				return fail(s, k, err)
			}
			sv.socks[k.Listen] = &socket{f, k.ReusePort, k.ModeBits, s.User}
			opened = append(opened, k.Listen)
		}
	}
	// Only once everything is open, so a reload that cannot open a socket changes nothing.
	seen := map[string]bool{}
	for _, s := range services {
		for _, k := range s.Sockets {
			if seen[k.Listen] {
				continue
			}
			seen[k.Listen] = true
			if err := sv.socks[k.Listen].update(k, s.User); err != nil {
				return fail(s, k, err)
			}
		}
	}
	return nil
}

// update applies k's settings to the open socket. Reopening it instead would drop the
// connections waiting in its queue.
func (o *socket) update(k config.Socket, user string) error {
	if path, ok := strings.CutPrefix(k.Listen, "unix:"); ok {
		if o.mode == k.ModeBits && o.user == user {
			return nil
		}
		uid, gid, err := socketOwner(user)
		if err != nil {
			return err
		}
		if user == "" && o.user != "" { // back to ct's own user
			uid, gid = os.Geteuid(), os.Getegid()
		}
		if err := setSocketFile(path, k.ModeBits, uid, gid); err != nil {
			return err
		}
		o.mode, o.user = k.ModeBits, user
		return nil
	}
	if o.reusePort == k.ReusePort {
		return nil
	}
	v := 0
	if k.ReusePort {
		v = 1
	}
	if err := syscall.SetsockoptInt(int(o.f.Fd()), syscall.SOL_SOCKET, soReusePort, v); err != nil {
		return os.NewSyscallError("setsockopt", err)
	}
	o.reusePort = k.ReusePort
	return nil
}

// closeSockets closes the sockets that no service in services declares any more.
func (sv *Supervisor) closeSockets(services []*config.Service) {
	used := map[string]bool{}
	for _, s := range services {
		for _, k := range s.Sockets {
			used[k.Listen] = true
		}
	}
	sv.mu.Lock()
	defer sv.mu.Unlock()
	for l := range sv.socks {
		if !used[l] {
			sv.closeSocketLocked(l)
		}
	}
}

func (sv *Supervisor) closeSocketLocked(listen string) {
	sv.socks[listen].f.Close()
	delete(sv.socks, listen)
	if path, ok := strings.CutPrefix(listen, "unix:"); ok {
		os.Remove(path)
	}
}

// socketFilesLocked appends s's socket fds to files, in declaration order (fd 3, 4...).
// Caller holds sv.mu, so a reload cannot close them before the fork.
func (sv *Supervisor) socketFilesLocked(s *svc, files []uintptr) ([]uintptr, error) {
	for _, k := range s.Sockets {
		o := sv.socks[k.Listen]
		if o == nil {
			return nil, fmt.Errorf("socket %s is not open", k.Name)
		}
		files = append(files, o.f.Fd()) // Fd also makes it blocking, as systemd passes them
	}
	return files, nil
}

// socketEnv sets LISTEN_FDS and LISTEN_FDNAMES; `ct setpriv` adds LISTEN_PID, which only
// the child knows.
func socketEnv(s *config.Service, env []string) []string {
	if len(s.Sockets) == 0 {
		return env
	}
	names := make([]string, len(s.Sockets))
	for i, k := range s.Sockets {
		names[i] = k.Name
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == "LISTEN_FDS" || k == "LISTEN_FDNAMES" || k == "LISTEN_PID"
	})
	return append(env, "LISTEN_FDS="+strconv.Itoa(len(names)), "LISTEN_FDNAMES="+strings.Join(names, ":"))
}

// openSocket binds k and returns a dup of its fd; the net listener itself is closed.
func openSocket(k config.Socket, user string) (*os.File, error) {
	network, addr, _ := strings.Cut(k.Listen, ":")
	var lc net.ListenConfig
	if k.ReusePort {
		lc.Control = reusePort
	}
	var c io.Closer
	var err error
	switch network {
	case "udp":
		c, err = lc.ListenPacket(context.Background(), family(network, addr), addr)
	case "unix":
		os.MkdirAll(filepath.Dir(addr), 0o755) // dirs: runs later, after the sockets open
		os.Remove(addr)                        // left over from an earlier run
		// bind gives the file the mode of the socket's inode minus the umask, so it never has
		// more permissions than k.ModeBits; setSocketFile adds those the umask removed.
		lc.Control = func(_, _ string, c syscall.RawConn) error {
			var err error
			if cerr := c.Control(func(fd uintptr) { err = syscall.Fchmod(int(fd), uint32(k.ModeBits)) }); cerr != nil {
				return cerr
			}
			return os.NewSyscallError("fchmod", err)
		}
		c, err = lc.Listen(context.Background(), network, addr)
	default:
		c, err = lc.Listen(context.Background(), family(network, addr), addr)
	}
	if err != nil {
		switch {
		case errors.Is(err, syscall.EADDRINUSE) && !k.ReusePort:
			err = fmt.Errorf("%w (another process listens there; set reuseport: true in both to share the port)", err)
		case errors.Is(err, syscall.EACCES):
			err = fmt.Errorf("%w (ports below 1024 need ct to run as root)", err)
		}
		return nil, err
	}
	defer c.Close()
	if u, ok := c.(*net.UnixListener); ok {
		u.SetUnlinkOnClose(false)
		uid, gid, err := socketOwner(user)
		if err == nil {
			err = setSocketFile(addr, k.ModeBits, uid, gid)
		}
		if err != nil {
			os.Remove(addr)
			return nil, err
		}
	}
	return c.(interface{ File() (*os.File, error) }).File()
}

// socketOwner returns the owner of a unix socket of a service that runs as user;
// -1, -1 (leave it as created) if the service runs as ct's own user.
func socketOwner(user string) (uid, gid int, err error) {
	if user == "" {
		return -1, -1, nil
	}
	cred, _, err := priv.ResolveUser(user)
	if err != nil {
		return 0, 0, fmt.Errorf("user %q: %w", user, err)
	}
	return int(cred.Uid), int(cred.Gid), nil
}

// setSocketFile sets the mode and owner of the unix socket at path. It goes through an
// O_PATH fd so that whatever is swapped in at path meanwhile (a symlink, say) is not touched.
func setSocketFile(path string, mode os.FileMode, uid, gid int) error {
	fd, err := syscall.Open(path, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFSOCK {
		return fmt.Errorf("%s is no longer a socket", path)
	}
	self := "/proc/self/fd/" + strconv.Itoa(fd) // fchmod and fchown reject O_PATH fds
	if os.FileMode(st.Mode&0o777) != mode {
		if err := os.Chmod(self, mode); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if uid >= 0 && (int(st.Uid) != uid || int(st.Gid) != gid) {
		if err := os.Chown(self, uid, gid); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// family picks tcp4/udp4 for an IPv4 address, so 0.0.0.0 means IPv4 only; [::] and
// names keep Go's default (dual stack for [::]).
func family(network, addr string) string {
	host, _, _ := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		return network + "4"
	}
	return network
}

func reusePort(_, _ string, c syscall.RawConn) error {
	var err error
	if cerr := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}

// socketList is "name=listen,..." for ctl status.
func socketList(s *config.Service) string {
	var out []string
	for _, k := range s.Sockets {
		out = append(out, k.Name+"="+k.Listen)
	}
	return strings.Join(out, ",")
}
