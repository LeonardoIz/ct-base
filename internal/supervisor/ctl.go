package supervisor

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Control socket candidates: /run when writable (root), /tmp otherwise (rootless containers).
// $CT_SOCKET overrides both.
var socketPaths = []string{"/run/ct.sock", "/tmp/ct.sock"}

func sockets() []string {
	if p := os.Getenv("CT_SOCKET"); p != "" {
		return []string{p}
	}
	return socketPaths
}

// Running reports whether another ct serves the control socket. A socket file left over from
// an earlier run refuses connections; one that denies them belongs to a ct of another user.
func Running() bool {
	for _, p := range sockets() {
		c, err := net.DialTimeout("unix", p, 2*time.Second)
		if err == nil {
			c.Close()
			return true
		}
		if errors.Is(err, syscall.EACCES) {
			return true
		}
	}
	return false
}

// listen serves the control socket. Failure only disables `ct health` and `ctl`.
func (sv *Supervisor) listen() {
	var l net.Listener
	var err error
	for _, p := range sockets() {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.Remove(p)
		old := syscall.Umask(0o077) // socket only for our own user; nothing else runs yet
		l, err = net.Listen("unix", p)
		syscall.Umask(old)
		if err == nil {
			sv.ctlPath = p
			break
		}
	}
	if err != nil {
		sv.errf("control socket disabled: %v", err)
		return
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go sv.handle(c)
		}
	}()
}

const ctlUsage = "status [--json] | health | logs [-f] <service> [lines] | reload | start|stop|restart <service> | signal <service> <SIG>"

// handle answers one request (see ctlUsage). The first reply line is "ok",
// "error: ..." or "unhealthy: ..."; the rest, if any, is the output.
func (sv *Supervisor) handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	line, _ := bufio.NewReader(c).ReadString('\n')
	f := strings.Fields(line)
	follow := len(f) > 1 && f[0] == "logs" && f[1] == "-f"
	if follow {
		f = append(f[:1:1], f[2:]...)
	}
	if follow || (len(f) == 1 && f[0] == "reload") || (len(f) == 2 && f[0] == "restart") {
		c.SetDeadline(time.Time{}) // as long as the client listens / services take to stop or get ready
	}
	reply := func(body string, err error) {
		if err != nil {
			fmt.Fprintf(c, "error: %v\n", err)
		} else {
			io.WriteString(c, "ok\n"+body)
		}
	}
	switch {
	case len(f) == 1 && f[0] == "status":
		var b strings.Builder
		for _, s := range sv.services() {
			fmt.Fprintf(&b, "%s\t%s\t%d", s.Name, s.getState(), s.pid.Load())
			if len(s.Sockets) > 0 {
				b.WriteString("\t" + socketList(s.Service))
			}
			b.WriteByte('\n')
		}
		reply(b.String(), nil)
	case len(f) == 2 && f[0] == "status" && f[1] == "--json":
		reply(sv.statusJSON(), nil)
	case len(f) == 1 && f[0] == "health":
		var bad []string
		for _, s := range sv.services() {
			if !s.healthy() {
				bad = append(bad, s.Name+"="+s.getState())
			}
		}
		if len(bad) > 0 {
			fmt.Fprintf(c, "unhealthy: %s\n", strings.Join(bad, " "))
		} else {
			reply("", nil)
		}
	case (len(f) == 2 || len(f) == 3) && f[0] == "logs":
		n := 100
		if len(f) == 3 {
			var err error
			if n, err = strconv.Atoi(f[2]); err != nil || n < 1 {
				reply("", fmt.Errorf("lines must be a positive number"))
				return
			}
		}
		if _, err := sv.lookup(f[1]); err != nil {
			reply("", err)
			return
		}
		r, _ := sv.rings.LoadOrStore(f[1], &ring{})
		if follow {
			sv.followLogs(c, r.(*ring), n)
			return
		}
		var b strings.Builder
		for _, l := range r.(*ring).last(n) {
			b.WriteString(l + "\n")
		}
		reply(b.String(), nil)
	case len(f) == 1 && f[0] == "reload":
		reply(sv.reload())
	case len(f) == 2 && f[0] == "restart":
		reply("", sv.restart(f[1]))
	case len(f) == 2 && f[0] == "stop":
		reply("", sv.stop(f[1]))
	case len(f) == 2 && f[0] == "start":
		reply("", sv.start(f[1]))
	case len(f) == 3 && f[0] == "signal":
		reply("", sv.signal(f[1], strings.ToUpper(f[2])))
	default:
		io.WriteString(c, "error: usage: "+ctlUsage+"\n")
	}
}

