package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"campusvision/internal/secrets"
	"campusvision/internal/store"
)

// Cookie names.
const (
	SessionCookie = "cv_session"
	loginCookie   = "cv_login"
	loginTTL      = 10 * time.Minute
	touchEvery    = time.Minute
)

// ErrUnauthenticated means the request carries no valid credentials (401).
var ErrUnauthenticated = errors.New("authentication required")

// SessionStore keeps browser sessions (Postgres in production, shared by gateway replicas).
type SessionStore interface {
	CreateSession(ctx context.Context, s *store.AuthSession) error
	GetSession(ctx context.Context, idHash []byte) (*store.AuthSession, error)
	UpdateSession(ctx context.Context, s *store.AuthSession) error
	TouchSession(ctx context.Context, idHash []byte, t time.Time) error
	DeleteSession(ctx context.Context, idHash []byte) error
	DeleteExpiredSessions(ctx context.Context, idleBefore, createdBefore time.Time) (int64, error)
}

// Auditor appends to the audit log (REQ-013-7).
type Auditor interface {
	WriteAudit(ctx context.Context, r store.AuditRecord) error
}

// Auth authenticates requests and serves /auth/login, /auth/callback and /auth/logout.
type Auth struct {
	cfg      Config
	sessions SessionStore
	box      *secrets.Box
	audit    Auditor
	tenants  *tenantCache // nil: tenants are not looked up (SPEC-017)
	now      func() time.Time
	log      *slog.Logger

	client     *http.Client
	oauth      *oauth2.Config
	idv, atv   *oidc.IDTokenVerifier
	endSession string
}

// NewOff returns the AUTH_MODE=off authenticator: every request is dev-anonymous with all
// roles and scope "*" (REQ-013-8). Audit records still name dev-anonymous.
func NewOff(cfg Config, audit Auditor) *Auth {
	cfg.Mode = ModeOff
	return &Auth{cfg: cfg, audit: audit, now: time.Now, log: slog.Default()}
}

// New discovers the provider and returns the OIDC authenticator. box seals the refresh tokens
// of browser sessions; it is required.
func New(ctx context.Context, cfg Config, sessions SessionStore, box *secrets.Box, audit Auditor) (*Auth, error) {
	if cfg.Mode != ModeOIDC {
		return nil, fmt.Errorf("auth.New: mode %q, use NewOff", cfg.Mode)
	}
	if box == nil {
		return nil, fmt.Errorf("AUTH_MODE=oidc needs %s: session tokens are sealed at rest", secrets.EnvKey)
	}
	a := &Auth{cfg: cfg, sessions: sessions, box: box, audit: audit, now: time.Now, log: slog.Default(),
		client: &http.Client{Timeout: 10 * time.Second}}
	pctx := oidc.ClientContext(ctx, a.client)
	discovery := cfg.Issuer
	if cfg.DiscoveryURL != "" && cfg.DiscoveryURL != cfg.Issuer {
		// The gateway reaches the provider by an internal name; tokens still carry the public issuer.
		pctx = oidc.InsecureIssuerURLContext(pctx, cfg.Issuer)
		discovery = cfg.DiscoveryURL
	}
	p, err := oidc.NewProvider(pctx, discovery)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	var extra struct {
		EndSession string `json:"end_session_endpoint"`
	}
	_ = p.Claims(&extra)
	a.endSession = extra.EndSession
	a.oauth = &oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: p.Endpoint(),
		RedirectURL: cfg.PublicURL + "/auth/callback", Scopes: []string{oidc.ScopeOpenID, "profile"}}
	vc := &oidc.Config{ClientID: cfg.ClientID, SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256},
		Now: func() time.Time { return a.now().Add(-cfg.ClockSkew) }}
	a.idv = p.VerifierContext(pctx, vc)
	a.atv = a.idv
	return a, nil
}

// Mode returns the configured mode.
func (a *Auth) Mode() string { return a.cfg.Mode }

// ---- principals from tokens ----

type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*l = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*l = many
	return nil
}

