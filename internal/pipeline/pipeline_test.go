package pipeline

import (
	"math"
	"sort"
	"testing"
	"time"

	"campusvision/internal/events"
	"campusvision/internal/geo"
	"campusvision/internal/seed"
	"campusvision/internal/sim"
	"campusvision/internal/track"
)

// demoSpec builds the demo floor from the same seed file the system loads (REQ-001-6).
func demoSpec(t *testing.T) FloorSpec {
	t.Helper()
	f, err := seed.Load("../../deploy/seed/demo-campus.json")
	if err != nil {
		t.Fatal(err)
	}
	fl := f.Buildings[0].Floors[0]
	spec := FloorSpec{SiteID: f.Site.ID, FloorID: fl.ID, Grid: fl.Grid(), Walls: fl.Segments()}
	for _, z := range fl.Zones {
		spec.Zones = append(spec.Zones, ZoneSpec{ID: z.ID, Name: z.Name, Kind: z.Kind, Capacity: z.Capacity, Poly: z.Poly()})
	}
	for _, c := range fl.Cameras {
		pose := c.Pose
		spec.Cameras = append(spec.Cameras, CameraSpec{
			ID: c.ID, H: pose.ImageToGround(), Pos: pose.Position(), MaxRange: c.MaxRangeM,
			ImageW: pose.ImageW, ImageH: pose.ImageH, Pose: &pose, Simulated: c.Simulated,
		})
	}
	return spec
}

var noon = time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)

