package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// notifier is the sd_notify socket of one instance of a service. Each instance has its own,
// so a late message from the previous one cannot make the next one look ready.
type notifier struct {
	path  string
	conn  net.PacketConn
	ready chan struct{} // closed by READY=1
}

// openNotify creates the socket next to the control socket, writable only by user.
func (sv *Supervisor) openNotify(user string) (*notifier, error) {
	if sv.ctlPath == "" {
		return nil, errors.New("ready.notify needs a writable directory for the control socket (see CT_SOCKET)")
	}
	uid, gid, err := socketOwner(user)
	if err != nil {
		return nil, err
	}
	n := &notifier{ready: make(chan struct{}),
		path: filepath.Join(filepath.Dir(sv.ctlPath), fmt.Sprintf("ct-notify-%d.sock", sv.notifySeq.Add(1)))}
	os.Remove(n.path) // left over from an earlier run
	lc := net.ListenConfig{Control: socketMode(0o600)}
	if n.conn, err = lc.ListenPacket(context.Background(), "unixgram", n.path); err != nil {
		return nil, err
	}
	if err := setSocketFile(n.path, 0o600, uid, gid); err != nil {
		n.close()
		return nil, err
	}
	go n.read()
	return n, nil
}

// read handles messages until close. It goes on after READY=1 so that later ones
// (STATUS=, WATCHDOG=1...), which ct ignores, never fill the queue and block the service.
func (n *notifier) read() {
	var once sync.Once
	b := make([]byte, 4096)
	for {
		k, _, err := n.conn.ReadFrom(b)
		if err != nil {
			return
		}
		if slices.Contains(strings.Split(string(b[:k]), "\n"), "READY=1") {
			once.Do(func() { close(n.ready) })
		}
	}
}

func (n *notifier) close() {
	n.conn.Close()
	os.Remove(n.path)
}

// socketMode is a net.ListenConfig.Control that sets the mode of a unix socket before bind,
// which gives it to the file minus the umask: the file never has more permissions than mode.
func socketMode(mode os.FileMode) func(_, _ string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) { err = syscall.Fchmod(int(fd), uint32(mode)) }); cerr != nil {
			return cerr
		}
		return os.NewSyscallError("fchmod", err)
	}
}
