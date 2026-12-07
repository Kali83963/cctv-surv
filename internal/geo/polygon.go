// Package geo holds the geometry core: points, polygons, homographies,
// the camera pose model, field-of-view footprints and the analytics grid.
// All map coordinates are metres in a floor-local frame (SPEC-002).
package geo

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Point is a 2D point (floor metres or image pixels depending on context).
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Dist returns the Euclidean distance between a and b.
func Dist(a, b Point) float64 { return math.Hypot(a.X-b.X, a.Y-b.Y) }

// Polygon is an outer ring; the closing vertex is implicit (first != last).
type Polygon []Point

// Contains reports whether pt lies inside p (ray casting; boundary is unspecified).
func (p Polygon) Contains(pt Point) bool {
	in := false
	n := len(p)
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		a, b := p[i], p[j]
		if (a.Y > pt.Y) != (b.Y > pt.Y) &&
			pt.X < (b.X-a.X)*(pt.Y-a.Y)/(b.Y-a.Y)+a.X {
			in = !in
		}
	}
	return in
}

// Area returns the unsigned area (shoelace).
func (p Polygon) Area() float64 {
	s := 0.0
	n := len(p)
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		s += p[i].X*p[j].Y - p[j].X*p[i].Y
	}
	return math.Abs(s) / 2
}

// Centroid returns the area centroid (falls back to the vertex mean for degenerate rings).
func (p Polygon) Centroid() Point {
	var a, cx, cy float64
	n := len(p)
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		c := p[i].X*p[j].Y - p[j].X*p[i].Y
		a += c
		cx += (p[i].X + p[j].X) * c
		cy += (p[i].Y + p[j].Y) * c
	}
	if math.Abs(a) < 1e-12 {
		var m Point
		for _, v := range p {
			m.X += v.X
			m.Y += v.Y
		}
		if n > 0 {
			m.X /= float64(n)
			m.Y /= float64(n)
		}
		return m
	}
	a /= 2
	return Point{cx / (6 * a), cy / (6 * a)}
}

// Bounds returns min and max corners.
func (p Polygon) Bounds() (min, max Point) {
	min = Point{math.Inf(1), math.Inf(1)}
	max = Point{math.Inf(-1), math.Inf(-1)}
	for _, v := range p {
		min.X, min.Y = math.Min(min.X, v.X), math.Min(min.Y, v.Y)
		max.X, max.Y = math.Max(max.X, v.X), math.Max(max.Y, v.Y)
	}
	return
}

// WKT renders the polygon as a closed WKT POLYGON.
func (p Polygon) WKT() string {
	if len(p) < 3 {
		return "POLYGON EMPTY"
	}
	var b strings.Builder
	b.WriteString("POLYGON((")
	for i, v := range append(p, p[0]) {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%.4f %.4f", v.X, v.Y)
	}
	b.WriteString("))")
	return b.String()
}

// MultiPolygon is a set of outer rings (holes are ignored by this package).
type MultiPolygon []Polygon

// Contains reports whether any member polygon contains pt.
func (m MultiPolygon) Contains(pt Point) bool {
	for _, p := range m {
		if p.Contains(pt) {
			return true
		}
	}
	return false
}

// Area sums member areas.
func (m MultiPolygon) Area() float64 {
	s := 0.0
	for _, p := range m {
		s += p.Area()
	}
	return s
}

// ParseGeoJSON parses a GeoJSON Polygon or MultiPolygon geometry, keeping outer rings only.
func ParseGeoJSON(b []byte) (MultiPolygon, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	ring := func(r [][2]float64) Polygon {
		out := make(Polygon, 0, len(r))
		for _, c := range r {
			out = append(out, Point{c[0], c[1]})
		}
		if len(out) > 1 && out[0] == out[len(out)-1] {
			out = out[:len(out)-1]
		}
		return out
	}
	switch g.Type {
	case "Polygon":
		var c [][][2]float64
		if err := json.Unmarshal(g.Coordinates, &c); err != nil {
			return nil, err
		}
		if len(c) == 0 {
			return nil, nil
		}
		return MultiPolygon{ring(c[0])}, nil
	case "MultiPolygon":
		var c [][][][2]float64
		if err := json.Unmarshal(g.Coordinates, &c); err != nil {
			return nil, err
		}
		var m MultiPolygon
		for _, poly := range c {
			if len(poly) > 0 {
				m = append(m, ring(poly[0]))
			}
		}
		return m, nil
	default:
		return nil, fmt.Errorf("geo: unsupported GeoJSON type %q", g.Type)
	}
}

// Poly builds a polygon from flat x,y pairs: Poly(0,0, 4,0, 4,2). A trailing odd value is ignored.
func Poly(xy ...float64) Polygon {
	p := make(Polygon, 0, len(xy)/2)
	for i := 0; i+1 < len(xy); i += 2 {
		p = append(p, Point{X: xy[i], Y: xy[i+1]})
	}
	return p
}
