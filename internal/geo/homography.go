package geo

import (
	"errors"
	"math"
)

// Homography is a 3x3 row-major projective transform.
// By convention in this codebase it maps image pixels (u,v) to floor metres (x,y).
type Homography [9]float64

// Identity returns the identity transform.
func Identity() Homography { return Homography{1, 0, 0, 0, 1, 0, 0, 0, 1} }

// Apply returns the raw homogeneous result (x', y', w) for input (x, y, 1).
func (h Homography) Apply(x, y float64) (float64, float64, float64) {
	return h[0]*x + h[1]*y + h[2], h[3]*x + h[4]*y + h[5], h[6]*x + h[7]*y + h[8]
}

// Project maps (x,y) through h. ok is false when the point maps to (or beyond) infinity.
// REQ-002-1
func (h Homography) Project(x, y float64) (Point, bool) {
	X, Y, W := h.Apply(x, y)
	if math.Abs(W) < 1e-12 {
		return Point{}, false
	}
	return Point{X / W, Y / W}, true
}

// Mul returns h·o (apply o first, then h).
func (h Homography) Mul(o Homography) Homography {
	var r Homography
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			r[i*3+j] = h[i*3]*o[j] + h[i*3+1]*o[3+j] + h[i*3+2]*o[6+j]
		}
	}
	return r
}

// Normalize scales h so that h[8] == 1 (when h[8] is not ~0).
func (h Homography) Normalize() Homography {
	if math.Abs(h[8]) < 1e-15 {
		return h
	}
	s := 1 / h[8]
	for i := range h {
		h[i] *= s
	}
	return h
}

// Inverse returns h⁻¹ via the adjugate.
func (h Homography) Inverse() (Homography, error) {
	a, b, c, d, e, f, g, hh, i := h[0], h[1], h[2], h[3], h[4], h[5], h[6], h[7], h[8]
	A := e*i - f*hh
	B := -(d*i - f*g)
	C := d*hh - e*g
	det := a*A + b*B + c*C
	if math.Abs(det) < 1e-18 {
		return Homography{}, errors.New("geo: singular homography")
	}
	inv := Homography{
		A, -(b*i - c*hh), b*f - c*e,
		B, a*i - c*g, -(a*f - c*d),
		C, -(a*hh - b*g), a*e - b*d,
	}
	for k := range inv {
		inv[k] /= det
	}
	return inv.Normalize(), nil
}

// Correspondence pairs an image pixel with its known floor position.
type Correspondence struct {
	Image Point `json:"image"`
	World Point `json:"world"`
}

// ErrDegenerate is returned when correspondences cannot define a homography.
var ErrDegenerate = errors.New("geo: degenerate correspondences (need >=4 non-collinear points)")

// FitHomography estimates the image→world homography with Hartley-normalised DLT
// solved by least squares (h33 = 1). REQ-002-2
func FitHomography(pairs []Correspondence) (Homography, error) {
	if len(pairs) < 4 {
		return Homography{}, ErrDegenerate
	}
	img := make([]Point, len(pairs))
	wld := make([]Point, len(pairs))
	for i, p := range pairs {
		img[i], wld[i] = p.Image, p.World
	}
	Ti, ok1 := normalizer(img)
	Tw, ok2 := normalizer(wld)
	if !ok1 || !ok2 || collinear(img) || collinear(wld) {
		return Homography{}, ErrDegenerate
	}

	// Normal equations AᵀA h = Aᵀb for the 8 unknowns.
	var ata [8][8]float64
	var atb [8]float64
	addRow := func(row [8]float64, rhs float64) {
		for r := 0; r < 8; r++ {
			atb[r] += row[r] * rhs
			for c := 0; c < 8; c++ {
				ata[r][c] += row[r] * row[c]
			}
		}
	}
	for i := range pairs {
		u, v := mustProject(Ti, img[i])
		x, y := mustProject(Tw, wld[i])
		addRow([8]float64{u, v, 1, 0, 0, 0, -u * x, -v * x}, x)
		addRow([8]float64{0, 0, 0, u, v, 1, -u * y, -v * y}, y)
	}
	sol, err := solve8(ata, atb)
	if err != nil {
		return Homography{}, ErrDegenerate
	}
	hn := Homography{sol[0], sol[1], sol[2], sol[3], sol[4], sol[5], sol[6], sol[7], 1}
	TwInv, err := Tw.Inverse()
	if err != nil {
		return Homography{}, ErrDegenerate
	}
	return TwInv.Mul(hn).Mul(Ti).Normalize(), nil
}

