// Package recording holds the recording service's logic (SPEC-014, ADR-018): per-camera policy
// and weekly schedules, fMP4 segment parsing, the segment index, retention and status.
//
// MediaMTX records each relay path to fMP4 segments; the files are the source of truth and this
// package indexes them. It has no cgo and no database code: the store implements its interfaces.
package recording

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Mode is a camera's recording mode. REQ-014-2
type Mode string

const (
	Off        Mode = "off"
	Continuous Mode = "continuous"
	Scheduled  Mode = "scheduled"
)

// Window is a weekly recording window in the site's time zone. Days are the days the window
// starts on; a window whose end is not after its start crosses midnight. REQ-014-2
type Window struct {
	Days []string `json:"days"`
	From string   `json:"from"` // HH:MM
	To   string   `json:"to"`   // HH:MM, or 24:00
}

// Policy is a camera's recording policy. RetentionDays 0 means the deployment default.
type Policy struct {
	Mode          Mode     `json:"mode"`
	Schedule      []Window `json:"schedule"`
	RetentionDays int      `json:"retention_days"`
}

// MaxRetentionDays bounds a camera's retention. REQ-014-2
const MaxRetentionDays = 365

// MaxWindows bounds a schedule.
const MaxWindows = 28

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// ErrInvalidPolicy marks a policy the API rejects (HTTP 400).
var ErrInvalidPolicy = errors.New("invalid recording policy")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPolicy, fmt.Sprintf(format, a...))
}

// parseClock parses HH:MM into minutes after midnight; 24:00 is allowed only as an end.
func parseClock(s string, end bool) (int, error) {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, fmt.Errorf("%q is not HH:MM", s)
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || mm < 0 || mm > 59 || hh < 0 || hh > 24 || (hh == 24 && (mm != 0 || !end)) {
		return 0, fmt.Errorf("%q is not a time of day", s)
	}
	return hh*60 + mm, nil
}

// Validate checks a policy. REQ-014-2
func (p Policy) Validate() error {
	switch p.Mode {
	case Off, Continuous:
		if len(p.Schedule) > 0 {
			return invalid("schedule is only allowed with mode scheduled")
		}
	case Scheduled:
		if len(p.Schedule) == 0 {
			return invalid("mode scheduled needs a schedule")
		}
		if len(p.Schedule) > MaxWindows {
			return invalid("at most %d schedule windows", MaxWindows)
		}
	default:
		return invalid("mode must be off, continuous or scheduled")
	}
	for i, w := range p.Schedule {
		if len(w.Days) == 0 {
			return invalid("window %d has no days", i)
		}
		seen := map[string]bool{}
		for _, d := range w.Days {
			if _, ok := dayNames[d]; !ok {
				return invalid("window %d: day %q is not one of mon..sun", i, d)
			}
			if seen[d] {
				return invalid("window %d: day %q repeated", i, d)
			}
			seen[d] = true
		}
		from, err := parseClock(w.From, false)
		if err != nil {
			return invalid("window %d from: %v", i, err)
		}
		to, err := parseClock(w.To, true)
		if err != nil {
			return invalid("window %d to: %v", i, err)
		}
		if from == to {
			return invalid("window %d is empty (from equals to)", i)
		}
	}
	if p.RetentionDays < 0 || p.RetentionDays > MaxRetentionDays {
		return invalid("retention_days must be 1..%d", MaxRetentionDays)
	}
	return nil
}

// Retention is the policy's retention, or def when the policy uses the default.
func (p Policy) Retention(def int) int {
	if p.RetentionDays > 0 {
		return p.RetentionDays
	}
	return def
}

// span is one occurrence of a window.
type span struct{ start, end time.Time }

// occurrences returns the occurrences of the schedule's windows that start on the local days
// from day-1 to day+7 around t. Times come from time.Date, so DST gaps and repeats follow Go's
// normalisation (a window starting in a skipped hour starts at the first valid instant after).
func (p Policy) occurrences(loc *time.Location, t time.Time) []span {
	lt := t.In(loc)
	var out []span
	for off := -1; off <= 7; off++ {
		day := time.Date(lt.Year(), lt.Month(), lt.Day()+off, 0, 0, 0, 0, loc)
		wd := day.Weekday()
		for _, w := range p.Schedule {
			match := false
			for _, d := range w.Days {
				if dayNames[d] == wd {
					match = true
					break
				}
			}
			if !match {
				continue
			}
			from, err1 := parseClock(w.From, false)
			to, err2 := parseClock(w.To, true)
			if err1 != nil || err2 != nil || from == to {
				continue
			}
			endDay := day
			if to <= from {
				endDay = day.AddDate(0, 0, 1) // crosses midnight
			}
			s := time.Date(day.Year(), day.Month(), day.Day(), from/60, from%60, 0, 0, loc)
			e := time.Date(endDay.Year(), endDay.Month(), endDay.Day(), to/60, to%60, 0, 0, loc)
			if e.After(s) {
				out = append(out, span{s, e})
			}
		}
	}
	return out
}

// ActiveSince reports whether the policy records at t and, for a schedule, since when the
// current window has been open (the earliest start of overlapping windows covering t). For
// continuous mode it returns the zero time. REQ-014-3
func (p Policy) ActiveSince(loc *time.Location, t time.Time) (bool, time.Time) {
	switch p.Mode {
	case Continuous:
		return true, time.Time{}
	case Scheduled:
	default:
		return false, time.Time{}
	}
	if loc == nil {
		loc = time.UTC
	}
	var since time.Time
	active := false
	for _, s := range p.occurrences(loc, t) {
		if !t.Before(s.start) && t.Before(s.end) {
			if !active || s.start.Before(since) {
				since = s.start
			}
			active = true
		}
	}
	return active, since
}

// Active reports whether the policy records at t. REQ-014-3
func (p Policy) Active(loc *time.Location, t time.Time) bool {
	a, _ := p.ActiveSince(loc, t)
	return a
}

// NextBoundary returns the first window start or end after t, or the zero time when the
// policy has none (off, continuous). REQ-014-3
func (p Policy) NextBoundary(loc *time.Location, t time.Time) time.Time {
	if p.Mode != Scheduled {
		return time.Time{}
	}
	if loc == nil {
		loc = time.UTC
	}
	var next time.Time
	for _, s := range p.occurrences(loc, t) {
		for _, b := range []time.Time{s.start, s.end} {
			if b.After(t) && (next.IsZero() || b.Before(next)) {
				next = b
			}
		}
	}
	return next
}
