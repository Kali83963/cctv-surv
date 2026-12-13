package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"campusvision/internal/auth/authtest"
	"campusvision/internal/secrets"
	"campusvision/internal/store"
)

const publicURL = "http://cv.test:8080"

type memSessions struct {
	mu sync.Mutex
	m  map[string]store.AuthSession
}

func (s *memSessions) CreateSession(_ context.Context, a *store.AuthSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[string(a.IDHash)] = *a
	return nil
}
func (s *memSessions) GetSession(_ context.Context, h []byte) (*store.AuthSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.m[string(h)]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &a, nil
}
func (s *memSessions) UpdateSession(_ context.Context, a *store.AuthSession) error {
	return s.CreateSession(context.Background(), a)
}
func (s *memSessions) TouchSession(_ context.Context, h []byte, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.m[string(h)]
	a.LastSeenAt = t
	s.m[string(h)] = a
	return nil
}
func (s *memSessions) DeleteSession(_ context.Context, h []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, string(h))
	return nil
}
func (s *memSessions) DeleteExpiredSessions(_ context.Context, idle, created time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, a := range s.m {
		if a.LastSeenAt.Before(idle) || a.CreatedAt.Before(created) {
			delete(s.m, k)
			n++
		}
	}
	return n, nil
}
func (s *memSessions) len() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.m) }

type memAudit struct {
	mu   sync.Mutex
	recs []store.AuditRecord
	err  error
}

func (m *memAudit) WriteAudit(_ context.Context, r store.AuditRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.recs = append(m.recs, r)
	return nil
}

func (m *memAudit) actions() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, r := range m.recs {
		out = append(out, r.Action+"/"+r.Outcome)
	}
	return out
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type fixture struct {
	a     *Auth
	idp   *authtest.IdP
	ss    *memSessions
	audit *memAudit
	clk   *clock
	logs  *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	idp := authtest.New("campus-vision", "s3cret-client")
	t.Cleanup(idp.Server.Close)
	clk := &clock{t: time.Now()}
	idp.Now = clk.now
	box, err := secrets.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(func(k string) string {
		return map[string]string{"OIDC_ISSUER": idp.Issuer, "OIDC_CLIENT_ID": "campus-vision",
			"OIDC_CLIENT_SECRET": "s3cret-client", "PUBLIC_URL": publicURL}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{idp: idp, ss: &memSessions{m: map[string]store.AuthSession{}}, audit: &memAudit{}, clk: clk, logs: &bytes.Buffer{}}
	f.a, err = New(context.Background(), cfg, f.ss, box, f.audit)
	if err != nil {
		t.Fatal(err)
	}
	f.a.now = clk.now
	f.a.log = slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return f
}

func user(roles ...string) *authtest.User {
	return &authtest.User{Subject: "sub-" + roles[0], Username: roles[0] + "-user", Name: "Test " + roles[0], Roles: roles, Scope: []string{"*"},
		Tenant: "demo"}
}

func newReq(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = "192.0.2.10:5555"
	return r
}

func cookieNamed(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// startLogin calls /auth/login and returns the provider URL and the login-state cookie.
func (f *fixture) startLogin(t *testing.T, returnTo string) (string, *http.Cookie) {
	t.Helper()
	w := httptest.NewRecorder()
	f.a.HandleLogin(w, newReq("GET", "/auth/login?return_to="+url.QueryEscape(returnTo)))
	if w.Code != http.StatusFound {
		t.Fatalf("login status %d", w.Code)
	}
	lc := cookieNamed(w, loginCookie)
	if lc == nil {
		t.Fatal("no login-state cookie")
	}
	return w.Header().Get("Location"), lc
}

// callback calls /auth/callback with the query and login cookie.
func (f *fixture) callback(q url.Values, lc *http.Cookie) *httptest.ResponseRecorder {
	r := newReq("GET", "/auth/callback?"+q.Encode())
	if lc != nil {
		r.AddCookie(lc)
	}
	w := httptest.NewRecorder()
	f.a.HandleCallback(w, r)
	return w
}

// login runs the whole browser flow and returns the session cookie.
func (f *fixture) login(t *testing.T, u *authtest.User, returnTo string) (*http.Cookie, *httptest.ResponseRecorder) {
	t.Helper()
	loc, lc := f.startLogin(t, returnTo)
	w := f.callback(f.idp.Authorize(loc, u), lc)
	sc := cookieNamed(w, SessionCookie)
	if w.Code != http.StatusSeeOther || sc == nil {
		t.Fatalf("callback status %d, cookie %v: %s", w.Code, sc, w.Body.String())
	}
	return sc, w
}

// as authenticates a request carrying the session cookie.
func (f *fixture) as(sc *http.Cookie) (*Principal, error) {
	r := newReq("GET", "/v1/sites")
	r.AddCookie(sc)
	return f.a.Authenticate(httptest.NewRecorder(), r)
}

func hashOf(t *testing.T, sc *http.Cookie) []byte {
	raw, err := base64.RawURLEncoding.DecodeString(sc.Value)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(raw)
	return h[:]
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }
