package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemapUser(t *testing.T) {
	dir := t.TempDir()
	passwd, group := filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	os.WriteFile(passwd, []byte("root:x:0:0:root:/root:/bin/sh\napp:x:1000:1000:app:"+filepath.Join(dir, "nohome")+":/sbin/nologin\n"), 0o644)
	os.WriteFile(group, []byte("root:x:0:\napp:x:1000:\n"), 0o644)
	if err := remapUser(passwd, group, "app", "1234", "4321"); err != nil {
		t.Fatal(err)
	}
	p, _ := os.ReadFile(passwd)
	g, _ := os.ReadFile(group)
	if !strings.Contains(string(p), "app:x:1234:4321:") || !strings.Contains(string(g), "app:x:4321:") || !strings.HasPrefix(string(p), "root:x:0:0:") {
		t.Fatalf("passwd=%q group=%q", p, g)
	}
	if err := remapUser(passwd, group, "app", "abc", ""); err == nil {
		t.Fatal("non-numeric PUID accepted")
	}
	if err := remapUser(passwd, group, "ghost", "1", ""); err == nil {
		t.Fatal("missing user accepted")
	}
}
