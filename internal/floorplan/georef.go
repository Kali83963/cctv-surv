// Package floorplan reads floor plans (raster images, GeoJSON, ASCII DXF) and fits them into a
// floor's metric frame (SPEC-016, ADR-020). It is pure Go: no cgo, no GDAL.
package floorplan

import (
	"errors"
	"fmt"
	"math"
)

// ErrInvalid marks bad input (HTTP 400).
var ErrInvalid = errors.New("invalid floor plan input")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Point is a 2D point.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// ControlPoint pairs a source position (image pixels, or drawing units) with its floor position
// in metres. REQ-016-3
type ControlPoint struct {
	Source Point `json:"source"`
	Floor  Point `json:"floor"`
}

// Transform maps source to floor coordinates: x' = A·x + B·y + C, y' = D·x + E·y + F.
type Transform [6]float64

// Identity is the transform that leaves coordinates unchanged.
var Identity = Transform{1, 0, 0, 0, 1, 0}

// Scale returns the transform that multiplies coordinates by k.
func Scale(k float64) Transform { return Transform{k, 0, 0, 0, k, 0} }

// Apply maps p.
func (t Transform) Apply(p Point) Point {
	return Point{t[0]*p.X + t[1]*p.Y + t[2], t[3]*p.X + t[4]*p.Y + t[5]}
}

// Then returns the transform that applies t, then u.
func (t Transform) Then(u Transform) Transform {
	return Transform{
		u[0]*t[0] + u[1]*t[3], u[0]*t[1] + u[1]*t[4], u[0]*t[2] + u[1]*t[5] + u[2],
		u[3]*t[0] + u[4]*t[3], u[3]*t[1] + u[4]*t[4], u[3]*t[2] + u[4]*t[5] + u[5],
	}
}

// Kind is the transform family fitted to control points. REQ-016-3
type Kind string

const (
	Similarity Kind = "similarity" // uniform scale, rotation, translation: ≥ 2 points
	Affine     Kind = "affine"     // also unequal scales and shear: ≥ 3 points
)

// Fit is a fitted transform with its errors. REQ-016-3
type Fit struct {
	Transform Transform `json:"transform"`
	Kind      Kind      `json:"kind"`
	RMSErrorM float64   `json:"rms_error_m"`
	ErrorsM   []float64 `json:"errors_m"`
	// WithoutRMSM[i] is the RMS of the other points under a fit that excludes point i (≥ 4
	// points; -1 when the others are degenerate), as for calibration (REQ-012-2).
	WithoutRMSM []float64 `json:"without_rms_m"`
}

// FitPoints fits a transform of the given kind to control points. yDown says the source's y axis
// points down (image pixels), while the floor's points up: the source is mirrored first, so the
// fitted similarity never needs a reflection and two points determine it. REQ-016-3
func FitPoints(kind Kind, pts []ControlPoint, yDown bool) (Fit, error) {
	t, err := fitOnly(kind, pts, yDown)
	if err != nil {
		return Fit{}, err
	}
	f := Fit{Transform: t, Kind: kind}
	f.ErrorsM, f.RMSErrorM = residuals(t, pts)
	if len(pts) >= 4 {
		f.WithoutRMSM = make([]float64, len(pts))
		others := make([]ControlPoint, 0, len(pts)-1)
		for i := range pts {
			others = append(append(others[:0], pts[:i]...), pts[i+1:]...)
			ot, err := fitOnly(kind, others, yDown)
			if err != nil {
				f.WithoutRMSM[i] = -1
				continue
			}
			_, f.WithoutRMSM[i] = residuals(ot, others)
		}
	}
	return f, nil
}

func residuals(t Transform, pts []ControlPoint) ([]float64, float64) {
	errs := make([]float64, len(pts))
	var ss float64
	for i, p := range pts {
		q := t.Apply(p.Source)
		errs[i] = math.Hypot(q.X-p.Floor.X, q.Y-p.Floor.Y)
		ss += errs[i] * errs[i]
	}
	if len(pts) == 0 {
		return errs, 0
	}
	return errs, math.Sqrt(ss / float64(len(pts)))
}

func fitOnly(kind Kind, pts []ControlPoint, yDown bool) (Transform, error) {
	flip := Identity
	if yDown {
		flip = Transform{1, 0, 0, 0, -1, 0}
	}
	src := make([]Point, len(pts))
	for i, p := range pts {
		src[i] = flip.Apply(p.Source)
		if !finite(p.Source.X, p.Source.Y, p.Floor.X, p.Floor.Y) {
			return Transform{}, invalid("point %d is not a finite number", i)
		}
	}
	var t Transform
	var err error
	switch kind {
	case Similarity, "":
		t, err = fitSimilarity(src, pts)
	case Affine:
		t, err = fitAffine(src, pts)
	default:
		return Transform{}, invalid("transform must be similarity or affine, got %q", kind)
	}
	if err != nil {
		return Transform{}, err
	}
	return flip.Then(t), nil
}

