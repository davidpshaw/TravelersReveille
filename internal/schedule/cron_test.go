package schedule

import (
	"testing"
	"time"
)

// TestNext checks the next-run calculation for common schedules,
// including the day-of-month/day-of-week "either" rule and DST changes.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestNext(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ny)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		expr, from, want string
	}{
		{"30 6 * * 1-5", "2026-11-27 07:00", "2026-11-30 06:30"}, // Friday after 6:30 -> Monday
		{"*/15 * * * *", "2026-11-30 08:41", "2026-11-30 08:45"},
		{"0 0 1 * *", "2026-11-30 08:00", "2026-12-01 00:00"},
		{"0 9 13 * fri", "2026-11-30 08:00", "2026-12-04 09:00"}, // the 13th OR any Friday
		{"@daily", "2026-11-30 23:59", "2026-12-01 00:00"},
		{"0 12 * jan sun", "2026-11-30 08:00", "2027-01-03 12:00"},
		{"0 0 29 2 *", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"30 2 * * *", "2027-03-14 01:00", "2027-03-15 02:30"}, // 2:30 doesn't exist on DST start day
		{"0 7 * * 7", "2026-11-30 08:00", "2026-12-06 07:00"},  // 7 = Sunday
	}
	for _, c := range cases {
		cr, err := Parse(c.expr)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		got := cr.Next(at(c.from))
		if got.Format("2006-01-02 15:04") != c.want {
			t.Errorf("%s from %s: got %s, want %s", c.expr, c.from, got.Format("2006-01-02 15:04 MST"), c.want)
		}
	}
}

// TestParseErrors checks that bad expressions are rejected with a reason.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestParseErrors(t *testing.T) {
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "5-1 * * * *", "*/0 * * * *", "x * * * *"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
	if err := Validate("0 0 31 2 *", "UTC"); err == nil {
		t.Error("Feb 31 should be rejected as never running")
	}
	if err := Validate("0 6 * * *", "Mars/Olympus"); err == nil {
		t.Error("bad time zone should be rejected")
	}
}
