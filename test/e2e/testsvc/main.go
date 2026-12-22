// testsvc is a tiny workload for the image e2e tests (scratch has no shell):
//
//	testsvc serve ADDR [STATUS]  HTTP server, /health answers 200; writes privileges to STATUS
//	testsvc sleep                block until SIGTERM, exit 0
//	testsvc id FILE              write "uid:gid:umask" to FILE
//	testsvc cat FILE             print FILE
//	testsvc append FILE          append a line to FILE
//	testsvc tz                   print the zone of $TZ (fails without tzdata)
//	testsvc stat PATH            print "uid:gid:mode" (octal permissions)
//	testsvc write FILE TEXT      write TEXT and a newline to FILE
//	testsvc serve-fds STATUS     serve HTTP / UDP echo on the systemd-style inherited sockets, send READY=1
//	testsvc load URL DUR N       GET URL from N workers for DUR, new connection each; report failures
//	testsvc notify FILE          write $KIT_SECRET to FILE, send READY=1 to $NOTIFY_SOCKET, sleep
//	testsvc udp ADDR MSG         send MSG and print the reply
//
// Invoked through a symlink ending in "hook", it writes $CT_EXIT_CODE to /tmp/hook-$CT_PHASE.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	if strings.HasSuffix(filepath.Base(os.Args[0]), "hook") {
		must(os.WriteFile("/tmp/hook-"+os.Getenv("CT_PHASE"), []byte(os.Getenv("CT_EXIT_CODE")+"\n"), 0o644))
		return
	}
	if len(os.Args) < 2 {
		fail("usage: testsvc serve ADDR | sleep | id FILE | cat FILE")
	}
	switch os.Args[1] {
	case "serve":
		http.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
		l, err := net.Listen("tcp", os.Args[2])
		must(err)
		if len(os.Args) > 3 {
			must(os.WriteFile(os.Args[3], status(), 0o644))
		}
		go func() { fail("%v", http.Serve(l, nil)) }()
		fmt.Println("listening on", os.Args[2])
		waitTerm()
	case "serve-fds":
		serveFds()
	case "load":
		dur, err := time.ParseDuration(os.Args[3])
		must(err)
		n, err := strconv.Atoi(os.Args[4])
		must(err)
		load(os.Args[2], dur, n)
	case "notify":
		must(os.WriteFile(os.Args[2], []byte("secret="+os.Getenv("KIT_SECRET")+"\n"), 0o644))
		notifyReady()
		waitTerm()
	case "udp":
		c, err := net.Dial("udp", os.Args[2])
		must(err)
		c.SetDeadline(time.Now().Add(3 * time.Second))
		_, err = c.Write([]byte(os.Args[3]))
		must(err)
		b := make([]byte, 512)
		n, err := c.Read(b)
		must(err)
		fmt.Println(string(b[:n]))
	case "sleep":
		fmt.Println("main started")
		waitTerm()
	case "id":
		m := syscall.Umask(0)
		syscall.Umask(m)
		must(os.WriteFile(os.Args[2], fmt.Appendf(nil, "%d:%d:%04o", os.Getuid(), os.Getgid(), m), 0o644))
	case "append":
		f, err := os.OpenFile(os.Args[2], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		must(err)
		fmt.Fprintln(f, time.Now().Unix())
		f.Close()
	case "tz":
		loc, err := time.LoadLocation(os.Getenv("TZ"))
		must(err)
		name, _ := time.Now().In(loc).Zone()
		fmt.Println(loc, name)
	case "stat":
		fi, err := os.Stat(os.Args[2])
		must(err)
		st := fi.Sys().(*syscall.Stat_t)
		fmt.Printf("%d:%d:%o\n", st.Uid, st.Gid, fi.Mode().Perm())
	case "write":
		must(os.WriteFile(os.Args[2], []byte(os.Args[3]+"\n"), 0o644))
	case "cat":
		b, err := os.ReadFile(os.Args[2])
		must(err)
		os.Stdout.Write(b)
	default:
		fail("unknown mode %q", os.Args[1])
	}
}

// serveFds serves the sockets ct passed (fd 3 on): HTTP on stream sockets, echo on datagram ones.
func serveFds() {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) {
		fail("LISTEN_PID=%q, pid %d", os.Getenv("LISTEN_PID"), os.Getpid())
	}
	n, _ := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	if n == 0 || len(names) != n {
		fail("LISTEN_FDS=%q LISTEN_FDNAMES=%q", os.Getenv("LISTEN_FDS"), os.Getenv("LISTEN_FDNAMES"))
	}
	http.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
	var srv http.Server
	var listeners []net.Listener
	for i := range n {
		f := os.NewFile(uintptr(3+i), names[i])
		if typ, _ := syscall.GetsockoptInt(3+i, syscall.SOL_SOCKET, syscall.SO_TYPE); typ == syscall.SOCK_DGRAM {
			pc, err := net.FilePacketConn(f)
			must(err)
			go func() {
				b := make([]byte, 512)
				for {
					n, addr, err := pc.ReadFrom(b)
					must(err)
					pc.WriteTo(append([]byte("echo "), b[:n]...), addr)
				}
			}()
			continue
		}
		l, err := net.FileListener(f)
		must(err)
		listeners = append(listeners, l)
		go srv.Serve(l)
	}
	must(os.WriteFile(os.Args[2], status(), 0o644))
	fmt.Println("serving", os.Getenv("LISTEN_FDNAMES"))
	notifyReady()
	waitTerm()
	// Shutdown drops connections it has just accepted, so stop accepting a little before.
	for _, l := range listeners {
		l.Close()
	}
	time.Sleep(200 * time.Millisecond)
	srv.Shutdown(context.Background())
}

func notifyReady() {
	c, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET"))
	must(err)
	_, err = c.Write([]byte("READY=1"))
	must(err)
}

// load sends GETs from n workers for dur, one connection per request, and fails if any
// was refused or more failed than could have been in flight in a process that died.
func load(url string, dur time.Duration, n int) {
	tr := &http.Transport{DisableKeepAlives: true}
	cl := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	var mu sync.Mutex
	var ok, refused, other int
	var errs []string
	var wg sync.WaitGroup
	end := time.Now().Add(dur)
	for range n {
		wg.Go(func() {
			for time.Now().Before(end) {
				resp, err := cl.Get(url)
				if err == nil {
					resp.Body.Close()
					if resp.StatusCode != 200 {
						err = fmt.Errorf("status %d", resp.StatusCode)
					}
				}
				mu.Lock()
				switch {
				case err == nil:
					ok++
				case errors.Is(err, syscall.ECONNREFUSED):
					refused++
				default:
					other++
					errs = append(errs, err.Error())
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	fmt.Printf("ok=%d refused=%d failed=%d %v\n", ok, refused, other, errs)
	if refused > 0 || other > n || ok == 0 {
		os.Exit(1)
	}
}

// status reports uid, capabilities, no_new_privs and the nofile limit, one per line.
func status() []byte {
	var out []byte
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		for _, k := range []string{"Uid:", "CapEff:", "CapBnd:", "CapAmb:", "NoNewPrivs:"} {
			if strings.HasPrefix(l, k) {
				f := strings.Fields(l)
				out = fmt.Appendf(out, "%s %s\n", strings.TrimSuffix(f[0], ":"), f[1])
			}
		}
	}
	var lim syscall.Rlimit
	syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim)
	return fmt.Appendf(out, "nofile %d %d\n", lim.Cur, lim.Max)
}

func waitTerm() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
	<-c
}

func must(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "testsvc: "+format+"\n", a...)
	os.Exit(1)
}
