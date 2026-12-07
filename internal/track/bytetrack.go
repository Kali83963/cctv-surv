// Package track implements a ByteTrack-style multi-object tracker for a single camera
// (SPEC-004, REQ-004-3). It is pure Go and CPU-light: constant-velocity prediction,
// greedy IoU association in two stages (high then low confidence).
package track

import "sort"

// Box is an axis-aligned pixel box.
type Box struct{ X1, Y1, X2, Y2 float64 }

// Area returns the box area (0 for inverted boxes).
func (b Box) Area() float64 {
	w, h := b.X2-b.X1, b.Y2-b.Y1
	if w <= 0 || h <= 0 {
		return 0
	}
	return w * h
}

// FootPoint returns the bottom-centre of the box (where the person touches the floor).
func (b Box) FootPoint() (float64, float64) { return (b.X1 + b.X2) / 2, b.Y2 }

// IoU returns intersection over union.
func IoU(a, b Box) float64 {
	ix := Box{max(a.X1, b.X1), max(a.Y1, b.Y1), min(a.X2, b.X2), min(a.Y2, b.Y2)}
	inter := ix.Area()
	if inter == 0 {
		return 0
	}
	return inter / (a.Area() + b.Area() - inter)
}

// Detection is one detector output.
type Detection struct {
	Box  Box
	Conf float64
}

// Track is a tracked object. Exported copies are returned by Update.
type Track struct {
	ID        uint64
	Box       Box
	Conf      float64
	Hits      int
	Misses    int
	Confirmed bool
	vel       [4]float64
}

// Config holds the association thresholds.
type Config struct {
	HighThresh  float64 // detections >= this start/extend tracks
	LowThresh   float64 // detections in [Low, High) can only extend confirmed tracks
	MatchIoU    float64 // stage-1 IoU gate
	LowMatchIoU float64 // stage-2 IoU gate
	MinHits     int     // hits before a track is confirmed
	MaxMisses   int     // consecutive misses before a confirmed track is dropped
}

// DefaultConfig matches REQ-004-3.
func DefaultConfig() Config {
	return Config{HighThresh: 0.5, LowThresh: 0.1, MatchIoU: 0.3, LowMatchIoU: 0.5, MinHits: 3, MaxMisses: 10}
}

// Tracker tracks objects for one camera. Not safe for concurrent use.
type Tracker struct {
	cfg    Config
	tracks []*Track
	nextID uint64
}

// New creates a tracker.
func New(cfg Config) *Tracker { return &Tracker{cfg: cfg} }

// Len returns the number of live (tentative + confirmed) tracks.
func (t *Tracker) Len() int { return len(t.tracks) }

// Update associates one frame of detections and returns the confirmed tracks that
// were matched in this frame.
func (t *Tracker) Update(dets []Detection) []Track {
	// 1. Predict.
	pred := make([]Box, len(t.tracks))
	for i, tr := range t.tracks {
		pred[i] = Box{tr.Box.X1 + tr.vel[0], tr.Box.Y1 + tr.vel[1], tr.Box.X2 + tr.vel[2], tr.Box.Y2 + tr.vel[3]}
	}

	var high, low []int
	for i, d := range dets {
		switch {
		case d.Conf >= t.cfg.HighThresh:
			high = append(high, i)
		case d.Conf >= t.cfg.LowThresh:
			low = append(low, i)
		}
	}

	matchedTrack := make([]bool, len(t.tracks))
	matchedDet := make([]bool, len(dets))
	var out []Track

	assign := func(detIdx []int, gate float64, confirmedOnly bool) {
		type pair struct {
			ti, di int
			iou    float64
		}
		var pairs []pair
		for ti, tr := range t.tracks {
			if matchedTrack[ti] || (confirmedOnly && !tr.Confirmed) {
				continue
			}
			for _, di := range detIdx {
				if iou := IoU(pred[ti], dets[di].Box); iou >= gate {
					pairs = append(pairs, pair{ti, di, iou})
				}
			}
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].iou > pairs[j].iou })
		for _, p := range pairs {
			if matchedTrack[p.ti] || matchedDet[p.di] {
				continue
			}
			matchedTrack[p.ti], matchedDet[p.di] = true, true
			tr := t.tracks[p.ti]
			nb := dets[p.di].Box
			d := [4]float64{nb.X1 - tr.Box.X1, nb.Y1 - tr.Box.Y1, nb.X2 - tr.Box.X2, nb.Y2 - tr.Box.Y2}
			for k := range tr.vel {
				tr.vel[k] = 0.5*tr.vel[k] + 0.5*d[k]
			}
			tr.Box, tr.Conf = nb, dets[p.di].Conf
			tr.Hits++
			tr.Misses = 0
			if tr.Hits >= t.cfg.MinHits {
				tr.Confirmed = true
			}
		}
	}

	// 2. Stage 1: high-confidence detections against all tracks.
	assign(high, t.cfg.MatchIoU, false)
	// 3. Stage 2: low-confidence detections against remaining confirmed tracks.
	assign(low, t.cfg.LowMatchIoU, true)

	// 4. Age unmatched tracks; drop stale ones.
	kept := t.tracks[:0]
	for i, tr := range t.tracks {
		if matchedTrack[i] {
			if tr.Confirmed {
				out = append(out, *tr)
			}
			kept = append(kept, tr)
			continue
		}
		tr.Misses++
		tr.Box = pred[i]
		if (tr.Confirmed && tr.Misses > t.cfg.MaxMisses) || (!tr.Confirmed && tr.Misses > 1) {
			continue
		}
		kept = append(kept, tr)
	}
	t.tracks = kept

	// 5. New tentative tracks from unmatched high-confidence detections.
	for _, di := range high {
		if matchedDet[di] {
			continue
		}
		t.nextID++
		t.tracks = append(t.tracks, &Track{ID: t.nextID, Box: dets[di].Box, Conf: dets[di].Conf, Hits: 1})
	}
	return out
}
