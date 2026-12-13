package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"campusvision/internal/auth/authtest"
	"campusvision/internal/store"
)

type memTenants map[string]*store.Tenant

func (m memTenants) GetTenant(_ context.Context, id string) (*store.Tenant, error) {
	if t, ok := m[id]; ok {
		return t, nil
	}
	return nil, store.ErrNotFound
}

// tenantProbe is a handler that reports the tenant bound to the request.
var tenantProbe = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"tenant": store.TenantFrom(r.Context()),
		"home": PrincipalFrom(r.Context()).Tenant})
})

func (f *fixture) guarded(perm Permission, tok, header string) (int, map[string]string) {
	r := newReq("GET", "/v1/sites")
	r.Header.Set("Authorization", "Bearer "+tok)
	if header != "" {
		r.Header.Set(TenantHeader, header)
	}
	w := newRecorder()
	f.a.Guard(perm, tenantProbe).ServeHTTP(w, r)
	var body map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

// REQ-017-6: the cv_tenant claim binds the request's tenant; a token without one is refused
// unless it is a platform admin's; a disabled or unknown tenant is refused (REQ-017-1).
func TestTenantClaim(t *testing.T) {
	f := newFixture(t)
	disabled := time.Now()
	f.a.UseTenants(memTenants{"demo": {ID: "demo", Name: "Demo"}, "ned": {ID: "ned", Name: "NED"},
		"gone": {ID: "gone", Name: "Gone", DisabledAt: &disabled}})
	tok := func(tenant string, roles ...string) string {
		return f.idp.AccessToken(&authtest.User{Subject: "s-" + tenant, Username: "u-" + tenant, Roles: roles, Tenant: tenant})
	}
	if code, body := f.guarded(AggregatesRead, tok("ned", "viewer"), ""); code != 200 || body["tenant"] != "ned" {
		t.Fatalf("ned viewer: %d %v", code, body)
	}
	for _, c := range []struct{ tenant, reason string }{
		{"", "no tenant assigned"}, {"nowhere", "unknown tenant"}, {"gone", "tenant disabled"},
	} {
		code, body := f.guarded(AggregatesRead, tok(c.tenant, "admin"), "")
		if code != http.StatusForbidden || body["reason"] != c.reason {
			t.Errorf("tenant %q: %d %v, want 403 %q", c.tenant, code, body, c.reason)
		}
	}
	// The disabled tenant's refusal is recorded in its own log.
	if last := f.audit.recs[len(f.audit.recs)-1]; last.TenantID != "gone" || last.Action != "access.denied" {
		t.Errorf("disabled refusal recorded as %+v", last)
	}
	// A claim with several tenants names none.
	multi := f.idp.Claims(&authtest.User{Subject: "m", Roles: []string{"viewer"}})
	multi["cv_tenant"] = []string{"demo", "ned"}
	if code, body := f.guarded(AggregatesRead, f.idp.Sign(multi), ""); code != http.StatusForbidden || body["reason"] != "no tenant assigned" {
		t.Errorf("two tenants: %d %v", code, body)
	}
	// A platform admin without a tenant reaches tenant administration, not tenant data.
	pa := tok("", "platform-admin")
	if code, body := f.guarded(TenantsAdmin, pa, ""); code != 200 || body["tenant"] != "" {
		t.Errorf("platform admin, tenants route: %d %v", code, body)
	}
	if code, body := f.guarded(AggregatesRead, pa, ""); code != http.StatusForbidden || !strings.HasPrefix(body["reason"], "no tenant selected") {
		t.Errorf("platform admin, tenant route without header: %d %v", code, body)
	}
}

// REQ-017-6: X-CV-Tenant is honoured only for platform admins; acting in another tenant is
// recorded in that tenant's log with details.acting_from (REQ-017-8).
func TestTenantHeaderOnlyPlatformAdmin(t *testing.T) {
	f := newFixture(t)
	f.a.UseTenants(memTenants{"demo": {ID: "demo", Name: "Demo"}, "ned": {ID: "ned", Name: "NED"}})
	admin := f.idp.AccessToken(&authtest.User{Subject: "a", Username: "admin", Roles: []string{"admin"}, Tenant: "demo"})
	code, body := f.guarded(AggregatesRead, admin, "ned")
	if code != http.StatusForbidden || body["reason"] != TenantHeader+" needs platform-admin" {
		t.Fatalf("tenant admin with header: %d %v", code, body)
	}
	if last := f.audit.recs[len(f.audit.recs)-1]; last.TenantID != "demo" || last.Outcome != store.OutcomeDenied {
		t.Errorf("refusal recorded as %+v", last)
	}
	// Even naming its own tenant: the header is not for tenant users.
	if code, _ := f.guarded(AggregatesRead, admin, "demo"); code != http.StatusForbidden {
		t.Errorf("tenant admin naming its own tenant: %d", code)
	}
	pa := f.idp.AccessToken(&authtest.User{Subject: "p", Username: "platform", Roles: []string{"platform-admin", "admin"}, Tenant: "demo"})
	if code, body := f.guarded(ConfigWrite, pa, "ned"); code != 200 || body["tenant"] != "ned" || body["home"] != "demo" {
		t.Fatalf("platform admin acting in ned: %d %v", code, body)
	}
	if code, body := f.guarded(ConfigWrite, pa, ""); code != 200 || body["tenant"] != "demo" {
		t.Fatalf("platform admin at home: %d %v", code, body)
	}
	if code, body := f.guarded(ConfigWrite, pa, "nowhere"); code != http.StatusForbidden || body["reason"] != "unknown tenant" {
		t.Fatalf("platform admin, unknown tenant: %d %v", code, body)
	}
	// What the handler records while acting in ned goes to ned's log, naming the home tenant.
	r := newReq("PUT", "/v1/sites/x")
	p := &Principal{Subject: "p", Username: "platform", Roles: []string{"platform-admin"}, Tenant: "demo"}
	if err := f.a.Record(store.WithTenant(r.Context(), "ned"), r, p, "site.upsert", "site:x", store.OutcomeOK, map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	last := f.audit.recs[len(f.audit.recs)-1]
	var d map[string]any
	_ = json.Unmarshal(last.Details, &d)
	if last.TenantID != "ned" || d["acting_from"] != "demo" || d["n"] != float64(1) {
		t.Errorf("acting record %+v %v", last, d)
	}
	// At home there is no acting_from.
	if err := f.a.Record(store.WithTenant(r.Context(), "demo"), r, p, "site.upsert", "site:x", store.OutcomeOK, nil); err != nil {
		t.Fatal(err)
	}
	if last := f.audit.recs[len(f.audit.recs)-1]; last.TenantID != "demo" || strings.Contains(string(last.Details), "acting_from") {
		t.Errorf("home record %+v", last)
	}
}

// REQ-017-1: tenant lookups are cached for 30 s, so a disabled tenant is refused within that.
func TestTenantCacheTTL(t *testing.T) {
	f := newFixture(t)
	src := memTenants{"ned": {ID: "ned", Name: "NED"}}
	f.a.UseTenants(src)
	tok := f.idp.AccessToken(&authtest.User{Subject: "n", Roles: []string{"viewer"}, Tenant: "ned"})
	if code, _ := f.guarded(AggregatesRead, tok, ""); code != 200 {
		t.Fatal(code)
	}
	now := f.clk.now()
	src["ned"] = &store.Tenant{ID: "ned", Name: "NED", DisabledAt: &now}
	if code, _ := f.guarded(AggregatesRead, tok, ""); code != 200 {
		t.Fatalf("within the TTL the cached lookup holds: %d", code)
	}
	f.clk.advance(tenantTTL)
	tok = f.idp.AccessToken(&authtest.User{Subject: "n", Roles: []string{"viewer"}, Tenant: "ned"})
	if code, body := f.guarded(AggregatesRead, tok, ""); code != http.StatusForbidden || body["reason"] != "tenant disabled" {
		t.Fatalf("after the TTL: %d %v", code, body)
	}
}

// REQ-017-6: a browser session keeps the tenant claim and re-reads it on refresh.
func TestSessionKeepsTenant(t *testing.T) {
	f := newFixture(t)
	u := user("viewer")
	u.Tenant = "ned"
	sc, _ := f.login(t, u, "/")
	if p, err := f.as(sc); err != nil || p.Tenant != "ned" {
		t.Fatalf("session principal %+v %v", p, err)
	}
	u.Tenant = "demo"
	f.clk.advance(f.idp.TTL + time.Second) // access token expired: refreshed on the next request
	if p, err := f.as(sc); err != nil || p.Tenant != "demo" {
		t.Fatalf("after refresh %+v %v", p, err)
	}
}
