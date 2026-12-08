package priv

import (
	"testing"
)

func TestParseCaps(t *testing.T) {
	got, err := ParseCaps([]string{"NET_BIND_SERVICE", "cap_chown", "Checkpoint_Restore"})
	if err != nil || len(got) != 3 || got[0] != 10 || got[1] != 0 || got[2] != 40 {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := ParseCaps([]string{"NET_FLY"}); err == nil {
		t.Fatal("unknown cap accepted")
	}
}

func TestParseRlimit(t *testing.T) {
	res, l, err := ParseRlimit("nofile", "1024:4096")
	if err != nil || res != 7 || l.Cur != 1024 || l.Max != 4096 {
		t.Fatalf("got %d %+v %v", res, l, err)
	}
	if _, l, _ := ParseRlimit("core", "unlimited"); l.Cur != ^uint64(0) || l.Max != l.Cur {
		t.Fatalf("unlimited: %+v", l)
	}
	for _, bad := range [][2]string{{"nofile", "x"}, {"nofile", "10:5"}, {"files", "1"}} {
		if _, _, err := ParseRlimit(bad[0], bad[1]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestResolveUserNumeric(t *testing.T) {
	c, u, err := ResolveUser("4242:4343")
	if err != nil || u != nil || c.Uid != 4242 || c.Gid != 4343 {
		t.Fatalf("got %+v %v %v", c, u, err)
	}
	if _, _, err := ResolveUser("no-such-user-xyz"); err == nil {
		t.Fatal("unknown name should fail")
	}
}
