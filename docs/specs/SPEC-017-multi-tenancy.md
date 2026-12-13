# SPEC-017: Multi-tenancy

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M2.5 |
| Owner | |
| Revisions | 2026-12-13 r1: initial draft; approved 2026-12-13; implemented 2026-12-13 |

## 1. Context
- One deployment must serve several organisations (tenants): the existing demo campus and NED University now, and more later (ADR-021).
- A tenant's users must never see or change another tenant's sites, cameras, footage, analytics or audit records, even through a bug in a handler.
- SPEC-013 gives each user roles and a scope (`*`, `site:<id>`, `building:<id>`). Scope stays; it now applies within the user's tenant.
- Architecture plan §14 names `tenant_id` in every table plus Postgres row-level security (RLS). This spec does that for configuration and reaches analytics through objects the tenant owns.

## 2. Decisions
- **D1: one database, shared tables, `tenant_id` column, RLS.** Not a schema or database per tenant: migrations, continuous aggregates and the workers stay single. RLS is the second line of defence behind the handlers' checks.
- **D2: two database roles.**
  - `cv_app` (api-gateway): RLS enforced. Every request's connection carries the tenant in the setting `app.tenant_id`; policies compare against it.
  - `cv_system` (vision-worker, analytics-aggregator, recorder-index, seed, migrations): `BYPASSRLS`. These services serve every tenant's cameras.
- **D3: the tenant comes from the identity provider.** A Keycloak user attribute `cv_tenant` is mapped into the token. A user belongs to one tenant. The platform-admin role (`platform-admin`) can act in any tenant by naming it in the `X-CV-Tenant` header; each such request is audited with both tenants.
- **D4: analytics hypertables get no `tenant_id`.** They are keyed by `floor_id` and `job_id`, which belong to a tenant. The store reads them only in queries that join or filter through a floor or job the tenant owns. This avoids rebuilding the continuous aggregates.
- **D5: ids stay global text keys.** An id already used by another tenant is refused with 409 `id taken`. This reveals that the id exists somewhere, not which tenant has it, nor any data. Ids should be prefixed per tenant (`ned-…`).

## 3. Requirements
- **REQ-017-1: tenants.**
  - Table `tenants(id, name, timezone, created_at, disabled_at)`; the id matches `^[a-z0-9-]{1,32}$`.
  - Migration 0010 creates tenant `demo` and assigns it all existing rows.
  - `GET /v1/tenants` and `PUT /v1/tenants/{id}` (create, rename, disable) need `platform-admin`. They are audited as `tenant.upsert`.
  - A disabled tenant's users get 403 `tenant disabled` on every `/v1` route; its cameras stop being processed within 30 s.
- **REQ-017-2: tenant columns.**
  - These tables get `tenant_id text NOT NULL REFERENCES tenants`: sites, buildings, floors, zones, cameras, camera_secrets, floor_plans, analysis_jobs, recordings, recording_stats, audit_log, and the footage tables of SPEC-019.
  - Each table's tenant equals its parent's, which a trigger enforces: a building's tenant is its site's, a camera's is its floor's.
  - An index exists on `tenant_id` where lookups need it.
- **REQ-017-3: row-level security.**
  - Every table in REQ-017-2 has RLS enabled and forced, with a policy `tenant_id = current_setting('app.tenant_id', true)` for `cv_app`.
  - With the setting missing, `cv_app` sees no rows and cannot write any.
  - `audit_log` stays append-only (SPEC-013); its RLS limits reads to the tenant.
- **REQ-017-4: connections carry the tenant.**
  - The store gives handlers a tenant-bound handle (`store.Tenant(ctx, tenantID)`). It sets `app.tenant_id` on the connection it acquires and resets it on release.
  - A pooled connection never carries one tenant's setting into another request.
  - The gateway connects as `cv_app`; the other services connect as `cv_system`. `DATABASE_URL` and a new `SYSTEM_DATABASE_URL` configure them.
- **REQ-017-5: analytics through owned objects.** Heatmap, time-series, coverage, quality, live and job reads check, in the same query, that the floor or job belongs to the tenant. A floor id from another tenant gives 404, exactly like an unknown id.
- **REQ-017-6: identity.**
  - The realm maps attribute `cv_tenant` to the claim `cv_tenant`, and adds role `platform-admin`.
  - A token without `cv_tenant` gets 403 `no tenant assigned`, unless it has `platform-admin`.
  - `GET /v1/me` adds `tenant {id, name}` and, for platform admins, `tenants`.
  - `X-CV-Tenant` is honoured only for platform admins. Anyone else sending it gets 403.
- **REQ-017-7: scope within the tenant.** SPEC-013 scope rules apply unchanged inside the tenant. `*` means every site of the user's tenant, not of the deployment.
- **REQ-017-8: audit.**
  - Every audit record carries the tenant.
  - `GET /v1/audit` shows the caller's tenant only.
  - A platform admin acting in another tenant is recorded in that tenant's log, with `details.acting_from` set to their own tenant.
- **REQ-017-9: events and workers.**
  - The vision-worker and aggregator process all tenants. Event payloads gain `tenant_id` (proto field added; JSON consumers keep working).
  - The live SSE stream (`/v1/floors/{id}/live`) delivers only the requested floor, which the tenant check of REQ-017-5 has already admitted.
