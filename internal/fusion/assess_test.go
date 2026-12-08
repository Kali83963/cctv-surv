package fusion

import (
	"math"
	"testing"

	"campusvision/internal/geo"
)

func viewOf(id string, p geo.CameraPose, maxRange float64, walls []geo.Segment) CameraView {
	h := p.ImageToGround()
	fov := geo.FieldOfViewROI(h, p.ImageW, p.ImageH, nil, p.Position(), maxRange)
	return CameraView{ID: id, Pos: p.Position(), FOV: geo.MultiPolygon{fov}, MaxRange: maxRange, Walls: walls,
		H: h, ImageW: p.ImageW, ImageH: p.ImageH}
}

func detectorPx(t *testing.T, v CameraView, p geo.Point, input int) float64 {
	t.Helper()
	sc, ok := geo.NewScaler(v.H, v.ImageW, v.ImageH)
	if !ok {
		t.Fatal("scaler")
	}
	h, ok := sc.PersonHeightPx(p)
	if !ok {
		return 0
	}
	return h * float64(input) / float64(max(v.ImageW, v.ImageH))
}

// REQ-015-6, SPEC-015 D5: a far zoomed camera beats a near wide one; within 10% the nearer wins.
func TestOwnershipByDetail(t *testing.T) {
	grid := geo.NewGrid(0, 0, 40, 10, 0.5)
	wide := viewOf("wide", geo.CameraPose{X: 0, Y: 5, HeightM: 4, YawDeg: 0, TiltDeg: 15, HFOVDeg: 100, ImageW: 1280, ImageH: 720}, 40, nil)
	zoom := viewOf("zoom", geo.CameraPose{X: 40, Y: 5, HeightM: 4, YawDeg: 180, TiltDeg: 9, HFOVDeg: 20, ImageW: 1920, ImageH: 1080}, 40, nil)
	q := Assess(grid, []CameraView{wide, zoom}, 0)
	p := geo.Point{X: 15.25, Y: 5.25} // 15 m from wide, 25 m from zoom
	ix, iy, _ := grid.CellOf(p)
	c := q.Cells[grid.Index(ix, iy)]
	if q.Cameras[c.Owner] != "zoom" || c.Band != BandGood {
		t.Fatalf("at %v: owner %s band %v (%.0f px)", p, q.Cameras[c.Owner], c.Band, c.DetectorPx)
	}

	// Two cameras face each other; every cell seen by both follows the rule, and both
	// branches of it occur: the larger picture wins, and a tie goes to the nearer camera.
	a := viewOf("a", geo.CameraPose{X: 0, Y: 5, HeightM: 4, YawDeg: 0, TiltDeg: 12, HFOVDeg: 90, ImageW: 1280, ImageH: 720}, 40, nil)
	b := viewOf("b", geo.CameraPose{X: 30, Y: 5, HeightM: 4, YawDeg: 180, TiltDeg: 12, HFOVDeg: 70, ImageW: 1280, ImageH: 720}, 40, nil)
	grid = geo.NewGrid(0, 0, 30, 10, 0.25)
	q = Assess(grid, []CameraView{a, b}, 0)
	var farWins, nearTies int
	for iy := 0; iy < grid.NY; iy++ {
		for ix := 0; ix < grid.NX; ix++ {
			p := grid.Center(ix, iy)
			if !a.covers(p) || !b.covers(p) {
				continue
			}
			pa, pb := detectorPx(t, a, p, 640), detectorPx(t, b, p, 640)
			da, db := geo.Dist(p, a.Pos), geo.Dist(p, b.Pos)
			best, near := "a", "a"
			if pb > pa {
				best = "b"
			}
			if db < da {
				near = "b"
			}
			want := best
			if math.Min(pa, pb) >= 0.9*math.Max(pa, pb) {
				want = near
				if near != best {
					nearTies++
				}
			} else if best != near {
				farWins++
			}
			if got := q.Cameras[q.Cells[grid.Index(ix, iy)].Owner]; got != want {
				t.Fatalf("at %v: owner %s, want %s (a %.1f px %.1f m, b %.1f px %.1f m)", p, got, want, pa, da, pb, db)
			}
		}
	}
	if farWins == 0 || nearTies == 0 {
		t.Fatalf("test geometry: far wins %d, near ties %d", farWins, nearTies)
	}
}

