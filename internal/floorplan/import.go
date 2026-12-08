package floorplan

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// MaxWalls is the most wall segments a floor holds (REQ-016-5, REQ-016-6).
const MaxWalls = 5000

// minSegmentM: shorter segments are drawing noise. REQ-016-5
const minSegmentM = 0.01

// Zone is a zone in floor metres. REQ-016-6
type Zone struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	Capacity int          `json:"capacity"`
	Polygon  [][2]float64 `json:"polygon"`
}

// Wall is a wall segment in floor metres: x1, y1, x2, y2.
type Wall = [4]float64

// Options says how to convert an imported file. REQ-016-4
type Options struct {
	Layers []string       // DXF: the wall layers; empty = layers whose name contains "WALL"
	Units  string         // DXF: mm|cm|m|in|ft, overriding $INSUNITS; ignored with control points
	Kind   Kind           // transform family when Points are given
	Points []ControlPoint // source (drawing units) → floor metres; none = units only
}

// Result is an imported file in floor metres, with what was read and skipped. REQ-016-4
type Result struct {
	Walls  []Wall `json:"walls"`
	Zones  []Zone `json:"zones"`
	Fit    *Fit   `json:"fit,omitempty"`
	Format string `json:"format"`
	// MetresPerUnit is the drawing scale used when no control points are given.
	MetresPerUnit float64        `json:"metres_per_unit,omitempty"`
	Layers        map[string]int `json:"layers,omitempty"` // DXF: segments per layer, all layers
	WallLayers    []string       `json:"wall_layers,omitempty"`
	Entities      map[string]int `json:"entities"`
	Ignored       map[string]int `json:"ignored"`
	Warnings      []string       `json:"warnings"`
}

// TooManyWallsError is returned when more than MaxWalls segments remain after cleaning (HTTP
// 422); Layers gives the count per layer, so fewer layers can be picked. REQ-016-5
type TooManyWallsError struct {
	Count  int
	Layers map[string]int
}

func (e *TooManyWallsError) Error() string {
	return fmt.Sprintf("%d wall segments after cleaning, the limit is %d: pick fewer layers", e.Count, MaxWalls)
}

