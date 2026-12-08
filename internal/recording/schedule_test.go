package recording

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("time zone %s unavailable: %v", name, err)
	}
	return l
}

// REQ-014-3: windows by weekday in the site's zone, crossing midnight, 24:00 ends, overlapping
// windows, and DST transitions.
func TestScheduleWindows(t *testing.T) {
	ber := mustLoc(t, "Europe/Berlin")
	at := func(loc *time.Location, y int, m time.Month, d, hh, mm int) time.Time {
		return time.Date(y, m, d, hh, mm, 0, 0, loc)
	}
	weekdays := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "07:00", To: "19:00"}}}
	night := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"fri"}, From: "22:00", To: "06:00"}}}
	late := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"sun"}, From: "18:00", To: "24:00"}}}
	overlap := Policy{Mode: Scheduled, Schedule: []Window{
		{Days: []string{"mon"}, From: "08:00", To: "10:00"}, {Days: []string{"mon"}, From: "09:00", To: "12:00"}}}
	// 2026-12-07 is a Monday; 2026-12-11 a Friday. DST in Berlin: 2026-03-29 02:00→03:00 (Sunday)
	// and 2026-10-25 03:00→02:00 (Sunday).
	dstSpring := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"sun"}, From: "01:00", To: "04:00"}}}
	cases := []struct {
		name string
		p    Policy
		t    time.Time
		want bool
	}{
		{"weekday inside", weekdays, at(ber, 2026, 12, 7, 12, 0), true},
		{"weekday at start", weekdays, at(ber, 2026, 12, 7, 7, 0), true},
		{"weekday at end (exclusive)", weekdays, at(ber, 2026, 12, 7, 19, 0), false},
		{"weekday before", weekdays, at(ber, 2026, 12, 7, 6, 59), false},
		{"saturday", weekdays, at(ber, 2026, 12, 12, 12, 0), false},
		{"site zone, not UTC", weekdays, time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC), true}, // 07:30 in Berlin
		{"night friday evening", night, at(ber, 2026, 12, 11, 23, 0), true},
		{"night saturday morning", night, at(ber, 2026, 12, 12, 5, 59), true},
		{"night saturday end", night, at(ber, 2026, 12, 12, 6, 0), false},
		{"night friday morning (thursday's window absent)", night, at(ber, 2026, 12, 11, 3, 0), false},
		{"until 24:00", late, at(ber, 2026, 12, 13, 23, 59), true},
		{"24:00 is monday 00:00", late, at(ber, 2026, 12, 14, 0, 0), false},
		{"overlap", overlap, at(ber, 2026, 12, 7, 11, 0), true},
		{"spring DST inside, after the gap", dstSpring, at(ber, 2026, 3, 29, 3, 30), true},
		{"spring DST end", dstSpring, at(ber, 2026, 3, 29, 4, 0), false},
		{"continuous", Policy{Mode: Continuous}, at(ber, 2026, 12, 12, 3, 0), true},
		{"off", Policy{Mode: Off}, at(ber, 2026, 12, 7, 12, 0), false},
	}
	for _, c := range cases {
		if got := c.p.Active(ber, c.t); got != c.want {
			t.Errorf("%s: Active=%v, want %v", c.name, got, c.want)
		}
	}
	// The spring window lasts 2 real hours (01:00–04:00 local with an hour skipped).
	var n int
	for m := 0; m < 6*60; m++ {
		if dstSpring.Active(ber, at(ber, 2026, 3, 29, 0, 0).Add(time.Duration(m)*time.Minute)) {
			n++
		}
	}
	if n != 120 {
		t.Errorf("spring DST window active for %d minutes, want 120", n)
	}
	// The autumn window 01:00–04:00 lasts 4 real hours (02:00–03:00 happens twice).
	autumn := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"sun"}, From: "01:00", To: "04:00"}}}
	n = 0
	for m := 0; m < 8*60; m++ {
		if autumn.Active(ber, at(ber, 2026, 10, 25, 0, 0).Add(time.Duration(m)*time.Minute)) {
			n++
		}
	}
	if n != 240 {
		t.Errorf("autumn DST window active for %d minutes, want 240", n)
	}
	// Overlapping windows: active since the earliest start.
	if ok, since := overlap.ActiveSince(ber, at(ber, 2026, 12, 7, 9, 30)); !ok || !since.Equal(at(ber, 2026, 12, 7, 8, 0)) {
		t.Errorf("ActiveSince %v %v", ok, since)
	}
}

// REQ-014-3: the next boundary is the first start or end after now, in the site's zone; none
// for continuous and off.
func TestNextBoundary(t *testing.T) {
	ber := mustLoc(t, "Europe/Berlin")
	at := func(d, hh, mm int) time.Time { return time.Date(2026, 12, d, hh, mm, 0, 0, ber) }
	p := Policy{Mode: Scheduled, Schedule: []Window{
		{Days: []string{"mon", "wed"}, From: "07:00", To: "19:00"},
		{Days: []string{"fri"}, From: "22:00", To: "06:00"},
	}}
	cases := []struct{ now, want time.Time }{
		{at(7, 6, 0), at(7, 7, 0)},     // Monday before the window: its start
		{at(7, 7, 0), at(7, 19, 0)},    // exactly at the start: the end is next
		{at(7, 20, 0), at(9, 7, 0)},    // Monday evening: Wednesday's start
		{at(10, 12, 0), at(11, 22, 0)}, // Thursday: Friday night's start
		{at(11, 23, 0), at(12, 6, 0)},  // inside the night window: its end on Saturday
		{at(12, 7, 0), at(14, 7, 0)},   // Saturday: next Monday
	}
	for _, c := range cases {
		if got := p.NextBoundary(ber, c.now); !got.Equal(c.want) {
			t.Errorf("NextBoundary(%v) = %v, want %v", c.now, got, c.want)
		}
	}
	for _, q := range []Policy{{Mode: Continuous}, {Mode: Off}} {
		if b := q.NextBoundary(ber, at(7, 6, 0)); !b.IsZero() {
			t.Errorf("%s: boundary %v", q.Mode, b)
		}
	}
	// A boundary is applied by waking at it: Active flips exactly there.
	b := p.NextBoundary(ber, at(7, 6, 0))
	if p.Active(ber, b.Add(-time.Nanosecond)) || !p.Active(ber, b) {
		t.Error("Active does not flip at the boundary")
	}
}
