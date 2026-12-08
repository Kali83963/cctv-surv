package geo

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// Segment is a wall: an opaque, full-height line segment on the floor (SPEC-015 D1).
type Segment struct {
	A, B Point
}

// WallClearance is how close a wall may pass to a camera before it is ignored: a camera is
// mounted on a wall and looks away from it. REQ-015-1
const WallClearance = 0.1

// distToSegment is the distance from p to segment s.
func distToSegment(p Point, s Segment) float64 {
	dx, dy := s.B.X-s.A.X, s.B.Y-s.A.Y
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return Dist(p, s.A)
	}
	t := math.Max(0, math.Min(1, ((p.X-s.A.X)*dx+(p.Y-s.A.Y)*dy)/l2))
	return Dist(p, Point{s.A.X + t*dx, s.A.Y + t*dy})
}

// occluders returns the walls that can block the view from pos.
func occluders(pos Point, walls []Segment) []Segment {
	out := make([]Segment, 0, len(walls))
	for _, w := range walls {
		if distToSegment(pos, w) >= WallClearance {
			out = append(out, w)
		}
	}
	return out
}

// rayHit returns the distance along the unit ray (o, d) to segment s, or +Inf.
func rayHit(o Point, dx, dy float64, s Segment) float64 {
	ex, ey := s.B.X-s.A.X, s.B.Y-s.A.Y
	den := dx*ey - dy*ex
	if math.Abs(den) < 1e-12 {
		return math.Inf(1) // parallel: a ray grazing along a wall is not blocked by it
	}
	wx, wy := s.A.X-o.X, s.A.Y-o.Y
	t := (wx*ey - wy*ex) / den // along the ray
	u := (wx*dy - wy*dx) / den // along the wall
	if t <= 1e-9 || u < 0 || u > 1 {
		return math.Inf(1)
	}
	return t
}

// Blocked reports whether the straight line from a camera at from to the point to crosses a
// wall (walls within WallClearance of the camera are ignored). A point on a wall is visible
// from its side. REQ-015-1, REQ-015-4
func Blocked(from, to Point, walls []Segment) bool {
	d := Dist(from, to)
	if d == 0 {
		return false
	}
	dx, dy := (to.X-from.X)/d, (to.Y-from.Y)/d
	for _, w := range walls {
		if distToSegment(from, w) < WallClearance {
			continue
		}
		if t := rayHit(from, dx, dy, w); t < d-1e-9 {
			return true
		}
	}
	return false
}

// Visibility returns the region visible from pos within radius: a polygon, star-shaped around
// pos, whose boundary is where rays first meet a wall (or the radius). Rays pass through each
// wall endpoint and just either side of it, so corners and door edges are exact, and at least
// every degree, so the range arc is smooth. REQ-015-1
func Visibility(pos Point, walls []Segment, radius float64) Polygon {
	ws := occluders(pos, walls)
	const delta = 1e-5
	angles := make([]float64, 0, 360+6*len(ws))
	for i := 0; i < 360; i++ {
		angles = append(angles, float64(i)*math.Pi/180)
	}
	for _, w := range ws {
		for _, e := range []Point{w.A, w.B} {
			if Dist(e, pos) > radius+1e-9 {
				continue // beyond the radius, the arc is already sampled
			}
			a := math.Atan2(e.Y-pos.Y, e.X-pos.X)
			angles = append(angles, a-delta, a, a+delta)
		}
	}
	for i, a := range angles {
		angles[i] = math.Mod(a+2*math.Pi, 2*math.Pi)
	}
	sort.Float64s(angles)
	ring := make(Polygon, 0, len(angles))
	last := math.Inf(-1)
	for _, a := range angles {
		if a-last < 1e-9 {
			continue
		}
		last = a
		dx, dy := math.Cos(a), math.Sin(a)
		t := radius
		for _, w := range ws {
			if h := rayHit(pos, dx, dy, w); h < t {
				t = h
			}
		}
		ring = append(ring, Point{pos.X + dx*t, pos.Y + dy*t})
	}
	return ring
}

// WallsFromGeoJSON reads wall segments from a GeoJSON LineString or MultiLineString (as stored
// with a floor); null or empty means no walls.
func WallsFromGeoJSON(b []byte) ([]Segment, error) {
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	var lines [][][2]float64
	switch g.Type {
	case "MultiLineString":
		if err := json.Unmarshal(g.Coordinates, &lines); err != nil {
			return nil, err
		}
	case "LineString":
		var l [][2]float64
		if err := json.Unmarshal(g.Coordinates, &l); err != nil {
			return nil, err
		}
		lines = [][][2]float64{l}
	default:
		return nil, fmt.Errorf("walls: unsupported geometry %q", g.Type)
	}
	var out []Segment
	for _, l := range lines {
		for i := 1; i < len(l); i++ {
			out = append(out, Segment{Point{l[i-1][0], l[i-1][1]}, Point{l[i][0], l[i][1]}})
		}
	}
	return out, nil
}
