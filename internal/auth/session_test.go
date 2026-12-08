package auth

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// REQ-013-2: the full browser flow creates a session; the database keeps only the cookie's hash
// and sealed tokens; the cookie is HttpOnly and SameSite=Lax; the login is audited.
func TestLoginCallbackCreatesSession(t *testing.T) {
	f := newFixture(t)
	loc, lc := f.startLogin(t, "/calibrate.html?camera=cam-1")
	u, _ := url.Parse(loc)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatalf("authorization URL lacks PKCE, state or nonce: %s", loc)
	}
	if q.Get("redirect_uri") != publicURL+"/auth/callback" || !lc.HttpOnly || lc.Path != "/auth/" {
		t.Fatalf("redirect %q, login cookie %+v", q.Get("redirect_uri"), lc)
	}
	w := f.callback(f.idp.Authorize(loc, user("admin")), lc)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/calibrate.html?camera=cam-1" {
		t.Fatalf("callback %d → %q", w.Code, w.Header().Get("Location"))
	}
	sc := cookieNamed(w, SessionCookie)
	if sc == nil || !sc.HttpOnly || sc.SameSite != http.SameSiteLaxMode || sc.Path != "/" || sc.Secure {
		t.Fatalf("session cookie %+v", sc)
	}
	if lcc := cookieNamed(w, loginCookie); lcc == nil || lcc.MaxAge >= 0 {
		t.Fatal("login-state cookie not cleared")
	}
	if f.ss.len() != 1 {
		t.Fatalf("%d sessions", f.ss.len())
	}
	s, err := f.ss.GetSession(t.Context(), hashOf(t, sc))
	if err != nil {
		t.Fatal("session not stored under the cookie's SHA-256")
	}
	for _, tok := range f.idp.Issued {
		if bytes.Contains(s.Sealed, []byte(tok)) {
			t.Fatal("a token is stored in plaintext")
		}
	}
	p, err := f.as(sc)
	if err != nil || p.Subject != "sub-admin" || !p.Can(ConfigWrite) || p.Method != MethodSession || !p.Scope.All {
		t.Fatalf("principal %+v, %v", p, err)
	}
	if !slices.Contains(f.audit.actions(), "auth.login/ok") {
		t.Fatalf("audit %v", f.audit.actions())
	}
}

// REQ-013-2: state, nonce, PKCE verifier and the login-state cookie are all checked.
func TestStateAndNonceChecked(t *testing.T) {
	f := newFixture(t)
	u := user("viewer")
	tamper := func(loc, key, val string) string {
		p, _ := url.Parse(loc)
		q := p.Query()
		q.Set(key, val)
		p.RawQuery = q.Encode()
		return p.String()
	}
	cases := map[string]func() (url.Values, *http.Cookie){
		"state changed": func() (url.Values, *http.Cookie) {
			loc, lc := f.startLogin(t, "/")
			q := f.idp.Authorize(loc, u)
			q.Set("state", "forged")
			return q, lc
		},
		"nonce in ID token differs": func() (url.Values, *http.Cookie) {
			loc, lc := f.startLogin(t, "/")
			return f.idp.Authorize(tamper(loc, "nonce", "other"), u), lc
		},
		"PKCE challenge differs": func() (url.Values, *http.Cookie) {
			loc, lc := f.startLogin(t, "/")
			return f.idp.Authorize(tamper(loc, "code_challenge", "AAAA"), u), lc
		},
		"no login-state cookie": func() (url.Values, *http.Cookie) {
			loc, _ := f.startLogin(t, "/")
			return f.idp.Authorize(loc, u), nil
		},
		"login-state cookie of another login": func() (url.Values, *http.Cookie) {
			loc, _ := f.startLogin(t, "/")
			_, other := f.startLogin(t, "/")
			return f.idp.Authorize(loc, u), other
		},
		"provider error": func() (url.Values, *http.Cookie) {
			loc, lc := f.startLogin(t, "/")
			q := f.idp.Authorize(loc, u)
			q.Del("code")
			q.Set("error", "access_denied")
			return q, lc
		},
		"expired login state": func() (url.Values, *http.Cookie) {
			loc, lc := f.startLogin(t, "/")
			f.clk.advance(11 * time.Minute)
			return f.idp.Authorize(loc, u), lc
		},
	}
	for name, mk := range cases {
		before := len(f.audit.actions())
		q, lc := mk()
		w := f.callback(q, lc)
		if w.Code != http.StatusUnauthorized || cookieNamed(w, SessionCookie) != nil || f.ss.len() != 0 {
			t.Fatalf("%s: status %d, sessions %d", name, w.Code, f.ss.len())
		}
		if got := f.audit.actions(); len(got) != before+1 || got[before] != "auth.login_failed/denied" {
			t.Fatalf("%s: audit %v", name, got)
		}
	}
}

