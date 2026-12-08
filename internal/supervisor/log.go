package supervisor

import (
	"bufio"
	"os"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

// logger writes ct-init's own messages and wrapped service output, as text
// ("ct-init: msg", "[svc] line") or as one JSON object per line.
type logger struct {
	json   bool
	prefix bool // text: "[svc] " before service lines
	mu     sync.Mutex
}

func (l *logger) write(w *os.File, source, level, msg string) {
	var b []byte
	switch {
	case l.json:
		b = append(b, `{"time":`...)
		b = appendJSONString(b, time.Now().UTC().Format(time.RFC3339Nano))
		b = append(b, `,"level":`...)
		b = appendJSONString(b, level)
		b = append(b, `,"source":`...)
		b = appendJSONString(b, source)
		b = append(b, `,"msg":`...)
		b = appendJSONString(b, msg)
		b = append(b, "}\n"...)
	case source == "ct-init":
		b = append(append(append(b, "ct-init: "...), msg...), '\n')
	case !l.prefix:
		b = append(append(b, msg...), '\n')
	default:
		b = append(append(append(append(append(b, '['), source...), "] "...), msg...), '\n')
	}
	l.mu.Lock()
	w.Write(b)
	l.mu.Unlock()
}

// appendJSONString quotes s as a JSON string (encoding/json would add ~400 KB).
func appendJSONString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r == '\n':
			b = append(b, '\\', 'n')
		case r == '\t':
			b = append(b, '\\', 't')
		case r < 0x20 || r == 0x7f:
			b = append(b, '\\', 'u', '0', '0', hex[r>>4], hex[r&0xf])
		default:
			b = utf8.AppendRune(b, r) // invalid bytes come in as U+FFFD
		}
	}
	return append(b, '"')
}

// childOutput returns the fds a child should use as stdout and stderr. With wrap they
// are pipes copied line by line through the logger as source name; release must be
// called once the child has (or has not) started.
func (sv *Supervisor) childOutput(name string, wrap bool) ([2]uintptr, func(started bool), error) {
	if !wrap {
		return [2]uintptr{1, 2}, func(bool) {}, nil
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return [2]uintptr{}, nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return [2]uintptr{}, nil, err
	}
	release := func(started bool) {
		outW.Close()
		errW.Close()
		if !started {
			outR.Close()
			errR.Close()
			return
		}
		go sv.copyLines(outR, os.Stdout, name, "info")
		go sv.copyLines(errR, os.Stderr, name, "error")
	}
	return [2]uintptr{outW.Fd(), errW.Fd()}, release, nil
}

// copyLines logs r line by line. Lines longer than 64 KiB are split, so a service writing
// binary data or one endless line cannot make PID 1 grow without bound.
func (sv *Supervisor) copyLines(r *os.File, w *os.File, name, level string) {
	defer r.Close()
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		if n := len(line); n > 0 {
			if line[n-1] == '\n' {
				line = line[:n-1]
			}
			sv.emit(w, name, level, string(line))
		}
		if err != nil && err != bufio.ErrBufferFull {
			return
		}
	}
}

func isTerminal(fd int) bool {
	var t syscall.Termios
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return e == 0
}
