package geo

import "math"

// CameraPose is a pinhole camera mounted above a flat floor. REQ-002-4
// World frame: X,Y on the floor (metres), Z up. Yaw 0 looks along +X, CCW positive.
// Tilt is degrees below the horizon.
type CameraPose struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	HeightM float64 `json:"height_m"`
	YawDeg  float64 `json:"yaw_deg"`
	TiltDeg float64 `json:"tilt_deg"`
	HFOVDeg float64 `json:"hfov_deg"`
	ImageW  int     `json:"image_w"`
	ImageH  int     `json:"image_h"`
}

// Focal returns the focal length in pixels.
func (c CameraPose) Focal() float64 {
	return float64(c.ImageW) / 2 / math.Tan(c.HFOVDeg*math.Pi/360)
}

// rotation returns world→camera rotation rows: right, down, forward.
func (c CameraPose) rotation() [3][3]float64 {
	psi := c.YawDeg * math.Pi / 180
	th := c.TiltDeg * math.Pi / 180
	f := [3]float64{math.Cos(psi) * math.Cos(th), math.Sin(psi) * math.Cos(th), -math.Sin(th)}
	r := [3]float64{math.Sin(psi), -math.Cos(psi), 0}
	d := [3]float64{
		f[1]*r[2] - f[2]*r[1],
		f[2]*r[0] - f[0]*r[2],
		f[0]*r[1] - f[1]*r[0],
	}
	return [3][3]float64{r, d, f}
}

// WorldToImage projects a 3D world point to pixels. ok is false if the point is behind the camera.
func (c CameraPose) WorldToImage(x, y, z float64) (Point, bool) {
	R := c.rotation()
	p := [3]float64{x - c.X, y - c.Y, z - c.HeightM}
	var pc [3]float64
	for i := 0; i < 3; i++ {
		pc[i] = R[i][0]*p[0] + R[i][1]*p[1] + R[i][2]*p[2]
	}
	if pc[2] <= 1e-6 {
		return Point{}, false
	}
	f := c.Focal()
	return Point{f*pc[0]/pc[2] + float64(c.ImageW)/2, f*pc[1]/pc[2] + float64(c.ImageH)/2}, true
}

// GroundToImage returns the homography mapping floor (x,y,z=0) to pixels: K·[R0 | R1 | −R·C].
func (c CameraPose) GroundToImage() Homography {
	R := c.rotation()
	C := [3]float64{c.X, c.Y, c.HeightM}
	var t [3]float64
	for i := 0; i < 3; i++ {
		t[i] = -(R[i][0]*C[0] + R[i][1]*C[1] + R[i][2]*C[2])
	}
	M := Homography{
		R[0][0], R[0][1], t[0],
		R[1][0], R[1][1], t[1],
		R[2][0], R[2][1], t[2],
	}
	f := c.Focal()
	K := Homography{f, 0, float64(c.ImageW) / 2, 0, f, float64(c.ImageH) / 2, 0, 0, 1}
	return K.Mul(M)
}

// ImageToGround returns the pixel→floor homography.
func (c CameraPose) ImageToGround() Homography {
	inv, err := c.GroundToImage().Inverse()
	if err != nil {
		return Identity()
	}
	return inv
}

// Position returns the camera's floor position.
func (c CameraPose) Position() Point { return Point{c.X, c.Y} }

// FieldOfView is the floor footprint of the whole image. REQ-002-5
func FieldOfView(h Homography, w, hgt int, pos Point, maxRange float64) Polygon {
	return FieldOfViewROI(h, w, hgt, nil, pos, maxRange)
}

// FieldOfViewROI is the floor footprint of an image region: the ROI (image pixels; nil or
// fewer than 3 vertices means the whole image), clipped to the ground-visible half of the
// image, densified, projected to the floor, with points farther than 3·maxRange pulled in
// along their bearing. Final clipping to the range disc and floor bounds is done in PostGIS.
// REQ-002-5, REQ-012-3
func FieldOfViewROI(h Homography, w, hgt int, roi Polygon, pos Point, maxRange float64) Polygon {
	W, H := float64(w-1), float64(hgt-1)
	// Sign of w for a pixel known to see the ground (bottom centre).
	_, _, w0 := h.Apply(W/2, H)
	if math.Abs(w0) < 1e-12 {
		return nil
	}
	sign := math.Copysign(1, w0)
	region := roi
	if len(region) < 3 {
		region = Polygon{{0, 0}, {W, 0}, {W, H}, {0, H}}
	}
	// The horizon is the image line where w = h6·u + h7·v + h8 = 0; keep the side with
	// sign·w ≥ eps (a small margin, so the kept points project to finite positions).
	eps := 1e-6 * math.Abs(w0)
	region = clipHalfPlane(region, sign*h[6], sign*h[7], sign*h[8]-eps)
	if len(region) < 3 {
		return nil
	}
	// Densify: the projection is not linear in image space, so long edges need samples.
	step := math.Max(W, H) / 24
	var samples []Point
	for i, a := range region {
		b := region[(i+1)%len(region)]
		n := max(1, int(math.Ceil(Dist(a, b)/step)))
		for k := 0; k < n; k++ {
			t := float64(k) / float64(n)
			samples = append(samples, Point{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t})
		}
	}
	limit := 3 * maxRange
	var ring Polygon
	for _, px := range samples {
		X, Y, Wv := h.Apply(px.X, px.Y)
		if Wv*sign <= 0 {
			continue // numerically on the horizon
		}
		p := Point{X / Wv, Y / Wv}
		if d := Dist(p, pos); d > limit {
			p = Point{pos.X + (p.X-pos.X)*limit/d, pos.Y + (p.Y-pos.Y)*limit/d}
		}
		ring = append(ring, p)
	}
	if len(ring) < 3 {
		return nil
	}
	return ring
}

// clipHalfPlane keeps the part of polygon p where a·x + b·y + c ≥ 0 (Sutherland–Hodgman).
func clipHalfPlane(p Polygon, a, b, c float64) Polygon {
	val := func(q Point) float64 { return a*q.X + b*q.Y + c }
	var out Polygon
	for i, cur := range p {
		prev := p[(i+len(p)-1)%len(p)]
		vc, vp := val(cur), val(prev)
		if vc >= 0 {
			if vp < 0 {
				out = append(out, lerpZero(prev, cur, vp, vc))
			}
			out = append(out, cur)
		} else if vp >= 0 {
			out = append(out, lerpZero(prev, cur, vp, vc))
		}
	}
	return out
}

func lerpZero(a, b Point, va, vb float64) Point {
	t := va / (va - vb)
	return Point{a.X + (b.X-a.X)*t, a.Y + (b.Y-a.Y)*t}
}
