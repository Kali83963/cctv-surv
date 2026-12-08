package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"campusvision/internal/auth/authtest"
)

// REQ-013-3: bearer JWTs are accepted only with a valid RS256/ES256 signature from the issuer's
// keys, the configured issuer, audience campus-vision, and exp/nbf within 60 s of skew.
func TestBearerValidation(t *testing.T) {
	f := newFixture(t)
	u := &authtest.User{Subject: "svc-1", Username: "report-script", Roles: []string{"viewer", "superuser"}, Scope: []string{"site:main-campus"}}
	bearer := func(tok string) (*Principal, error) {
		r := newReq("GET", "/v1/sites")
		r.Header.Set("Authorization", "Bearer "+tok)
		return f.a.Authenticate(newRecorder(), r)
	}
	p, err := bearer(f.idp.AccessToken(u))
	if err != nil || p.Method != MethodBearer || !slices.Equal(p.Roles, []string{"viewer"}) || !p.Scope.Allows("main-campus", "") {
		t.Fatalf("valid token: %+v %v", p, err)
	}
	now := f.clk.now()
	with := func(mod func(c map[string]any)) string {
		c := f.idp.Claims(u)
		mod(c)
		return f.idp.Sign(c)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	unsigned := func() string {
		h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		b, _ := json.Marshal(f.idp.Claims(u))
		return h + "." + base64.RawURLEncoding.EncodeToString(b) + "."
	}
	reject := map[string]string{
		"signed by another key":     authtest.SignWith(jose.RS256, other, "k1", f.idp.Claims(u)),
		"alg none":                  unsigned(),
		"HS256 with a shared key":   authtest.SignWith(jose.HS256, []byte("0123456789abcdef0123456789abcdef"), "k1", f.idp.Claims(u)),
		"other issuer":              with(func(c map[string]any) { c["iss"] = "https://evil.example/realms/x" }),
		"audience lacks the client": with(func(c map[string]any) { c["aud"] = []string{"account"} }),
		"expired beyond skew":       with(func(c map[string]any) { c["exp"] = now.Add(-2 * time.Minute).Unix() }),
		"not yet valid":             with(func(c map[string]any) { c["nbf"] = now.Add(10 * time.Minute).Unix() }),
		"ID token as bearer":        with(func(c map[string]any) { c["typ"] = "ID" }),
		"refresh token as bearer":   with(func(c map[string]any) { c["typ"] = "Refresh" }),
		"no subject":                with(func(c map[string]any) { delete(c, "sub") }),
		"garbage":                   "not-a-jwt",
	}
	for name, tok := range reject {
		if _, err := bearer(tok); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	if _, err := bearer(with(func(c map[string]any) { c["exp"] = now.Add(-30 * time.Second).Unix() })); err != nil {
		t.Errorf("expired 30 s ago (within skew): %v", err)
	}
	r := newReq("GET", "/v1/sites")
	r.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	if _, err := f.a.Authenticate(newRecorder(), r); !errors.Is(err, ErrUnauthenticated) {
		t.Error("Basic auth accepted")
	}
}

// REQ-013-4, REQ-013-5: the role matrix of SPEC-013 D4 and scope parsing.
func TestPermissionsAndScope(t *testing.T) {
	want := map[string][]Permission{
		RoleViewer:   {AggregatesRead},
		RoleOperator: {AggregatesRead, LiveRead},
		RoleSecurity: {AggregatesRead, LiveRead, VideoView},
		RoleAdmin:    {AggregatesRead, AuditRead, ConfigWrite, LiveRead, VideoView},
	}
	for role, perms := range want {
		p := &Principal{Roles: []string{role}}
		if got := p.Permissions(); !slices.Equal(got, perms) {
			t.Errorf("%s: %v, want %v", role, got, perms)
		}
		if !p.Can(Authenticated) {
			t.Errorf("%s: not authenticated", role)
		}
	}
	if (&Principal{}).Can(AggregatesRead) || !(&Principal{}).Can(Authenticated) {
		t.Error("a principal without roles")
	}
	s := ParseScope([]string{"site:north", "building:lib", "bogus", "site:"})
	if s.All || !s.Allows("north", "x") || !s.Allows("south", "lib") || s.Allows("south", "gym") ||
		!s.AllowsSite("south", []string{"gym", "lib"}) || s.AllowsSite("south", []string{"gym"}) {
		t.Fatalf("scope %+v", s)
	}
	if ParseScope(nil).Allows("north", "lib") || !ParseScope([]string{"*"}).Allows("any", "") {
		t.Fatal("empty or global scope")
	}
}
