package floorplan

import (
	"bufio"
	"bytes"
	"math"
	"strconv"
	"strings"
)

// Limits that bound the work of reading a DXF, whatever it contains. REQ-016-5
const (
	maxInsertDepth = 8
	maxRawSegments = 200000
	arcChordErrorM = 0.05
	maxArcSegments = 256
)

// Segment is a line segment on a DXF layer.
type Segment struct {
	A, B  Point
	Layer string
}

// Drawing is what a DXF holds that matters for walls, in drawing units.
type Drawing struct {
	Segments []Segment
	InsUnits int            // $INSUNITS; 0 = unitless
	Entities map[string]int // entities read, by type
	Ignored  map[string]int // entities skipped, by type or reason
}

type pair struct {
	code int
	val  string
}

type entity struct {
	typ   string
	pairs []pair
	verts []entity // POLYLINE: its VERTEX entities
}

func (e *entity) str(code int, def string) string {
	for _, p := range e.pairs {
		if p.code == code {
			return p.val
		}
	}
	return def
}

func (e *entity) num(code int, def float64) float64 {
	for _, p := range e.pairs {
		if p.code == code {
			if v, err := strconv.ParseFloat(p.val, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				return v
			}
			return def
		}
	}
	return def
}

func (e *entity) flags() int { return int(e.num(70, 0)) }

// mirrored reports an extrusion direction of (0,0,−1): the entity's own coordinates (OCS) then
// have x mirrored. Other extrusions are rare in 2D plans and are read as (0,0,1).
func (e *entity) mirrored() bool { return e.num(230, 1) < 0 }

type block struct {
	base Point
	ents []entity
}

// ReadDXF parses an ASCII DXF and expands its wall-relevant geometry: LINE, LWPOLYLINE and
// POLYLINE (bulges as arcs), ARC, CIRCLE, and INSERT (block references, nested up to 8 deep).
// Malformed input returns an error; it never panics. REQ-016-5
func ReadDXF(b []byte, metresPerUnit float64) (*Drawing, error) {
	if bytes.HasPrefix(b, []byte("AutoCAD Binary DXF")) {
		return nil, invalid("binary DXF is not supported: save the drawing as ASCII DXF")
	}
	pairs, err := readPairs(b)
	if err != nil {
		return nil, err
	}
	d := &Drawing{Entities: map[string]int{}, Ignored: map[string]int{}}
	blocks := map[string]*block{}
	var top []entity
	section := ""
	var cur *[]entity // where entities go: the ENTITIES section or the current block
	for i := 0; i < len(pairs); {
		p := pairs[i]
		if p.code != 0 {
			if section == "HEADER" && p.code == 9 && p.val == "$INSUNITS" && i+1 < len(pairs) && pairs[i+1].code == 70 {
				d.InsUnits, _ = strconv.Atoi(pairs[i+1].val)
			}
			i++
			continue
		}
		switch p.val {
		case "SECTION":
			section = ""
			if i+1 < len(pairs) && pairs[i+1].code == 2 {
				section = pairs[i+1].val
			}
			cur = nil
			if section == "ENTITIES" {
				cur = &top
			}
			i++
			continue
		case "ENDSEC":
			section, cur = "", nil
			i++
			continue
		case "EOF":
			i = len(pairs)
			continue
		}
		e, next := readEntity(pairs, i)
		i = next
		switch {
		case section == "BLOCKS" && e.typ == "BLOCK":
			bl := &block{base: Point{e.num(10, 0), e.num(20, 0)}}
			blocks[e.str(2, "")] = bl
			cur = &bl.ents
		case section == "BLOCKS" && e.typ == "ENDBLK":
			cur = nil
		case e.typ == "POLYLINE" && cur != nil:
			// Its vertices follow as VERTEX entities up to SEQEND.
			for i < len(pairs) {
				v, n := readEntity(pairs, i)
				i = n
				if v.typ != "VERTEX" {
					break // SEQEND, or a malformed file: stop here
				}
				e.verts = append(e.verts, v)
			}
			*cur = append(*cur, e)
		case cur != nil:
			*cur = append(*cur, e)
		}
	}
	tol := arcChordErrorM / metresPerUnit
	if metresPerUnit <= 0 || math.IsNaN(tol) || math.IsInf(tol, 0) {
		tol = arcChordErrorM
	}
	x := expander{d: d, blocks: blocks, tol: tol}
	x.emit(top, Identity, "", 0)
	if x.overflow {
		return nil, invalid("the drawing expands to more than %d segments (block references?): export only the wall layers", maxRawSegments)
	}
	return d, nil
}

