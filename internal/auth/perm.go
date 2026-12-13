// Package auth authenticates API callers and authorizes them by role and scope (SPEC-013, ADR-017).
// Browsers sign in through the gateway (OIDC authorization code + PKCE) and hold only an opaque
// session cookie; API clients send bearer JWTs validated against the issuer's keys.
package auth

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Permission is what a route requires (REQ-013-4, SPEC-013 D4).
type Permission string

// Permissions.
const (
	// Authenticated is met by any signed-in principal, whatever its roles (only /v1/me).
	Authenticated  Permission = "authenticated"
	AggregatesRead Permission = "aggregates:read"
	LiveRead       Permission = "live:read"
	VideoView      Permission = "video:view"
	ConfigWrite    Permission = "config:write"
	AuditRead      Permission = "audit:read"
	// TenantsAdmin manages tenants (SPEC-017 REQ-017-1). Its routes need no tenant of their own.
	TenantsAdmin Permission = "tenants:admin"
)

// AllPermissions lists every permission a route may require.
var AllPermissions = []Permission{Authenticated, AggregatesRead, LiveRead, VideoView, ConfigWrite, AuditRead, TenantsAdmin}

// Roles (the client roles of the campus-vision client in the identity provider).
const (
	RoleViewer   = "viewer"
	RoleOperator = "operator"
	RoleSecurity = "security"
	RoleAdmin    = "admin"
	// RolePlatformAdmin manages tenants and may act in any tenant through TenantHeader
	// (SPEC-017 D3). It grants nothing inside a tenant: the tenant roles above still apply.
	RolePlatformAdmin = "platform-admin"
)

// AllRoles in ascending privilege; the platform role last.
var AllRoles = []string{RoleViewer, RoleOperator, RoleSecurity, RoleAdmin, RolePlatformAdmin}

// TenantHeader names the tenant a platform admin acts in (SPEC-017 REQ-017-6).
const TenantHeader = "X-CV-Tenant"

// RolePermissions is the matrix of SPEC-013 D4.
var RolePermissions = map[string][]Permission{
	RoleViewer:   {AggregatesRead},
	RoleOperator: {AggregatesRead, LiveRead},
	RoleSecurity: {AggregatesRead, LiveRead, VideoView},
	RoleAdmin:    {AggregatesRead, LiveRead, VideoView, ConfigWrite, AuditRead},
	// SPEC-017
	RolePlatformAdmin: {TenantsAdmin},
}

// Principal is an authenticated caller.
type Principal struct {
	Subject  string    `json:"subject"`
	Username string    `json:"username"`
	Name     string    `json:"name"`
	Roles    []string  `json:"roles"`
	Tenant   string    `json:"tenant"` // the cv_tenant claim: the user's own tenant, or "" (SPEC-017)
	Scope    Scope     `json:"-"`
	Expires  time.Time `json:"-"`      // when the credentials must be re-checked (access-token expiry)
	Method   string    `json:"method"` // "session", "bearer" or "off"
}

// Authentication methods.
const (
	MethodSession = "session"
	MethodBearer  = "bearer"
	MethodOff     = "off"
)

// Display is the name shown and recorded for the principal.
func (p *Principal) Display() string {
	if p.Username != "" {
		return p.Username
	}
	return p.Subject
}

// PlatformAdmin reports whether the principal holds the platform-admin role (SPEC-017 D3).
func (p *Principal) PlatformAdmin() bool {
	return p != nil && slices.Contains(p.Roles, RolePlatformAdmin)
}

// Permissions returns the principal's permissions, sorted.
func (p *Principal) Permissions() []Permission {
	var out []Permission
	for _, r := range p.Roles {
		for _, perm := range RolePermissions[r] {
			if !slices.Contains(out, perm) {
				out = append(out, perm)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Can reports whether the principal holds perm.
func (p *Principal) Can(perm Permission) bool {
	if p == nil {
		return false
	}
	if perm == Authenticated {
		return true
	}
	for _, r := range p.Roles {
		if slices.Contains(RolePermissions[r], perm) {
			return true
		}
	}
	return false
}

// knownRoles keeps the roles this product defines and ignores the rest (REQ-013-4).
func knownRoles(in []string) []string {
	out := []string{}
	for _, r := range in {
		if _, ok := RolePermissions[r]; ok && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	slices.Sort(out)
	return out
}

// Scope limits a principal to sites or buildings (REQ-013-5, SPEC-013 D5).
type Scope struct {
	All       bool
	Sites     []string
	Buildings []string
}

// ParseScope reads cv_scope values: "*", "site:<id>", "building:<id>". Others are ignored.
func ParseScope(values []string) Scope {
	var s Scope
	for _, v := range values {
		v = strings.TrimSpace(v)
		switch {
		case v == "*":
			s.All = true
		case strings.HasPrefix(v, "site:") && len(v) > 5:
			s.Sites = append(s.Sites, v[5:])
		case strings.HasPrefix(v, "building:") && len(v) > 9:
			s.Buildings = append(s.Buildings, v[9:])
		}
	}
	return s
}

// Strings returns the scope in its claim form.
func (s Scope) Strings() []string {
	out := []string{}
	if s.All {
		out = append(out, "*")
	}
	for _, v := range s.Sites {
		out = append(out, "site:"+v)
	}
	for _, v := range s.Buildings {
		out = append(out, "building:"+v)
	}
	return out
}

// Allows reports whether a resource in the building of the site is within scope.
func (s Scope) Allows(siteID, buildingID string) bool {
	return s.All || (siteID != "" && slices.Contains(s.Sites, siteID)) || (buildingID != "" && slices.Contains(s.Buildings, buildingID))
}

// AllowsSite reports whether any part of the site is within scope: the whole site, or one of
// buildingIDs (the site's buildings).
func (s Scope) AllowsSite(siteID string, buildingIDs []string) bool {
	if s.All || slices.Contains(s.Sites, siteID) {
		return true
	}
	for _, b := range buildingIDs {
		if slices.Contains(s.Buildings, b) {
			return true
		}
	}
	return false
}

type ctxKey struct{}

// WithPrincipal stores the principal in the context.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// PrincipalFrom returns the request's principal, or nil.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
