// Package authtest is a minimal in-process OIDC provider for tests (SPEC-013): discovery, JWKS,
// and a token endpoint for the authorization-code (with PKCE) and refresh-token grants.
// Tokens are shaped like Keycloak's (resource_access.<client>.roles, cv_scope, cv_tenant, typ).
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// User is an identity at the provider. Change Roles or Scope to simulate an administrator's change;
// it shows in the next token issued.
type User struct {
	Subject  string
	Username string
	Name     string
	Roles    []string
	Scope    []string
	Tenant   string // the cv_tenant claim; empty: none (SPEC-017)
}

// IdP is the fake provider.
type IdP struct {
	Server       *httptest.Server
	Issuer       string
	ClientID     string
	ClientSecret string
	TTL          time.Duration    // access-token lifetime, default 5 min
	Now          func() time.Time // token times; share the clock with the code under test
	Key          *rsa.PrivateKey
	// RefreshDisabled makes refresh grants fail (session revoked at the provider).
	RefreshDisabled bool

	mu      sync.Mutex
	codes   map[string]grant
	refresh map[string]*User
	// Issued records every token string the provider returned, for leak tests.
	Issued []string
}

type grant struct {
	user      *User
	nonce     string
	challenge string
	redirect  string
}

// New starts a provider. Close it with p.Server.Close().
func New(clientID, clientSecret string) *IdP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	p := &IdP{ClientID: clientID, ClientSecret: clientSecret, TTL: 5 * time.Minute, Now: time.Now, Key: key,
		codes: map[string]grant{}, refresh: map[string]*User{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("POST /token", p.token)
	p.Server = httptest.NewServer(mux)
	p.Issuer = p.Server.URL
	return p
}

func (p *IdP) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{
		"issuer": p.Issuer, "authorization_endpoint": p.Issuer + "/auth", "token_endpoint": p.Issuer + "/token",
		"jwks_uri": p.Issuer + "/jwks", "end_session_endpoint": p.Issuer + "/logout",
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
}

func (p *IdP) jwks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.Key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
}

// Claims returns a Keycloak-shaped access token's claims for u.
func (p *IdP) Claims(u *User) map[string]any {
	now := p.Now()
	c := map[string]any{
		"iss": p.Issuer, "sub": u.Subject, "aud": []string{p.ClientID, "account"}, "azp": p.ClientID, "typ": "Bearer",
		"iat": now.Unix(), "exp": now.Add(p.TTL).Unix(), "preferred_username": u.Username, "name": u.Name,
		"resource_access": map[string]any{p.ClientID: map[string]any{"roles": u.Roles}, "account": map[string]any{"roles": []string{"view-profile"}}},
	}
	if u.Scope != nil {
		c["cv_scope"] = u.Scope
	}
	if u.Tenant != "" {
		c["cv_tenant"] = u.Tenant
	}
	return c
}

// Sign signs claims with the provider's RS256 key.
func (p *IdP) Sign(claims map[string]any) string {
	return SignWith(jose.RS256, p.Key, "k1", claims)
}

// SignWith signs claims with any algorithm and key (for negative tests).
func SignWith(alg jose.SignatureAlgorithm, key any, kid string, claims map[string]any) string {
	opts := (&jose.SignerOptions{}).WithType("JWT")
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: jose.JSONWebKey{Key: key, KeyID: kid}}, opts)
	if err != nil {
		panic(err)
	}
	b, _ := json.Marshal(claims)
	obj, err := s.Sign(b)
	if err != nil {
		panic(err)
	}
	out, _ := obj.CompactSerialize()
	return out
}

// AccessToken issues a valid access token for u.
func (p *IdP) AccessToken(u *User) string { return p.Sign(p.Claims(u)) }

// Authorize plays the user signing in at the authorization URL the gateway redirected to, and
// returns the callback URL's query (code and state), as the browser would receive it.
func (p *IdP) Authorize(authURL string, u *User) url.Values {
	q, _ := url.Parse(authURL)
	v := q.Query()
	code := random()
	p.mu.Lock()
	p.codes[code] = grant{user: u, nonce: v.Get("nonce"), challenge: v.Get("code_challenge"), redirect: v.Get("redirect_uri")}
	p.mu.Unlock()
	return url.Values{"code": {code}, "state": {v.Get("state")}}
}

func (p *IdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.ClientID || secret != p.ClientSecret {
		writeJSON(w, 401, map[string]string{"error": "invalid_client"})
		return
	}
	var u *User
	nonce := ""
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		p.mu.Lock()
		g, found := p.codes[r.PostForm.Get("code")]
		delete(p.codes, r.PostForm.Get("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !found || g.redirect != r.PostForm.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		u, nonce = g.user, g.nonce
	case "refresh_token":
		p.mu.Lock()
		u = p.refresh[r.PostForm.Get("refresh_token")]
		p.mu.Unlock()
		if u == nil || p.RefreshDisabled {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	now := p.Now()
	idc := map[string]any{"iss": p.Issuer, "sub": u.Subject, "aud": p.ClientID, "typ": "ID", "iat": now.Unix(),
		"exp": now.Add(p.TTL).Unix(), "preferred_username": u.Username, "name": u.Name}
	if nonce != "" {
		idc["nonce"] = nonce
	}
	rt := random()
	at, idt := p.AccessToken(u), p.Sign(idc)
	p.mu.Lock()
	p.refresh[rt] = u
	p.Issued = append(p.Issued, at, idt, rt)
	p.mu.Unlock()
	writeJSON(w, 200, map[string]any{"access_token": at, "id_token": idt, "refresh_token": rt,
		"token_type": "Bearer", "expires_in": int(p.TTL.Seconds())})
}

func random() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
