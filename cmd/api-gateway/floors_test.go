package main

import (
	"bytes"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"campusvision/internal/floorplan"
	"campusvision/internal/store"
)

func decodeBody[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return v
}

// REQ-016-1: sites, buildings and floors are created and renamed within scope; nothing moves.
func TestHierarchyUpsert(t *testing.T) {
	g := newGateway(t)
	admin, north := g.token("admin", "*"), g.token("admin", "site:north")
	lib := g.token("admin", "building:lib")
	steps := []struct {
		name, tok, method, path, body string
		code                          int
		action, outcome               string
	}{
		{"site", admin, "PUT", "/v1/sites/east", `{"name":"East","timezone":"Europe/Amsterdam"}`, 200, "site.upsert", store.OutcomeOK},
		{"site needs *", north, "PUT", "/v1/sites/north", `{"name":"N"}`, 403, "site.upsert", store.OutcomeDenied},
		{"bad tz", admin, "PUT", "/v1/sites/west", `{"name":"W","timezone":"Mars/Olympus"}`, 400, "site.upsert", store.OutcomeError},
		{"bad id", admin, "PUT", "/v1/sites/West", `{"name":"W"}`, 400, "site.upsert", store.OutcomeError},
		{"building", north, "PUT", "/v1/buildings/lab", `{"site_id":"north","name":"Lab"}`, 200, "building.upsert", store.OutcomeOK},
		{"building out of scope", north, "PUT", "/v1/buildings/annex", `{"site_id":"south","name":"Annex"}`, 404, "building.upsert", store.OutcomeDenied},
		{"rename own building", lib, "PUT", "/v1/buildings/lib", `{"site_id":"north","name":"Library"}`, 200, "building.upsert", store.OutcomeOK},
		{"building cannot move", admin, "PUT", "/v1/buildings/lib", `{"site_id":"south","name":"Library"}`, 409, "building.upsert", store.OutcomeError},
		{"unknown site", admin, "PUT", "/v1/buildings/x", `{"site_id":"nowhere","name":"X"}`, 400, "building.upsert", store.OutcomeError},
		{"floor", north, "PUT", "/v1/floors/lab-1", `{"building_id":"lab","name":"Lab 1","width_m":20,"height_m":10}`, 200, "floor.upsert", store.OutcomeOK},
		{"floor out of scope", lib, "PUT", "/v1/floors/lab-2", `{"building_id":"lab","name":"Lab 2","width_m":20,"height_m":10}`, 404, "floor.upsert", store.OutcomeDenied},
		{"existing floor elsewhere", lib, "PUT", "/v1/floors/hall-1", `{"building_id":"lib","name":"H","width_m":20,"height_m":10}`, 404, "floor.upsert", store.OutcomeDenied},
		{"floor cannot move", admin, "PUT", "/v1/floors/lib-g", `{"building_id":"gym","name":"G","width_m":40,"height_m":30}`, 409, "floor.upsert", store.OutcomeError},
		{"bad grid", admin, "PUT", "/v1/floors/lab-1", `{"building_id":"lab","name":"Lab 1","width_m":-1,"height_m":10}`, 400, "floor.upsert", store.OutcomeError},
		{"no building", admin, "PUT", "/v1/floors/lab-3", `{"name":"Lab 3","width_m":20,"height_m":10}`, 400, "floor.upsert", store.OutcomeError},
		{"unknown field", admin, "PUT", "/v1/floors/lab-1", `{"building_id":"lab","name":"L","width_m":20,"height_m":10,"walls":[]}`, 400, "floor.upsert", store.OutcomeError},
	}
	for _, s := range steps {
		before := len(g.audit.recs)
		w := g.do(s.tok, s.method, s.path, s.body)
		if w.Code != s.code {
			t.Errorf("%s: %d %s", s.name, w.Code, w.Body)
			continue
		}
		rec := g.audit.last()
		if len(g.audit.recs) != before+1 || rec.Action != s.action || rec.Outcome != s.outcome {
			t.Errorf("%s: audit %+v", s.name, rec)
		}
	}
	// The new floor is readable, with a default 0.5 m cell; the scope check covers it.
	w := g.do(north, "GET", "/v1/floors/lab-1", "")
	fl := decodeBody[store.Floor](t, w)
	if w.Code != 200 || fl.SiteID != "north" || fl.CellM != 0.5 || fl.WidthM != 20 {
		t.Fatalf("lab-1: %d %+v", w.Code, fl)
	}
	if w := g.do(lib, "GET", "/v1/floors/lab-1", ""); w.Code != 404 {
		t.Fatalf("lab-1 as lib: %d", w.Code)
	}
}

