package scheduler

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var (
	reDayRule     = regexp.MustCompile(`^day-(\d{1,2})\s+(\d{1,2}):(\d{2})$`)
	reWeekdayRule = regexp.MustCompile(`^(first|second|third|fourth|last)-(sunday|monday|tuesday|wednesday|thursday|friday|saturday)\s+(\d{1,2}):(\d{2})$`)
	reHHMM        = regexp.MustCompile(`^(\d{1,2}):(\d{2})$`)
)

var weekdayMap = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

// Rule computes the next fire time in a given location.
type Rule interface {
	Next(after time.Time) time.Time
	String() string
}

type cronRule struct {
	expr  string
	sched cron.Schedule
	loc   *time.Location
}

func (r cronRule) Next(after time.Time) time.Time {
	return r.sched.Next(after.In(r.loc))
}

func (r cronRule) String() string { return r.expr }

type monthlyDayRule struct {
	raw        string
	day        int
	hour, min  int
	loc        *time.Location
}

func (r monthlyDayRule) Next(after time.Time) time.Time {
	t := after.In(r.loc)
	y, m := t.Year(), t.Month()
	for i := 0; i < 24; i++ {
		last := daysInMonth(y, m)
		d := r.day
		if d > last {
			d = last
		}
		cand := time.Date(y, m, d, r.hour, r.min, 0, 0, r.loc)
		if cand.After(t) {
			return cand
		}
		m++
		if m > 12 {
			m = 1
			y++
		}
	}
	return time.Time{}
}

func (r monthlyDayRule) String() string { return r.raw }

type monthlyWeekdayRule struct {
	raw       string
	ordinal   string // first|second|third|fourth|last
	weekday   time.Weekday
	hour, min int
	loc       *time.Location
}

func (r monthlyWeekdayRule) Next(after time.Time) time.Time {
	t := after.In(r.loc)
	y, m := t.Year(), t.Month()
	for i := 0; i < 24; i++ {
		day := nthWeekdayOfMonth(y, m, r.weekday, r.ordinal)
		cand := time.Date(y, m, day, r.hour, r.min, 0, 0, r.loc)
		if cand.After(t) {
			return cand
		}
		m++
		if m > 12 {
			m = 1
			y++
		}
	}
	return time.Time{}
}

func (r monthlyWeekdayRule) String() string { return r.raw }

// ParseCron parses a standard 5-field cron expression in loc.
func ParseCron(expr string, loc *time.Location) (Rule, error) {
	if loc == nil {
		loc = time.UTC
	}
	trimmed := strings.TrimSpace(expr)
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression %q: %w", expr, err)
	}
	return cronRule{expr: trimmed, sched: sched, loc: loc}, nil
}

// ParseMonthlyRule parses calendar-aware monthly rules ("day-1 09:00", "first-monday 09:00",
// "last-friday 18:00") or falls back to a standard 5-field cron expression.
func ParseMonthlyRule(expr string, loc *time.Location) (Rule, error) {
	if loc == nil {
		loc = time.UTC
	}
	raw := strings.TrimSpace(expr)
	low := strings.ToLower(raw)
	if m := reDayRule.FindStringSubmatch(low); m != nil {
		day, _ := strconv.Atoi(m[1])
		hour, _ := strconv.Atoi(m[2])
		min, _ := strconv.Atoi(m[3])
		if day < 1 || day > 31 || hour > 23 || min > 59 {
			return nil, fmt.Errorf("invalid day rule %q", expr)
		}
		return monthlyDayRule{raw: raw, day: day, hour: hour, min: min, loc: loc}, nil
	}
	if m := reWeekdayRule.FindStringSubmatch(low); m != nil {
		hour, _ := strconv.Atoi(m[3])
		min, _ := strconv.Atoi(m[4])
		if hour > 23 || min > 59 {
			return nil, fmt.Errorf("invalid weekday rule %q", expr)
		}
		return monthlyWeekdayRule{
			raw:     raw,
			ordinal: m[1],
			weekday: weekdayMap[m[2]],
			hour:    hour,
			min:     min,
			loc:     loc,
		}, nil
	}
	return ParseCron(raw, loc)
}

// IsInQuietHours returns true when now (in loc) falls inside [start, end), supporting overnight ranges (e.g. 22:00-07:00).
func IsInQuietHours(now time.Time, start, end string, loc *time.Location) bool {
	if strings.TrimSpace(start) == "" || strings.TrimSpace(end) == "" {
		return false
	}
	sMin, ok1 := parseClockMinutes(start)
	eMin, ok2 := parseClockMinutes(end)
	if !ok1 || !ok2 || sMin == eMin {
		return false
	}
	if loc != nil {
		now = now.In(loc)
	}
	cur := now.Hour()*60 + now.Minute()
	if sMin < eMin {
		return cur >= sMin && cur < eMin
	}
	return cur >= sMin || cur < eMin
}

func parseClockMinutes(s string) (int, bool) {
	m := reHHMM.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	if h > 23 || mi > 59 {
		return 0, false
	}
	return h*60 + mi, true
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func nthWeekdayOfMonth(year int, month time.Month, wd time.Weekday, ordinal string) int {
	if ordinal == "last" {
		lastDay := daysInMonth(year, month)
		t := time.Date(year, month, lastDay, 12, 0, 0, 0, time.UTC)
		diff := (int(t.Weekday()) - int(wd) + 7) % 7
		return lastDay - diff
	}
	first := time.Date(year, month, 1, 12, 0, 0, 0, time.UTC)
	offset := (int(wd) - int(first.Weekday()) + 7) % 7
	day := 1 + offset
	switch ordinal {
	case "second":
		day += 7
	case "third":
		day += 14
	case "fourth":
		day += 21
	}
	return day
}
