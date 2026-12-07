// Package fusion prevents double counting where camera views overlap (ADR-006, REQ-004-5).
package fusion

import (
	"math"

	"campusvision/internal/geo"
)

// CameraView is a camera's floor position and FOV footprint.
// MaxRange > 0 additionally limits coverage to that distance (FOVs loaded from PostGIS
// are already clipped; raw FOVs from geo.FieldOfView are not).
type CameraView struct {
	ID       string
	Pos      geo.Point
	FOV      geo.MultiPolygon
	MaxRange float64
}

func (c CameraView) covers(p geo.Point) bool {
	if c.MaxRange > 0 && geo.Dist(p, c.Pos) > c.MaxRange {
		return false
	}
	return c.FOV.Contains(p)
}

// Ownership assigns each grid cell to at most one camera.
type Ownership struct {
	grid  geo.Grid
	owner []int16 // index into cams, -1 = uncovered
	cams  []string
}

// Build assigns each cell to the nearest camera whose FOV contains the cell centre.
func Build(grid geo.Grid, cams []CameraView) *Ownership {
	o := &Ownership{grid: grid, owner: make([]int16, grid.NX*grid.NY)}
	for _, c := range cams {
		o.cams = append(o.cams, c.ID)
	}
	for iy := 0; iy < grid.NY; iy++ {
		for ix := 0; ix < grid.NX; ix++ {
			c := grid.Center(ix, iy)
			best, bestD := int16(-1), math.Inf(1)
			for i, cam := range cams {
				if !cam.covers(c) {
					continue
				}
				if d := geo.Dist(c, cam.Pos); d < bestD {
					best, bestD = int16(i), d
				}
			}
			o.owner[grid.Index(ix, iy)] = best
		}
	}
	return o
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
