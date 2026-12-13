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

// Detector produces person detections for the frame at ts (pull model). REQ-004-1
// Simulated cameras implement it (sim.Camera). Real cameras push detections from the
// decoder + inference server through Camera.Observe instead (SPEC-010 REQ-010-3).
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
	ROI     geo.Polygon    // image pixels; empty = whole image (REQ-012-3)
	det     Detector
	tracker *track.Tracker
	own     *fusion.Ownership
	last    map[uint64]lastPos
}

// NewCamera wires a camera pipeline.
func NewCamera(id string, h geo.Homography, det Detector, own *fusion.Ownership) *Camera {
	return &Camera{ID: id, H: h, det: det, tracker: track.New(track.DefaultConfig()), own: own, last: map[uint64]lastPos{}}
}

// Process pulls detections from the camera's Detector and runs the chain. REQ-004-3/4/5
func (c *Camera) Process(ts time.Time) ([]events.Detection, error) {
	if c.det == nil {
		return nil, fmt.Errorf("camera %s has no pull detector (use Observe)", c.ID)
	}
	dets, err := c.det.Detect(ts)
	if err != nil {
		return nil, err
	}
	return c.Observe(ts, dets), nil
}

// Observe runs tracking, projection, velocity and ownership on detections for the frame at
// ts. Real cameras call it with inference results. Not safe for concurrent use per camera.
// REQ-004-3/4/5, REQ-010-3
func (c *Camera) Observe(ts time.Time, dets []track.Detection) []events.Detection {
	if len(c.ROI) >= 3 { // outside the region of interest: never tracked (REQ-012-3)
		kept := dets[:0:0]
		for _, d := range dets {
			if fx, fy := d.Box.FootPoint(); c.ROI.Contains(geo.Point{X: fx, Y: fy}) {
				kept = append(kept, d)
			}
		}
		dets = kept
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
	return out
}

// Batch wraps a camera's detections as an event. REQ-004-2
func Batch(siteID, floorID, cameraID string, ts time.Time, jobID string, dets []events.Detection) events.DetectionBatch {
	return events.DetectionBatch{V: events.SchemaVersion, SiteID: siteID, FloorID: floorID, CameraID: cameraID,
		TS: ts.UnixMilli(), JobID: jobID, Detections: dets}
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
	ROI       geo.Polygon // image pixels; empty = whole image (REQ-012-3)
	// RealDetector marks a non-simulated camera whose stream is decoded and run through the
	// inference server (SPEC-010). Such cameras own cells and get a Floor.Real pipeline.
	RealDetector bool
}

func (c CameraSpec) detects() bool {
	return (c.Simulated && c.Pose != nil) || (!c.Simulated && c.RealDetector)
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
	TenantID        string // stamped on every batch (SPEC-017 REQ-017-9)
	Grid            geo.Grid
	Zones           []ZoneSpec
	Cameras         []CameraSpec
	Walls           []geo.Segment // block simulated cameras' and owners' line of sight (SPEC-015)
	// DetectorInputPx is the detector's input size, for ownership by image detail; 0 means
	// fusion.DefaultDetectorInputPx. REQ-015-10
	DetectorInputPx int
}

// Floor runs all cameras of one floor against one simulated world.
type Floor struct {
	SiteID, FloorID string
	TenantID        string
	World           *sim.World
	Cameras         []*Camera          // simulated, driven by Tick
	Real            map[string]*Camera // real cameras with a detector, driven by Observe
	Own             *fusion.Ownership
	Skipped         []string // cameras without a usable detector
}

// BuildOwnership computes the ownership mask for a floor's cameras.
func BuildOwnership(spec FloorSpec) *fusion.Ownership {
	var views []fusion.CameraView
	for _, c := range spec.Cameras {
		fov := c.FOV
		if len(fov) == 0 && c.ImageW > 0 {
			if p := geo.FieldOfViewROI(c.H, c.ImageW, c.ImageH, c.ROI, c.Pos, c.MaxRange); p != nil {
				fov = geo.MultiPolygon{p}
			}
		}
		views = append(views, fusion.CameraView{ID: c.ID, Pos: c.Pos, FOV: fov, MaxRange: c.MaxRange, Walls: spec.Walls,
			H: c.H, ImageW: c.ImageW, ImageH: c.ImageH})
	}
	return fusion.Build(spec.Grid, views, spec.DetectorInputPx)
}

// NewSimFloor builds a floor whose simulated cameras observe a simulated world, and whose real
// detecting cameras get pipelines that share the same ownership mask.
// scale multiplies the daily population curve. A floor without zones has no simulated world.
func NewSimFloor(spec FloorSpec, seed int64, scale float64, noise sim.Noise) (*Floor, error) {
	var zones []sim.ZoneProfile
	var entrances []geo.Point
	for _, z := range spec.Zones {
		zones = append(zones, sim.ProfileForKind(z.Name, z.Kind, z.Poly, z.Capacity))
		if z.Kind == "entrance" {
			entrances = append(entrances, z.Poly.Centroid())
		}
	}
	f := &Floor{SiteID: spec.SiteID, FloorID: spec.FloorID, TenantID: spec.TenantID, Real: map[string]*Camera{}}
	if len(zones) > 0 {
		f.World = sim.NewWorld(seed, zones, entrances, scale)
	}
	// Only cameras that produce detections may own cells: otherwise an ingest-only camera
	// would take cells from a detecting one and those people would never be counted. REQ-009-7
	detecting := spec
	detecting.Cameras = nil
	for _, c := range spec.Cameras {
		if c.detects() && (!c.Simulated || f.World != nil) {
			detecting.Cameras = append(detecting.Cameras, c)
		} else {
			f.Skipped = append(f.Skipped, c.ID)
		}
	}
	f.Own = BuildOwnership(detecting)
	for i, c := range spec.Cameras {
		switch {
		case !c.detects():
		case c.Simulated && f.World != nil:
			det := sim.NewCamera(*c.Pose, f.World, noise, seed+int64(i)+1)
			det.Walls = spec.Walls
			cam := NewCamera(c.ID, c.H, det, f.Own)
			cam.ROI = c.ROI
			f.Cameras = append(f.Cameras, cam)
		case !c.Simulated:
			cam := NewCamera(c.ID, c.H, nil, f.Own)
			cam.ROI = c.ROI
			f.Real[c.ID] = cam
		}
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
		b := Batch(f.SiteID, f.FloorID, c.ID, ts, jobID, dets)
		b.TenantID = f.TenantID
		out = append(out, b)
	}
	return out, nil
}

// TruthInCoverage counts simulated people standing in a covered (owned) cell.
func (f *Floor) TruthInCoverage() int {
	if f.World == nil {
		return 0
	}
	n := 0
	for _, a := range f.World.Agents() {
		if _, ok := f.Own.Owner(a.Pos); ok {
			n++
		}
	}
	return n
}
