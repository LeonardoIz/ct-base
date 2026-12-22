package supervisor

import (
	"os"
	"runtime"
	"syscall"
	"testing"

	"github.com/LeonardoIz/ct-base/internal/config"
)

func TestDevNullSurvivesGC(t *testing.T) {
	fd := openDevNull()
	runtime.GC()
	runtime.GC() // finalizers run after the first cycle
	var st syscall.Stat_t
	if err := syscall.Fstat(int(fd), &st); err != nil {
		t.Fatalf("/dev/null fd closed after GC: %v", err)
	}
}

func TestMakeDirRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := dir + "/target"
	os.Mkdir(target, 0o755)
	os.Symlink(target, dir+"/link")
	if err := makeDir(config.Dir{Path: dir + "/link", Mode: "0700", ModeBits: 0o700}, ""); err == nil {
		t.Fatal("a symlink was accepted")
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o755 {
		t.Fatalf("symlink target was chmodded to %o", fi.Mode().Perm())
	}
	if err := makeDir(config.Dir{Path: dir + "/a/b", Mode: "0700", ModeBits: 0o700}, ""); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir + "/a/b"); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(dir + "/a"); fi.Mode().Perm()&0o011 == 0 {
		t.Fatalf("parent got the restrictive mode %o", fi.Mode().Perm())
	}
}

func TestSetSocketFileRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := dir + "/target"
	os.WriteFile(target, nil, 0o600)
	os.Symlink(target, dir+"/a.sock")
	for _, p := range []string{target, dir + "/a.sock"} {
		if err := setSocketFile(p, 0o666, -1, -1); err == nil {
			t.Errorf("%s was accepted as a socket", p)
		}
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o600 {
		t.Fatalf("target was chmodded to %o", fi.Mode().Perm())
	}
}