type tokenClaims struct {
	Subject        string `json:"sub"`
	Username       string `json:"preferred_username"`
	Name           string `json:"name"`
	Typ            string `json:"typ"`
	ResourceAccess map[string]struct {
		Roles []string `json:"roles"`
	} `json:"resource_access"`
	Scope  stringList `json:"cv_scope"`
	Tenant stringList `json:"cv_tenant"`
}

// tenantClaim is the user's tenant: exactly one value, else none (a user belongs to one tenant).
func tenantClaim(v stringList) string {
	if len(v) != 1 {
		return ""
	}
	return strings.TrimSpace(v[0])
}

// verifyAccess validates a JWT access token (REQ-013-3) and returns its principal.
func (a *Auth) verifyAccess(ctx context.Context, raw string) (*Principal, error) {
	tok, err := a.atv.Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	var c tokenClaims
	if err := tok.Claims(&c); err != nil {
		return nil, err
	}
	switch c.Typ { // Keycloak marks its non-access tokens; they are never accepted as bearer tokens.
	case "ID", "Refresh", "Logout":
		return nil, fmt.Errorf("token type %q is not an access token", c.Typ)
	}
	if c.Subject == "" {
		return nil, errors.New("token has no subject")
	}
	return &Principal{Subject: c.Subject, Username: c.Username, Name: c.Name,
		Roles: knownRoles(c.ResourceAccess[a.cfg.ClientID].Roles), Tenant: tenantClaim(c.Tenant), Scope: ParseScope(c.Scope),
		Expires: tok.Expiry}, nil
}

// DevTenant is the tenant of the AUTH_MODE=off principal; as a platform admin it may name
// another with TenantHeader.
const DevTenant = "demo"

func devPrincipal() *Principal {
	return &Principal{Subject: "dev-anonymous", Username: "dev-anonymous", Name: "Development (AUTH_MODE=off)",
		Roles: append([]string(nil), AllRoles...), Tenant: DevTenant, Scope: Scope{All: true}, Method: MethodOff}
}

