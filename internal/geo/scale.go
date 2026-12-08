package geo

import "math"

// PersonHeightM is the assumed height of a person for image-detail estimates (SPEC-015 D3).
const PersonHeightM = 1.7

// Scaler gives the image scale of a camera at floor points (REQ-015-5). It holds the
// floor→image homography (the inverse of the camera's image→floor H) and, when H allows it,
// the camera recovered from H, which projects a standing person exactly.
type Scaler struct {
	g    Homography
	sign float64 // sign of the projective w for points in front of the camera

	posed      bool
	f, cx, cy  float64
	r1, r2, r3 [3]float64 // camera-frame images of the floor X, Y and up axes
	t          [3]float64 // camera-frame position of the floor origin
}

// NewScaler builds a Scaler from the image→floor homography and the image size. The bottom
// centre pixel, which always sees the floor, fixes which side of the camera is in front.
func NewScaler(h Homography, imageW, imageH int) (Scaler, bool) {
	g, err := h.Inverse()
	if err != nil || imageW <= 0 || imageH <= 0 {
		return Scaler{}, false
	}
	q, ok := h.Project(float64(imageW-1)/2, float64(imageH-1))
	if !ok {
		return Scaler{}, false
	}
	_, _, w := g.Apply(q.X, q.Y)
	if math.Abs(w) < 1e-12 {
		return Scaler{}, false
	}
	s := Scaler{g: g, sign: math.Copysign(1, w), cx: float64(imageW) / 2, cy: float64(imageH) / 2}
	s.recoverPose()
	return s, true
}

// recoverPose decomposes G = K·[r1 r2 t] with K = [[f 0 cx] [0 f cy] [0 0 1]] (principal point at
// the image centre, square pixels). r1 ⟂ r2 and |r1| = |r2| give f; the person's up axis is
// r1 × r2, oriented so the camera is above the floor. It leaves posed false when H does not fit
// such a camera (a camera looking straight down, or a noisy calibration), and the Jacobian is used.
func (s *Scaler) recoverPose() {
	g := s.g
	col := func(j int) [3]float64 {
		z := g[6+j]
		return [3]float64{g[j] - s.cx*z, g[3+j] - s.cy*z, z}
	}
	g1, g2, g3 := col(0), col(1), col(2)
	// Least squares in w = 1/f² of: w(g1x g2x + g1y g2y) + g1z g2z = 0 and
	// w(|g1xy|² − |g2xy|²) + g1z² − g2z² = 0.
	a1, b1 := g1[0]*g2[0]+g1[1]*g2[1], g1[2]*g2[2]
	a2, b2 := g1[0]*g1[0]+g1[1]*g1[1]-g2[0]*g2[0]-g2[1]*g2[1], g1[2]*g1[2]-g2[2]*g2[2]
	den := a1*a1 + a2*a2
	if den < 1e-300 {
		return
	}
	w := -(a1*b1 + a2*b2) / den
	if !(w > 0) {
		return
	}
	f := 1 / math.Sqrt(w)
	kinv := func(v [3]float64) [3]float64 { return [3]float64{v[0] / f, v[1] / f, v[2]} }
	k1, k2, k3 := kinv(g1), kinv(g2), kinv(g3)
	n1, n2 := norm3(k1), norm3(k2)
	if n1 == 0 || n2 == 0 || math.Abs(n1-n2) > 0.2*math.Max(n1, n2) {
		return // not a rotation: H does not come from a pinhole camera with this K
	}
	lam := math.Sqrt(n1*n2) * s.sign // depth (row 3 of G) positive in front
	for i := 0; i < 3; i++ {
		s.r1[i], s.r2[i], s.t[i] = k1[i]/lam, k2[i]/lam, k3[i]/lam
	}
	r3 := cross3(s.r1, s.r2)
	n3 := norm3(r3)
	if n3 == 0 {
		return
	}
	// Camera height above the floor is −r3·t; up must point towards the camera.
	if dot3(r3, s.t) > 0 {
		n3 = -n3
	}
	for i := range r3 {
		s.r3[i] = r3[i] / n3
	}
	s.f = f
	s.posed = true
}

// Posed reports whether the camera could be recovered from H (REQ-015-5).
func (s Scaler) Posed() bool { return s.posed }

// At returns the singular values of the Jacobian of the floor→image mapping at floor point p,
// in pixels per metre: across ≥ depth. ok is false where p is behind the camera. REQ-015-5
func (s Scaler) At(p Point) (across, depth float64, ok bool) {
	g := s.g
	X, Y, W := g.Apply(p.X, p.Y)
	if W*s.sign <= 1e-12 {
		return 0, 0, false
	}
	u, v := X/W, Y/W
	a := (g[0] - u*g[6]) / W
	b := (g[1] - u*g[7]) / W
	c := (g[3] - v*g[6]) / W
	d := (g[4] - v*g[7]) / W
	// Singular values of [[a b][c d]].
	f := a*a + b*b + c*c + d*d
	det := math.Abs(a*d - b*c)
	disc := math.Sqrt(math.Max(0, f*f-4*det*det))
	return math.Sqrt((f + disc) / 2), math.Sqrt(math.Max(0, (f-disc)/2)), true
}

// PersonHeightPx is how tall a person standing at p appears in the image, in pixels. With a
// recovered camera it projects the person's feet and head; otherwise it is PersonHeightM × the
// scale across the view (SPEC-015 D3). ok is false where p is behind the camera.
func (s Scaler) PersonHeightPx(p Point) (float64, bool) {
	across, _, ok := s.At(p)
	if !ok {
		return 0, false
	}
	if s.posed {
		var foot, head [3]float64
		for i := 0; i < 3; i++ {
			foot[i] = s.r1[i]*p.X + s.r2[i]*p.Y + s.t[i]
			head[i] = foot[i] + PersonHeightM*s.r3[i]
		}
		if foot[2] > 1e-9 && head[2] > 1e-9 {
			return s.f * math.Hypot(foot[0]/foot[2]-head[0]/head[2], foot[1]/foot[2]-head[1]/head[2]), true
		}
	}
	return PersonHeightM * across, true
}

func dot3(a, b [3]float64) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
func norm3(a [3]float64) float64   { return math.Sqrt(dot3(a, a)) }
func cross3(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}