// REQ-013-2: return_to accepts only same-origin relative paths.
func TestReturnToMustBeRelative(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "/",
		"/":                          "/",
		"/calibrate.html?camera=c-1": "/calibrate.html?camera=c-1",
		"https://evil.example/":      "/",
		"//evil.example/x":           "/",
		"/\\evil.example":            "/",
		"javascript:alert(1)":        "/",
		"evil.example":               "/",
		"/auth/login":                "/",
		"/x\r\nSet-Cookie: a=b":      "/",
	} {
		if got := SafeReturn(in); got != want {
			t.Errorf("SafeReturn(%q) = %q, want %q", in, got, want)
		}
	}
	f := newFixture(t)
	_, w := f.login(t, user("viewer"), "https://evil.example/")
	if loc := w.Header().Get("Location"); loc != "/" {
		t.Fatalf("redirected to %q", loc)
	}
}

// REQ-013-2: sessions end after 30 min idle or 12 h in total.
func TestSessionExpiry(t *testing.T) {
	f := newFixture(t)
	sc, _ := f.login(t, user("viewer"), "/")
	f.clk.advance(29 * time.Minute)
	if _, err := f.as(sc); err != nil {
		t.Fatalf("active session rejected: %v", err)
	}
	f.clk.advance(31 * time.Minute)
	if _, err := f.as(sc); !errors.Is(err, ErrUnauthenticated) || f.ss.len() != 0 {
		t.Fatalf("idle session accepted (%v), %d sessions", err, f.ss.len())
	}

	sc, _ = f.login(t, user("viewer"), "/")
	for elapsed := time.Duration(0); elapsed < 12*time.Hour-20*time.Minute; elapsed += 20 * time.Minute {
		f.clk.advance(20 * time.Minute)
		if _, err := f.as(sc); err != nil {
			t.Fatalf("active session rejected after %v: %v", elapsed, err)
		}
	}
	f.clk.advance(21 * time.Minute)
	if _, err := f.as(sc); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("session older than 12 h accepted: %v", err)
	}
}

// REQ-013-2: roles and scope are re-read from each refreshed token; a refused refresh ends the session.
func TestRefreshRereadsRoles(t *testing.T) {
	f := newFixture(t)
	u := user("admin")
	sc, _ := f.login(t, u, "/")
	u.Roles, u.Scope = []string{"viewer"}, []string{"building:library"}
	f.clk.advance(4 * time.Minute)
	if p, _ := f.as(sc); !p.Can(ConfigWrite) {
		t.Fatal("roles changed before the access token expired")
	}
	f.clk.advance(2 * time.Minute)
	p, err := f.as(sc)
	if err != nil || p.Can(ConfigWrite) || !p.Can(AggregatesRead) || p.Scope.All || !p.Scope.Allows("main-campus", "library") {
		t.Fatalf("after refresh: %+v %v", p, err)
	}
	f.idp.RefreshDisabled = true
	f.clk.advance(6 * time.Minute)
	if _, err := f.as(sc); !errors.Is(err, ErrUnauthenticated) || f.ss.len() != 0 {
		t.Fatalf("revoked session accepted: %v", err)
	}
}

// REQ-013-2: logout deletes the session, clears the cookie, ends the provider session, and is
// refused cross-origin.
func TestLogout(t *testing.T) {
	f := newFixture(t)
	sc, _ := f.login(t, user("viewer"), "/")
	r := newReq("POST", "/auth/logout")
	r.Header.Set("Origin", "https://evil.example")
	r.AddCookie(sc)
	w := newRecorder()
	f.a.HandleLogout(w, r)
	if w.Code != http.StatusForbidden || f.ss.len() != 1 {
		t.Fatalf("cross-origin logout: %d", w.Code)
	}
	r = newReq("POST", "/auth/logout")
	r.Header.Set("Origin", publicURL)
	r.AddCookie(sc)
	w = newRecorder()
	f.a.HandleLogout(w, r)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || f.ss.len() != 0 || !strings.HasPrefix(loc, f.idp.Issuer+"/logout?") ||
		!strings.Contains(loc, "id_token_hint=") || !strings.Contains(loc, url.QueryEscape(publicURL+"/")) {
		t.Fatalf("logout %d → %s", w.Code, loc)
	}
	if c := cookieNamed(w, SessionCookie); c == nil || c.MaxAge >= 0 {
		t.Fatal("session cookie not cleared")
	}
	if _, err := f.as(sc); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("session valid after logout")
	}
	if a := f.audit.actions(); a[len(a)-1] != "auth.logout/ok" {
		t.Fatalf("audit %v", a)
	}
}