// ImportDXF converts the wall layers of an ASCII DXF into floor metres. REQ-016-4, REQ-016-5
func ImportDXF(b []byte, opt Options) (*Result, error) {
	res := &Result{Format: "dxf", Zones: []Zone{}, Warnings: []string{}}
	// The scale used for arc tolerance and, without control points, for the transform.
	mpu := 0.0
	if opt.Units != "" {
		v, ok := UnitsByName(opt.Units)
		if !ok {
			return nil, invalid("units must be mm, cm, m, in or ft, got %q", opt.Units)
		}
		mpu = v
	}
	// A first pass needs the header's units for the arc tolerance; it is cheap to read twice.
	if mpu == 0 {
		if d, err := ReadDXF(b, 1); err == nil {
			mpu = UnitsToMetres(d.InsUnits)
		}
	}
	unitless := mpu == 0
	if unitless {
		mpu = 1
	}
	d, err := ReadDXF(b, mpu)
	if err != nil {
		return nil, err
	}
	res.Entities, res.Ignored = d.Entities, d.Ignored
	t := Scale(mpu)
	if len(opt.Points) > 0 {
		f, err := FitPoints(opt.Kind, opt.Points, false)
		if err != nil {
			return nil, err
		}
		res.Fit, t = &f, f.Transform
	} else {
		res.MetresPerUnit = mpu
		if unitless {
			res.Warnings = append(res.Warnings, "the drawing has no units: read as metres (set units or control points)")
		}
	}
	// Wall layers.
	res.Layers = map[string]int{}
	for _, s := range d.Segments {
		res.Layers[s.Layer]++
	}
	want := map[string]bool{}
	for _, l := range opt.Layers {
		if _, ok := res.Layers[l]; !ok {
			res.Warnings = append(res.Warnings, fmt.Sprintf("layer %q is not in the drawing", l))
		}
		want[l] = true
	}
	if len(opt.Layers) == 0 {
		for l := range res.Layers {
			if strings.Contains(strings.ToUpper(l), "WALL") {
				want[l] = true
			}
		}
		if len(want) == 0 {
			res.Warnings = append(res.Warnings, "no layer name contains WALL: pick the wall layers")
		}
	}
	for l := range want {
		res.WallLayers = append(res.WallLayers, l)
	}
	sort.Strings(res.WallLayers)
	var segs []Segment
	for _, s := range d.Segments {
		if want[s.Layer] {
			segs = append(segs, Segment{t.Apply(s.A), t.Apply(s.B), s.Layer})
		}
	}
	res.Walls, err = clean(segs)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// clean drops segments under 1 cm and merges collinear overlapping segments of one layer.
func clean(segs []Segment) ([]Wall, error) {
	type line struct {
		layer        string
		angle, offst int64 // quantised direction and distance from the origin
	}
	type span struct{ t0, t1 float64 }
	groups := map[line][]span{}
	dirs := map[line][2]float64{} // unit direction and offset point basis
	var order []line
	perLayer := map[string]int{}
	for _, s := range segs {
		dx, dy := s.B.X-s.A.X, s.B.Y-s.A.Y
		l := math.Hypot(dx, dy)
		if l < minSegmentM || math.IsNaN(l) || math.IsInf(l, 0) {
			continue
		}
		ux, uy := dx/l, dy/l
		if ux < -1e-12 || (math.Abs(ux) <= 1e-12 && uy < 0) { // one orientation per line
			ux, uy = -ux, -uy
		}
		off := s.A.X*uy - s.A.Y*ux // signed distance of the line from the origin
		k := line{s.Layer, int64(math.Round(math.Atan2(uy, ux) * 1e5)), int64(math.Round(off * 1e4))}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
			dirs[k] = [2]float64{ux, uy}
		}
		u := dirs[k]
		t0, t1 := s.A.X*u[0]+s.A.Y*u[1], s.B.X*u[0]+s.B.Y*u[1]
		if t1 < t0 {
			t0, t1 = t1, t0
		}
		groups[k] = append(groups[k], span{t0, t1})
	}
	var out []Wall
	for _, k := range order {
		sp := groups[k]
		sort.Slice(sp, func(i, j int) bool { return sp[i].t0 < sp[j].t0 })
		u := dirs[k]
		off := float64(k.offst) / 1e4
		// A point on the line: off·(u_y, −u_x).
		px, py := off*u[1], -off*u[0]
		flush := func(a, b float64) {
			out = append(out, Wall{round4(px + a*u[0]), round4(py + a*u[1]), round4(px + b*u[0]), round4(py + b*u[1])})
			perLayer[k.layer]++
		}
		cur := sp[0]
		for _, s := range sp[1:] {
			if s.t0 <= cur.t1+1e-6 {
				cur.t1 = math.Max(cur.t1, s.t1)
				continue
			}
			flush(cur.t0, cur.t1)
			cur = s
		}
		flush(cur.t0, cur.t1)
	}
	if len(out) > MaxWalls {
		return nil, &TooManyWallsError{Count: len(out), Layers: perLayer}
	}
	if out == nil {
		out = []Wall{}
	}
	return out, nil
}

