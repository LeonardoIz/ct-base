package tmpl

import (
	"strings"
	"testing"
)

func TestExpand(t *testing.T) {
	env := map[string]string{"HOST": "db", "EMPTY": ""}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	cases := map[string]string{
		"plain":                    "plain",
		"${HOST}:5432":             "db:5432",
		"$host ${HOST}":            "$host db",
		"${MISSING:-x}${EMPTY:-y}": "xy",
		"a $${HOST} b":             "a ${HOST} b",
		"${HOST:-unused}":          "db",
		"${EMPTY}|":                "|",
		"${HOST:-a:b}":             "db",
		"${MISSING:-http://x:1/}":  "http://x:1/",
	}
	for in, want := range cases {
		got, err := Expand(in, lookup)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for in, msg := range map[string]string{
		"${MISSING}":        "not set",
		"${EMPTY:?need it}": "need it",
		"${HOST":            "unclosed",
		"${1BAD}":           "bad variable",
	} {
		if _, err := Expand(in, lookup); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: want error containing %q, got %v", in, msg, err)
		}
	}
}
