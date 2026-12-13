package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"campusvision/internal/auth"
	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

// tenantAdmin is the system connection's view of tenants (SPEC-017 REQ-017-1). It bypasses
// row-level security, so only platform-admin routes and /v1/me use it.
type tenantAdmin interface {
	ListTenants(ctx context.Context) ([]store.Tenant, error)
	GetTenant(ctx context.Context, id string) (*store.Tenant, error)
	UpsertTenant(ctx context.Context, t store.Tenant, disabled bool) (*store.Tenant, bool, error)
}

// REQ-017-1: GET /v1/tenants (platform-admin).
func (a *API) listTenants(w http.ResponseWriter, r *http.Request) {
	ts, err := a.tenants.ListTenants(r.Context())
	respond(w, ts, err)
}

// tenantInput is the body of PUT /v1/tenants/{id}.
type tenantInput struct {
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
	Disabled bool   `json:"disabled"`
}

// REQ-017-1: PUT /v1/tenants/{id} creates, renames, disables or enables a tenant
// (platform-admin). It is recorded as tenant.upsert in that tenant's own log.
func (a *API) putTenant(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in tenantInput
	err := decode(r, &in)
	in.Name, in.Timezone = strings.TrimSpace(in.Name), strings.TrimSpace(in.Timezone)
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	switch {
	case err != nil:
	case !store.TenantIDPattern.MatchString(id):
		err = fmt.Errorf("%w: tenant id must match %s", mapsvc.ErrInvalid, store.TenantIDPattern)
	case in.Name == "" || len(in.Name) > 200:
		err = fmt.Errorf("%w: name is required (at most 200 characters)", mapsvc.ErrInvalid)
	default:
		if _, lerr := time.LoadLocation(in.Timezone); lerr != nil {
			err = fmt.Errorf("%w: unknown time zone %q", mapsvc.ErrInvalid, in.Timezone)
		}
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	t, created, err := a.tenants.UpsertTenant(r.Context(), store.Tenant{ID: id, Name: in.Name, Timezone: in.Timezone}, in.Disabled)
	if err == nil {
		a.auth.ForgetTenant(id) // applies at once on this replica; others within 30 s
	}
	ctx := store.WithTenant(r.Context(), id)
	if err != nil {
		ctx = r.Context() // a failed create has no log of its own
	}
	_ = a.auth.Record(ctx, r, principal(r), "tenant.upsert", "tenant:"+id, auditOutcome(err),
		map[string]any{"name": in.Name, "timezone": in.Timezone, "disabled": in.Disabled, "created": created})
	respond(w, t, err)
}

// auditOutcome classifies a handler error like API.record.
func auditOutcome(err error) string {
	if err == nil {
		return store.OutcomeOK
	}
	return store.OutcomeError
}

// meTenant is the tenant part of GET /v1/me (REQ-017-6): the tenant the request acts in and,
// for platform admins, every tenant to choose from.
func (a *API) meTenant(r *http.Request, p *auth.Principal, out map[string]any) error {
	out["tenant"] = nil
	if id := store.TenantFrom(r.Context()); id != "" {
		t, err := a.auth.Tenant(r.Context(), id)
		if err != nil {
			return err
		}
		out["tenant"] = map[string]string{"id": t.ID, "name": t.Name, "timezone": t.Timezone}
		if p.Tenant != id {
			out["acting_from"] = p.Tenant
		}
	}
	if p.PlatformAdmin() && a.tenants != nil {
		ts, err := a.tenants.ListTenants(r.Context())
		if err != nil {
			return err
		}
		out["tenants"] = ts
	}
	return nil
}