- **REQ-017-10: seed and dev realm.**
  - Seed files name their tenant (`tenant: {id, name, timezone}`).
  - The dev realm gets the users `ned-admin` and `ned-viewer` (tenant `ned`) and `platform` (`platform-admin`), each with a dev password like the existing users.
  - The existing users stay in `demo`.

## 4. Design notes
- Migration 0010 adds the columns as nullable, backfills `demo`, then sets them `NOT NULL`. The roles are created only if missing; their passwords come from the environment in compose.
- Policies use `USING` and `WITH CHECK` with the same expression.
- `store.Tenant` wraps a `pgxpool.Conn`. Its `set_config('app.tenant_id', $1, false)` is undone in `AfterRelease` with `RESET app.tenant_id`. Handlers get only the tenant handle, never the pool.
- The gateway middleware resolves the tenant after authentication. The resolution order is the `X-CV-Tenant` header (platform admin only), then the claim. The middleware puts the tenant on the request context next to the principal.

## 5. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-017-1 | `api-gateway`: `TestTenantAdmin` (platform admin only, audit, disabled tenant gets 403) |
| REQ-017-2 | store integration: `TestTenantColumns` (backfill; a child with another tenant than its parent is refused) |
| REQ-017-3 | store integration: `TestRLSIsolation` (as `cv_app` with tenant A: zero rows of B in every table; insert with B refused; no setting: zero rows) |
| REQ-017-4 | store integration: `TestTenantConnReset` (a released connection has no tenant; 200 interleaved requests of two tenants never cross) |
| REQ-017-5 | `api-gateway`: `TestCrossTenant404` (every floor and camera route with another tenant's id gives 404) |
| REQ-017-6 | `auth`: `TestTenantClaim`, `TestTenantHeaderOnlyPlatformAdmin` |
| REQ-017-7 | the existing scope tests run inside a tenant |
| REQ-017-8 | `api-gateway`: `TestAuditPerTenant` |
| REQ-017-9 | `events`: codec round trip with `tenant_id`; JSON without it still decodes |
| REQ-017-10 | seed test; browser check: `ned-admin` sees only NED, `admin` only the demo campus |

## 6. Out of scope
- NATS accounts per tenant and separate edge credentials (M5).
- Per-tenant encryption keys for camera secrets: one key for the deployment, as in SPEC-008.
- Self-service tenant sign-up and billing.
- Users in several tenants.

## 7. Implementation notes
Where the implementation differs from the text above:
- **Login roles (D2, REQ-017-4).** `cv_app` and `cv_system` are created `NOLOGIN`, so no password lives in a migration.
  - The gateway's request pool logs in with `DATABASE_URL` and switches to `cv_app` on connect (`set_config('role', …)`), so RLS applies.
  - In compose both URLs are the `postgres` superuser. The workers use it as their system connection, standing in for `cv_system`.
  - In production, give `cv_app` `LOGIN` and a password, and point `DATABASE_URL` at it.
- **The tenant handle (REQ-017-4)** is the context: `store.WithTenant(ctx, id)`. No separate handle type exists.
  - Every store method run with that context gets a connection whose `app.tenant_id` was set in `PrepareConn` and is reset in `AfterRelease`.
  - Handlers still see only the store's methods, never the pool.
- **Audit log tenant (REQ-017-2, REQ-017-8)** is nullable: a failed sign-in names no tenant and is kept as a platform event with no tenant.
  - Audit records are written on the system connection with an explicit tenant. `cv_app` may only read the log.
- **Rows without a parent tenant.** `recordings` and `recording_stats` have no foreign key to cameras (the files are the source of truth). A segment or stats row of an unknown camera is dropped by the trigger instead of being stored without a tenant.
- **Sites** take their tenant from `app.tenant_id` by column default. A system connection must bind a tenant to create a site, as `seed.Apply` and the integration tests do.
- **Platform admins** without a `cv_tenant` claim can use the tenant routes. Any other route needs `X-CV-Tenant` (403 `no tenant selected`).
  - `platform-admin` grants only `tenants:admin`; inside a tenant the usual roles apply. The dev user `platform` has `admin` and belongs to `demo`.
- **Disabling** takes effect at once on the gateway that made the change. Other replicas see it within the 30 s cache of tenant lookups.
- **Errors.** A write refused by RLS because the id exists in another tenant (Postgres 42501 "row-level security") is reported as 409 `id taken` (`store.IDTaken`). A tenant mismatch caught by the trigger is SQLSTATE 23514.
- **`AUTH_MODE=off`.** The dev principal belongs to `demo` and holds `platform-admin`, so tools can name another tenant.
- **Browser check (2026-12-13).**
  - As `platform`, creating tenant `ned` and a site in it with `X-CV-Tenant` worked. Writing `main-campus` from `ned` gave 409 `id taken`.
  - `ned-admin` saw only the NED site. The demo floor gave 404, the header gave 403, and the audit list held only `ned` records.
  - The check site was deleted afterwards. Tenant `ned` remains for SPEC-019.
