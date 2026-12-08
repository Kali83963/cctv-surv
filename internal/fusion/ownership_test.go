package fusion

import (
	"testing"

	"campusvision/internal/geo"
)

// REQ-004-5: in the overlap, the nearer camera owns the cell; outside all FOVs nobody does.
// Without H neither camera shows any detail, so it is a tie the nearer one wins (REQ-015-6).
func TestNearestCameraOwnsOverlap(t *testing.T) {
	grid := geo.NewGrid(0, 0, 20, 10, 0.5)
	fovA := geo.MultiPolygon{geo.Poly(0, 0, 12, 0, 12, 10, 0, 10)}
	fovB := geo.MultiPolygon{geo.Poly(8, 0, 20, 0, 20, 10, 8, 10)}
	o := Build(grid, []CameraView{
		{ID: "A", Pos: geo.Point{X: 0, Y: 5}, FOV: fovA},
		{ID: "B", Pos: geo.Point{X: 20, Y: 5}, FOV: fovB},
	}, 0)
	cases := []struct {
		p    geo.Point
		want string
	}{
		{geo.Point{X: 2, Y: 5}, "A"},
		{geo.Point{X: 9, Y: 5}, "A"},  // overlap, nearer A
		{geo.Point{X: 11, Y: 5}, "B"}, // overlap, nearer B
		{geo.Point{X: 18, Y: 5}, "B"},
	}
	for _, c := range cases {
		if got, _ := o.Owner(c.p); got != c.want {
			t.Errorf("owner(%v) = %q, want %q", c.p, got, c.want)
		}
	}
	if !o.Owns("A", geo.Point{X: 9, Y: 5}) || o.Owns("B", geo.Point{X: 9, Y: 5}) {
		t.Fatal("Owns mismatch")
	}
	if _, ok := o.Owner(geo.Point{X: 25, Y: 5}); ok {
		t.Fatal("outside grid owned")
	}
	if n := o.CoveredCells(); n["A"]+n["B"] != grid.NX*grid.NY {
		t.Fatalf("every cell is covered by one camera, got %v", n)
	}
}
