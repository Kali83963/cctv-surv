package auth

import (
	"context"
	"errors"
	"sync"
	"time"

	"campusvision/internal/store"
)

// TenantSource looks tenants up (the store's system connection in production).
type TenantSource interface {
	GetTenant(ctx context.Context, id string) (*store.Tenant, error)
}

// tenantTTL bounds how long a tenant lookup is reused: a disabled tenant's users are refused
// within this time on every gateway replica (REQ-017-1).
const tenantTTL = 30 * time.Second

type tenantEntry struct {
	t  *store.Tenant // nil: unknown
	at time.Time
}

type tenantCache struct {
	mu  sync.Mutex
	src TenantSource
	m   map[string]tenantEntry
}

// UseTenants sets where tenants are looked up. Without a source every named tenant is accepted
// as enabled (tests and tools).
func (a *Auth) UseTenants(src TenantSource) {
	a.tenants = &tenantCache{src: src, m: map[string]tenantEntry{}}
}

// Tenant returns the tenant, cached for up to 30 s, or store.ErrNotFound.
func (a *Auth) Tenant(ctx context.Context, id string) (*store.Tenant, error) {
	if a.tenants == nil {
		return &store.Tenant{ID: id, Name: id, Timezone: "UTC"}, nil
	}
	c := a.tenants
	now := a.now()
	c.mu.Lock()
	e, ok := c.m[id]
	c.mu.Unlock()
	if !ok || now.Sub(e.at) >= tenantTTL {
		t, err := c.src.GetTenant(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		e = tenantEntry{t: t, at: now}
		c.mu.Lock()
		c.m[id] = e
		c.mu.Unlock()
	}
	if e.t == nil {
		return nil, store.ErrNotFound
	}
	t := *e.t
	return &t, nil
}

// ForgetTenant drops a cached lookup, so a change made on this replica applies at once.
func (a *Auth) ForgetTenant(id string) {
	if a.tenants == nil {
		return
	}
	a.tenants.mu.Lock()
	delete(a.tenants.m, id)
	a.tenants.mu.Unlock()
}

// tenantRefusal is why a request gets no tenant, as the 403 reason.
type tenantRefusal string

func (e tenantRefusal) Error() string { return string(e) }

// The refusals of REQ-017-1 and REQ-017-6.
const (
	errNoTenant       tenantRefusal = "no tenant assigned"
	errNoTenantChosen tenantRefusal = "no tenant selected: send " + TenantHeader
	errHeaderNotAdmin tenantRefusal = TenantHeader + " needs platform-admin"
	errUnknownTenant  tenantRefusal = "unknown tenant"
	errTenantDisabled tenantRefusal = "tenant disabled"
)

// resolveTenant picks the tenant a request acts in: the header (platform admins only), else the
// principal's own. needTenant is false for tenant-administration routes, which may run without
// one. REQ-017-6
func (a *Auth) resolveTenant(ctx context.Context, p *Principal, header string, needTenant bool) (string, error) {
	if header != "" && !p.PlatformAdmin() {
		return "", errHeaderNotAdmin
	}
	id := p.Tenant
	if header != "" {
		id = header
	}
	if id == "" {
		switch {
		case !needTenant:
			return "", nil
		case p.PlatformAdmin():
			return "", errNoTenantChosen
		}
		return "", errNoTenant
	}
	t, err := a.Tenant(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", errUnknownTenant
	case err != nil:
		return "", err
	case t.DisabledAt != nil && needTenant:
		return "", errTenantDisabled
	}
	return id, nil
}
