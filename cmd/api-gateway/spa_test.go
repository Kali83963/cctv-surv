package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// REQ-018-11: unknown non-API paths serve index.html; /v1/* and /auth/* are never shadowed.
func TestSPAFallback(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<!doctype html>APP")
	write("assets/index-abc.js", "console.log(1)")
	write("classic/index.html", "<!doctype html>CLASSIC")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"ok": "me"}) })
	mux.Handle("GET /", spaHandler(dir))

	cases := []struct {
		path, want, ctype string
		status            int
	}{
		{"/", "APP", "text/html", 200},
		{"/floors/library-g", "APP", "text/html", 200},                // deep link
		{"/cameras/cam-1?x=1", "APP", "text/html", 200},               // with a query
		{"/assets/index-abc.js", "console.log(1)", "javascript", 200}, // a file
		{"/classic/", "CLASSIC", "text/html", 200},                    // the classic UI
		{"/assets/missing.js", "", "", 404},                           // a missing file is not a route
		{"/v1/x", `{"error":"not found"}`, "application/json", 404},   // never shadowed
		{"/v1/me", `"ok":"me"`, "application/json", 200},              // real routes still win
		{"/auth/unknown", `{"error":"not found"}`, "application/json", 404},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.path, rec.Code, c.status)
			continue
		}
		if c.want != "" && !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: body %q, want it to contain %q", c.path, rec.Body.String(), c.want)
		}
		if c.ctype != "" && !strings.Contains(rec.Header().Get("Content-Type"), c.ctype) {
			t.Errorf("%s: content type %q, want %q", c.path, rec.Header().Get("Content-Type"), c.ctype)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/index-abc.js", nil))
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("assets: Cache-Control %q, want immutable", rec.Header().Get("Cache-Control"))
	}
}
