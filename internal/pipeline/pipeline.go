// Package pipeline is the per-camera perception chain of the vision worker (SPEC-004):
// Detector → Tracker → foot point → homography → velocity → ownership → event.
package pipeline

import (
	"fmt"
	"math"
	"time"

	"campusvision/internal/events"
	"campusvision/internal/fusion"
	"campusvision/internal/geo"
	"campusvision/internal/sim"
	"campusvision/internal/track"
)

// Detector produces person detections for the frame at ts. REQ-004-1
// M0: sim.Camera. M1: a decoder + Triton implementation.
type Detector interface {
	Detect(ts time.Time) ([]track.Detection, error)
}

type lastPos struct {
	p  geo.Point
	v  geo.Point
	ts time.Time
}

// Camera runs the perception chain for one camera.
type Camera struct {
	ID      string
	H       geo.Homography // image → floor
	det     Detector
	tracker *track.Tracker
	own     *fusion.Ownership
	last    map[uint64]lastPos
}

// NewCamera wires a camera pipeline.
func NewCamera(id string, h geo.Homography, det Detector, own *fusion.Ownership) *Camera {
	return &Camera{ID: id, H: h, det: det, tracker: track.New(track.DefaultConfig()), own: own, last: map[uint64]lastPos{}}
}

// Process runs one frame. REQ-004-3, REQ-004-4, REQ-004-5
func (c *Camera) Process(ts time.Time) ([]events.Detection, error) {
	dets, err := c.det.Detect(ts)
	if err != nil {
		return nil, err
	}
	tracks := c.tracker.Update(dets)
	out := make([]events.Detection, 0, len(tracks))
	for _, t := range tracks {
		fx, fy := t.Box.FootPoint()
		w, ok := c.H.Project(fx, fy)
		if !ok {
			continue
		}
		var vel geo.Point
		if lp, seen := c.last[t.ID]; seen {
			if dt := ts.Sub(lp.ts).Seconds(); dt > 0 {
				inst := geo.Point{X: (w.X - lp.p.X) / dt, Y: (w.Y - lp.p.Y) / dt}
				vel = geo.Point{X: 0.7*lp.v.X + 0.3*inst.X, Y: 0.7*lp.v.Y + 0.3*inst.Y}
			}
		}
		c.last[t.ID] = lastPos{p: w, v: vel, ts: ts}
		out = append(out, events.Detection{
			TrackID: t.ID,
			BBox:    [4]float64{px(t.Box.X1), px(t.Box.Y1), px(t.Box.X2), px(t.Box.Y2)},
			Conf:    round(t.Conf, 1000),
			Foot:    [2]float64{px(fx), px(fy)},
			World:   [2]float64{mm(w.X), mm(w.Y)},
			Vel:     [2]float64{mm(vel.X), mm(vel.Y)},
			Owned:   c.own != nil && c.own.Owns(c.ID, w),
		})
	}
	// Forget tracks not seen for 10 s.
	for id, lp := range c.last {
		if ts.Sub(lp.ts) > 10*time.Second {
			delete(c.last, id)
		}
	}
	return out, nil
}

// Event precision (REQ-004-8): rounding keeps JSON compact without losing physical meaning.
func round(v, scale float64) float64 { return math.Round(v*scale) / scale }
func px(v float64) float64           { return round(v, 10) }   // 0.1 px
func mm(v float64) float64           { return round(v, 1000) } // 1 mm (or 1 mm/s)

// CameraSpec describes a camera for building a floor.
type CameraSpec struct {
	ID        string
	H         geo.Homography
	Pos       geo.Point
	FOV       geo.MultiPolygon // empty → computed from H
	MaxRange  float64
	ImageW    int
	ImageH    int
	Pose      *geo.CameraPose
	Simulated bool
}

// ZoneSpec describes a zone.
type ZoneSpec struct {
	ID, Name, Kind string
	Capacity       int
	Poly           geo.Polygon
}

