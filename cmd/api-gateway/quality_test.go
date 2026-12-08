package main

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"

	"campusvision/internal/fusion"
	"campusvision/internal/geo"
	"campusvision/internal/store"
)

type qualityBody struct {
	Grid            geo.Grid        `json:"grid"`
	DetectorInputPx int             `json:"detector_input_px"`
	Thresholds      map[string]any  `json:"thresholds"`
	Cells           [][5]any        `json:"cells"`
	AreaM2          store.BandAreas `json:"area_m2"`
}

func (g *gw) quality(t *testing.T, tok, floor string) qualityBody {
	t.Helper()
	w := g.do(tok, "GET", "/v1/floors/"+floor+"/quality", "")
	if w.Code != http.StatusOK {
		t.Fatalf("quality %s: %d %s", floor, w.Code, w.Body.String())
	}
	var q qualityBody
	if err := json.Unmarshal(w.Body.Bytes(), &q); err != nil {
		t.Fatal(err)
	}
	return q
}

// REQ-015-7: bands follow the thresholds, areas add up, scope applies, a fine grid over 50 000
// cells falls back to 1 m, and DETECTOR_INPUT_PX scales the heights (REQ-015-10).
func TestQualityAPI(t *testing.T) {
	g := newGateway(t)
	viewer := g.token("viewer", "*")
	q := g.quality(t, viewer, "lib-g")
	if q.DetectorInputPx != 640 || q.Thresholds["good_px"] != 64.0 || q.Thresholds["fair_px"] != 32.0 || q.Grid.Cell != 0.5 {
		t.Fatalf("header: %+v", q)
	}
	count := map[string]int{}
	px := map[[2]int]float64{}
	for _, c := range q.Cells {
		v, band := c[3].(float64), c[4].(string)
		if c[2] != "cam-lib" || fusion.BandOf(v).String() != band {
			t.Fatalf("cell %v", c)
		}
		count[band]++
		px[[2]int{int(c[0].(float64)), int(c[1].(float64))}] = v
	}
	if count["good"] == 0 || count["fair"] == 0 || count["poor"] == 0 {
		t.Fatalf("want all bands, got %v", count)
	}
	if q.AreaM2.Good != float64(count["good"])*0.25 || q.AreaM2.Fair != float64(count["fair"])*0.25 || q.AreaM2.Poor != float64(count["poor"])*0.25 {
		t.Fatalf("areas %+v for %v", q.AreaM2, count)
	}

	// Out of scope looks like not found.
	if w := g.do(g.token("viewer", "building:gym"), "GET", "/v1/floors/lib-g/quality", ""); w.Code != http.StatusNotFound {
		t.Fatalf("out of scope: %d", w.Code)
	}

	// A wall across the view: cells behind it drop out once the configuration changes.
	g.st.mu.Lock()
	fl := g.st.floors["lib-g"]
	fl.Walls = json.RawMessage(`{"type":"MultiLineString","coordinates":[[[0,8],[40,8]]]}`)
	g.st.floors["lib-g"] = fl
	g.st.version++
	g.st.mu.Unlock()
	walled := g.quality(t, viewer, "lib-g")
	if len(walled.Cells) == 0 || len(walled.Cells) >= len(q.Cells) {
		t.Fatalf("wall: %d cells, before %d", len(walled.Cells), len(q.Cells))
	}
	for _, c := range walled.Cells {
		if y := q.Grid.OriginY + (c[1].(float64)+0.5)*q.Grid.Cell; y > 8 {
			t.Fatalf("cell %v behind the wall", c)
		}
	}

	// 150 m × 100 m at 0.5 m is 60 000 cells: the layer uses 1 m.
	g.st.mu.Lock()
	g.st.floors["big"] = store.Floor{ID: "big", BuildingID: "lib", SiteID: "north", WidthM: 150, HeightM: 100, CellM: 0.5}
	g.st.mu.Unlock()
	if big := g.quality(t, viewer, "big"); big.Grid.Cell != 1 || big.Grid.NX != 150 || big.Grid.NY != 100 {
		t.Fatalf("coarse grid %+v", big.Grid)
	}

	// A smaller detector input scales every height by 416/640.
	g2 := newGateway(t)
	g2.api.detectorPx = 416
	q2 := g2.quality(t, g2.token("viewer", "*"), "lib-g")
	if q2.DetectorInputPx != 416 || len(q2.Cells) != len(q.Cells) {
		t.Fatalf("416: %d, %d cells", q2.DetectorInputPx, len(q2.Cells))
	}
	for _, c := range q2.Cells {
		k := [2]int{int(c[0].(float64)), int(c[1].(float64))}
		if want := px[k] * 416 / 640; math.Abs(c[3].(float64)-want) > 0.2 {
			t.Fatalf("cell %v: %v px, want %.1f", k, c[3], want)
		}
	}
}

// REQ-015-8: coverage adds band areas (floor and zones) and each camera's suggested range: the
// farthest owned cell that is not poor, rounded down to 0.5 m.
func TestCoverageQuality(t *testing.T) {
	g := newGateway(t)
	g.st.mu.Lock()
	fl := g.st.floors["lib-g"]
	fl.Zones = []store.Zone{{ID: "z1", Name: "Front", Geometry: json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[20,0],[20,15],[0,15],[0,0]]]}`)}}
	g.st.floors["lib-g"] = fl
	g.st.coverZones = []store.ZoneCoverage{{ZoneID: "z1", Name: "Front"}}
	g.st.mu.Unlock()
	viewer := g.token("viewer", "*")
	w := g.do(viewer, "GET", "/v1/floors/lib-g/coverage", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var cv store.Coverage
	if err := json.Unmarshal(w.Body.Bytes(), &cv); err != nil {
		t.Fatal(err)
	}
	q := g.quality(t, viewer, "lib-g")
	if cv.QualityAreaM2 == nil || *cv.QualityAreaM2 != q.AreaM2 {
		t.Fatalf("floor areas %+v, quality %+v", cv.QualityAreaM2, q.AreaM2)
	}
	var zone store.BandAreas
	far := 0.0
	cam, _ := g.st.GetCamera(t.Context(), "cam-lib")
	for _, c := range q.Cells {
		p := q.Grid.Center(int(c[0].(float64)), int(c[1].(float64)))
		band := fusion.BandOf(c[3].(float64))
		if p.X < 20 && p.Y < 15 {
			addBand(&zone, band, 0.25)
		}
		if band != fusion.BandPoor {
			far = math.Max(far, geo.Dist(p, cam.Position))
		}
	}
	roundAreas(&zone)
	if len(cv.Zones) != 1 || cv.Zones[0].QualityAreaM2 == nil || *cv.Zones[0].QualityAreaM2 != zone {
		t.Fatalf("zone areas %+v, want %+v", cv.Zones[0].QualityAreaM2, zone)
	}
	if len(cv.Cameras) != 1 || cv.Cameras[0].CameraID != "cam-lib" || cv.Cameras[0].SuggestedMaxRangeM == nil ||
		*cv.Cameras[0].SuggestedMaxRangeM != math.Floor(far*2)/2 || *cv.Cameras[0].SuggestedMaxRangeM >= cv.Cameras[0].MaxRangeM {
		t.Fatalf("cameras %+v (far %.2f)", cv.Cameras, far)
	}
}
