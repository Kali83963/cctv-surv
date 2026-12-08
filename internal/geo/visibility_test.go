package geo

import (
	"math"
	"testing"
)

// A 10×10 room (0..10, 0..10) with a door 4..6 in its top wall (y=10), seen from (5, 2).
func roomWalls() []Segment {
	return []Segment{
		{Point{0, 0}, Point{10, 0}}, {Point{10, 0}, Point{10, 10}}, {Point{0, 0}, Point{0, 10}},
		{Point{0, 10}, Point{4, 10}}, {Point{6, 10}, Point{10, 10}},
	}
}

// REQ-015-1: the room is visible, the space behind its walls only through the door.
func TestVisibilityRoom(t *testing.T) {
	vis := Visibility(Point{5, 2}, roomWalls(), 30)
	for _, c := range []struct {
		p    Point
		want bool
	}{
		{Point{1, 1}, true}, {Point{9, 9}, true}, {Point{5, 9.9}, true},
		{Point{5, 14}, true},  // straight through the door
		{Point{2, 14}, false}, // behind the wall left of the door
		{Point{12, 5}, false}, // behind the right wall
		{Point{-3, 5}, false}, // behind the left wall
		{Point{5, 33}, false}, // beyond the radius
	} {
		if got := vis.Contains(c.p); got != c.want {
			t.Errorf("%v: visible=%v, want %v", c.p, got, c.want)
		}
		if blocked := Blocked(Point{5, 2}, c.p, roomWalls()); c.p.Y < 30 && blocked == c.want {
			t.Errorf("%v: Blocked=%v disagrees with the polygon", c.p, blocked)
		}
	}
	// The visible area beyond the door is the wedge between the rays through the door edges.
	if a := vis.Area(); a < 100 || a > 300 {
		t.Errorf("area %.1f", a)
	}
}

// REQ-015-1: the polygon passes exactly through wall endpoints (door edges).
func TestVisibilityCorners(t *testing.T) {
	vis := Visibility(Point{5, 2}, roomWalls(), 30)
	for _, corner := range []Point{{4, 10}, {6, 10}} {
		best := math.Inf(1)
		for _, v := range vis {
			best = math.Min(best, Dist(v, corner))
		}
		if best > 1e-6 {
			t.Errorf("no vertex at door edge %v (nearest %.2g m)", corner, best)
		}
	}
	// No walls: a disc.
	disc := Visibility(Point{0, 0}, nil, 10)
	if a := disc.Area(); math.Abs(a-math.Pi*100)/(math.Pi*100) > 0.001 {
		t.Errorf("disc area %.2f", a)
	}
}

// REQ-015-1: a camera mounted on a wall (or in a corner) is not blinded by it.
func TestCameraOnWall(t *testing.T) {
	walls := roomWalls()
	for _, pos := range []Point{{5, 0}, {5, 0.05}, {0, 0}, {10, 10}} {
		vis := Visibility(pos, walls, 30)
		if !vis.Contains(Point{5, 5}) {
			t.Errorf("camera at %v cannot see the room", pos)
		}
		if Blocked(pos, Point{5, 5}, walls) {
			t.Errorf("camera at %v: centre blocked", pos)
		}
	}
	// 0.2 m from the wall is not "on" it: that wall still blocks the outside.
	if !Blocked(Point{5, 0.2}, Point{5, -3}, walls) {
		t.Error("wall 0.2 m away did not block")
	}
}

func TestWallsFromGeoJSON(t *testing.T) {
	w, err := WallsFromGeoJSON([]byte(`{"type":"MultiLineString","coordinates":[[[0,6],[26,6]],[[34,6],[60,6],[60,40]]]}`))
	if err != nil || len(w) != 3 || w[2].B != (Point{60, 40}) {
		t.Fatalf("%+v %v", w, err)
	}
	if w, err := WallsFromGeoJSON([]byte(`null`)); err != nil || w != nil {
		t.Fatalf("null: %v %v", w, err)
	}
}
