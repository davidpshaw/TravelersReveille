// Package schedule runs Wake-on-LAN on cron-style schedules.
//
// The cron parser here supports the standard 5-field format:
//
//	minute hour day-of-month month day-of-week
//
// Each field accepts *, a number, a range (1-5), a list (1,3,5), a step
// (*/15 or 0-30/10), and month or weekday names (jan, mon). Weekday 0 and 7
// both mean Sunday. A few shortcuts are also accepted: @hourly, @daily,
// @midnight, @weekly, @monthly and @yearly.
package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron is a parsed cron expression. Each field is a set of allowed values
// stored as bits: bit n is set if value n is allowed.
type Cron struct {
	minute, hour, dom, month, dow uint64
	// domAny and dowAny record whether those fields were "*". Cron's rule is:
	// if both day fields are restricted, a day matches if EITHER matches.
	domAny, dowAny bool
}

// field describes one cron field's allowed range and optional names.
type field struct {
	name     string
	min, max int
	names    map[string]int
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dayNames   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	fields     = []field{
		{"minute", 0, 59, nil},
		{"hour", 0, 23, nil},
		{"day of month", 1, 31, nil},
		{"month", 1, 12, monthNames},
		{"day of week", 0, 7, dayNames},
	}
	shortcuts = map[string]string{
		"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
		"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
	}
)

// Parse reads a cron expression.
//
// Parameters:
//   - expr: e.g. "30 6 * * 1-5" (6:30 on weekdays) or "@daily".
//
// Returns:
//   - Cron: the parsed schedule.
//   - error: non-nil, naming the bad field, if expr is invalid.
func Parse(expr string) (Cron, error) {
	expr = strings.TrimSpace(strings.ToLower(expr))
	if s, ok := shortcuts[expr]; ok {
		expr = s
	}
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return Cron{}, fmt.Errorf("cron needs 5 fields (minute hour day month weekday), got %d", len(parts))
	}
	var c Cron
	dst := []*uint64{&c.minute, &c.hour, &c.dom, &c.month, &c.dow}
	for i, p := range parts {
		bits, err := parseField(p, fields[i])
		if err != nil {
			return Cron{}, fmt.Errorf("%s: %w", fields[i].name, err)
		}
		*dst[i] = bits
	}
	if c.dow&(1<<7) != 0 { // 7 is another way to write Sunday
		c.dow = c.dow&^(1<<7) | 1
	}
	c.domAny, c.dowAny = parts[2] == "*", parts[4] == "*"
	return c, nil
}

// parseField reads one comma-separated cron field into a bit set.
//
// Parameters:
//   - s: the field text, e.g. "1-5" or "*/15".
//   - f: the field's limits and names.
//
// Returns:
//   - uint64: the allowed values as bits.
//   - error: non-nil if a part is malformed or out of range.
func parseField(s string, f field) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(s, ",") {
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("bad step %q", stepText)
			}
			step = n
		}
		lo, hi := f.min, f.max
		if rng != "*" {
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if lo, err = value(a, f); err != nil {
				return 0, err
			}
			hi = lo
			if isRange {
				if hi, err = value(b, f); err != nil {
					return 0, err
				}
			} else if hasStep {
				hi = f.max // "5/10" means "from 5 to the end, every 10"
			}
			if hi < lo {
				return 0, fmt.Errorf("range %q runs backwards", rng)
			}
		}
		for v := lo; v <= hi; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

// value reads one number or name in a cron field and checks its range.
//
// Parameters:
//   - s: the text, e.g. "5" or "mon".
//   - f: the field's limits and names.
//
// Returns:
//   - int: the value.
//   - error: non-nil if s is not a number or known name, or is out of range.
func value(s string, f field) (int, error) {
	if n, ok := f.names[s]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	if n < f.min || n > f.max {
		return 0, fmt.Errorf("%d is outside %d-%d", n, f.min, f.max)
	}
	return n, nil
}

// has reports whether bit v is set.
//
// Parameters:
//   - bits: the set.
//   - v: the value to test.
//
// Returns:
//   - bool: true if v is in the set.
func has(bits uint64, v int) bool {
	return bits&(1<<uint(v)) != 0
}

// dayMatches applies cron's day rule: with both day fields restricted, a day
// matches if either field matches; otherwise both must match.
//
// Parameters:
//   - t: the day to test.
//
// Returns:
//   - bool: true if the schedule may run on t's date.
func (c Cron) dayMatches(t time.Time) bool {
	dom, dow := has(c.dom, t.Day()), has(c.dow, int(t.Weekday()))
	if !c.domAny && !c.dowAny {
		return dom || dow
	}
	return dom && dow
}

// Next returns the first time after `after` when the schedule fires, in
// after's time zone. It searches up to five years ahead (enough for "Feb 29
// on a Monday" style schedules) and returns the zero time if nothing matches.
//
// Parameters:
//   - after: the starting point; the result is strictly later.
//
// Returns:
//   - time.Time: the next run, or the zero time if there is none.
func (c Cron) Next(after time.Time) time.Time {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.AddDate(5, 0, 0)
	for t.Before(limit) {
		if !has(c.month, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !has(c.hour, t.Hour()) {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			if !next.After(t) { // daylight-saving fall-back can repeat an hour
				next = t.Add(time.Hour).Truncate(time.Hour)
			}
			t = next
			continue
		}
		if !has(c.minute, t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}