func finite(v ...float64) bool {
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return false
		}
	}
	return true
}

// fitSimilarity solves x' = a·x − b·y + tx, y' = b·x + a·y + ty by least squares.
func fitSimilarity(src []Point, pts []ControlPoint) (Transform, error) {
	if len(pts) < 2 {
		return Transform{}, invalid("a similarity transform needs at least 2 points, got %d", len(pts))
	}
	var sx, sy, fx, fy float64
	for i, p := range pts {
		sx, sy, fx, fy = sx+src[i].X, sy+src[i].Y, fx+p.Floor.X, fy+p.Floor.Y
	}
	n := float64(len(pts))
	sx, sy, fx, fy = sx/n, sy/n, fx/n, fy/n
	var num1, num2, den, spread float64
	for i, p := range pts {
		x, y := src[i].X-sx, src[i].Y-sy
		u, v := p.Floor.X-fx, p.Floor.Y-fy
		num1 += x*u + y*v
		num2 += x*v - y*u
		den += x*x + y*y
		spread += u*u + v*v
	}
	if den < 1e-12 || spread < 1e-12 {
		return Transform{}, invalid("control points coincide: the scale is undefined")
	}
	a, b := num1/den, num2/den
	if math.Hypot(a, b) < 1e-12 {
		return Transform{}, invalid("the fitted scale is zero")
	}
	return Transform{a, -b, fx - a*sx + b*sy, b, a, fy - b*sx - a*sy}, nil
}

// fitAffine solves the two 3-unknown least-squares systems of an affine transform.
func fitAffine(src []Point, pts []ControlPoint) (Transform, error) {
	if len(pts) < 3 {
		return Transform{}, invalid("an affine transform needs at least 3 points, got %d", len(pts))
	}
	// Centre the source for conditioning.
	var cx, cy float64
	for _, s := range src {
		cx, cy = cx+s.X, cy+s.Y
	}
	n := float64(len(src))
	cx, cy = cx/n, cy/n
	var sxx, sxy, syy, sx, sy float64
	var bx, by [3]float64
	for i, p := range pts {
		x, y := src[i].X-cx, src[i].Y-cy
		sxx, sxy, syy, sx, sy = sxx+x*x, sxy+x*y, syy+y*y, sx+x, sy+y
		bx[0], bx[1], bx[2] = bx[0]+x*p.Floor.X, bx[1]+y*p.Floor.X, bx[2]+p.Floor.X
		by[0], by[1], by[2] = by[0]+x*p.Floor.Y, by[1]+y*p.Floor.Y, by[2]+p.Floor.Y
	}
	m := [3][3]float64{{sxx, sxy, sx}, {sxy, syy, sy}, {sx, sy, n}}
	det := det3(m)
	scale := (sxx + syy) * (sxx + syy) * n
	if scale < 1e-12 || math.Abs(det) < 1e-9*scale {
		return Transform{}, invalid("control points are collinear: an affine transform is undefined")
	}
	px, py := solve3(m, bx, det), solve3(m, by, det)
	if math.Abs(px[0]*py[1]-px[1]*py[0]) < 1e-12 {
		return Transform{}, invalid("the fitted transform collapses the plan")
	}
	// Undo the centring: x' = a(x−cx) + b(y−cy) + c.
	return Transform{px[0], px[1], px[2] - px[0]*cx - px[1]*cy, py[0], py[1], py[2] - py[0]*cx - py[1]*cy}, nil
}

func det3(m [3][3]float64) float64 {
	return m[0][0]*(m[1][1]*m[2][2]-m[1][2]*m[2][1]) - m[0][1]*(m[1][0]*m[2][2]-m[1][2]*m[2][0]) +
		m[0][2]*(m[1][0]*m[2][1]-m[1][1]*m[2][0])
}

// solve3 solves m·x = b by Cramer's rule.
func solve3(m [3][3]float64, b [3]float64, det float64) [3]float64 {
	var x [3]float64
	for c := 0; c < 3; c++ {
		mc := m
		for r := 0; r < 3; r++ {
			mc[r][c] = b[r]
		}
		x[c] = det3(mc) / det
	}
	return x
}