// REQ-016-7: a floor's grid cannot change once the floor has analytics data; the name can.
func TestGridFixedWithData(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "*")
	oldest := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	g.st.ff().dataRange["lib-g"] = [2]time.Time{oldest, oldest.Add(4 * time.Hour)}
	w := g.do(admin, "PUT", "/v1/floors/lib-g", `{"building_id":"lib","name":"Library G","width_m":50,"height_m":30}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "2026-12-01T08:00:00Z") || !strings.Contains(w.Body.String(), "2026-12-01T12:00:00Z") {
		t.Fatalf("grid change with data: %d %s", w.Code, w.Body)
	}
	if w := g.do(admin, "PUT", "/v1/floors/lib-g", `{"building_id":"lib","name":"Library ground","width_m":40,"height_m":30}`); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, w.Body)
	}
	if w := g.do(admin, "PUT", "/v1/floors/gym-1", `{"building_id":"gym","name":"Gym 1","width_m":50,"height_m":30}`); w.Code != 200 {
		t.Fatalf("grid change without data: %d %s", w.Code, w.Body)
	}
}

func ftoa(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func testPNG(t *testing.T, w, h int, meta string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	if meta == "" {
		return b
	}
	// A tEXt chunk right after IHDR.
	chunk := []byte{0, 0, 0, byte(len(meta)), 't', 'E', 'X', 't'}
	chunk = append(chunk, meta...)
	crc := crc32.ChecksumIEEE(chunk[4:])
	chunk = append(chunk, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
	return append(append(append([]byte{}, b[:33]...), chunk...), b[33:]...)
}

// REQ-016-2, REQ-016-3: a plan is uploaded without its metadata, georeferenced (dry run first),
// and shows in the floor response.
func TestPlanUpload(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "*")
	if w := g.do(admin, "POST", "/v1/floors/lib-g/plan", `<svg xmlns="http://www.w3.org/2000/svg"/>`); w.Code != 400 {
		t.Fatalf("svg: %d", w.Code)
	}
	if rec := g.audit.last(); rec.Action != "floor.plan" || rec.Outcome != store.OutcomeError {
		t.Fatalf("audit %+v", rec)
	}
	// A plan for a floor out of scope looks like a missing floor.
	if w := g.do(g.token("admin", "site:south"), "POST", "/v1/floors/lib-g/plan", string(testPNG(t, 8, 8, ""))); w.Code != 404 {
		t.Fatalf("out of scope: %d", w.Code)
	}
	// Georeferencing needs a plan.
	if w := g.do(admin, "PUT", "/v1/floors/lib-g/plan/georef", `{"points":[{"source":{"x":0,"y":0},"floor":{"x":0,"y":0}},{"source":{"x":1,"y":0},"floor":{"x":1,"y":0}}]}`); w.Code != 400 {
		t.Fatalf("georef without plan: %d", w.Code)
	}
	w := g.do(admin, "POST", "/v1/floors/lib-g/plan", string(testPNG(t, 2000, 1500, "Author\x00Jane Doe")))
	meta := decodeBody[store.PlanMeta](t, w)
	if w.Code != 200 || meta.ContentType != "image/png" || meta.WidthPx != 2000 || meta.HeightPx != 1500 || meta.Transform != nil {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if rec := g.audit.last(); rec.Outcome != store.OutcomeOK || !strings.Contains(string(rec.Details), `"width_px":2000`) {
		t.Fatalf("audit %+v", rec)
	}
	if data, _, _, _ := g.st.GetPlanImage(t.Context(), "lib-g"); bytes.Contains(data, []byte("Jane Doe")) {
		t.Fatal("metadata stored")
	}
	// 50 px per metre, origin at the bottom-left: (0,1500) px → (0,0) m, (2000,0) px → (40,30) m.
	pts := `[{"source":{"x":0,"y":1500},"floor":{"x":0,"y":0}},{"source":{"x":2000,"y":0},"floor":{"x":40,"y":30}}]`
	before := len(g.audit.recs)
	w = g.do(admin, "PUT", "/v1/floors/lib-g/plan/georef", `{"points":`+pts+`,"dry_run":true}`)
	fit := decodeBody[struct {
		Transform [6]float64 `json:"transform"`
		RMS       float64    `json:"rms_error_m"`
	}](t, w)
	if w.Code != 200 || fit.RMS > 1e-9 || len(g.audit.recs) != before {
		t.Fatalf("dry run: %d %s (audit %d → %d)", w.Code, w.Body, before, len(g.audit.recs))
	}
	if pm, _ := g.st.GetPlanMeta(t.Context(), "lib-g"); pm.Transform != nil {
		t.Fatal("dry run stored the transform")
	}
	if w := g.do(admin, "PUT", "/v1/floors/lib-g/plan/georef", `{"points":`+pts+`}`); w.Code != 200 {
		t.Fatalf("georef: %d %s", w.Code, w.Body)
	}
	if rec := g.audit.last(); rec.Action != "floor.georef" || rec.Outcome != store.OutcomeOK {
		t.Fatalf("audit %+v", rec)
	}
	pm, _ := g.st.GetPlanMeta(t.Context(), "lib-g")
	if pm.Transform == nil || pm.Transform.Apply(floorplan.Point{X: 1000, Y: 750}) != (floorplan.Point{X: 20, Y: 15}) {
		t.Fatalf("stored transform %+v", pm.Transform)
	}
	// Collinear affine points are refused.
	if w := g.do(admin, "PUT", "/v1/floors/lib-g/plan/georef", `{"transform":"affine","points":[{"source":{"x":0,"y":0},"floor":{"x":0,"y":0}},{"source":{"x":1,"y":1},"floor":{"x":1,"y":1}},{"source":{"x":2,"y":2},"floor":{"x":2,"y":2}}]}`); w.Code != 400 {
		t.Fatalf("collinear: %d", w.Code)
	}
	// Over the size limit: 413.
	if w := g.do(admin, "POST", "/v1/floors/lib-g/plan", strings.Repeat("x", 20<<20+1)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d", w.Code)
	}
}

// REQ-016-9: the plan image is served with an ETag and private caching, within scope.
func TestPlanImage(t *testing.T) {
	g := newGateway(t)
	admin, viewer := g.token("admin", "*"), g.token("viewer", "site:north")
	if w := g.do(viewer, "GET", "/v1/floors/lib-g/plan/image", ""); w.Code != 404 {
		t.Fatalf("no plan: %d", w.Code)
	}
	img := testPNG(t, 30, 20, "")
	if w := g.do(admin, "POST", "/v1/floors/lib-g/plan", string(img)); w.Code != 200 {
		t.Fatalf("upload: %d", w.Code)
	}
	w := g.do(viewer, "GET", "/v1/floors/lib-g/plan/image", "")
	etag := w.Header().Get("ETag")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || etag == "" ||
		w.Header().Get("Cache-Control") != "private, max-age=300" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("image: %d %v", w.Code, w.Header())
	}
	if _, err := png.Decode(w.Body); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/v1/floors/lib-g/plan/image", nil)
	r.Header.Set("Authorization", "Bearer "+viewer)
	r.Header.Set("If-None-Match", etag)
	rw := httptest.NewRecorder()
	g.mux.ServeHTTP(rw, r)
	if rw.Code != http.StatusNotModified || rw.Body.Len() != 0 {
		t.Fatalf("If-None-Match: %d", rw.Code)
	}
	if w := g.do(g.token("viewer", "site:south"), "GET", "/v1/floors/lib-g/plan/image", ""); w.Code != 404 {
		t.Fatalf("out of scope: %d", w.Code)
	}
}

// REQ-016-4: import converts and reports, and stores nothing; it is not audited.
func TestImportStoresNothing(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "*")
	gj := `{"type":"FeatureCollection","features":[
	 {"type":"Feature","properties":{"kind":"wall"},"geometry":{"type":"LineString","coordinates":[[1,1],[10,1],[10,8]]}},
	 {"type":"Feature","properties":{"id":"study","name":"Study","kind":"study","capacity":20},"geometry":{"type":"Polygon","coordinates":[[[2,2],[8,2],[8,6],[2,6],[2,2]]]}},
	 {"type":"Feature","properties":{"kind":"wall"},"geometry":{"type":"LineString","coordinates":[[35,25],[90,25]]}}]}`
	before := len(g.audit.recs)
	w := g.do(admin, "POST", "/v1/floors/lib-g/import?format=geojson", gj)
	res := decodeBody[struct {
		Walls        [][4]float64 `json:"walls"`
		Zones        []struct{ ID string }
		WallsOutside []int `json:"walls_outside"`
	}](t, w)
	if w.Code != 200 || len(res.Walls) != 3 || len(res.Zones) != 1 || res.Zones[0].ID != "study" ||
		len(res.WallsOutside) != 1 || res.WallsOutside[0] != 2 {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	geom, _ := g.st.GetGeometry(t.Context(), "lib-g")
	if len(geom.Walls) != 0 || len(geom.Zones) != 0 || geom.Version != 1 || len(g.audit.recs) != before {
		t.Fatalf("import stored something: %+v, audit %d → %d", geom, before, len(g.audit.recs))
	}
	for name, path := range map[string]string{
		"format": "/v1/floors/lib-g/import?format=svg",
		"points": "/v1/floors/lib-g/import?format=dxf&points=nope",
		"units":  "/v1/floors/lib-g/import?format=dxf&units=furlong",
	} {
		if w := g.do(admin, "POST", path, "0\nEOF\n"); w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// Too many walls: 422 with the count per layer, so fewer layers can be picked.
	var dxf strings.Builder
	dxf.WriteString("0\nSECTION\n2\nENTITIES\n")
	for i := range 5001 {
		y := float64(i%100) * 0.2
		x := float64(i/100) * 0.5
		dxf.WriteString("0\nLINE\n8\nWALLS\n10\n" + ftoa(x) + "\n20\n" + ftoa(y) + "\n11\n" + ftoa(x+0.3) + "\n21\n" + ftoa(y) + "\n")
	}
	dxf.WriteString("0\nENDSEC\n0\nEOF\n")
	w = g.do(admin, "POST", "/v1/floors/lib-g/import?format=dxf&units=m", dxf.String())
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"WALLS":5001`) {
		t.Fatalf("too many: %d %s", w.Code, w.Body)
	}
}

