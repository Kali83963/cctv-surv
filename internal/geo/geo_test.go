package geo

import (
	"math"
	"math/rand"
	"testing"
)

func testPose() CameraPose {
	return CameraPose{X: 2, Y: 3, HeightM: 4, YawDeg: 30, TiltDeg: 25, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
}

// REQ-002-1
func TestHomographyInverseRoundTrip(t *testing.T) {
	h := testPose().ImageToGround()
	inv, err := h.Inverse()
	if err != nil {
		t.Fatal(err)
	}
	for _, px := range []Point{{640, 700}, {100, 500}, {1200, 650}} {
		w, ok := h.Project(px.X, px.Y)
		if !ok {
			t.Fatalf("pixel %v did not project", px)
		}
		back, _ := inv.Project(w.X, w.Y)
		if Dist(back, px) > 1e-6 {
			t.Fatalf("round trip %v -> %v", px, back)
		}
	}
	if _, ok := (Homography{1, 0, 0, 0, 1, 0, 1, 0, -5}).Project(5, 0); ok {
		t.Fatal("expected ok=false at infinity")
	}
}

// REQ-002-4
func TestCameraPoseRoundTrip(t *testing.T) {
	c := testPose()
	h := c.ImageToGround()
	for _, w := range []Point{{8, 8}, {6, 10}, {12, 4}} {
		px, ok := c.WorldToImage(w.X, w.Y, 0)
		if !ok {
			t.Fatalf("world %v behind camera", w)
		}
		back, ok := h.Project(px.X, px.Y)
		if !ok || Dist(back, w) > 1e-6 {
			t.Fatalf("round trip %v -> %v -> %v", w, px, back)
		}
	}
	if _, ok := c.WorldToImage(-10, -10, 0); ok {
		t.Fatal("point behind the camera should not project")
	}
}

func pairsFrom(h Homography, pxs []Point) []Correspondence {
	var out []Correspondence
	for _, p := range pxs {
		w, _ := h.Project(p.X, p.Y)
		out = append(out, Correspondence{Image: p, World: w})
	}
	return out
}

// REQ-002-2
func TestFitHomographyExact(t *testing.T) {
	h := testPose().ImageToGround()
	pairs := pairsFrom(h, []Point{{100, 700}, {1180, 690}, {900, 420}, {300, 430}, {640, 550}})
	fit, err := FitHomography(pairs)
	if err != nil {
		t.Fatal(err)
	}
	if _, rms := ReprojectionErrors(fit, pairs); rms > 1e-6 {
		t.Fatalf("rms %g", rms)
	}
	// Generalises to unseen pixels.
	a, _ := h.Project(800, 600)
	b, _ := fit.Project(800, 600)
	if Dist(a, b) > 1e-5 {
		t.Fatalf("unseen pixel mismatch %v vs %v", a, b)
	}
}

// REQ-002-2, REQ-002-3
func TestFitHomographyNoisy(t *testing.T) {
	h := testPose().ImageToGround()
	rng := rand.New(rand.NewSource(1))
	var pxs []Point
	for i := 0; i < 12; i++ {
		pxs = append(pxs, Point{50 + rng.Float64()*1180, 400 + rng.Float64()*310})
	}
	pairs := pairsFrom(h, pxs)
	for i := range pairs {
		pairs[i].World.X += rng.NormFloat64() * 0.05
		pairs[i].World.Y += rng.NormFloat64() * 0.05
	}
	fit, err := FitHomography(pairs)
	if err != nil {
		t.Fatal(err)
	}
	errs, rms := ReprojectionErrors(fit, pairs)
	if len(errs) != len(pairs) || rms > 0.15 || rms == 0 {
		t.Fatalf("unexpected rms %g", rms)
	}
}

// REQ-002-2
func TestFitHomographyDegenerate(t *testing.T) {
	if _, err := FitHomography([]Correspondence{{}, {}, {}}); err == nil {
		t.Fatal("expected error for <4 points")
	}
	line := []Correspondence{
		{Image: Point{0, 0}, World: Point{0, 0}}, {Image: Point{1, 1}, World: Point{1, 0}},
		{Image: Point{2, 2}, World: Point{2, 1}}, {Image: Point{3, 3}, World: Point{0, 3}},
	}
	if _, err := FitHomography(line); err == nil {
		t.Fatal("expected error for collinear image points")
	}
}

// REQ-002-5
func TestFieldOfViewInFrontOfCamera(t *testing.T) {
	c := testPose()
	fov := FieldOfView(c.ImageToGround(), c.ImageW, c.ImageH, c.Position(), 20)
	if len(fov) < 3 {
		t.Fatal("empty FOV")
	}
	// The point where the optical axis meets the floor is inside the footprint.
	d := c.HeightM / math.Tan(c.TiltDeg*math.Pi/180)
	yaw := c.YawDeg * math.Pi / 180
	axis := Point{c.X + d*math.Cos(yaw), c.Y + d*math.Sin(yaw)}
	if !fov.Contains(axis) {
		t.Fatalf("axis point %v not in FOV", axis)
	}
	behind := Point{c.X - 3*math.Cos(yaw), c.Y - 3*math.Sin(yaw)}
	if fov.Contains(behind) {
		t.Fatal("point behind camera is inside FOV")
	}
	for _, p := range fov {
		if Dist(p, c.Position()) > 60+1e-6 {
			t.Fatalf("vertex %v beyond 3*maxRange", p)
		}
	}
}

// REQ-012-3: an ROI shrinks the footprint to the projection of that image region, and an
// ROI that sees no ground has no footprint.
func TestFieldOfViewROI(t *testing.T) {
	c := testPose()
	h := c.ImageToGround()
	W, H := float64(c.ImageW-1), float64(c.ImageH-1)
	full := FieldOfView(h, c.ImageW, c.ImageH, c.Position(), 20)
	low := Polygon{{0, 0.7 * H}, {W, 0.7 * H}, {W, H}, {0, H}} // bottom 30% of the image
	part := FieldOfViewROI(h, c.ImageW, c.ImageH, low, c.Position(), 20)
	if len(part) < 3 || part.Area() >= full.Area() {
		t.Fatalf("ROI footprint area %.1f, full %.1f", part.Area(), full.Area())
	}
	inside, _ := h.Project(W/2, 0.9*H)
	if !part.Contains(inside) {
		t.Fatalf("ground point of an ROI pixel %v not in ROI footprint", inside)
	}
	above, _ := h.Project(W/2, 0.3*H)
	if part.Contains(above) || !full.Contains(above) {
		t.Fatalf("ground point of a pixel outside the ROI %v: in ROI footprint %v, in full %v", above, part.Contains(above), full.Contains(above))
	}
	// A shallow camera sees sky in its top rows: an ROI there has no ground footprint.
	sky := CameraPose{X: 0, Y: 0, HeightM: 3, YawDeg: 0, TiltDeg: 10, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
	band := Polygon{{0, 0}, {1279, 0}, {1279, 60}, {0, 60}}
	if fov := FieldOfViewROI(sky.ImageToGround(), 1280, 720, band, sky.Position(), 20); fov != nil {
		t.Fatalf("ROI above the horizon has footprint %v", fov)
	}
}

// REQ-002-6
func TestGrid(t *testing.T) {
	g := NewGrid(0, 0, 10, 5, 0.5)
	if g.NX != 20 || g.NY != 10 {
		t.Fatalf("dims %d x %d", g.NX, g.NY)
	}
	ix, iy, ok := g.CellOf(Point{1.2, 0.7})
	if !ok || ix != 2 || iy != 1 {
		t.Fatalf("cell %d,%d", ix, iy)
	}
	if c := g.Center(2, 1); c != (Point{1.25, 0.75}) {
		t.Fatalf("center %v", c)
	}
	if _, _, ok := g.CellOf(Point{10.1, 1}); ok {
		t.Fatal("outside point accepted")
	}
	if _, _, ok := g.CellOf(Point{-0.1, 1}); ok {
		t.Fatal("negative point accepted")
	}
}

// REQ-002-7
func TestPolygonOps(t *testing.T) {
	sq := Polygon{{0, 0}, {4, 0}, {4, 2}, {0, 2}}
	if sq.Area() != 8 {
		t.Fatalf("area %g", sq.Area())
	}
	if c := sq.Centroid(); Dist(c, Point{2, 1}) > 1e-9 {
		t.Fatalf("centroid %v", c)
	}
	if !sq.Contains(Point{1, 1}) || sq.Contains(Point{5, 1}) {
		t.Fatal("contains")
	}
	if got := sq.WKT(); got != "POLYGON((0.0000 0.0000,4.0000 0.0000,4.0000 2.0000,0.0000 2.0000,0.0000 0.0000))" {
		t.Fatalf("wkt %s", got)
	}
}

// REQ-002-7
func TestParseGeoJSON(t *testing.T) {
	m, err := ParseGeoJSON([]byte(`{"type":"MultiPolygon","coordinates":[[[[0,0],[2,0],[2,2],[0,2],[0,0]]],[[[5,5],[6,5],[6,6],[5,5]]]]}`))
	if err != nil || len(m) != 2 || len(m[0]) != 4 {
		t.Fatalf("parse: %v %v", m, err)
	}
	if !m.Contains(Point{1, 1}) || m.Contains(Point{3, 3}) {
		t.Fatal("contains")
	}
	p, err := ParseGeoJSON([]byte(`{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]]}`))
	if err != nil || len(p) != 1 {
		t.Fatal(err)
	}
	if _, err := ParseGeoJSON([]byte(`{"type":"Point","coordinates":[1,2]}`)); err == nil {
		t.Fatal("expected error")
	}
}
