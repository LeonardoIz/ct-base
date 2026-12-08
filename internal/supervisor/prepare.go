package supervisor

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/LeonardoIz/ct-base/internal/config"
	"github.com/LeonardoIz/ct-base/internal/priv"
	"github.com/LeonardoIz/ct-base/internal/tmpl"
)

// prepare runs once before s first starts: dirs, then templates, then wait.
func (sv *Supervisor) prepare(s *svc) error {
	for _, d := range s.Dirs {
		if err := makeDir(d, s.User); err != nil {
			return fmt.Errorf("dirs: %w", err)
		}
	}
	for _, t := range s.Templates {
		if err := render(t, s.Service); err != nil {
			return fmt.Errorf("templates: %w", err)
		}
	}
	if len(s.WaitProbes) == 0 {
		return nil
	}
	s.setState("waiting")
	deadline := time.Now().Add(s.WaitTimeout)
	for i, p := range s.WaitProbes {
		for !Check(p) {
			if time.Now().After(deadline) {
				return fmt.Errorf("wait: %s not available after %v", s.Wait[i], s.WaitTimeout)
			}
			select {
			case <-time.After(250 * time.Millisecond):
			case <-s.ctx.Done():
				return s.ctx.Err()
			}
		}
	}
	return nil
}

func makeDir(d config.Dir, svcUser string) error {
	// Parents get the usual 0755; only the directory itself gets d.Mode.
	if err := os.MkdirAll(filepath.Dir(d.Path), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(d.Path, d.ModeBits); err != nil && !os.IsExist(err) {
		return err
	}
	// Work on an fd opened without following symlinks: a service that can write to the
	// parent must not be able to redirect root's chmod/chown with a symlink.
	fd, err := syscall.Open(d.Path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w (must be a directory, not a symlink)", d.Path, err)
	}
	defer syscall.Close(fd)
	if d.Mode != "" { // MkdirAll is subject to umask and leaves existing dirs alone
		if err := syscall.Fchmod(fd, uint32(d.ModeBits)); err != nil {
			return fmt.Errorf("%s: chmod: %w", d.Path, err)
		}
	}
	owner := d.Owner
	if owner == "" {
		owner = svcUser
	}
	if owner == "" {
		return nil
	}
	cred, _, err := priv.ResolveUser(owner)
	if err != nil {
		return fmt.Errorf("%s: owner %q: %w", d.Path, owner, err)
	}
	uid, gid := int(cred.Uid), int(cred.Gid)
	if err := syscall.Fchown(fd, uid, gid); err != nil {
		return fmt.Errorf("%s: chown: %w", d.Path, err)
	}
	if !d.Recursive {
		return nil
	}
	// shortcut: path-based Lchown, like chown -R; racing a concurrent symlink swap inside the
	// tree is possible, but needs a process already running as the owner during startup.
	return filepath.WalkDir(d.Path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

// render expands t.Src with the service environment into t.Dst, owned by the service user.
func render(t config.Template, s *config.Service) error {
	env, cred, err := serviceEnv(s)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(t.Src)
	if err != nil {
		return err
	}
	out, err := tmpl.Expand(string(src), func(k string) (string, bool) { return envGet(env, k) })
	if err != nil {
		return fmt.Errorf("%s: %w", t.Src, err)
	}
	if err := os.MkdirAll(filepath.Dir(t.Dst), 0o755); err != nil {
		return err
	}
	// Write then rename, so a service reading the file never sees half of it.
	// Unique temp name: replicas render the same template at the same time.
	f, err := os.CreateTemp(filepath.Dir(t.Dst), "."+filepath.Base(t.Dst)+".*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(out)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), t.ModeBits)
	}
	if err == nil && cred != nil {
		err = os.Chown(f.Name(), int(cred.Uid), int(cred.Gid))
	}
	if err == nil {
		err = os.Rename(f.Name(), t.Dst)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// envGet looks key up in env (last match wins, as for execve).
func envGet(env []string, key string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v, true
		}
	}
	return "", false
}
