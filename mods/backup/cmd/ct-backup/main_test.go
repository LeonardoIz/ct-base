package main

import (
	"strings"
	"testing"
)

func env(kv ...string) func(string) string {
	m := map[string]string{"BACKUP_NAME": "app"}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestBackupArgs(t *testing.T) {
	for want, e := range map[string]func(string) string{
		"backup --host app --tag ct-backup -- /data": env(),
		"backup --host app --tag ct-backup --exclude *.tmp --exclude /data/cache -- /data /my files": env(
			"BACKUP_PATHS", "/data:/my files:", "BACKUP_EXCLUDE", "*.tmp:/data/cache"),
	} {
		if got := strings.Join(backupArgs(e), " "); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestForgetArgs(t *testing.T) {
	base := "forget --prune --host app --tag ct-backup --group-by host"
	for keep, want := range map[string]string{
		"":                base + " --keep-daily 7 --keep-weekly 4 --keep-monthly 6",
		"last=3 yearly=1": base + " --keep-last 3 --keep-yearly 1",
		"all":             "",
	} {
		got, err := forgetArgs(env("BACKUP_KEEP", keep))
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%q: got %q, %v", keep, got, err)
		}
	}
	// A typo must never turn into a retention that deletes more than intended.
	for _, keep := range []string{"daily", "daily=0", "daily=-1", "dayly=7", "daily=7,weekly=4", "7", " "} {
		if got, err := forgetArgs(env("BACKUP_KEEP", keep)); err == nil {
			t.Errorf("%q accepted: %q", keep, got)
		}
	}
}

func TestPreArgs(t *testing.T) {
	if got := preArgs("a 'b c' | d", true); len(got) != 3 || got[2] != "a 'b c' | d" {
		t.Errorf("with a shell: %q", got)
	}
	if got := preArgs("/bin/dump  --to /data", false); len(got) != 3 || got[0] != "/bin/dump" {
		t.Errorf("without: %q", got)
	}
}
