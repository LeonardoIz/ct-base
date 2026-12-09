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

const soReusePort = 0xf // SO_REUSEPORT on Linux amd64 and arm64; package syscall lacks it

// openSockets opens the sockets that services declare and are not open yet. Sockets are
// keyed by listen address, so replicas (and services declaring the same address) share
// one. On error nothing new stays open.
func (sv *Supervisor) openSockets(services []*config.Service) error {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	var opened []string
	for _, s := range services {
		for _, k := range s.Sockets {
			if sv.socks[k.Listen] != nil {
				continue
			}
			f, err := openSocket(k, s.User)
			if err != nil {
				for _, l := range opened {
					sv.closeSocketLocked(l)
				}
				return fmt.Errorf("service %q: socket %s (%s): %w", s.Name, k.Name, k.Listen, err)
			}
			sv.socks[k.Listen] = f
			opened = append(opened, k.Listen)
		}
	}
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
	sv.socks[listen].Close()
	delete(sv.socks, listen)
	if path, ok := strings.CutPrefix(listen, "unix:"); ok {
		os.Remove(path)
	}
}

// socketFilesLocked appends s's socket fds to files, in declaration order (fd 3, 4...).
// Caller holds sv.mu, so a reload cannot close them before the fork.
func (sv *Supervisor) socketFilesLocked(s *svc, files []uintptr) ([]uintptr, error) {
	for _, k := range s.Sockets {
		f := sv.socks[k.Listen]
		if f == nil {
			return nil, fmt.Errorf("socket %s is not open", k.Name)
		}
		files = append(files, f.Fd()) // Fd also makes it blocking, as systemd passes them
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

// openSocket binds k (caller holds sv.mu) and returns a dup of its fd; the net listener itself is closed.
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
		// Created with its mode, not chmod'ed after: chmod would follow a symlink swapped in.
		// The caller holds sv.mu, so no child is forked with this umask.
		old := syscall.Umask(int(0o777 &^ k.ModeBits))
		c, err = lc.Listen(context.Background(), network, addr)
		syscall.Umask(old)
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
		if err := chownSocket(addr, user); err != nil {
			os.Remove(addr)
			return nil, err
		}
	}
	return c.(interface{ File() (*os.File, error) }).File()
}

// chownSocket gives a unix socket the service user as owner.
func chownSocket(path, user string) error {
	if user == "" {
		return nil
	}
	cred, _, err := priv.ResolveUser(user)
	if err != nil {
		return fmt.Errorf("user %q: %w", user, err)
	}
	return os.Lchown(path, int(cred.Uid), int(cred.Gid))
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
