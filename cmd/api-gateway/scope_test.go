package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// REQ-013-5: a resource outside the caller's scope answers exactly like one that does not exist.
func TestOutOfScopeIs404(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "building:lib") // everything, but only in the library
	missing := g.do(admin, "GET", "/v1/floors/no-such-floor", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing floor: %d", missing.Code)
	}
	reads := []string{
		"/v1/floors/gym-1", "/v1/floors/gym-1/coverage", "/v1/floors/gym-1/heatmap", "/v1/floors/gym-1/timeseries",
		"/v1/floors/gym-1/live", "/v1/cameras/cam-gym", "/v1/cameras/cam-gym/snapshot", "/v1/floors/hall-1",
	}
	for _, p := range reads {
		w := g.do(admin, "GET", p, "")
		if w.Code != http.StatusNotFound || w.Body.String() != missing.Body.String() {
			t.Errorf("GET %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	for _, p := range []string{"/v1/floors/lib-g", "/v1/floors/lib-g/coverage", "/v1/cameras/cam-lib", "/v1/cameras/cam-lib/snapshot"} {
		if w := g.do(admin, "GET", p, ""); w.Code != http.StatusOK {
			t.Errorf("in scope GET %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	pose := `"pose":{"x":2,"y":3,"height_m":4,"yaw_deg":30,"tilt_deg":25,"hfov_deg":90,"image_w":640,"image_h":360}`
	writes := []struct{ method, path, body string }{
		{"POST", "/v1/cameras", `{"id":"cam-new","floor_id":"gym-1",` + pose + `}`}, // create out of scope
		{"POST", "/v1/cameras", `{"id":"cam-lib","floor_id":"gym-1",` + pose + `}`}, // move out of scope
		{"POST", "/v1/cameras", `{"id":"cam-gym","floor_id":"lib-g",` + pose + `}`}, // move into scope
		{"POST", "/v1/cameras/cam-gym/calibration", `{"points":[]}`},
		{"POST", "/v1/cameras/cam-gym/calibration?dry_run=true", `{"points":[]}`},
		{"PUT", "/v1/cameras/cam-gym/roi", `{"polygon":[]}`},
	}
	for _, c := range writes {
		before := len(g.audit.recs)
		if w := g.do(admin, c.method, c.path, c.body); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
		if c.path != "/v1/cameras/cam-gym/calibration?dry_run=true" && (len(g.audit.recs) != before+1 || g.audit.last().Outcome != "denied") {
			t.Errorf("%s %s: attempt not audited as denied: %+v", c.method, c.path, g.audit.last())
		}
	}
	if c, _ := g.st.GetCamera(t.Context(), "cam-lib"); c.FloorID != "lib-g" {
		t.Fatal("camera moved out of scope")
	}
	if _, err := g.st.GetCamera(t.Context(), "cam-new"); err == nil {
		t.Fatal("camera created out of scope")
	}
	// No scope at all: nothing exists.
	if w := g.do(g.token("admin"), "GET", "/v1/floors/lib-g", ""); w.Code != http.StatusNotFound {
		t.Fatalf("no scope: %d", w.Code)
	}
	// The audit log spans all sites: it needs scope "*".
	if w := g.do(admin, "GET", "/v1/audit", ""); w.Code != http.StatusForbidden {
		t.Fatalf("scoped audit read: %d", w.Code)
	}
	if w := g.do(g.token("admin", "*"), "GET", "/v1/audit", ""); w.Code != http.StatusOK {
		t.Fatalf("audit read: %d", w.Code)
	}
}

// REQ-013-5: lists hold only what is in scope.
func TestListsFiltered(t *testing.T) {
	g := newGateway(t)
	type building struct {
		ID string `json:"id"`
	}
	type site struct {
		ID        string     `json:"id"`
		Buildings []building `json:"buildings"`
	}
	sites := func(scope ...string) map[string][]string {
		var out []site
		w := g.do(g.token("viewer", scope...), "GET", "/v1/sites", "")
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, w.Body.String())
		}
		m := map[string][]string{}
		for _, s := range out {
			for _, b := range s.Buildings {
				m[s.ID] = append(m[s.ID], b.ID)
			}
		}
		return m
	}
	jobs := func(scope ...string) []string {
		var out []struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(g.do(g.token("viewer", scope...), "GET", "/v1/jobs", "").Body.Bytes(), &out)
		var ids []string
		for _, j := range out {
			ids = append(ids, j.ID)
		}
		return ids
	}
	check := func(name string, got, want any) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Errorf("%s: %s, want %s", name, gb, wb)
		}
	}
	check("sites *", sites("*"), map[string][]string{"north": {"gym", "lib"}, "south": {"hall"}})
	check("sites site:north", sites("site:north"), map[string][]string{"north": {"gym", "lib"}})
	check("sites building:lib", sites("building:lib"), map[string][]string{"north": {"lib"}})
	check("sites lib + south", sites("building:lib", "site:south"), map[string][]string{"north": {"lib"}, "south": {"hall"}})
	check("sites none", sites(), map[string][]string{})
	check("jobs *", jobs("*"), []string{"job-lib", "job-gym", "job-hall"})
	check("jobs building:lib", jobs("building:lib"), []string{"job-lib"})
	check("jobs site:south", jobs("site:south"), []string{"job-hall"})
	check("jobs none", jobs(), nil)
}
