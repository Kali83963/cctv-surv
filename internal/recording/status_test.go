package recording

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// REQ-014-6: status from policy, schedule, last segment and corruption, with a grace period
// after recording starts.
func TestStatus(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // Monday
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	cont := Policy{Mode: Continuous}
	inWindow := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"mon"}, From: "11:59", To: "13:00"}}}
	outWindow := Policy{Mode: Scheduled, Schedule: []Window{{Days: []string{"tue"}, From: "08:00", To: "09:00"}}}
	cases := []struct {
		name          string
		p             Policy
		set, last     *time.Time
		corrupt, real bool
		want          string
	}{
		{"off", Policy{Mode: Off}, ago(time.Hour), ago(time.Second), false, true, StatusOff},
		{"simulated camera", cont, ago(time.Hour), nil, false, false, StatusOff},
		{"outside window", outWindow, ago(time.Hour), ago(time.Hour), false, true, StatusIdle},
		{"recent segment", cont, ago(time.Hour), ago(30 * time.Second), false, true, StatusRecording},
		{"just turned on", cont, ago(30 * time.Second), nil, false, true, StatusRecording},
		{"window just opened", inWindow, ago(time.Hour), ago(time.Hour), false, true, StatusRecording},
		{"no segment for 2 min", cont, ago(time.Hour), ago(2 * time.Minute), false, true, StatusStalled},
		{"never recorded", cont, ago(time.Hour), nil, false, true, StatusStalled},
		{"corrupt newest", cont, ago(time.Hour), ago(10 * time.Second), true, true, StatusError},
	}
	for _, c := range cases {
		if got := Status(c.p, time.UTC, now, c.set, c.last, c.corrupt, c.real); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	info := CameraInfo{Policy: Policy{Mode: Continuous}, CanRecord: true, Timezone: "Mars/Olympus", LastSegmentEnd: ago(time.Minute)}
	info.Resolve(now, 14)
	if info.RetentionDays != 14 || info.Status != StatusRecording {
		t.Fatalf("resolved %+v", info)
	}
}

// REQ-014-6: stats per camera: newest end, oldest start, bytes, and the storage rate.
func TestComputeStats(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var segs []Segment
	for d := 0; d < 10; d++ { // 10 days, 1 GB a day, from 10 days ago
		ts := now.Add(-time.Duration(10-d) * 24 * time.Hour)
		segs = append(segs, Segment{CameraID: "a", TStart: ts, TEnd: ts.Add(time.Minute), Bytes: 1e9})
	}
	segs = append(segs, Segment{CameraID: "a", TStart: now.Add(-time.Minute), TEnd: now.Add(-time.Minute), Bytes: 10, Corrupt: true})
	st := ComputeStats(segs, now, 7*24*time.Hour)
	if len(st) != 1 {
		t.Fatalf("%+v", st)
	}
	s := st[0]
	if !s.LastCorrupt || !s.LastSegmentEnd.Equal(segs[9].TEnd) || !s.OldestSegmentStart.Equal(segs[0].TStart) || s.Bytes != 10e9+10 {
		t.Fatalf("stats %+v", s)
	}
	if s.BytesPerDay < 0.99e9 || s.BytesPerDay > 1.01e9 {
		t.Fatalf("bytes per day %d", s.BytesPerDay)
	}
	// A short history is not diluted: 10 minutes at 10 MB a minute is 14.4 GB a day.
	var short []Segment
	for m := 0; m < 10; m++ {
		ts := now.Add(-time.Duration(10-m) * time.Minute)
		short = append(short, Segment{CameraID: "b", TStart: ts, TEnd: ts.Add(time.Minute), Bytes: 10e6})
	}
	if r := ComputeStats(short, now, 7*24*time.Hour)[0].BytesPerDay; r < 14.3e9 || r > 14.5e9 {
		t.Fatalf("short-history rate %d", r)
	}
}

// REQ-014-9: the index and retention log camera IDs and file names only. The indexer is never
// given stream URLs; this guards against one being added to its logs.
func TestNoStreamURLsInLogs(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a")
	old := clk.t.Add(-30 * 24 * time.Hour)
	place(t, root, "cam-a", old, []byte("garbage"), old)
	place(t, root, "cam-x", old, readFixture(t, fixtures[0]), old)
	ix := NewIndexer(Config{Root: root, Now: clk.Now}, st)
	if err := ix.Retention(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "cam-a") || !strings.Contains(out, "retention") {
		t.Fatalf("expected log lines missing:\n%s", out)
	}
	for _, bad := range []string{"rtsp://", "rtsps://", "password", "@"} {
		if strings.Contains(out, bad) {
			t.Fatalf("log contains %q:\n%s", bad, out)
		}
	}
}

// REQ-014-7: merging segments into intervals.
func TestMerge(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	s := func(a, b float64) Segment {
		return Segment{TStart: t0.Add(time.Duration(a * float64(time.Second))), TEnd: t0.Add(time.Duration(b * float64(time.Second)))}
	}
	got := Merge([]Segment{s(120.5, 180), s(0, 60), s(60.9, 120), s(200, 260)}, MergeGap)
	if len(got) != 2 || !got[0].End.Equal(t0.Add(180*time.Second)) || !got[1].Start.Equal(t0.Add(200*time.Second)) {
		t.Fatalf("%+v", got)
	}
	if got := Merge(nil, MergeGap); got == nil || len(got) != 0 {
		t.Fatalf("empty: %#v", got)
	}
}
