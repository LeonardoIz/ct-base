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
//
// Invoked through a symlink ending in "hook", it writes $CT_INIT_EXIT_CODE to /tmp/hook-$CT_INIT_PHASE.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	if strings.HasSuffix(filepath.Base(os.Args[0]), "hook") {
		must(os.WriteFile("/tmp/hook-"+os.Getenv("CT_INIT_PHASE"), []byte(os.Getenv("CT_INIT_EXIT_CODE")+"\n"), 0o644))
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
