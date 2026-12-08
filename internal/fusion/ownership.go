// Package fusion prevents double counting where camera views overlap (ADR-006, REQ-004-5).
package fusion

import (
	"campusvision/internal/geo"
)

// CameraView is a camera's floor position and FOV footprint.
// MaxRange > 0 additionally limits coverage to that distance, and Walls to the cells the camera
// has a line of sight to (FOVs loaded from PostGIS are already clipped; raw FOVs from
// geo.FieldOfView are not). H and the image size give image detail (SPEC-015).
type CameraView struct {
	ID             string
	Pos            geo.Point
	FOV            geo.MultiPolygon
	MaxRange       float64
	Walls          []geo.Segment
	H              geo.Homography // image → floor
	ImageW, ImageH int
}

func (c CameraView) covers(p geo.Point) bool {
	if c.MaxRange > 0 && geo.Dist(p, c.Pos) > c.MaxRange {
		return false
	}
	return c.FOV.Contains(p) && !geo.Blocked(c.Pos, p, c.Walls)
}

// Ownership assigns each grid cell to at most one camera.
type Ownership struct {
	grid  geo.Grid
	owner []int16 // index into cams, -1 = uncovered
	cams  []string
}

// Build assigns each cell to the camera that sees a person there best (Assess): the ownership
// mask of the vision-worker and the simulator. detectorInputPx ≤ 0 means the default. REQ-015-6
func Build(grid geo.Grid, cams []CameraView, detectorInputPx int) *Ownership {
	return Assess(grid, cams, detectorInputPx).Ownership()
}

// Owner returns the owning camera of the cell containing p.
func (o *Ownership) Owner(p geo.Point) (string, bool) {
	ix, iy, ok := o.grid.CellOf(p)
	if !ok {
		return "", false
	}
	i := o.owner[o.grid.Index(ix, iy)]
	if i < 0 {
		return "", false
	}
	return o.cams[i], true
}

// Owns reports whether camID owns the cell containing p.
func (o *Ownership) Owns(camID string, p geo.Point) bool {
	id, ok := o.Owner(p)
	return ok && id == camID
}

// CoveredCells returns how many cells each camera owns (diagnostics).
func (o *Ownership) CoveredCells() map[string]int {
	m := map[string]int{}
	for _, i := range o.owner {
		if i >= 0 {
			m[o.cams[i]]++
		}
	}
	return m
}
