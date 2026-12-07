package geo

import "math"

// Grid is the per-floor analytics binning grid (metres). REQ-002-6
type Grid struct {
	OriginX float64 `json:"origin_x"`
	OriginY float64 `json:"origin_y"`
	Cell    float64 `json:"cell_m"`
	NX      int     `json:"nx"`
	NY      int     `json:"ny"`
}

// NewGrid covers a width×height rectangle starting at origin with square cells.
func NewGrid(originX, originY, width, height, cell float64) Grid {
	return Grid{
		OriginX: originX, OriginY: originY, Cell: cell,
		NX: int(math.Ceil(width / cell)), NY: int(math.Ceil(height / cell)),
	}
}

// CellOf returns the cell containing p.
func (g Grid) CellOf(p Point) (ix, iy int, ok bool) {
	fx := (p.X - g.OriginX) / g.Cell
	fy := (p.Y - g.OriginY) / g.Cell
	if fx < 0 || fy < 0 {
		return 0, 0, false
	}
	ix, iy = int(fx), int(fy)
	if ix >= g.NX || iy >= g.NY {
		return 0, 0, false
	}
	return ix, iy, true
}

// Center returns the centre of cell (ix, iy).
func (g Grid) Center(ix, iy int) Point {
	return Point{g.OriginX + (float64(ix)+0.5)*g.Cell, g.OriginY + (float64(iy)+0.5)*g.Cell}
}

// Index flattens (ix, iy).
func (g Grid) Index(ix, iy int) int { return iy*g.NX + ix }
