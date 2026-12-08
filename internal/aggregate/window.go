// Package aggregate turns per-frame detections into per-second occupancy windows (SPEC-005).
package aggregate

import (
	"math"
	"sort"
	"strconv"

	"campusvision/internal/events"
	"campusvision/internal/geo"
)

// DefaultLatenessS is how far (event time) the watermark must pass a window's end before it closes.
const DefaultLatenessS = 2

// ZoneDef is a zone used for counting.
type ZoneDef struct {
	ID, Name string
	Capacity int
	Poly     geo.Polygon
}

// FloorDef is the static description of a floor needed for aggregation.
type FloorDef struct {
	FloorID string
	Grid    geo.Grid
	Zones   []ZoneDef
}

// CellKey identifies a grid cell.
type CellKey struct{ IX, IY int }

// CellAcc accumulates one cell in one second.
type CellAcc struct{ Count, VX, VY float64 }

// Closed is a finished one-second window.
type Closed struct {
	FloorID, JobID string
	Sec            int64 // unix seconds (window start)
	Cells          map[CellKey]*CellAcc
	Zones          []events.ZoneCount // every zone, including zeros
	Total          int
}

type obs struct {
	x, y, vx, vy float64
	ts           int64
	owned        bool
}

// FloorAgg aggregates one (floor, job) stream. Not safe for concurrent use.
type FloorAgg struct {
	def         FloorDef
	job         string
	windows     map[int64]map[string]obs // sec → cam/track → last observation
	watermarkMS int64
	closedUpTo  int64 // last closed second (inclusive)
	LatenessS   int64
	Late        int // detections dropped because their window had closed
}

// NewFloorAgg creates an aggregator for one floor and job ("" = live).
func NewFloorAgg(def FloorDef, job string) *FloorAgg {
	return &FloorAgg{def: def, job: job, windows: map[int64]map[string]obs{}, closedUpTo: math.MinInt64, watermarkMS: math.MinInt64, LatenessS: DefaultLatenessS}
}

// SetDef replaces the floor's grid and zones after an edit. Open windows keep their raw
// observations, so every window closed from now on uses the new zones. REQ-016-8
func (f *FloorAgg) SetDef(def FloorDef) { f.def = def }

// Add ingests one batch. Each (camera, track) counts once per second, at its latest
// observation, and only if that latest observation is owned (ADR-006). Keeping unowned
// observations lets a later unowned frame cancel an earlier owned one, so a person whose
// projection jitters across an ownership border is not counted by both cameras. REQ-005-1 (r2)
func (f *FloorAgg) Add(b events.DetectionBatch) {
	sec := floorDiv(b.TS, 1000)
	if sec <= f.closedUpTo {
		for _, d := range b.Detections {
			if d.Owned {
				f.Late++
			}
		}
		return
	}
	if b.TS > f.watermarkMS {
		f.watermarkMS = b.TS
	}
	w, ok := f.windows[sec]
	if !ok {
		w = map[string]obs{}
		f.windows[sec] = w // empty windows still produce a frame (denominator for averages)
	}
	for _, d := range b.Detections {
		key := b.CameraID + "/" + strconv.FormatUint(d.TrackID, 10)
		if prev, seen := w[key]; seen && prev.ts > b.TS {
			continue // keep the latest observation
		}
		w[key] = obs{x: d.World[0], y: d.World[1], vx: d.Vel[0], vy: d.Vel[1], ts: b.TS, owned: d.Owned}
	}
}

// Advance closes every window whose end is at least LatenessS behind the watermark. REQ-005-2
func (f *FloorAgg) Advance() []Closed {
	if f.watermarkMS == math.MinInt64 {
		return nil
	}
	limit := floorDiv(f.watermarkMS, 1000) - f.LatenessS // windows with sec+1 <= wmSec-lateness+1
	return f.closeWhere(func(sec int64) bool { return sec+1 <= limit })
}

// FlushAll closes every open window (job end).
func (f *FloorAgg) FlushAll() []Closed { return f.closeWhere(func(int64) bool { return true }) }

// Open returns the number of open windows.
func (f *FloorAgg) Open() int { return len(f.windows) }

func (f *FloorAgg) closeWhere(pred func(int64) bool) []Closed {
	var secs []int64
	for s := range f.windows {
		if pred(s) {
			secs = append(secs, s)
		}
	}
	sort.Slice(secs, func(i, j int) bool { return secs[i] < secs[j] })
	out := make([]Closed, 0, len(secs))
	for _, s := range secs {
		out = append(out, f.build(s, f.windows[s]))
		delete(f.windows, s)
		if s > f.closedUpTo {
			f.closedUpTo = s
		}
	}
	return out
}

func (f *FloorAgg) build(sec int64, w map[string]obs) Closed {
	c := Closed{FloorID: f.def.FloorID, JobID: f.job, Sec: sec, Cells: map[CellKey]*CellAcc{}}
	counts := make([]int, len(f.def.Zones))
	for _, o := range w {
		if !o.owned {
			continue
		}
		c.Total++
		p := geo.Point{X: o.x, Y: o.y}
		if ix, iy, ok := f.def.Grid.CellOf(p); ok {
			k := CellKey{ix, iy}
			acc := c.Cells[k]
			if acc == nil {
				acc = &CellAcc{}
				c.Cells[k] = acc
			}
			acc.Count++
			acc.VX += o.vx
			acc.VY += o.vy
		}
		for i, z := range f.def.Zones {
			if z.Poly.Contains(p) {
				counts[i]++
			}
		}
	}
	c.Zones = make([]events.ZoneCount, len(f.def.Zones))
	for i, z := range f.def.Zones {
		c.Zones[i] = events.ZoneCount{ZoneID: z.ID, Name: z.Name, Count: counts[i], Capacity: z.Capacity}
	}
	return c
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