// Authenticate returns the request's principal: a bearer token if an Authorization header is
// present, otherwise the session cookie (refreshing its access token when it expired).
// It returns ErrUnauthenticated for missing or invalid credentials (REQ-013-1).
func (a *Auth) Authenticate(w http.ResponseWriter, r *http.Request) (*Principal, error) {
	if a.cfg.Mode == ModeOff {
		return devPrincipal(), nil
	}
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, raw, ok := strings.Cut(h, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || raw == "" {
			return nil, ErrUnauthenticated
		}
		p, err := a.verifyAccess(r.Context(), strings.TrimSpace(raw))
		if err != nil {
			a.log.Debug("bearer token rejected", "err", err) // never the token itself (REQ-013-10)
			return nil, ErrUnauthenticated
		}
		p.Method = MethodBearer
		return p, nil
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	return a.sessionPrincipal(w, r, c.Value)
}

func (a *Auth) sessionPrincipal(w http.ResponseWriter, r *http.Request, cookie string) (*Principal, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil || len(raw) != 32 {
		a.clearSessionCookie(w)
		return nil, ErrUnauthenticated
	}
	hash := sha256.Sum256(raw)
	ctx := r.Context()
	s, err := a.sessions.GetSession(ctx, hash[:])
	if errors.Is(err, store.ErrNotFound) {
		a.clearSessionCookie(w)
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	now := a.now()
	if now.Sub(s.LastSeenAt) > a.cfg.IdleTimeout || now.Sub(s.CreatedAt) > a.cfg.AbsoluteTimeout {
		_ = a.sessions.DeleteSession(ctx, hash[:])
		a.clearSessionCookie(w)
		return nil, ErrUnauthenticated
	}
	switch {
	case !now.Before(s.AccessExpiresAt):
		if err := a.refresh(ctx, raw, s); err != nil {
			// Revoked at the provider, user disabled, or provider unreachable: sign in again.
			a.log.Info("session refresh failed; session ended", "subject", s.Subject, "err", safeErr(err))
			_ = a.sessions.DeleteSession(ctx, hash[:])
			a.clearSessionCookie(w)
			return nil, ErrUnauthenticated
		}
	case now.Sub(s.LastSeenAt) >= touchEvery:
		if err := a.sessions.TouchSession(ctx, hash[:], now); err != nil {
			return nil, err
		}
	}
	return &Principal{Subject: s.Subject, Username: s.Username, Name: s.Name, Roles: knownRoles(s.Roles), Tenant: s.Tenant,
		Scope: ParseScope(s.Scope), Expires: s.AccessExpiresAt, Method: MethodSession}, nil
}

// sealedTokens is what a session keeps of the provider's tokens.
type sealedTokens struct {
	Refresh string `json:"r"`
	ID      string `json:"i"`
}

func (a *Auth) seal(cookie []byte, t sealedTokens) (ct, nonce []byte, err error) {
	plain, err := json.Marshal(t)
	if err != nil {
		return nil, nil, err
	}
	return a.box.SealBytes(cookie, plain)
}

func (a *Auth) open(cookie []byte, s *store.AuthSession) (sealedTokens, error) {
	var t sealedTokens
	plain, err := a.box.OpenBytes(cookie, s.Sealed, s.SealNonce)
	if err != nil {
		return t, err
	}
	err = json.Unmarshal(plain, &t)
	return t, err
}

// refresh gets a new access token and re-reads roles, scope and tenant from it (REQ-013-2,
// REQ-017-6).
func (a *Auth) refresh(ctx context.Context, cookie []byte, s *store.AuthSession) error {
	t, err := a.open(cookie, s)
	if err != nil {
		return err
	}
	if t.Refresh == "" {
		return errors.New("session has no refresh token")
	}
	octx := context.WithValue(ctx, oauth2.HTTPClient, a.client)
	tok, err := a.oauth.TokenSource(octx, &oauth2.Token{RefreshToken: t.Refresh}).Token()
	if err != nil {
		return err
	}
	p, err := a.verifyAccess(ctx, tok.AccessToken)
	if err != nil {
		return fmt.Errorf("refreshed access token: %w", err)
	}
	if p.Subject != s.Subject {
		return errors.New("refreshed token has another subject")
	}
	if tok.RefreshToken != "" {
		t.Refresh = tok.RefreshToken
	}
	if id, ok := tok.Extra("id_token").(string); ok && id != "" {
		t.ID = id
	}
	if s.Sealed, s.SealNonce, err = a.seal(cookie, t); err != nil {
		return err
	}
	s.Username, s.Name, s.Roles, s.Scope, s.Tenant = p.Username, p.Name, p.Roles, p.Scope.Strings(), p.Tenant
	s.AccessExpiresAt, s.LastSeenAt = p.Expires, a.now()
	return a.sessions.UpdateSession(ctx, s)
}

// ---- login, callback, logout (REQ-013-2) ----

type loginState struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	ReturnTo string    `json:"r"`
	Expires  time.Time `json:"e"`
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SafeReturn accepts only same-origin relative paths (no open redirect); anything else is "/".
func SafeReturn(s string) string {
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n\t") {
		return "/"
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || strings.HasPrefix(u.Path, "/auth/") {
		return "/"
	}
	return s
}

// HandleLogin starts the authorization-code flow with PKCE, state and nonce.
func (a *Auth) HandleLogin(w http.ResponseWriter, r *http.Request) {
	ret := SafeReturn(r.URL.Query().Get("return_to"))
	w.Header().Set("Cache-Control", "no-store")
	if a.cfg.Mode == ModeOff {
		http.Redirect(w, r, ret, http.StatusFound)
		return
	}
	ls := loginState{State: randomString(32), Nonce: randomString(32), Verifier: oauth2.GenerateVerifier(),
		ReturnTo: ret, Expires: a.now().Add(loginTTL)}
	plain, _ := json.Marshal(ls)
	ct, nonce, err := a.box.SealBytes([]byte(loginCookie), plain)
	if err != nil {
		a.log.Error("seal login state", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: base64.RawURLEncoding.EncodeToString(nonce) + "." +
		base64.RawURLEncoding.EncodeToString(ct), Path: "/auth/", MaxAge: int(loginTTL.Seconds()),
		HttpOnly: true, Secure: a.cfg.secure(), SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, a.oauth.AuthCodeURL(ls.State, oidc.Nonce(ls.Nonce), oauth2.S256ChallengeOption(ls.Verifier)), http.StatusFound)
}

func (a *Auth) readLogin(r *http.Request) (*loginState, error) {
	c, err := r.Cookie(loginCookie)
	if err != nil {
		return nil, errors.New("no sign-in state (cookie missing)")
	}
	n, ct, ok := strings.Cut(c.Value, ".")
	nonce, err1 := base64.RawURLEncoding.DecodeString(n)
	data, err2 := base64.RawURLEncoding.DecodeString(ct)
	if !ok || err1 != nil || err2 != nil {
		return nil, errors.New("malformed sign-in state")
	}
	plain, err := a.box.OpenBytes([]byte(loginCookie), data, nonce)
	if err != nil {
		return nil, errors.New("sign-in state does not decrypt")
	}
	var ls loginState
	if err := json.Unmarshal(plain, &ls); err != nil {
		return nil, err
	}
	if a.now().After(ls.Expires) {
		return nil, errors.New("sign-in state expired")
	}
	return &ls, nil
}

const failPage = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>Sign-in failed</title>
<link rel="stylesheet" href="/style.css"></head><body><main style="padding:2rem"><h1>Sign-in failed</h1>
<p>The sign-in could not be completed. <a href="/auth/login">Try again</a>.</p></main></body></html>`

// HandleCallback completes sign-in: checks state, exchanges the code with the PKCE verifier,
// verifies the ID token and its nonce, and creates the session.
func (a *Auth) HandleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.cfg.Mode == ModeOff {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	ctx := r.Context()
	fail := func(reason string, err error) {
		a.log.Info("sign-in failed", "reason", reason, "err", safeErr(err))
		a.Record(ctx, r, nil, "auth.login_failed", "", store.OutcomeDenied, map[string]string{"reason": reason})
		a.clearCookie(w, loginCookie, "/auth/")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, failPage)
	}
	ls, err := a.readLogin(r)
	if err != nil {
		fail("no valid sign-in state", err)
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		fail("provider refused", errors.New(truncate(e, 64)))
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(ls.State)) != 1 {
		fail("state mismatch", nil)
		return
	}
	code := q.Get("code")
	if code == "" {
		fail("no authorization code", nil)
		return
	}
	octx := context.WithValue(ctx, oauth2.HTTPClient, a.client)
	tok, err := a.oauth.Exchange(octx, code, oauth2.VerifierOption(ls.Verifier))
	if err != nil {
		fail("code exchange failed", err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	idt, err := a.idv.Verify(ctx, rawID)
	if err != nil {
		fail("invalid ID token", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(ls.Nonce)) != 1 {
		fail("nonce mismatch", nil)
		return
	}
	p, err := a.verifyAccess(ctx, tok.AccessToken)
	if err != nil {
		fail("invalid access token", err)
		return
	}
	if p.Subject != idt.Subject {
		fail("ID and access token subjects differ", nil)
		return
	}
	if old, err := r.Cookie(SessionCookie); err == nil { // replace a previous session
		if raw, err := base64.RawURLEncoding.DecodeString(old.Value); err == nil {
			h := sha256.Sum256(raw)
			_ = a.sessions.DeleteSession(ctx, h[:])
		}
	}
	cookie := make([]byte, 32)
	_, _ = rand.Read(cookie)
	hash := sha256.Sum256(cookie)
	now := a.now()
	s := &store.AuthSession{IDHash: hash[:], Subject: p.Subject, Username: p.Username, Name: p.Name,
		Roles: p.Roles, Scope: p.Scope.Strings(), Tenant: p.Tenant, AccessExpiresAt: p.Expires, CreatedAt: now, LastSeenAt: now}
	if s.Sealed, s.SealNonce, err = a.seal(cookie, sealedTokens{Refresh: tok.RefreshToken, ID: rawID}); err == nil {
		err = a.sessions.CreateSession(ctx, s)
	}
	if err != nil {
		a.log.Error("create session", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	p.Method = MethodSession
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: base64.RawURLEncoding.EncodeToString(cookie), Path: "/",
		MaxAge: int(a.cfg.AbsoluteTimeout.Seconds()), HttpOnly: true, Secure: a.cfg.secure(), SameSite: http.SameSiteLaxMode})
	a.clearCookie(w, loginCookie, "/auth/")
	a.Record(ctx, r, p, "auth.login", "", store.OutcomeOK, map[string]any{"roles": p.Roles, "scope": p.Scope.Strings()})
	http.Redirect(w, r, ls.ReturnTo, http.StatusSeeOther)
}

// HandleLogout ends the session here and at the provider (POST, same origin only).
func (a *Auth) HandleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.cfg.Mode == ModeOff {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !a.sameOrigin(r) {
		a.Record(r.Context(), r, nil, "access.denied", "POST /auth/logout", store.OutcomeDenied, map[string]string{"reason": "cross-origin request"})
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "cross-origin request"})
		return
	}
	target := a.cfg.PublicURL + "/"
	idHint := ""
	if c, err := r.Cookie(SessionCookie); err == nil {
		if raw, err := base64.RawURLEncoding.DecodeString(c.Value); err == nil && len(raw) == 32 {
			h := sha256.Sum256(raw)
			if s, err := a.sessions.GetSession(r.Context(), h[:]); err == nil {
				if t, err := a.open(raw, s); err == nil {
					idHint = t.ID
				}
				_ = a.sessions.DeleteSession(r.Context(), h[:])
				a.Record(r.Context(), r, &Principal{Subject: s.Subject, Username: s.Username, Tenant: s.Tenant}, "auth.logout", "",
					store.OutcomeOK, nil)
			}
		}
	}
	a.clearSessionCookie(w)
	if a.endSession != "" {
		v := url.Values{"post_logout_redirect_uri": {target}, "client_id": {a.cfg.ClientID}}
		if idHint != "" {
			v.Set("id_token_hint", idHint)
		}
		target = a.endSession + "?" + v.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *Auth) clearCookie(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: path, MaxAge: -1, HttpOnly: true,
		Secure: a.cfg.secure(), SameSite: http.SameSiteLaxMode})
}

func (a *Auth) clearSessionCookie(w http.ResponseWriter) { a.clearCookie(w, SessionCookie, "/") }

// ---- guard (REQ-013-1, -4, -6) ----

// Guard authenticates the request, checks CSRF for cookie-authenticated state changes, resolves
// the tenant (REQ-017-6) and requires perm, then calls h with the principal and the tenant
// (store.WithTenant) in the context.
func (a *Auth) Guard(perm Permission, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.Authenticate(w, r)
		if errors.Is(err, ErrUnauthenticated) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="campus-vision"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required", "login_url": "/auth/login"})
			return
		}
		if err != nil {
			a.log.Error("authenticate", "err", safeErr(err))
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		resource := r.Method + " " + r.URL.Path
		if p.Method == MethodSession && stateChanging(r.Method) && !a.sameOrigin(r) {
			a.Record(r.Context(), r, p, "access.denied", resource, store.OutcomeDenied, map[string]string{"reason": "cross-origin request"})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "cross-origin request"})
			return
		}
		tenant, err := a.resolveTenant(r.Context(), p, strings.TrimSpace(r.Header.Get(TenantHeader)), perm != TenantsAdmin)
		var refusal tenantRefusal
		if errors.As(err, &refusal) {
			ctx := r.Context()
			if refusal == errTenantDisabled {
				ctx = store.WithTenant(ctx, p.Tenant) // recorded in the disabled tenant's own log
			}
			a.Record(ctx, r, p, "access.denied", resource, store.OutcomeDenied, map[string]string{"reason": string(refusal)})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": string(refusal)})
			return
		}
		if err != nil {
			a.log.Error("tenant lookup", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		ctx := store.WithTenant(r.Context(), tenant)
		if !p.Can(perm) {
			a.Record(ctx, r, p, "access.denied", resource, store.OutcomeDenied, map[string]string{"missing": string(perm)})
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "missing": string(perm)})
			return
		}
		h.ServeHTTP(w, r.WithContext(WithPrincipal(ctx, p)))
	})
}

func stateChanging(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// sameOrigin checks Origin, or Referer without it, against the public origin (REQ-013-6).
func (a *Auth) sameOrigin(r *http.Request) bool {
	want := a.cfg.origin()
	if o := r.Header.Get("Origin"); o != "" {
		return o == want
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	if err != nil || ref.Host == "" {
		return false
	}
	return ref.Scheme+"://"+ref.Host == want
}

// ---- audit (REQ-013-7) ----

// ClientIP is the connection's address (no proxy headers are trusted).
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Record writes an audit record for principal p (nil: anonymous). Details must never hold
// passwords, tokens or stream credentials. A failed write is logged at ERROR and returned.
// The record goes to the log of the tenant bound to ctx, else of p's own tenant; a principal
// acting in a tenant not its own is recorded with details.acting_from (REQ-017-8).
func (a *Auth) Record(ctx context.Context, r *http.Request, p *Principal, action, resource, outcome string, details any) error {
	rec := store.AuditRecord{ActorSub: "anonymous", Action: action, Resource: resource, Outcome: outcome, ClientIP: ClientIP(r),
		TenantID: store.TenantFrom(ctx)}
	if p != nil {
		rec.ActorSub, rec.ActorName = p.Subject, p.Display()
		if rec.TenantID == "" {
			rec.TenantID = p.Tenant
		}
	}
	if details != nil {
		b, err := json.Marshal(details)
		if err != nil {
			return err
		}
		rec.Details = b
	}
	if p != nil && rec.TenantID != "" && p.Tenant != rec.TenantID {
		from := p.Tenant
		if from == "" {
			from = "platform"
		}
		b, err := withDetail(rec.Details, "acting_from", from)
		if err != nil {
			return err
		}
		rec.Details = b
	}
	if a.audit == nil {
		err := errors.New("no audit log configured")
		a.log.Error("audit write failed", "actor", rec.ActorName, "action", action, "err", err)
		return err
	}
	if err := a.audit.WriteAudit(ctx, rec); err != nil {
		a.log.Error("audit write failed", "actor", rec.ActorName, "action", action, "resource", resource, "err", err)
		return err
	}
	return nil
}

// withDetail adds key to a JSON object of details (empty: a new object).
func withDetail(details json.RawMessage, key string, v any) (json.RawMessage, error) {
	m := map[string]any{}
	if len(details) > 0 && string(details) != "null" {
		if err := json.Unmarshal(details, &m); err != nil {
			return nil, fmt.Errorf("audit details must be an object: %w", err)
		}
	}
	m[key] = v
	return json.Marshal(m)
}

// ---- background ----

// Run warns periodically in AUTH_MODE=off and deletes expired sessions in oidc mode.
func (a *Auth) Run(ctx context.Context) {
	if a.cfg.Mode == ModeOff {
		warnOff()
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				warnOff()
			}
		}
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		now := a.now()
		if n, err := a.sessions.DeleteExpiredSessions(ctx, now.Add(-a.cfg.IdleTimeout), now.Add(-a.cfg.AbsoluteTimeout)); err != nil {
			a.log.Warn("delete expired sessions", "err", err)
		} else if n > 0 {
			a.log.Info("expired sessions deleted", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func warnOff() {
	slog.Warn("AUTH_MODE=off: the API is open and every caller is dev-anonymous with all roles; never use this outside tests and tools")
}

// ---- helpers ----

// safeErr renders an error without OAuth response bodies (they never carry tokens, but the
// error description is not ours to log).
func safeErr(err error) string {
	if err == nil {
		return ""
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.ErrorCode != "" {
			return "oauth2: " + re.ErrorCode
		}
		if re.Response != nil {
			return "oauth2: HTTP " + re.Response.Status
		}
		return "oauth2: token request failed"
	}
	return err.Error()
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
