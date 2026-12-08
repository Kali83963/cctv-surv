package recording

import (
	"sort"
	"time"
)

// Recording statuses. REQ-014-6
const (
	StatusOff       = "off"
	StatusIdle      = "idle"
	StatusRecording = "recording"
	StatusStalled   = "stalled"
	StatusError     = "error"
)

// StallAfter is how long a recording camera may go without a completed segment.
const StallAfter = 2 * time.Minute

// CameraInfo is the recording block of a camera in the API. REQ-014-6
type CameraInfo struct {
	Policy
	Status             string     `json:"status"`
	LastSegmentEnd     *time.Time `json:"last_segment_end"`
	OldestSegmentStart *time.Time `json:"oldest_segment_start"`
	Bytes              int64      `json:"bytes"`
	BytesPerDay        int64      `json:"bytes_per_day"`

	LastCorrupt bool       `json:"-"`
	PolicySetAt *time.Time `json:"-"` // when the policy last changed
	Timezone    string     `json:"-"` // the site's
	CanRecord   bool       `json:"-"` // real camera with a stream
}

// Resolve fills the effective retention and the status at now. REQ-014-6
func (c *CameraInfo) Resolve(now time.Time, defaultRetention int) {
	c.RetentionDays = c.Retention(defaultRetention)
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil || c.Timezone == "" {
		loc = time.UTC
	}
	c.Status = Status(c.Policy, loc, now, c.PolicySetAt, c.LastSegmentEnd, c.LastCorrupt, c.CanRecord)
}

// Status is a camera's recording status:
//   - off: mode off, or a camera that cannot record;
//   - idle: scheduled, outside a window;
//   - error: should record and the newest segment is corrupt;
//   - recording: a segment ended within StallAfter, or recording started less than StallAfter ago
//     (the first segment completes only after a segment duration);
//   - stalled: should record, no segment ended within StallAfter.
func Status(p Policy, loc *time.Location, now time.Time, policySetAt, lastEnd *time.Time, lastCorrupt, canRecord bool) string {
	if p.Mode == Off || !canRecord {
		return StatusOff
	}
	active, since := p.ActiveSince(loc, now)
	if !active {
		return StatusIdle
	}
	if lastCorrupt {
		return StatusError
	}
	if lastEnd != nil && now.Sub(*lastEnd) < StallAfter {
		return StatusRecording
	}
	if policySetAt != nil && policySetAt.After(since) {
		since = *policySetAt
	}
	if !since.IsZero() && now.Sub(since) < StallAfter {
		return StatusRecording
	}
	return StatusStalled
}

// Interval is a stretch of recorded time. REQ-014-7
type Interval struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// MergeGap is the largest gap merged into one interval. REQ-014-7
const MergeGap = 2 * time.Second

// Merge joins segments into intervals where the gap between them is under gap. Corrupt segments
// are skipped.
func Merge(segs []Segment, gap time.Duration) []Interval {
	s := make([]Segment, 0, len(segs))
	for _, x := range segs {
		if !x.Corrupt && x.TEnd.After(x.TStart) {
			s = append(s, x)
		}
	}
	sort.Slice(s, func(i, j int) bool { return s[i].TStart.Before(s[j].TStart) })
	out := []Interval{}
	for _, x := range s {
		if n := len(out); n > 0 && x.TStart.Sub(out[n-1].End) < gap {
			if x.TEnd.After(out[n-1].End) {
				out[n-1].End = x.TEnd
			}
			continue
		}
		out = append(out, Interval{Start: x.TStart, End: x.TEnd})
	}
	return out
}
