package floorplan

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

// dxfDoc builds an ASCII DXF from alternating group codes and values.
func dxfDoc(kv ...any) []byte {
	var b strings.Builder
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, "%3d\r\n%v\r\n", kv[i], kv[i+1])
	}
	return []byte(b.String())
}

// r12 is an R12-style drawing in millimetres (no $INSUNITS): a 10 m × 5 m room as a closed
// POLYLINE, a LINE that overlaps its bottom edge, a door on another layer, and a text.
func r12() []byte {
	return dxfDoc(
		0, "SECTION", 2, "HEADER", 9, "$ACADVER", 1, "AC1009", 0, "ENDSEC",
		0, "SECTION", 2, "ENTITIES",
		0, "LINE", 8, "WALLS", 10, 0, 20, 0, 30, 0, 11, 6000, 21, 0, 31, 0,
		0, "POLYLINE", 8, "WALLS", 66, 1, 70, 1,
		0, "VERTEX", 8, "WALLS", 10, 0, 20, 0,
		0, "VERTEX", 8, "WALLS", 10, 10000, 20, 0,
		0, "VERTEX", 8, "WALLS", 10, 10000, 20, 5000,
		0, "VERTEX", 8, "WALLS", 10, 0, 20, 5000,
		0, "SEQEND",
		0, "LINE", 8, "DOORS", 10, 4000, 20, 0, 11, 5000, 21, 1000,
		0, "TEXT", 8, "NOTES", 10, 1, 20, 1, 1, "Room 101",
		0, "ENDSEC", 0, "EOF")
}

// r2018 is a newer drawing in metres: an LWPOLYLINE with a semicircular bulge, and a block WING
// (a wall on layer 0 and a nested column block) placed rotated by 90° on layer A-WALL.
func r2018() []byte {
	return dxfDoc(
		0, "SECTION", 2, "HEADER", 9, "$ACADVER", 1, "AC1032", 9, "$INSUNITS", 70, 6, 0, "ENDSEC",
		0, "SECTION", 2, "BLOCKS",
		0, "BLOCK", 8, "0", 2, "COL", 70, 0, 10, 1, 20, 1,
		0, "CIRCLE", 8, "0", 10, 1, 20, 1, 40, 0.5,
		0, "ENDBLK",
		0, "BLOCK", 8, "0", 2, "WING", 70, 0, 10, 0, 20, 0,
		0, "LINE", 8, "0", 10, 0, 20, 0, 11, 2, 21, 0,
		0, "INSERT", 8, "0", 2, "COL", 10, 5, 20, 0,
		0, "ENDBLK",
		0, "ENDSEC",
		0, "SECTION", 2, "ENTITIES",
		0, "LWPOLYLINE", 8, "A-WALL", 90, 2, 70, 0, 10, 0, 20, 0, 42, 1, 10, 2, 20, 0,
		0, "INSERT", 8, "A-WALL", 2, "WING", 10, 10, 20, 0, 50, 90,
		0, "HATCH", 8, "A-WALL",
		0, "ENDSEC", 0, "EOF")
}

