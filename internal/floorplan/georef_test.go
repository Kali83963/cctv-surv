package floorplan

import (
	"errors"
	"math"
	"testing"
)

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

// REQ-016-3: two clicks on a y-down image fix a similarity exactly; more points are fitted by
// least squares; the transform maps the image into the y-up floor frame without mirroring it.
func TestSimilarityFit(t *testing.T) {
	// A 2000×1000 px plan at 50 px per metre, origin at the image's bottom-left, y down.
	toFloor := func(p Point) Point { return Point{p.X / 50, (1000 - p.Y) / 50} }
	src := []Point{{100, 900}, {1900, 100}, {1000, 500}, {300, 300}}
	var pts []ControlPoint
	for _, s := range src {
		pts = append(pts, ControlPoint{Source: s, Floor: toFloor(s)})
	}
	f, err := FitPoints(Similarity, pts[:2], true)
	if err != nil {
		t.Fatal(err)
	}
	if f.RMSErrorM > 1e-9 || f.WithoutRMSM != nil {
		t.Fatalf("2 points: %+v", f)
	}
	for _, s := range src {
		if q, want := f.Transform.Apply(s), toFloor(s); !near(q.X, want.X, 1e-9) || !near(q.Y, want.Y, 1e-9) {
			t.Fatalf("%v → %v, want %v", s, q, want)
		}
	}
	// Rotated by 30° and shifted: still exact, with 4 points and leave-one-out errors of 0.
	rot := func(p Point) Point {
		c, s := math.Cos(math.Pi/6), math.Sin(math.Pi/6)
		q := toFloor(p)
		return Point{c*q.X - s*q.Y + 5, s*q.X + c*q.Y - 3}
	}
	for i := range pts {
		pts[i].Floor = rot(pts[i].Source)
	}
	f, err = FitPoints(Similarity, pts, true)
	if err != nil || f.RMSErrorM > 1e-9 || len(f.WithoutRMSM) != 4 || len(f.ErrorsM) != 4 {
		t.Fatalf("rotated: %+v %v", f, err)
	}
}

// REQ-016-3: an affine fit recovers unequal x and y scales (a stretched scan); a similarity cannot.
func TestAffineFit(t *testing.T) {
	toFloor := func(p Point) Point { return Point{p.X * 0.02, p.Y * 0.025} }
	var pts []ControlPoint
	for _, s := range []Point{{0, 0}, {1000, 0}, {0, 800}, {1000, 800}} {
		pts = append(pts, ControlPoint{Source: s, Floor: toFloor(s)})
	}
	f, err := FitPoints(Affine, pts, false)
	if err != nil || f.RMSErrorM > 1e-9 {
		t.Fatalf("affine: %+v %v", f, err)
	}
	if q := f.Transform.Apply(Point{500, 400}); !near(q.X, 10, 1e-9) || !near(q.Y, 10, 1e-9) {
		t.Fatalf("midpoint %v", q)
	}
	s, _ := FitPoints(Similarity, pts, false)
	if s.RMSErrorM < 0.5 {
		t.Fatalf("similarity fitted a stretched plan: rms %.3f", s.RMSErrorM)
	}
}

// REQ-016-3: one wrong point stands out: leaving it out makes the others fit.
func TestOutlierPoint(t *testing.T) {
	var pts []ControlPoint
	for _, s := range []Point{{0, 0}, {100, 0}, {100, 100}, {0, 100}, {50, 20}} {
		pts = append(pts, ControlPoint{Source: s, Floor: Point{s.X / 10, s.Y / 10}})
	}
	pts[2].Floor.X += 3 // mis-clicked by 3 m
	f, err := FitPoints(Similarity, pts, false)
	if err != nil {
		t.Fatal(err)
	}
	best := 0
	for i, v := range f.WithoutRMSM {
		if v < f.WithoutRMSM[best] {
			best = i
		}
	}
	if best != 2 || f.WithoutRMSM[2] > 1e-9 || f.RMSErrorM < 0.5 {
		t.Fatalf("outlier not identified: %+v", f)
	}
}

// REQ-016-3: too few, coincident or collinear points are refused.
func TestDegenerate(t *testing.T) {
	p := func(x, y, fx, fy float64) ControlPoint { return ControlPoint{Point{x, y}, Point{fx, fy}} }
	cases := []struct {
		kind Kind
		pts  []ControlPoint
	}{
		{Similarity, []ControlPoint{p(0, 0, 0, 0)}},
		{Similarity, []ControlPoint{p(5, 5, 0, 0), p(5, 5, 1, 1)}},
		{Similarity, []ControlPoint{p(0, 0, 1, 1), p(10, 0, 1, 1)}}, // floor points coincide: scale 0
		{Affine, []ControlPoint{p(0, 0, 0, 0), p(1, 1, 1, 1)}},
		{Affine, []ControlPoint{p(0, 0, 0, 0), p(1, 1, 1, 1), p(2, 2, 2, 2)}},
		{"projective", []ControlPoint{p(0, 0, 0, 0), p(1, 1, 1, 1), p(2, 0, 2, 0)}},
		{Similarity, []ControlPoint{p(math.NaN(), 0, 0, 0), p(1, 1, 1, 1)}},
	}
	for i, c := range cases {
		if _, err := FitPoints(c.kind, c.pts, false); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: %v", i, err)
		}
	}
}