// ImportGeoJSON converts walls (LineString, MultiLineString) and zones (Polygon, MultiPolygon with
// properties id, name, kind, capacity) into floor metres. A FeatureCollection, a Feature or a bare
// geometry is accepted. REQ-016-4
func ImportGeoJSON(b []byte, opt Options) (*Result, error) {
	res := &Result{Format: "geojson", Zones: []Zone{}, Entities: map[string]int{}, Ignored: map[string]int{}, Warnings: []string{}}
	t := Identity
	if len(opt.Points) > 0 {
		f, err := FitPoints(opt.Kind, opt.Points, false)
		if err != nil {
			return nil, err
		}
		res.Fit, t = &f, f.Transform
	}
	var root struct {
		Type       string            `json:"type"`
		Features   []json.RawMessage `json:"features"`
		Geometry   json.RawMessage   `json:"geometry"`
		Properties json.RawMessage   `json:"properties"`
	}
	if err := json.Unmarshal(b, &root); err != nil {
		return nil, invalid("GeoJSON: %v", err)
	}
	var feats []json.RawMessage
	switch root.Type {
	case "FeatureCollection":
		feats = root.Features
	case "Feature":
		feats = []json.RawMessage{b}
	default:
		feats = []json.RawMessage{mustFeature(b)}
	}
	var segs []Segment
	for i, raw := range feats {
		var f struct {
			Geometry *struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties struct {
				ID       any    `json:"id"`
				Name     string `json:"name"`
				Kind     string `json:"kind"`
				Capacity any    `json:"capacity"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, invalid("feature %d: %v", i, err)
		}
		if f.Geometry == nil {
			res.Ignored["feature without geometry"]++
			continue
		}
		g := f.Geometry
		res.Entities[g.Type]++
		switch g.Type {
		case "LineString", "MultiLineString":
			var lines [][][2]float64
			if g.Type == "LineString" {
				var l [][2]float64
				if err := json.Unmarshal(g.Coordinates, &l); err != nil {
					return nil, invalid("feature %d: %v", i, err)
				}
				lines = [][][2]float64{l}
			} else if err := json.Unmarshal(g.Coordinates, &lines); err != nil {
				return nil, invalid("feature %d: %v", i, err)
			}
			for _, l := range lines {
				for j := 1; j < len(l); j++ {
					segs = append(segs, Segment{t.Apply(Point{l[j-1][0], l[j-1][1]}), t.Apply(Point{l[j][0], l[j][1]}), "geojson"})
				}
			}
		case "Polygon", "MultiPolygon":
			var polys [][][][2]float64
			if g.Type == "Polygon" {
				var p [][][2]float64
				if err := json.Unmarshal(g.Coordinates, &p); err != nil {
					return nil, invalid("feature %d: %v", i, err)
				}
				polys = [][][][2]float64{p}
			} else if err := json.Unmarshal(g.Coordinates, &polys); err != nil {
				return nil, invalid("feature %d: %v", i, err)
			}
			for j, p := range polys {
				if len(p) == 0 {
					continue
				}
				if len(p) > 1 {
					res.Ignored["zone holes"] += len(p) - 1
				}
				ring := p[0]
				if n := len(ring); n > 1 && ring[0] == ring[n-1] {
					ring = ring[:n-1]
				}
				z := Zone{Name: f.Properties.Name, Kind: f.Properties.Kind, Capacity: toInt(f.Properties.Capacity)}
				if id := fmt.Sprint(f.Properties.ID); f.Properties.ID != nil && id != "" {
					z.ID = id
				}
				if z.ID == "" {
					z.ID = fmt.Sprintf("zone-%d", len(res.Zones)+1)
				} else if len(polys) > 1 {
					z.ID = fmt.Sprintf("%s-%d", z.ID, j+1)
				}
				if z.Name == "" {
					z.Name = z.ID
				}
				if z.Kind == "" {
					z.Kind = "other"
				}
				for _, v := range ring {
					q := t.Apply(Point{v[0], v[1]})
					z.Polygon = append(z.Polygon, [2]float64{round4(q.X), round4(q.Y)})
				}
				res.Zones = append(res.Zones, z)
			}
		default:
			res.Ignored[g.Type]++
		}
	}
	var err error
	if res.Walls, err = clean(segs); err != nil {
		return nil, err
	}
	return res, nil
}

// mustFeature wraps a bare geometry as a Feature.
func mustFeature(g []byte) json.RawMessage {
	b, _ := json.Marshal(map[string]json.RawMessage{"type": json.RawMessage(`"Feature"`), "geometry": g})
	return b
}

func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		var n int
		_, _ = fmt.Sscan(x, &n)
		return n
	}
	return 0
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// IsTooMany reports whether err is a TooManyWallsError.
func IsTooMany(err error) (*TooManyWallsError, bool) {
	var t *TooManyWallsError
	ok := errors.As(err, &t)
	return t, ok
}
