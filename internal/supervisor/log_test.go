package supervisor

import (
	"strings"
	"testing"
)

func TestAppendJSONString(t *testing.T) {
	got := string(appendJSONString(nil, "a\"b\\c\n\t\x1b\x7fé\xff"))
	want := `"a\"b\\c\n\t\u001b\u007fé` + "�" + `"`
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if strings.ContainsAny(got[1:len(got)-1], "\n\x1b") {
		t.Fatal("raw control characters in output")
	}
}