// followLogs streams r to c until the client goes away.
func (sv *Supervisor) followLogs(c net.Conn, r *ring, n int) {
	lines, ch, stop := r.follow(n)
	defer stop()
	gone := make(chan struct{})
	go func() { io.Copy(io.Discard, c); close(gone) }() // EOF when the client disconnects
	w := bufio.NewWriter(c)
	w.WriteString("ok\n")
	for _, l := range lines {
		w.WriteString(l + "\n")
	}
	for {
		c.SetWriteDeadline(time.Now().Add(10 * time.Second)) // drop clients that stopped reading
		if w.Flush() != nil {
			return
		}
		select {
		case l := <-ch:
			w.WriteString(l + "\n")
		case <-gone:
			return
		case <-sv.ctx.Done():
			return
		}
	}
}

func (sv *Supervisor) statusJSON() string {
	b := []byte{'['}
	for i, s := range sv.services() {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"name":`...)
		b = appendJSONString(b, s.Name)
		b = append(b, `,"type":`...)
		b = appendJSONString(b, s.Type)
		b = append(b, `,"state":`...)
		b = appendJSONString(b, s.getState())
		b = fmt.Appendf(b, `,"healthy":%t,"pid":%d,"exit_code":%d,"runs":%d,"failures":%d,"started_at":%d,"finished_at":%d,"succeeded_at":%d,"sockets":[`,
			s.healthy(), s.pid.Load(), s.code.Load(), s.runs.Load(), s.failures.Load(), s.startedAt.Load(), s.finishedAt.Load(), s.succeededAt.Load())
		for j, k := range s.Sockets {
			if j > 0 {
				b = append(b, ',')
			}
			b = append(b, `{"name":`...)
			b = appendJSONString(b, k.Name)
			b = append(b, `,"listen":`...)
			b = appendJSONString(b, k.Listen)
			b = fmt.Appendf(b, `,"reuseport":%t}`, k.ReusePort)
		}
		b = append(b, "]}"...)
	}
	return string(append(b, "]\n"...))
}

// Ctl sends cmd to the running ct, copies the reply to w and returns the exit code.
func Ctl(cmd string, w io.Writer) int {
	var c net.Conn
	var err error
	for _, p := range sockets() {
		if c, err = net.DialTimeout("unix", p, 2*time.Second); err == nil {
			break
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ct: cannot reach ct: %v\n", err)
		return 1
	}
	defer c.Close()
	if !strings.HasPrefix(cmd, "logs -f") && !strings.HasPrefix(cmd, "restart ") && cmd != "reload" { // those run until done
		c.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if _, err := io.WriteString(c, cmd+"\n"); err != nil {
		fmt.Fprintf(os.Stderr, "ct: %v\n", err)
		return 1
	}
	br := bufio.NewReader(c)
	head, err := br.ReadString('\n')
	head = strings.TrimSuffix(head, "\n")
	if err != nil || head != "ok" {
		if head == "" {
			head = "error: no reply from ct"
		}
		fmt.Fprintln(w, head)
		return 1
	}
	n, err := io.Copy(w, br)
	if n == 0 && err == nil {
		io.WriteString(w, "ok\n") // plain acknowledgement
	}
	if err != nil {
		return 1
	}
	return 0
}