// REQ-015-6, REQ-015-10: Build's mask is Assess's owners, at a non-default detector size; the
// detector height is the stream height scaled by input/longer side, and the band follows it.
func TestOwnershipMatchesQuality(t *testing.T) {
	grid := geo.NewGrid(0, 0, 40, 10, 0.5)
	views := []CameraView{
		viewOf("a", geo.CameraPose{X: 0, Y: 5, HeightM: 4, YawDeg: 0, TiltDeg: 12, HFOVDeg: 90, ImageW: 1280, ImageH: 720}, 30, nil),
		viewOf("b", geo.CameraPose{X: 40, Y: 5, HeightM: 4, YawDeg: 180, TiltDeg: 10, HFOVDeg: 60, ImageW: 1920, ImageH: 1080}, 30, nil),
	}
	q := Assess(grid, views, 416)
	o := Build(grid, views, 416)
	bands := map[Band]int{}
	for iy := 0; iy < grid.NY; iy++ {
		for ix := 0; ix < grid.NX; ix++ {
			p := grid.Center(ix, iy)
			c := q.Cells[grid.Index(ix, iy)]
			id, ok := o.Owner(p)
			if ok != (c.Owner >= 0) || (ok && id != q.Cameras[c.Owner]) {
				t.Fatalf("at %v: mask %q %v, quality owner %d", p, id, ok, c.Owner)
			}
			if !ok {
				if c.Band != BandNone {
					t.Fatalf("unowned cell with band %v", c.Band)
				}
				continue
			}
			v := views[c.Owner]
			want := float64(c.StreamPx) * 416 / float64(max(v.ImageW, v.ImageH))
			if math.Abs(float64(c.DetectorPx)-want) > 1e-3*want+1e-4 || c.Band != BandOf(float64(c.DetectorPx)) {
				t.Fatalf("at %v: %+v", p, c)
			}
			bands[c.Band]++
		}
	}
	if bands[BandGood] == 0 || bands[BandFair] == 0 || bands[BandPoor] == 0 {
		t.Fatalf("want all three bands, got %v", bands)
	}
	if q.DetectorInputPx != 416 || Assess(grid, views, 0).DetectorInputPx != DefaultDetectorInputPx {
		t.Fatal("detector input size")
	}
}

// REQ-015-6: a cell behind a wall belongs to no camera, even inside the raw footprint.
func TestNoOwnerBehindWall(t *testing.T) {
	grid := geo.NewGrid(0, 0, 20, 30, 0.5)
	wall := []geo.Segment{{A: geo.Point{X: 0, Y: 10}, B: geo.Point{X: 8, Y: 10}}, {A: geo.Point{X: 12, Y: 10}, B: geo.Point{X: 20, Y: 10}}}
	v := viewOf("a", geo.CameraPose{X: 10, Y: 1, HeightM: 4, YawDeg: 90, TiltDeg: 15, HFOVDeg: 90, ImageW: 1280, ImageH: 720}, 25, wall)
	q := Assess(grid, []CameraView{v}, 0)
	at := func(x, y float64) CellQuality {
		ix, iy, _ := grid.CellOf(geo.Point{X: x, Y: y})
		return q.Cells[grid.Index(ix, iy)]
	}
	if c := at(4.25, 15.25); c.Owner != -1 || c.Band != BandNone {
		t.Fatalf("behind the wall: %+v", c)
	}
	if c := at(10.25, 15.25); c.Owner != 0 { // through the door
		t.Fatalf("through the door: %+v", c)
	}
	if c := at(4.25, 8.25); c.Owner != 0 {
		t.Fatalf("in front of the wall: %+v", c)
	}
}
