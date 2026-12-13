package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"campusvision/internal/auth"
)

// REQ-013-4: every /v1 route is in the route table with exactly one known permission, and no
// /v1 route is registered anywhere else (deny by default).
func TestEveryRouteHasPermission(t *testing.T) {
	g := newGateway(t)
	seen := map[string]bool{}
	for _, rt := range g.api.routeTable() {
		if seen[rt.pattern] {
			t.Errorf("%s registered twice", rt.pattern)
		}
		seen[rt.pattern] = true
		if !slices.Contains(auth.AllPermissions, rt.perm) {
			t.Errorf("%s: unknown permission %q", rt.pattern, rt.perm)
		}
		if method, path, ok := strings.Cut(rt.pattern, " "); !ok || method == "" || !strings.HasPrefix(path, "/v1/") {
			t.Errorf("%s: pattern must be \"METHOD /v1/...\"", rt.pattern)
		}
		if rt.handler == nil {
			t.Errorf("%s: no handler", rt.pattern)
		}
	}
	// Any registration with a literal /v1 pattern outside the table bypasses the guard.
	direct := regexp.MustCompile(`\.Handle(Func)?\(\s*"[A-Z]*\s*/v1/`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		if direct.Match(b) {
			t.Errorf("%s registers a /v1 route outside the route table", f)
		}
	}
}

// REQ-013-4: every route × every role, against SPEC-013 D4 written out independently here.
func TestRolePermissionMatrix(t *testing.T) {
	all := []string{"viewer", "operator", "security", "admin"}
	want := map[string][]string{
		"GET /v1/me":                        all,
		"GET /v1/tenants":                   {}, // platform-admin only (TestTenantAdmin)
		"PUT /v1/tenants/{id}":              {},
		"GET /v1/sites":                     all,
		"GET /v1/floors/{id}":               all,
		"GET /v1/floors/{id}/coverage":      all,
		"GET /v1/floors/{id}/quality":       all,
		"GET /v1/floors/{id}/heatmap":       all,
		"GET /v1/floors/{id}/timeseries":    all,
		"GET /v1/jobs":                      all,
		"GET /v1/cameras/{id}":              all,
		"GET /v1/floors/{id}/live":          {"operator", "security", "admin"},
		"GET /v1/cameras/{id}/snapshot":     {"security", "admin"},
		"POST /v1/cameras":                  {"admin"},
		"POST /v1/cameras/{id}/calibration": {"admin"},
		"PUT /v1/cameras/{id}/roi":          {"admin"},
		"PUT /v1/cameras/{id}/recording":    {"admin"},
		"GET /v1/cameras/{id}/recordings":   {"security", "admin"},
		"GET /v1/recording/storage":         {"admin"},
		"POST /v1/onvif/probe":              {"admin"},
		"POST /v1/onvif/discover":           {"admin"},
		"GET /v1/audit":                     {"admin"},
		"PUT /v1/sites/{id}":                {"admin"},
		"PUT /v1/buildings/{id}":            {"admin"},
		"PUT /v1/floors/{id}":               {"admin"},
		"GET /v1/floors/{id}/geometry":      all,
		"PUT /v1/floors/{id}/geometry":      {"admin"},
		"POST /v1/floors/{id}/plan":         {"admin"},
		"PUT /v1/floors/{id}/plan/georef":   {"admin"},
		"GET /v1/floors/{id}/plan/image":    all,
		"POST /v1/floors/{id}/import":       {"admin"},
	}
	g := newGateway(t)
	table := g.api.routeTable()
	if len(table) != len(want) {
		t.Fatalf("route table has %d routes, the matrix %d: add new routes to this test", len(table), len(want))
	}
	// The same guards over stub handlers: this tests authorization, not the handlers.
	mux := http.NewServeMux()
	for _, rt := range table {
		if _, ok := want[rt.pattern]; !ok {
			t.Fatalf("%s is not in the matrix", rt.pattern)
		}
		mux.Handle(rt.pattern, g.api.auth.Guard(rt.perm, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(299) })))
	}
	g.mux = mux
	for pattern, allowed := range want {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "x")
		if w := g.do("", method, path, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d", pattern, w.Code)
		}
		for _, role := range append(all, "none") {
			w := g.do(g.token(role, "*"), method, path, "")
			ok := slices.Contains(allowed, role) || (role == "none" && pattern == "GET /v1/me")
			if ok && w.Code != 299 || !ok && w.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d (allowed %v)", pattern, role, w.Code, ok)
			}
		}
	}
}
