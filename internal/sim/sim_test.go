package sim

import (
	"testing"
	"time"

	"campusvision/internal/geo"
)

func testZones() []ZoneProfile {
	return []ZoneProfile{
		ProfileForKind("Entrance", "entrance", geo.Poly(0, 0, 4, 0, 4, 4, 0, 4), 20),
		ProfileForKind("Hall", "hall", geo.Poly(0, 4, 20, 4, 20, 20, 0, 20), 100),
		ProfileForKind("Cafe", "cafeteria", geo.Poly(20, 4, 40, 4, 40, 20, 20, 20), 80),
	}
}

// REQ-004-2: a person in front of the camera is rendered with a plausible box; people
// behind it or with feet out of frame are not.
func TestCameraRendersVisiblePeople(t *testing.T) {
	pose := geo.CameraPose{X: 0, Y: 10, HeightM: 4, YawDeg: 0, TiltDeg: 20, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
	c := NewCamera(pose, nil, DefaultNoise(), 1)
	b, ok := c.VisibleBox(geo.Point{X: 12, Y: 10})
	if !ok {
		t.Fatal("person on the optical axis should be visible")
	}
	if h := b.Y2 - b.Y1; h < 40 || h > 200 {
		t.Fatalf("implausible box height %g px at 12 m", h)
	}
	// Feet project to the foot point within a pixel.
	fx, fy := b.FootPoint()
	want, _ := pose.WorldToImage(12, 10, 0)
	if geo.Dist(geo.Point{X: fx, Y: fy}, want) > 1e-6 {
		t.Fatal("foot point mismatch")
	}
	if _, ok := c.VisibleBox(geo.Point{X: -5, Y: 10}); ok {
		t.Fatal("person behind camera visible")
	}
	if _, ok := c.VisibleBox(geo.Point{X: 0.5, Y: 10}); ok {
		t.Fatal("person under the camera (feet out of frame) visible")
	}
}

// REQ-004-2: population converges towards the daily target curve.
func TestWorldPopulationFollowsTarget(t *testing.T) {
	w := NewWorld(7, testZones(), []geo.Point{{X: 2, Y: 0}}, 1)
	noon := time.Date(2026, 12, 7, 12, 45, 0, 0, time.UTC)
	w.Step(noon, 0.2)
	target := w.Target(noon)
	if got := len(w.Agents()); got != target {
		t.Fatalf("warm start: got %d agents, want %d", got, target)
	}
	night := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)
	for i := 0; i < 5*60*60; i++ { // 1 simulated hour at 5 fps
		w.Step(night.Add(time.Duration(i)*200*time.Millisecond), 0.2)
	}
	if got, tgt := len(w.Agents()), w.Target(night); got > tgt*2+5 {
		t.Fatalf("population did not fall towards night target: %d vs %d", got, tgt)
	}
	for _, a := range w.Agents() {
		if a.Pos.X < -1 || a.Pos.X > 41 || a.Pos.Y < -1 || a.Pos.Y > 21 {
			t.Fatalf("agent escaped the floor: %+v", a.Pos)
		}
	}
}

// REQ-015-4: a person behind a wall is not detected; through a door, or with no walls, they are.
func TestOcclusion(t *testing.T) {
	pose := geo.CameraPose{X: 0, Y: 10, HeightM: 4, YawDeg: 0, TiltDeg: 15, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
	c := NewCamera(pose, nil, DefaultNoise(), 1)
	behind, door, front := geo.Point{X: 12, Y: 8}, geo.Point{X: 12, Y: 10}, geo.Point{X: 5.5, Y: 9}
	for _, p := range []geo.Point{behind, door, front} {
		if _, ok := c.VisibleBox(p); !ok {
			t.Fatalf("%v not visible without walls", p)
		}
	}
	c.Walls = []geo.Segment{
		{A: geo.Point{X: 6, Y: 0}, B: geo.Point{X: 6, Y: 9.5}},
		{A: geo.Point{X: 6, Y: 10.5}, B: geo.Point{X: 6, Y: 20}},
		{A: geo.Point{X: 0.05, Y: 0}, B: geo.Point{X: 0.05, Y: 20}}, // the camera's own wall: ignored
	}
	if _, ok := c.VisibleBox(behind); ok {
		t.Fatal("person behind the wall detected")
	}
	if _, ok := c.VisibleBox(door); !ok {
		t.Fatal("person seen through the door not detected")
	}
	if _, ok := c.VisibleBox(front); !ok {
		t.Fatal("person in front of the wall not detected")
	}
}
