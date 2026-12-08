package cron

import (
	"testing"
	"time"
)

func TestNext(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 30, 15, 0, time.UTC) // Tuesday
	cases := []struct{ expr, want string }{
		{"* * * * *", "2026-12-08 10:31"},
		{"*/15 * * * *", "2026-12-08 10:45"},
		{"0 3 * * *", "2026-12-09 03:00"},
		{"@hourly", "2026-12-08 11:00"},
		{"0 0 1 1 *", "2027-01-01 00:00"},
		{"30 9 * * 1-5", "2026-12-09 09:30"},
		{"0 12 * * 0", "2026-12-13 12:00"},
		{"0 12 * * 7", "2026-12-13 12:00"},
		{"0 0 29 2 *", "2028-02-29 00:00"},
		{"0 0 1 * 1", "2026-12-14 00:00"}, // dom and dow both set: either matches
		{"5,35 10 * * *", "2026-12-08 10:35"},
		{"5/20 * * * *", "2026-12-08 10:45"},
	}
	for _, c := range cases {
		s, err := Parse(c.expr)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		if got := s.Next(base).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s: got %s, want %s", c.expr, got, c.want)
		}
	}
	s, _ := Parse("@every 90s")
	if got := s.Next(base); got != base.Add(90*time.Second) {
		t.Errorf("@every: %v", got)
	}
	if s, _ := Parse("0 0 30 2 *"); !s.Next(base).IsZero() {
		t.Error("impossible schedule should return zero time")
	}
}

func TestParseErrors(t *testing.T) {
	for _, e := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "*/0 * * * *", "a * * * *", "5-1 * * * *", "@every 10ms", "@every x"} {
		if _, err := Parse(e); err == nil {
			t.Errorf("%q: want error", e)
		}
	}
}
