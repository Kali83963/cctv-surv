package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"campusvision/internal/auth"
	"campusvision/internal/store"
)

// doIn sends a request as a platform admin acting in tenant (X-CV-Tenant).
func (g *gw) doIn(tok, tenant, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "198.51.100.7:4000"
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set(auth.TenantHeader, tenant)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, r)
	return w
}

func details(t *testing.T, rec store.AuditRecord) map[string]any {
	t.Helper()
	m := map[string]any{}
	if len(rec.Details) > 0 {
		if err := json.Unmarshal(rec.Details, &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

// REQ-017-1: only platform admins list and change tenants; each change is audited as
// tenant.upsert in that tenant's log; a disabled tenant's users get 403 on every /v1 route.
func TestTenantAdmin(t *testing.T) {
	g := newGateway(t)
	pa := g.tokenIn("", "platform-admin")
	demoAdmin, nedViewer := g.tokenIn("demo", "admin"), g.tokenIn("ned", "viewer")

	if w := g.do(demoAdmin, "GET", "/v1/tenants", ""); w.Code != http.StatusForbidden {
		t.Fatalf("tenant admin lists tenants: %d", w.Code)
	}
	if w := g.do(demoAdmin, "PUT", "/v1/tenants/acme", `{"name":"Acme"}`); w.Code != http.StatusForbidden {
		t.Fatalf("tenant admin creates a tenant: %d", w.Code)
	}
	w := g.do(pa, "GET", "/v1/tenants", "")
	if ts := decodeBody[[]store.Tenant](t, w); w.Code != 200 || len(ts) != 2 || ts[0].ID != "demo" || ts[1].ID != "ned" {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	for _, bad := range []struct{ path, body string }{
		{"/v1/tenants/Acme", `{"name":"Acme"}`},
		{"/v1/tenants/acme", `{"name":""}`},
		{"/v1/tenants/acme", `{"name":"Acme","timezone":"Mars/Olympus"}`},
		{"/v1/tenants/acme", `{"name":"Acme","owner":"x"}`},
	} {
		if w := g.do(pa, "PUT", bad.path, bad.body); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: %d", bad.path, bad.body, w.Code)
		}
	}
	w = g.do(pa, "PUT", "/v1/tenants/acme", `{"name":"Acme Labs","timezone":"Europe/Amsterdam"}`)
	if tn := decodeBody[store.Tenant](t, w); w.Code != 200 || tn.Name != "Acme Labs" || tn.DisabledAt != nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	rec := g.audit.last()
	if rec.Action != "tenant.upsert" || rec.TenantID != "acme" || rec.Outcome != store.OutcomeOK ||
		details(t, rec)["created"] != true || details(t, rec)["acting_from"] != "platform" {
		t.Fatalf("create audit %+v %s", rec, rec.Details)
	}

	if w := g.do(nedViewer, "GET", "/v1/sites", ""); w.Code != 200 {
		t.Fatalf("ned before disable: %d", w.Code)
	}
	if w := g.do(pa, "PUT", "/v1/tenants/ned", `{"name":"NED University","disabled":true}`); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if rec := g.audit.last(); rec.TenantID != "ned" || details(t, rec)["disabled"] != true {
		t.Fatalf("disable audit %+v", rec)
	}
	for _, path := range []string{"/v1/me", "/v1/sites", "/v1/floors/ned-1"} {
		w := g.do(nedViewer, "GET", path, "")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "tenant disabled") {
			t.Errorf("%s while disabled: %d %s", path, w.Code, w.Body)
		}
	}
	// The other tenants are untouched; enabling again restores access.
	if w := g.do(demoAdmin, "GET", "/v1/sites", ""); w.Code != 200 {
		t.Fatalf("demo while ned disabled: %d", w.Code)
	}
	if w := g.do(pa, "PUT", "/v1/tenants/ned", `{"name":"NED University"}`); w.Code != 200 {
		t.Fatalf("enable: %d", w.Code)
	}
	if w := g.do(nedViewer, "GET", "/v1/sites", ""); w.Code != 200 {
		t.Fatalf("ned after enable: %d", w.Code)
	}
}

// REQ-017-5, D5: another tenant's floors and cameras are not found on every route; writing an
// id another tenant holds is 409 "id taken", which says nothing about that tenant.
func TestCrossTenant404(t *testing.T) {
	g := newGateway(t)
	demo := g.tokenIn("demo", "admin")
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/floors/ned-1", ""},
		{"GET", "/v1/floors/ned-1/coverage", ""},
		{"GET", "/v1/floors/ned-1/quality", ""},
		{"GET", "/v1/floors/ned-1/heatmap", ""},
		{"GET", "/v1/floors/ned-1/timeseries", ""},
		{"GET", "/v1/floors/ned-1/live", ""},
		{"GET", "/v1/floors/ned-1/geometry", ""},
		{"PUT", "/v1/floors/ned-1/geometry", `{"version":1,"walls":[],"zones":[]}`},
		{"POST", "/v1/floors/ned-1/plan", "\x89PNG"},
		{"PUT", "/v1/floors/ned-1/plan/georef", `{"points":[]}`},
		{"GET", "/v1/floors/ned-1/plan/image", ""},
		{"POST", "/v1/floors/ned-1/import", "{}"},
		{"GET", "/v1/cameras/cam-ned", ""},
		{"GET", "/v1/cameras/cam-ned/snapshot", ""},
		{"POST", "/v1/cameras/cam-ned/calibration", `{"points":[]}`},
		{"PUT", "/v1/cameras/cam-ned/roi", `{"polygon":[]}`},
		{"PUT", "/v1/cameras/cam-ned/recording", `{"mode":"off"}`},
		{"GET", "/v1/cameras/cam-ned/recordings", ""},
		{"POST", "/v1/cameras", `{"id":"cam-x","floor_id":"ned-1","pose":{"x":1,"y":1,"height_m":3,"yaw_deg":0,"tilt_deg":30,"hfov_deg":90,"image_w":640,"image_h":360}}`},
		{"PUT", "/v1/buildings/b-x", `{"site_id":"ned-main","name":"X"}`},
		{"PUT", "/v1/floors/f-x", `{"building_id":"ned-b","name":"X","width_m":10,"height_m":10}`},
	} {
		w := g.do(demo, c.method, c.path, c.body)
		ok := w.Code == http.StatusNotFound || (c.method == "PUT" && strings.HasPrefix(c.path, "/v1/buildings/") && w.Code == http.StatusBadRequest) ||
			(c.method == "PUT" && strings.HasPrefix(c.path, "/v1/floors/f-") && w.Code == http.StatusBadRequest)
		if !ok {
			t.Errorf("%s %s as demo: %d %s", c.method, c.path, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "tenant") {
			t.Errorf("%s %s: the response mentions a tenant: %s", c.method, c.path, w.Body)
		}
	}
	// Lists leave the other tenant out.
	if w := g.do(demo, "GET", "/v1/sites", ""); strings.Contains(w.Body.String(), "ned-main") {
		t.Errorf("sites list shows ned: %s", w.Body)
	}
	if w := g.do(demo, "GET", "/v1/jobs", ""); strings.Contains(w.Body.String(), "job-ned") {
		t.Errorf("jobs list shows ned: %s", w.Body)
	}
	// Ids held by another tenant.
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/v1/sites/ned-main", `{"name":"Mine"}`},
		{"PUT", "/v1/buildings/ned-b", `{"site_id":"north","name":"Mine"}`},
		{"PUT", "/v1/floors/ned-1", `{"building_id":"lib","name":"Mine","width_m":10,"height_m":10}`},
		{"POST", "/v1/cameras", `{"id":"cam-ned","floor_id":"lib-g","pose":{"x":1,"y":1,"height_m":3,"yaw_deg":0,"tilt_deg":30,"hfov_deg":90,"image_w":640,"image_h":360}}`},
	} {
		w := g.do(demo, c.method, c.path, c.body)
		if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"error":"id taken"}` {
			t.Errorf("%s %s: %d %s, want 409 id taken", c.method, c.path, w.Code, w.Body)
		}
	}
	// The owner still sees its own.
	if w := g.do(g.tokenIn("ned", "viewer"), "GET", "/v1/floors/ned-1", ""); w.Code != 200 {
		t.Fatalf("ned's own floor: %d", w.Code)
	}
}

// REQ-017-8: every audit record carries the tenant the request acted in; a platform admin acting
// in another tenant is recorded there with details.acting_from.
func TestAuditPerTenant(t *testing.T) {
	g := newGateway(t)
	roi := `{"polygon":[]}`
	if w := g.do(g.tokenIn("ned", "admin"), "PUT", "/v1/cameras/cam-ned/roi", roi); w.Code != 200 {
		t.Fatalf("ned admin: %d %s", w.Code, w.Body)
	}
	if rec := g.audit.last(); rec.TenantID != "ned" || details(t, rec)["acting_from"] != nil {
		t.Errorf("ned record %+v", rec)
	}
	if w := g.do(g.tokenIn("demo", "admin"), "PUT", "/v1/cameras/cam-lib/roi", roi); w.Code != 200 {
		t.Fatalf("demo admin: %d", w.Code)
	}
	if rec := g.audit.last(); rec.TenantID != "demo" {
		t.Errorf("demo record %+v", rec)
	}
	pa := g.tokenIn("demo", "platform-admin", "admin")
	if w := g.doIn(pa, "ned", "PUT", "/v1/cameras/cam-ned/roi", roi); w.Code != 200 {
		t.Fatalf("platform admin in ned: %d %s", w.Code, w.Body)
	}
	if rec := g.audit.last(); rec.TenantID != "ned" || details(t, rec)["acting_from"] != "demo" || rec.Action != "camera.roi" {
		t.Errorf("acting record %+v %s", rec, rec.Details)
	}
	// Acting in ned, the demo camera is another tenant's.
	if w := g.doIn(pa, "ned", "GET", "/v1/cameras/cam-lib", ""); w.Code != http.StatusNotFound {
		t.Errorf("platform admin in ned reads a demo camera: %d", w.Code)
	}
	// A tenant user naming a tenant is refused and recorded in its own log.
	if w := g.doIn(g.tokenIn("demo", "admin"), "ned", "GET", "/v1/sites", ""); w.Code != http.StatusForbidden {
		t.Errorf("tenant admin with header: %d", w.Code)
	}
	if rec := g.audit.last(); rec.TenantID != "demo" || rec.Outcome != store.OutcomeDenied {
		t.Errorf("header refusal %+v", rec)
	}
}

// REQ-017-6: GET /v1/me names the tenant; platform admins also get every tenant.
func TestMeTenant(t *testing.T) {
	g := newGateway(t)
	w := g.do(g.tokenIn("ned", "viewer"), "GET", "/v1/me", "")
	me := decodeBody[map[string]any](t, w)
	if tn, _ := me["tenant"].(map[string]any); w.Code != 200 || tn["id"] != "ned" || tn["name"] != "NED University" || me["tenants"] != nil {
		t.Fatalf("ned viewer: %d %s", w.Code, w.Body)
	}
	if w := g.do(g.tokenIn("", "viewer"), "GET", "/v1/me", ""); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "no tenant assigned") {
		t.Fatalf("no tenant: %d %s", w.Code, w.Body)
	}
	pa := g.tokenIn("demo", "platform-admin")
	w = g.doIn(pa, "ned", "GET", "/v1/me", "")
	me = decodeBody[map[string]any](t, w)
	ts, _ := me["tenants"].([]any)
	if tn, _ := me["tenant"].(map[string]any); w.Code != 200 || tn["id"] != "ned" || me["acting_from"] != "demo" || len(ts) != 2 {
		t.Fatalf("platform admin: %d %s", w.Code, w.Body)
	}
}
