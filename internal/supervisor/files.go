package supervisor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
)

// Polling instead of inotify: it also catches atomic renames, symlink swaps (Kubernetes
// ConfigMaps) and bind-mounted files, and costs nothing for a handful of paths.
var (
	watchInterval = 2 * time.Second
	tailInterval  = time.Second
)

// watch restarts or signals s when any of its watched paths changes.
func (sv *Supervisor) watch(s *svc) {
	prev := snapshot(s.Watch)
	for {
		select {
		case <-time.After(watchInterval):
		case <-s.ctx.Done():
			return
		}
		cur := snapshot(s.Watch)
		if cur == prev {
			continue
		}
		// Let a burst of writes (cert + key) settle before acting once.
		select {
		case <-time.After(watchInterval):
		case <-s.ctx.Done():
			return
		}
		prev = snapshot(s.Watch)
		t := s.target() // read once: 0 would signal ct's own process group
		if t == 0 {
			continue
		}
		sv.logf("%s: watched files changed, %s", s.Name, s.OnChange)
		if s.OnChange == "restart" {
			ok, err := sv.restartOverlap(s)
			for errors.Is(err, errRestarting) { // that instance may have read the old files
				ok, err = sv.restartOverlap(s)
			}
			if !ok { // a failed overlap has been logged, and the current instance goes on
				sv.kill(s, true)
			}
		} else {
			syscall.Kill(t, config.Signals[s.OnChange])
		}
	}
}

// snapshot fingerprints the files matching globs (stat follows symlinks).
func snapshot(globs []string) string {
	var b strings.Builder
	for _, g := range globs {
		paths, _ := filepath.Glob(g)
		for _, p := range paths {
			if fi, err := os.Stat(p); err == nil {
				st, _ := fi.Sys().(*syscall.Stat_t)
				fmt.Fprintf(&b, "%s %d %d %d\n", p, fi.Size(), fi.ModTime().UnixNano(), st.Ino)
			}
		}
	}
	return b.String()
}

type tailed struct {
	ino     uint64
	off     int64
	partial []byte
}

// tail follows s's log files and writes their lines to stdout as s. Files present at
// start are followed from their end; files that appear later, from the beginning.
// shortcut: lines written to a file after it is renamed away (rotation) are lost; fine for logs.
func (sv *Supervisor) tail(s *svc) {
	files := map[string]*tailed{}
	buf := make([]byte, 64<<10)
	for first := true; ; first = false {
		seen := map[string]bool{}
		for _, g := range s.Logs {
			paths, _ := filepath.Glob(g)
			for _, p := range paths {
				seen[p] = true
				sv.tailFile(s.Name, p, files, first, buf)
			}
		}
		for p := range files {
			if !seen[p] {
				delete(files, p)
			}
		}
		select {
		case <-time.After(tailInterval):
		case <-s.ctx.Done():
			return
		}
	}
}

func (sv *Supervisor) tailFile(name, p string, files map[string]*tailed, first bool, buf []byte) {
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	ino := fi.Sys().(*syscall.Stat_t).Ino
	t := files[p]
	if t == nil {
		t = &tailed{ino: ino}
		if first {
			t.off = fi.Size()
		}
		files[p] = t
	}
	if t.ino != ino || fi.Size() < t.off { // replaced or truncated: start over
		*t = tailed{ino: ino}
	}
	if _, err := f.Seek(t.off, io.SeekStart); err != nil {
		return
	}
	for {
		n, err := f.Read(buf)
		t.off += int64(n)
		data := append(t.partial, buf[:n]...)
		for {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				break
			}
			sv.emit(os.Stdout, name, "info", string(data[:i]))
			data = data[i+1:]
		}
		t.partial = append(t.partial[:0], data...)
		if len(t.partial) > 64<<10 { // a "line" this long is flushed as is
			sv.emit(os.Stdout, name, "info", string(t.partial))
			t.partial = t.partial[:0]
		}
		if err != nil || n == 0 {
			return
		}
	}
}

// ring keeps the last lines a source wrote, for `ctl logs`, and feeds `ctl logs -f`.
type ring struct {
	mu    sync.Mutex
	lines []string
	next  int
	subs  map[chan string]struct{}
}

const ringSize = 500

func (r *ring) add(line string) {
	r.mu.Lock()
	if len(r.lines) < ringSize {
		r.lines = append(r.lines, line)
	} else {
		r.lines[r.next] = line
		r.next = (r.next + 1) % ringSize
	}
	for ch := range r.subs {
		select {
		case ch <- line:
		default: // a follower too slow to keep up loses lines rather than blocking the service
		}
	}
	r.mu.Unlock()
}

func (r *ring) last(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastLocked(n)
}

func (r *ring) lastLocked(n int) []string {
	all := append(slices.Clone(r.lines[r.next:]), r.lines[:r.next]...)
	return all[max(0, len(all)-n):]
}

// follow returns the last n lines and a channel with every later line, with no gap
// between them. stop must be called when done.
func (r *ring) follow(n int) (lines []string, ch chan string, stop func()) {
	ch = make(chan string, 256)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.subs == nil {
		r.subs = map[chan string]struct{}{}
	}
	r.subs[ch] = struct{}{}
	return r.lastLocked(n), ch, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		r.mu.Unlock()
	}
}

// emit logs one line of source's output and keeps it for `ctl logs`.
func (sv *Supervisor) emit(w *os.File, source, level, line string) {
	r, _ := sv.rings.LoadOrStore(source, &ring{})
	r.(*ring).add(line)
	sv.log.write(w, source, level, line)
}