// REQ-016-6: geometry is saved at the version read; every problem is listed; FOVs are recomputed
// and the change is audited.
func TestGeometryEndpoint(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "*")
	w := g.do(g.token("viewer", "site:north"), "GET", "/v1/floors/lib-g/geometry", "")
	geom := decodeBody[store.Geometry](t, w)
	if w.Code != 200 || geom.Version != 1 || geom.Grid.WidthM != 40 {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	bad := `{"version":1,"walls":[[0,0,0,0],[0,0,60,0]],"zones":[{"id":"Z","name":"","kind":"pool","capacity":-1,"polygon":[[0,0],[1,0]]}]}`
	w = g.do(admin, "PUT", "/v1/floors/lib-g/geometry", bad)
	ve := decodeBody[struct {
		Problems []struct {
			Item  string `json:"item"`
			Index int    `json:"index"`
		} `json:"problems"`
	}](t, w)
	if w.Code != 400 || len(ve.Problems) < 6 {
		t.Fatalf("invalid: %d %s", w.Code, w.Body)
	}
	good := `{"version":1,"walls":[[0,10,20,10]],"zones":[{"id":"study","name":"Study","kind":"study","capacity":20,"polygon":[[1,1],[9,1],[9,8],[1,8]]}]}`
	w = g.do(admin, "PUT", "/v1/floors/lib-g/geometry", good)
	res := decodeBody[struct {
		Version        int      `json:"version"`
		FOVsRecomputed int      `json:"fovs_recomputed"`
		Warnings       []string `json:"warnings"`
	}](t, w)
	if w.Code != 200 || res.Version != 2 || res.FOVsRecomputed != 1 || res.Warnings == nil {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	rec := g.audit.last()
	if rec.Action != "floor.geometry" || rec.Outcome != store.OutcomeOK || !strings.Contains(string(rec.Details), `"new_version":2`) {
		t.Fatalf("audit %+v", rec)
	}
	// A second save at the old version is a conflict.
	if w := g.do(admin, "PUT", "/v1/floors/lib-g/geometry", good); w.Code != 409 || !strings.Contains(w.Body.String(), "version 2") {
		t.Fatalf("stale save: %d %s", w.Code, w.Body)
	}
	if w := g.do(g.token("admin", "site:south"), "PUT", "/v1/floors/lib-g/geometry", strings.Replace(good, `"version":1`, `"version":2`, 1)); w.Code != 404 {
		t.Fatalf("out of scope: %d", w.Code)
	}
	if geom, _ := g.st.GetGeometry(t.Context(), "lib-g"); geom.Version != 2 || len(geom.Walls) != 1 {
		t.Fatalf("stored %+v", geom)
	}
}
