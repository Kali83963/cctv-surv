package recording

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"time"
)

// Relay recording settings (REQ-014-1). MediaMTX expands %path to cam/<camera-id> and %z to the
// zone ("Z" in UTC), so a segment is /recordings/cam/<id>/2026-12-08_10-00-00-123456_Z.mp4.
const (
	Dir             = "/recordings" // inside the mediamtx and recorder-index containers
	PathTemplate    = Dir + "/%path/%Y-%m-%d_%H-%M-%S-%f_%z"
	Format          = "fmp4"
	SegmentDuration = 60 * time.Second
	PartDuration    = time.Second
)

// nameRE matches a segment file name: start time with microseconds, then an optional zone.
var nameRE = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})_(\d{2})-(\d{2})-(\d{2})-(\d{6})(?:_(Z|[+-]\d{4}))?\.mp4$`)

// ParseName returns a segment's start time from its file name. A name without a zone is UTC
// (MediaMTX's container clock). REQ-014-4
func ParseName(name string) (time.Time, error) {
	m := nameRE.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, fmt.Errorf("%q is not a segment name", name)
	}
	n := make([]int, 7)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	loc := time.UTC
	if z := m[8]; z != "" && z != "Z" {
		hh, _ := strconv.Atoi(z[1:3])
		mm, _ := strconv.Atoi(z[3:5])
		off := hh*3600 + mm*60
		if z[0] == '-' {
			off = -off
		}
		loc = time.FixedZone(z, off)
	}
	t := time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], n[6]*1000, loc)
	if t.Month() != time.Month(n[1]) || t.Day() != n[2] || n[3] > 23 || n[4] > 59 || n[5] > 59 {
		return time.Time{}, fmt.Errorf("%q has an impossible time", name)
	}
	return t.UTC(), nil
}

// Info describes a parsed segment.
type Info struct {
	Duration time.Duration // of the video track's samples
	Samples  int
	Codec    string // sample entry type, e.g. avc1
}

// ParseSegment reads a segment's duration from its fMP4 boxes: the sum of the video track's
// sample durations (the first track when there is no video). A file cut short keeps its complete
// fragments. REQ-014-4
func ParseSegment(data []byte) (Info, error) {
	return ParseSegmentFrom(bytes.NewReader(data), int64(len(data)))
}

// ParseSegmentFrom is ParseSegment over a file: it reads box headers, moov and moof, and skips
// the media data.
func ParseSegmentFrom(r io.ReaderAt, size int64) (Info, error) {
	f, err := ScanFile(r, size)
	if err != nil {
		return Info{}, err
	}
	t := f.Video()
	if t == nil {
		t = f.Tracks[0]
	}
	if t.TimeScale == 0 {
		return Info{}, errors.New("track has no time scale")
	}
	if len(t.Samples) == 0 {
		return Info{}, errors.New("no complete samples")
	}
	var ticks uint64
	for _, s := range t.Samples {
		ticks += uint64(s.Duration)
	}
	d := time.Duration(ticks * uint64(time.Second) / uint64(t.TimeScale))
	return Info{Duration: d, Samples: len(t.Samples), Codec: t.Codec}, nil
}
