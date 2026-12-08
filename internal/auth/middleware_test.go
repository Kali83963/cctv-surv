package auth

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if PrincipalFrom(r.Context()) == nil {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	w.WriteHeader(http.StatusOK)
})

// REQ-013-1: without valid credentials a guarded route answers 401 with a login URL.
func TestUnauthenticatedGets401(t *testing.T) {
	f := newFixture(t)
	h := f.a.Guard(AggregatesRead, okHandler)
	cases := map[string]func(r *http.Request){
		"no credentials":   func(*http.Request) {},
		"unknown cookie":   func(r *http.Request) { r.AddCookie(&http.Cookie{Name: SessionCookie, Value: strings.Repeat("A", 43)}) },
		"malformed cookie": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "%%%"}) },
		"bad bearer":       func(r *http.Request) { r.Header.Set("Authorization", "Bearer x.y.z") },
	}
	for name, mod := range cases {
		r := newReq("GET", "/v1/sites")
		mod(r)
		w := newRecorder()
		h.ServeHTTP(w, r)
		var body map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusUnauthorized || body["login_url"] != "/auth/login" || body["error"] == "" {
			t.Errorf("%s: %d %v", name, w.Code, body)
		}
	}
	// A valid session passes and the principal reaches the handler.
	sc, _ := f.login(t, user("viewer"), "/")
	r := newReq("GET", "/v1/sites")
	r.AddCookie(sc)
	w := newRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("valid session: %d", w.Code)
	}
}

// REQ-013-4: a missing permission is 403 naming it, and is audited.
func TestGuardPermission(t *testing.T) {
	f := newFixture(t)
	sc, _ := f.login(t, user("viewer"), "/")
	r := newReq("GET", "/v1/cameras/c1/snapshot")
	r.AddCookie(sc)
	w := newRecorder()
	f.a.Guard(VideoView, okHandler).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"missing":"video:view"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	last := f.audit.recs[len(f.audit.recs)-1]
	if last.Action != "access.denied" || last.Outcome != "denied" || last.ActorSub != "sub-viewer" ||
		last.Resource != "GET /v1/cameras/c1/snapshot" || last.ClientIP != "192.0.2.10" {
		t.Fatalf("audit %+v", last)
	}
}

// REQ-013-6: cookie-authenticated state changes need the public Origin (or Referer); safe
// methods and bearer requests do not.
func TestCSRFOriginCheck(t *testing.T) {
	f := newFixture(t)
	sc, _ := f.login(t, user("admin"), "/")
	bearer := f.idp.AccessToken(user("admin"))
	cases := []struct {
		name, method, origin, referer string
		bearer                        bool
		want                          int
	}{
		{"same origin", "POST", publicURL, "", false, 200},
		{"other origin", "POST", "https://evil.example", "", false, 403},
		{"other port", "PUT", "http://cv.test:9999", "", false, 403},
		{"null origin", "POST", "null", "", false, 403},
		{"referer only, same origin", "POST", "", publicURL + "/calibrate.html", false, 200},
		{"referer only, other origin", "POST", "", "https://evil.example/x", false, 403},
		{"neither header", "POST", "", "", false, 403},
		{"GET from another origin", "GET", "https://evil.example", "", false, 200},
		{"bearer from another origin", "POST", "https://evil.example", "", true, 200},
	}
	for _, c := range cases {
		r := newReq(c.method, "/v1/cameras")
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.referer != "" {
			r.Header.Set("Referer", c.referer)
		}
		if c.bearer {
			r.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			r.AddCookie(sc)
		}
		w := newRecorder()
		f.a.Guard(ConfigWrite, okHandler).ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, w.Code, c.want)
		}
	}
	if !slices.Contains(f.audit.actions(), "access.denied/denied") {
		t.Fatal("CSRF refusals not audited")
	}
}

// REQ-013-8: AUTH_MODE=off makes every caller dev-anonymous with everything.
func TestModeOff(t *testing.T) {
	audit := &memAudit{}
	a := NewOff(Config{}, audit)
	w := newRecorder()
	r := newReq("POST", "/v1/cameras")
	var got *Principal
	a.Guard(ConfigWrite, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = PrincipalFrom(r.Context()) })).ServeHTTP(w, r)
	if got == nil || got.Subject != "dev-anonymous" || !got.Scope.All || !got.Can(AuditRead) {
		t.Fatalf("principal %+v", got)
	}
	_ = a.Record(r.Context(), r, got, "camera.upsert", "camera:c1", "ok", nil)
	if audit.recs[0].ActorSub != "dev-anonymous" {
		t.Fatalf("audit %+v", audit.recs)
	}
}