// FloorSpec is everything needed to run a floor.
type FloorSpec struct {
	SiteID, FloorID string
	Grid            geo.Grid
	Zones           []ZoneSpec
	Cameras         []CameraSpec
}

// Floor runs all cameras of one floor against one simulated world.
type Floor struct {
	SiteID, FloorID string
	World           *sim.World
	Cameras         []*Camera
	Own             *fusion.Ownership
	Skipped         []string // cameras without a usable detector
}

// BuildOwnership computes the ownership mask for a floor's cameras.
func BuildOwnership(spec FloorSpec) *fusion.Ownership {
	var views []fusion.CameraView
	for _, c := range spec.Cameras {
		fov := c.FOV
		if len(fov) == 0 && c.ImageW > 0 {
			if p := geo.FieldOfView(c.H, c.ImageW, c.ImageH, c.Pos, c.MaxRange); p != nil {
				fov = geo.MultiPolygon{p}
			}
		}
		views = append(views, fusion.CameraView{ID: c.ID, Pos: c.Pos, FOV: fov, MaxRange: c.MaxRange})
	}
	return fusion.Build(spec.Grid, views)
}

// NewSimFloor builds a floor whose simulated cameras observe a simulated world.
// scale multiplies the daily population curve.
func NewSimFloor(spec FloorSpec, seed int64, scale float64, noise sim.Noise) (*Floor, error) {
	if len(spec.Zones) == 0 {
		return nil, fmt.Errorf("floor %s has no zones to simulate", spec.FloorID)
	}
	var zones []sim.ZoneProfile
	var entrances []geo.Point
	for _, z := range spec.Zones {
		zones = append(zones, sim.ProfileForKind(z.Name, z.Kind, z.Poly, z.Capacity))
		if z.Kind == "entrance" {
			entrances = append(entrances, z.Poly.Centroid())
		}
	}
	f := &Floor{SiteID: spec.SiteID, FloorID: spec.FloorID, World: sim.NewWorld(seed, zones, entrances, scale)}
	// Only cameras that produce detections may own cells: otherwise an ingest-only camera
	// would take cells from a detecting one and those people would never be counted. REQ-009-7
	detecting := spec
	detecting.Cameras = nil
	for _, c := range spec.Cameras {
		if c.Simulated && c.Pose != nil {
			detecting.Cameras = append(detecting.Cameras, c)
		} else {
			f.Skipped = append(f.Skipped, c.ID)
		}
	}
	f.Own = BuildOwnership(detecting)
	for i, c := range spec.Cameras {
		if !c.Simulated || c.Pose == nil {
			continue
		}
		det := sim.NewCamera(*c.Pose, f.World, noise, seed+int64(i)+1)
		f.Cameras = append(f.Cameras, NewCamera(c.ID, c.H, det, f.Own))
	}
	return f, nil
}

// Tick advances the world by dt and runs every camera at ts. REQ-004-6
func (f *Floor) Tick(ts time.Time, dt float64, jobID string) ([]events.DetectionBatch, error) {
	if f.World != nil {
		f.World.Step(ts, dt)
	}
	out := make([]events.DetectionBatch, 0, len(f.Cameras))
	for _, c := range f.Cameras {
		dets, err := c.Process(ts)
		if err != nil {
			return nil, fmt.Errorf("camera %s: %w", c.ID, err)
		}
		out = append(out, events.DetectionBatch{
			V: events.SchemaVersion, SiteID: f.SiteID, FloorID: f.FloorID, CameraID: c.ID,
			TS: ts.UnixMilli(), JobID: jobID, Detections: dets,
		})
	}
	return out, nil
}

// TruthInCoverage counts simulated people standing in a covered (owned) cell.
func (f *Floor) TruthInCoverage() int {
	n := 0
	for _, a := range f.World.Agents() {
		if _, ok := f.Own.Owner(a.Pos); ok {
			n++
		}
	}
	return n
}