// REQ-016-5: an R12 drawing in mm: closed POLYLINE, overlapping LINE merged, other layers left
// out, TEXT ignored; units from the request.
func TestDXFR12(t *testing.T) {
	res, err := ImportDXF(r12(), Options{Units: "mm", Layers: []string{"WALLS"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Walls) != 4 {
		t.Fatalf("want the 4 room walls (LINE merged into the bottom edge), got %v", res.Walls)
	}
	for _, w := range res.Walls {
		for _, v := range w {
			if v != 0 && v != 10 && v != 5 {
				t.Fatalf("wall %v not in metres", w)
			}
		}
	}
	if res.Layers["DOORS"] != 1 || res.Ignored["TEXT"] != 1 || res.Entities["POLYLINE"] != 1 || res.MetresPerUnit != 0.001 {
		t.Fatalf("stats %+v", res)
	}
	// Default layer choice: names containing WALL.
	def, _ := ImportDXF(r12(), Options{Units: "mm"})
	if len(def.WallLayers) != 1 || def.WallLayers[0] != "WALLS" || len(def.Walls) != 4 {
		t.Fatalf("default layers %v", def.WallLayers)
	}
	// Without units: read as metres, with a warning.
	nou, _ := ImportDXF(r12(), Options{})
	if len(nou.Warnings) == 0 || nou.MetresPerUnit != 1 {
		t.Fatalf("unitless: %+v", nou)
	}
	// Control points replace the units: (0,0) → (100,100), (10000,0) → (110,100).
	cp, err := ImportDXF(r12(), Options{Kind: Similarity, Points: []ControlPoint{
		{Point{0, 0}, Point{100, 100}}, {Point{10000, 0}, Point{110, 100}}}})
	if err != nil || cp.Fit == nil {
		t.Fatal(err)
	}
	for _, w := range cp.Walls {
		if w[0] < 100-1e-6 || w[0] > 110+1e-6 || w[1] < 100-1e-6 || w[1] > 105+1e-6 {
			t.Fatalf("wall %v outside the fitted room", w)
		}
	}
}

// REQ-016-5: $INSUNITS, bulge arcs, nested INSERT with rotation, layer-0 inheritance.
func TestDXFBlocksAndBulges(t *testing.T) {
	res, err := ImportDXF(r2018(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.MetresPerUnit != 1 || len(res.Warnings) != 0 || res.Ignored["HATCH"] != 1 {
		t.Fatalf("header/stats: %+v", res)
	}
	var arc, wing, col int
	for _, w := range res.Walls {
		a, b := Point{w[0], w[1]}, Point{w[2], w[3]}
		switch {
		case a.X <= 2+1e-6 && b.X <= 2+1e-6 && a.Y <= 1e-6 && b.Y <= 1e-6: // the bulge: lower half circle round (1,0)
			for _, p := range []Point{a, b} {
				if r := math.Hypot(p.X-1, p.Y); math.Abs(r-1) > 1e-3 {
					t.Fatalf("bulge point %v at radius %.4f", p, r)
				}
			}
			arc++
		case math.Abs(a.X-10) < 1e-6 && math.Abs(b.X-10) < 1e-6: // WING's line, rotated to x = 10
			if math.Abs(math.Abs(b.Y-a.Y)-2) > 1e-6 {
				t.Fatalf("wing wall %v", w)
			}
			wing++
		default: // COL's circle: block base (1,1) at WING (5,0) → rotated → (10,5)
			for _, p := range []Point{a, b} {
				if r := math.Hypot(p.X-10, p.Y-5); math.Abs(r-0.5) > 1e-3 {
					t.Fatalf("column point %v at radius %.4f from (10,5)", p, r)
				}
			}
			col++
		}
	}
	if arc < 4 || wing != 1 || col < 6 { // 0.5 m circle at 5 cm chord error: 7 chords
		t.Fatalf("arc %d wing %d column %d segments: %v", arc, wing, col, res.Walls)
	}
	if res.Layers["A-WALL"] != len(res.Walls) || res.Entities["INSERT"] != 2 {
		t.Fatalf("layer inheritance: %+v", res.Layers)
	}
}

// REQ-016-5: binary DXF is refused with a hint; so is text that is not DXF.
func TestBinaryDXFRefused(t *testing.T) {
	_, err := ImportDXF([]byte("AutoCAD Binary DXF\r\n\x1a\x00\x00\x00"), Options{})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "ASCII") {
		t.Fatalf("binary: %v", err)
	}
	for _, b := range []string{"", "hello\nworld\n", "0\nSECTION\n2"} {
		if _, err := ImportDXF([]byte(b), Options{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", b, err)
		}
	}
}

// REQ-016-5: more than 5 000 walls after cleaning is refused with per-layer counts; a block that
// expands without end stops at the depth and segment limits.
func TestTooManySegments(t *testing.T) {
	kv := []any{0, "SECTION", 2, "ENTITIES"}
	for i := 0; i < MaxWalls+10; i++ {
		x := float64(i)
		kv = append(kv, 0, "LINE", 8, "WALLS", 10, x, 20, 0, 11, x, 21, 1+x/1000)
	}
	kv = append(kv, 0, "LINE", 8, "OTHER", 10, 0, 20, 0, 11, 1, 21, 1, 0, "ENDSEC", 0, "EOF")
	_, err := ImportDXF(dxfDoc(kv...), Options{Units: "m", Layers: []string{"WALLS"}})
	tm, ok := IsTooMany(err)
	if !ok || tm.Layers["WALLS"] != MaxWalls+10 {
		t.Fatalf("got %v", err)
	}
	// A block that inserts itself 10 times: 10^8 copies without the limits.
	bomb := dxfDoc(0, "SECTION", 2, "BLOCKS", 0, "BLOCK", 2, "B", 10, 0, 20, 0,
		0, "LINE", 8, "WALL", 10, 0, 20, 0, 11, 1, 21, 0,
		0, "INSERT", 2, "B", 10, 1, 20, 0, 70, 1,
		0, "INSERT", 2, "B", 10, 2, 20, 0, 0, "INSERT", 2, "B", 10, 3, 20, 0, 0, "INSERT", 2, "B", 10, 4, 20, 0,
		0, "INSERT", 2, "B", 10, 5, 20, 0, 0, "INSERT", 2, "B", 10, 6, 20, 0, 0, "INSERT", 2, "B", 10, 7, 20, 0,
		0, "INSERT", 2, "B", 10, 8, 20, 0, 0, "INSERT", 2, "B", 10, 9, 20, 0, 0, "INSERT", 2, "B", 10, 10, 20, 0,
		0, "ENDBLK", 0, "ENDSEC", 0, "SECTION", 2, "ENTITIES", 0, "INSERT", 8, "WALL", 2, "B", 10, 0, 20, 0, 0, "ENDSEC", 0, "EOF")
	if _, err := ImportDXF(bomb, Options{Units: "m"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("block bomb: %v", err)
	}
}

// REQ-016-4: GeoJSON walls and zones, with a transform.
func TestGeoJSONImport(t *testing.T) {
	doc := `{"type":"FeatureCollection","features":[
	  {"type":"Feature","geometry":{"type":"MultiLineString","coordinates":[[[0,0],[10,0],[10,5]],[[0,0],[4,0]]]},"properties":{}},
	  {"type":"Feature","geometry":{"type":"Polygon","coordinates":[[[0,0],[10,0],[10,5],[0,5],[0,0]],[[1,1],[2,1],[2,2],[1,1]]]},
	   "properties":{"id":"room-1","name":"Room 1","kind":"study","capacity":"12"}},
	  {"type":"Feature","geometry":{"type":"Point","coordinates":[1,1]},"properties":{}}]}`
	res, err := ImportGeoJSON([]byte(doc), Options{Kind: Similarity, Points: []ControlPoint{
		{Point{0, 0}, Point{20, 20}}, {Point{10, 0}, Point{40, 20}}}}) // scale 2, shift 20
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Walls) != 2 || res.Ignored["Point"] != 1 || res.Ignored["zone holes"] != 1 {
		t.Fatalf("walls %v ignored %v", res.Walls, res.Ignored)
	}
	z := res.Zones
	if len(z) != 1 || z[0].ID != "room-1" || z[0].Kind != "study" || z[0].Capacity != 12 || len(z[0].Polygon) != 4 ||
		z[0].Polygon[2] != [2]float64{40, 30} {
		t.Fatalf("zones %+v", z)
	}
	// A bare geometry works too.
	bare, err := ImportGeoJSON([]byte(`{"type":"LineString","coordinates":[[0,0],[3,4]]}`), Options{})
	if err != nil || len(bare.Walls) != 1 {
		t.Fatalf("bare: %v %v", bare, err)
	}
	if _, err := ImportGeoJSON([]byte(`{"type":`), Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("broken JSON: %v", err)
	}
}

// REQ-016-5: arbitrary input never panics, and the work stays bounded.
func FuzzDXF(f *testing.F) {
	f.Add(r12())
	f.Add(r2018())
	f.Add([]byte("0\nSECTION\n2\nENTITIES\n0\nLWPOLYLINE\n8\nW\n10\n1e308\n20\nNaN\n42\n-inf\n0\nEOF\n"))
	f.Add([]byte("0\nSECTION\n2\nENTITIES\n0\nARC\n10\n0\n20\n0\n40\n1e-300\n50\n0\n51\n360\n0\nPOLYLINE\n70\n1\n0\nEOF\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		res, err := ImportDXF(b, Options{Units: "m", Layers: []string{"W", "WALLS", "A-WALL"}})
		if err == nil && len(res.Walls) > MaxWalls {
			t.Fatalf("%d walls", len(res.Walls))
		}
	})
}