// readPairs splits a DXF into (group code, value) pairs.
func readPairs(b []byte) ([]pair, error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var out []pair
	for sc.Scan() {
		codeLine := strings.TrimSpace(sc.Text())
		if !sc.Scan() {
			if codeLine == "" {
				break
			}
			return nil, invalid("DXF ends in the middle of a group")
		}
		code, err := strconv.Atoi(codeLine)
		if err != nil {
			return nil, invalid("not an ASCII DXF: group code %q on line %d", truncate(codeLine, 20), 2*len(out)+1)
		}
		out = append(out, pair{code, strings.TrimSpace(sc.Text())})
	}
	if err := sc.Err(); err != nil {
		return nil, invalid("DXF: %v", err)
	}
	if len(out) == 0 {
		return nil, invalid("empty DXF")
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// readEntity reads the entity starting at pairs[i] (code 0) up to the next code 0.
func readEntity(pairs []pair, i int) (entity, int) {
	e := entity{typ: pairs[i].val}
	i++
	for i < len(pairs) && pairs[i].code != 0 {
		e.pairs = append(e.pairs, pairs[i])
		i++
	}
	return e, i
}

type expander struct {
	d        *Drawing
	blocks   map[string]*block
	tol      float64
	overflow bool
}

func (x *expander) add(a, b Point, layer string) {
	if len(x.d.Segments) >= maxRawSegments {
		x.overflow = true
		return
	}
	x.d.Segments = append(x.d.Segments, Segment{a, b, layer})
}

// emit expands entities under transform t. Entities on layer "0" inside a block take the layer
// of the INSERT that places them (the DXF convention).
func (x *expander) emit(ents []entity, t Transform, insertLayer string, depth int) {
	for i := range ents {
		if x.overflow {
			return
		}
		e := &ents[i]
		layer := e.str(8, "0")
		if layer == "0" && insertLayer != "" {
			layer = insertLayer
		}
		ocs := t
		if e.mirrored() {
			ocs = Transform{-1, 0, 0, 0, 1, 0}.Then(t)
		}
		switch e.typ {
		case "LINE":
			x.d.Entities["LINE"]++
			x.add(t.Apply(Point{e.num(10, 0), e.num(20, 0)}), t.Apply(Point{e.num(11, 0), e.num(21, 0)}), layer)
		case "LWPOLYLINE":
			x.d.Entities["LWPOLYLINE"]++
			var vs []Point
			var bulges []float64
			for _, p := range e.pairs {
				switch p.code {
				case 10:
					v, _ := strconv.ParseFloat(p.val, 64)
					vs, bulges = append(vs, Point{X: v}), append(bulges, 0)
				case 20:
					if len(vs) > 0 {
						vs[len(vs)-1].Y, _ = strconv.ParseFloat(p.val, 64)
					}
				case 42:
					if len(bulges) > 0 {
						bulges[len(bulges)-1], _ = strconv.ParseFloat(p.val, 64)
					}
				}
			}
			x.polyline(vs, bulges, e.flags()&1 != 0, ocs, layer)
		case "POLYLINE":
			if e.flags()&(16|64) != 0 { // 3D mesh or polyface: not a plan outline
				x.d.Ignored["POLYLINE (mesh)"]++
				continue
			}
			x.d.Entities["POLYLINE"]++
			var vs []Point
			var bulges []float64
			for j := range e.verts {
				v := &e.verts[j]
				if v.flags()&16 != 0 { // spline frame control point
					continue
				}
				vs = append(vs, Point{v.num(10, 0), v.num(20, 0)})
				bulges = append(bulges, v.num(42, 0))
			}
			x.polyline(vs, bulges, e.flags()&1 != 0, ocs, layer)
		case "ARC":
			x.d.Entities["ARC"]++
			a0, a1 := e.num(50, 0)*math.Pi/180, e.num(51, 0)*math.Pi/180
			for a1 <= a0 {
				a1 += 2 * math.Pi
			}
			x.arc(Point{e.num(10, 0), e.num(20, 0)}, e.num(40, 0), a0, a1-a0, ocs, layer)
		case "CIRCLE":
			x.d.Entities["CIRCLE"]++
			x.arc(Point{e.num(10, 0), e.num(20, 0)}, e.num(40, 0), 0, 2*math.Pi, ocs, layer)
		case "INSERT":
			bl := x.blocks[e.str(2, "")]
			if bl == nil {
				x.d.Ignored["INSERT (unknown block)"]++
				continue
			}
			if depth >= maxInsertDepth {
				x.d.Ignored["INSERT (nested deeper than 8)"]++
				continue
			}
			if e.num(70, 1) > 1 || e.num(71, 1) > 1 {
				x.d.Ignored["INSERT array copies"]++ // only the first copy is placed
			}
			x.d.Entities["INSERT"]++
			sx, sy := e.num(41, 1), e.num(42, 1)
			rot := e.num(50, 0) * math.Pi / 180
			c, s := math.Cos(rot), math.Sin(rot)
			// p → insert + R·S·(p − base), then the entity's OCS and the parent transform.
			local := Transform{1, 0, -bl.base.X, 0, 1, -bl.base.Y}.
				Then(Transform{sx, 0, 0, 0, sy, 0}).
				Then(Transform{c, -s, e.num(10, 0), s, c, e.num(20, 0)})
			x.emit(bl.ents, local.Then(ocs), layer, depth+1)
		default:
			x.d.Ignored[e.typ]++
		}
	}
}

func (x *expander) polyline(vs []Point, bulges []float64, closed bool, t Transform, layer string) {
	n := len(vs)
	last := n - 1
	if closed {
		last = n
	}
	for i := 0; i < last && n > 1; i++ {
		a, b := vs[i], vs[(i+1)%n]
		if bu := bulges[i]; math.Abs(bu) > 1e-9 && !math.IsNaN(bu) && !math.IsInf(bu, 0) {
			x.bulge(a, b, bu, t, layer)
			continue
		}
		x.add(t.Apply(a), t.Apply(b), layer)
	}
}

// bulge draws the arc from a to b whose bulge is tan(sweep/4), counter-clockwise when positive.
func (x *expander) bulge(a, b Point, bu float64, t Transform, layer string) {
	dx, dy := b.X-a.X, b.Y-a.Y
	k := (1 - bu*bu) / (4 * bu)
	c := Point{a.X + dx/2 - dy*k, a.Y + dy/2 + dx*k}
	r := math.Hypot(a.X-c.X, a.Y-c.Y)
	x.arc(c, r, math.Atan2(a.Y-c.Y, a.X-c.X), 4*math.Atan(bu), t, layer)
}

// arc adds an arc as chords no further than the tolerance from it.
func (x *expander) arc(c Point, r, start, sweep float64, t Transform, layer string) {
	if !(r > 0) || math.IsInf(r, 0) || math.IsNaN(start) || math.IsNaN(sweep) {
		x.d.Ignored["ARC (invalid)"]++
		return
	}
	step := 2 * math.Acos(math.Max(-1, 1-x.tol/r))
	n := maxArcSegments
	if step > 0 {
		n = int(math.Min(maxArcSegments, math.Max(1, math.Ceil(math.Abs(sweep)/step))))
	}
	prev := Point{c.X + r*math.Cos(start), c.Y + r*math.Sin(start)}
	for i := 1; i <= n; i++ {
		a := start + sweep*float64(i)/float64(n)
		p := Point{c.X + r*math.Cos(a), c.Y + r*math.Sin(a)}
		x.add(t.Apply(prev), t.Apply(p), layer)
		prev = p
	}
}

// UnitsToMetres returns metres per drawing unit for $INSUNITS, or 0 when unknown or unitless.
func UnitsToMetres(insUnits int) float64 {
	switch insUnits {
	case 1:
		return 0.0254
	case 2:
		return 0.3048
	case 4:
		return 0.001
	case 5:
		return 0.01
	case 6:
		return 1
	}
	return 0
}

// UnitsByName returns metres per unit for mm, cm, m, in or ft. REQ-016-4
func UnitsByName(s string) (float64, bool) {
	m := map[string]float64{"mm": 0.001, "cm": 0.01, "m": 1, "in": 0.0254, "ft": 0.3048}
	v, ok := m[strings.ToLower(s)]
	return v, ok
}