// ReprojectionErrors returns per-pair floor-space errors (metres) and their RMS. REQ-002-3
func ReprojectionErrors(h Homography, pairs []Correspondence) (errs []float64, rms float64) {
	errs = make([]float64, len(pairs))
	sum := 0.0
	for i, p := range pairs {
		q, ok := h.Project(p.Image.X, p.Image.Y)
		if !ok {
			errs[i] = math.Inf(1)
		} else {
			errs[i] = Dist(q, p.World)
		}
		sum += errs[i] * errs[i]
	}
	if len(pairs) > 0 {
		rms = math.Sqrt(sum / float64(len(pairs)))
	}
	return
}

func mustProject(h Homography, p Point) (float64, float64) {
	q, _ := h.Project(p.X, p.Y)
	return q.X, q.Y
}

// normalizer builds a similarity moving the centroid to the origin with mean distance √2.
func normalizer(pts []Point) (Homography, bool) {
	var cx, cy float64
	for _, p := range pts {
		cx += p.X
		cy += p.Y
	}
	n := float64(len(pts))
	cx /= n
	cy /= n
	md := 0.0
	for _, p := range pts {
		md += math.Hypot(p.X-cx, p.Y-cy)
	}
	md /= n
	if md < 1e-12 {
		return Homography{}, false
	}
	s := math.Sqrt2 / md
	return Homography{s, 0, -s * cx, 0, s, -s * cy, 0, 0, 1}, true
}

// collinear reports whether all points lie (nearly) on one line.
func collinear(pts []Point) bool {
	_, max := Polygon(pts).Bounds()
	min, _ := Polygon(pts).Bounds()
	scale := math.Max(max.X-min.X, max.Y-min.Y)
	if scale == 0 {
		return true
	}
	for i := 0; i < len(pts); i++ {
		for j := i + 1; j < len(pts); j++ {
			for k := j + 1; k < len(pts); k++ {
				a, b, c := pts[i], pts[j], pts[k]
				cross := (b.X-a.X)*(c.Y-a.Y) - (b.Y-a.Y)*(c.X-a.X)
				if math.Abs(cross) > 1e-6*scale*scale {
					return false
				}
			}
		}
	}
	return true
}

// solve8 solves an 8x8 linear system with Gaussian elimination and partial pivoting.
func solve8(a [8][8]float64, b [8]float64) ([8]float64, error) {
	const n = 8
	for col := 0; col < n; col++ {
		piv := col
		for r := col + 1; r < n; r++ {
			if math.Abs(a[r][col]) > math.Abs(a[piv][col]) {
				piv = r
			}
		}
		if math.Abs(a[piv][col]) < 1e-12 {
			return b, errors.New("singular")
		}
		a[col], a[piv] = a[piv], a[col]
		b[col], b[piv] = b[piv], b[col]
		for r := col + 1; r < n; r++ {
			f := a[r][col] / a[col][col]
			for c := col; c < n; c++ {
				a[r][c] -= f * a[col][c]
			}
			b[r] -= f * b[col]
		}
	}
	var x [8]float64
	for r := n - 1; r >= 0; r-- {
		s := b[r]
		for c := r + 1; c < n; c++ {
			s -= a[r][c] * x[c]
		}
		x[r] = s / a[r][r]
	}
	return x, nil
}