// REQ-004-4: projected foot points land near the true (simulated) positions.
func TestProjectionMatchesTruth(t *testing.T) {
	f, err := NewSimFloor(demoSpec(t), 42, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	var errs []float64
	for i := 0; i < 50; i++ {
		ts := noon.Add(time.Duration(i) * 200 * time.Millisecond)
		batches, err := f.Tick(ts, 0.2, "")
		if err != nil {
			t.Fatal(err)
		}
		agents := f.World.Agents()
		for _, b := range batches {
			for _, d := range b.Detections {
				best := math.Inf(1)
				for _, a := range agents {
					best = math.Min(best, geo.Dist(a.Pos, geo.Point{X: d.World[0], Y: d.World[1]}))
				}
				errs = append(errs, best)
			}
		}
	}
	if len(errs) < 100 {
		t.Fatalf("too few detections: %d", len(errs))
	}
	sort.Float64s(errs)
	if med := errs[len(errs)/2]; med > 0.3 {
		t.Fatalf("median projection error %.2f m > 0.3 m", med)
	}
}

// REQ-004-7: accuracy gate. Per-frame count of owned confirmed tracks vs people in coverage.
func TestCountAccuracyGate(t *testing.T) {
	f, err := NewSimFloor(demoSpec(t), 7, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Cameras) != 6 {
		t.Fatalf("want 6 simulated cameras, got %d (skipped %v)", len(f.Cameras), f.Skipped)
	}
	const fps = 5
	var absErr, truthSum float64
	frames := 0
	for i := 0; i < (10+120)*fps; i++ {
		ts := noon.Add(time.Duration(i) * time.Second / fps)
		batches, err := f.Tick(ts, 1.0/fps, "")
		if err != nil {
			t.Fatal(err)
		}
		if i < 10*fps {
			continue // warm-up
		}
		est := 0
		for _, b := range batches {
			for _, d := range b.Detections {
				if d.Owned {
					est++
				}
			}
		}
		truth := f.TruthInCoverage()
		absErr += math.Abs(float64(est - truth))
		truthSum += float64(truth)
		frames++
	}
	mean := truthSum / float64(frames)
	rel := absErr / float64(frames) / mean
	t.Logf("mean people in coverage %.1f, count MAE %.2f (%.1f%%)", mean, absErr/float64(frames), rel*100)
	if mean < 10 {
		t.Fatalf("scenario too empty to be meaningful: %.1f", mean)
	}
	if rel > 0.15 {
		t.Fatalf("count MAE %.1f%% exceeds 15%% gate", rel*100)
	}
}

// REQ-004-8: published values carry physical precision only.
func TestEventPrecision(t *testing.T) {
	f, err := NewSimFloor(demoSpec(t), 3, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	isMult := func(v, step float64) bool { return math.Abs(v/step-math.Round(v/step)) < 1e-6 }
	n := 0
	for i := 0; i < 20; i++ {
		batches, _ := f.Tick(noon.Add(time.Duration(i)*200*time.Millisecond), 0.2, "")
		for _, b := range batches {
			for _, d := range b.Detections {
				n++
				for _, v := range append(d.BBox[:], d.Foot[:]...) {
					if !isMult(v, 0.1) {
						t.Fatalf("pixel value %v not rounded to 0.1", v)
					}
				}
				for _, v := range append(d.World[:], d.Vel[:]...) {
					if !isMult(v, 0.001) {
						t.Fatalf("metric value %v not rounded to 1 mm", v)
					}
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no detections")
	}
}

// REQ-009-7: an ingest-only (non-simulated, no detector yet) camera owns no cells, and the
// detecting cameras keep exactly the cells they owned without it.
func TestIngestOnlyCameraOwnsNothing(t *testing.T) {
	spec := demoSpec(t)
	base, err := NewSimFloor(spec, 1, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	real := spec.Cameras[0] // same pose and FOV as a detecting camera, so it would win ties
	real.ID, real.Simulated = "cam-real", false
	spec.Cameras = append([]CameraSpec{real}, spec.Cameras...)
	f, err := NewSimFloor(spec, 1, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	cells := f.Own.CoveredCells()
	if cells["cam-real"] != 0 {
		t.Fatalf("ingest-only camera owns %d cells", cells["cam-real"])
	}
	for id, n := range base.Own.CoveredCells() {
		if cells[id] != n {
			t.Fatalf("camera %s owns %d cells, want %d", id, cells[id], n)
		}
	}
	if len(f.Skipped) != 1 || f.Skipped[0] != "cam-real" {
		t.Fatalf("skipped %v", f.Skipped)
	}
}

// REQ-010-3: a real camera with a detector owns cells like a simulated one, gets an Observe
// pipeline, and projects pushed detections onto the floor.
func TestRealDetectorCameraObserves(t *testing.T) {
	spec := demoSpec(t)
	real := spec.Cameras[0]
	real.ID, real.Simulated, real.RealDetector = "cam-real", false, true
	spec.Cameras = append([]CameraSpec{real}, spec.Cameras...) // first, so it wins ties with its twin
	f, err := NewSimFloor(spec, 1, 1, sim.DefaultNoise())
	if err != nil {
		t.Fatal(err)
	}
	cam := f.Real["cam-real"]
	if cam == nil || f.Own.CoveredCells()["cam-real"] == 0 {
		t.Fatalf("real detecting camera has no pipeline or owns no cells: %v", f.Own.CoveredCells())
	}
	// A person standing 6 m in front of the camera: project a floor point into the image and back.
	pose := *real.Pose
	img := pose.GroundToImage()
	ground := pose.Position()
	target := geo.Point{X: ground.X + 6*math.Cos(pose.YawDeg*math.Pi/180), Y: ground.Y + 6*math.Sin(pose.YawDeg*math.Pi/180)}
	foot, ok := img.Project(target.X, target.Y)
	if !ok {
		t.Fatal("target not in front of camera")
	}
	det := track.Detection{Box: track.Box{X1: foot.X - 20, Y1: foot.Y - 120, X2: foot.X + 20, Y2: foot.Y}, Conf: 0.9}
	var out []events.Detection
	for i := 0; i < 3; i++ { // tracker confirms after a few frames
		out = cam.Observe(noon.Add(time.Duration(i)*200*time.Millisecond), []track.Detection{det})
	}
	if len(out) != 1 {
		t.Fatalf("got %d detections", len(out))
	}
	if d := geo.Dist(geo.Point{X: out[0].World[0], Y: out[0].World[1]}, target); d > 0.01 {
		t.Fatalf("projected %.3f m from the target", d)
	}
}

// REQ-012-3: detections whose foot point is outside the ROI are dropped before tracking.
func TestROIFiltersDetections(t *testing.T) {
	cam := NewCamera("c", geo.Identity(), nil, nil)
	cam.ROI = geo.Polygon{{X: 0, Y: 300}, {X: 640, Y: 300}, {X: 640, Y: 480}, {X: 0, Y: 480}} // bottom band
	in := track.Detection{Box: track.Box{X1: 100, Y1: 300, X2: 140, Y2: 400}, Conf: 0.9}      // foot (120, 400)
	out := track.Detection{Box: track.Box{X1: 300, Y1: 100, X2: 340, Y2: 200}, Conf: 0.9}     // foot (320, 200)
	var got []events.Detection
	for i := 0; i < 3; i++ {
		got = cam.Observe(noon.Add(time.Duration(i)*200*time.Millisecond), []track.Detection{in, out})
	}
	if len(got) != 1 || got[0].Foot != [2]float64{120, 400} {
		t.Fatalf("got %+v, want only the detection inside the ROI", got)
	}
	cam.ROI = nil
	for i := 3; i < 6; i++ {
		got = cam.Observe(noon.Add(time.Duration(i)*200*time.Millisecond), []track.Detection{in, out})
	}
	if len(got) != 2 {
		t.Fatalf("without an ROI got %d detections, want 2", len(got))
	}
}
