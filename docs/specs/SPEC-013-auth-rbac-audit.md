# SPEC-013: Authentication, role-based access and audit log

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M2.1 |
| Revisions | 2026-12-08 r1: initial draft · r1 approved 2026-12-08 · implemented and verified in the browser 2026-12-08 |

## 1. Context
The API is open to anyone who can reach port 8080. That includes camera snapshots, which are video (SPEC-012), camera configuration, and the ONVIF probe, which makes the gateway send requests to any address (SPEC-008 notes). Plan §14 requires authentication through the institution's identity provider, roles scoped by site or building, and an audit log of every video view and configuration change. Plan §3 picks Keycloak (OIDC) with RBAC in the gateway. This is the first M2 task because no pilot can run without it.

## 2. Decisions (ADR-017)
- **D1: identity provider.** Keycloak is the OIDC provider. In the pilot it brokers the institution's IdP (SAML, OIDC or LDAP), so users sign in with their campus account. The gateway depends only on standard OIDC (discovery + JWKS), so another OIDC provider such as Entra ID can replace Keycloak without code changes. Dev runs Keycloak in compose with an imported realm.
- **D2: browser sessions through the gateway (backend for frontend).** The gateway runs the authorization-code flow with PKCE and keeps the tokens server-side. The browser holds only an opaque, HttpOnly session cookie, so JavaScript never sees a token. Sessions live in Postgres so that gateway replicas share them.
- **D3: API clients** (scripts, integrations) send `Authorization: Bearer <access token>` obtained from Keycloak, for example with the client-credentials grant. The gateway validates them locally against the issuer's keys.
- **D4: permissions.** Roles map to permissions; routes declare one permission each; everything else is denied.

  | Permission | Allows | viewer | operator | security | admin |
  |---|---|:-:|:-:|:-:|:-:|
  | `aggregates:read` | sites, floors, coverage, heatmaps, time series, jobs, camera metadata | ✓ | ✓ | ✓ | ✓ |
  | `live:read` | live occupancy stream | | ✓ | ✓ | ✓ |
  | `video:view` | camera snapshots | | | ✓ | ✓ |
  | `config:write` | cameras, credentials, calibration, ROI, ONVIF probe and discovery | | | | ✓ |
  | `audit:read` | audit log | | | | ✓ |

  Calibration needs both `config:write` and, for the snapshot, `video:view`. Admins hold both, and every snapshot an admin views is audited.
- **D5: scope.** A user's access is limited to the sites or buildings in the token claim `cv_scope` (`"*"`, `"site:<id>"`, `"building:<id>"`). A user without a scope sees nothing.

## 3. Requirements
- **REQ-013-1: authentication everywhere.** Every `/v1/*` route requires an authenticated principal: a session cookie or a bearer token. Unauthenticated requests get 401 with JSON `{"error": ..., "login_url": "/auth/login"}`. `/healthz` and the static UI files stay public; they hold no data.
- **REQ-013-2: browser login.**
  - `GET /auth/login?return_to=<path>` starts the authorization-code flow with PKCE (S256), a random `state` and a `nonce`, kept in a short-lived, HttpOnly cookie for that login only.
  - `GET /auth/callback` checks `state`, exchanges the code, verifies the ID token (signature, issuer, audience, expiry, nonce), creates a session and redirects to `return_to`. Only same-origin relative paths are accepted (no open redirect).
  - Session cookie `cv_session`: 32 random bytes, `HttpOnly`, `SameSite=Lax`, `Secure` when the public URL is https, path `/`. The database stores only its SHA-256.
  - The refresh token is sealed with AES-256-GCM (`internal/secrets`, session ID as additional data). Access tokens are refreshed when they expire. Roles and scope are re-read from each new token, so a revoked role takes effect within one access-token lifetime (5 min in the dev realm).
  - Sessions end after 30 min idle or 12 h in total, whichever is first.
  - `POST /auth/logout` deletes the session, clears the cookie and redirects to the provider's end-session endpoint.
- **REQ-013-3: bearer tokens.** JWT access tokens are accepted when the signature verifies against the issuer's JWKS (RS256 or ES256 only), `iss` equals the configured issuer, `aud` contains `campus-vision`, and `exp`/`nbf` hold with 60 s of clock skew. Any other token gets 401.
- **REQ-013-4: permissions (D4).**
  - Roles come from the token claim `resource_access.campus-vision.roles`. Unknown roles are ignored.
  - Every route is registered with exactly one permission, in one table. A missing permission gets 403 `{"error": "forbidden", "missing": "<permission>"}`.
  - A route registered without a permission entry fails the build's tests (deny by default).
  - `GET /v1/me` returns the caller's subject, name, roles, permissions and scope, for the UI.
- **REQ-013-5: scope (D5).**
  - Floors resolve to their building and site, cameras to their floor, and jobs to their site and floor.
  - A resource outside the caller's scope gets 404, the same as a resource that does not exist, so scope does not reveal what exists elsewhere.
  - Lists (`/v1/sites`, `/v1/jobs`) are filtered to the caller's scope.
  - Creating or moving a camera needs `config:write` in the scope of the target floor and, when moving, of the current one.
- **REQ-013-6: CSRF.** A state-changing request (POST, PUT, PATCH, DELETE) authenticated by the session cookie must carry an `Origin` header (or, without one, a `Referer`) equal to the configured public origin; otherwise it gets 403. Bearer-token requests are exempt, because browsers never attach bearer tokens on their own.
- **REQ-013-7: audit log.**
  - Every video view (snapshot), every configuration change (camera create or update, credential change, stored calibration, ROI), every ONVIF probe and discovery, every login, logout and failed login, and every 403 is recorded.
  - Record fields: time, actor subject and username, action, resource, outcome (`ok`, `denied`, `error`), client IP, and details (JSON). Details never contain passwords, tokens or stream credentials.
  - The log is append-only: a database trigger rejects UPDATE and DELETE. Retention is 365 days by default (`AUDIT_RETENTION_DAYS`), enforced by dropping whole time chunks, which the trigger does not block.
  - A snapshot is served only after its audit record is written. If the audit write fails, the request gets 503 (fail closed). For configuration changes the record is written after the change. A failed write is logged at ERROR, with the actor and action.
  - `GET /v1/audit?from&to&actor&action&limit` lists records for `audit:read`, newest first.
- **REQ-013-8: modes and dev stack.**
  - `AUTH_MODE=oidc` (the default) needs `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` and `PUBLIC_URL`. Without them the gateway refuses to start.
  - `AUTH_MODE=off` is for unit tests and tools only. Every request becomes the principal `dev-anonymous` with all roles and scope `*`. The gateway logs a warning at start and every 10 minutes, and audit records still name `dev-anonymous`.
  - Compose runs Keycloak with an imported realm `campusvision`. It has a confidential client `campus-vision` and one dev user per role, with the passwords in the realm file (dev-only, documented). The gateway is configured for it.
- **REQ-013-9: UI.**
  - On 401 the prototype UI sends the browser to `/auth/login?return_to=<current page>`.
  - The header shows the user's name and roles, with a logout button.
  - Controls the user lacks the permission for are hidden: Live mode without `live:read`, Calibrate links and the studio without `config:write`, snapshots without `video:view`. The server enforces permissions regardless.
- **REQ-013-10: secrets stay out.** Tokens, the session cookie, the client secret and authorization codes never appear in logs, audit details, error messages or URLs other than the OIDC redirect itself. The request log records the path without its query string for `/auth/*`.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-013-1 | `auth/middleware_test.go: TestUnauthenticatedGets401`; integration: curl without a session |
| REQ-013-2 | `auth/session_test.go: TestLoginCallbackCreatesSession`, `TestStateAndNonceChecked`, `TestReturnToMustBeRelative`, `TestSessionExpiry`, `TestRefreshRereadsRoles`; integration: Keycloak login and logout in Chrome |
| REQ-013-3 | `auth/token_test.go: TestBearerValidation` (bad signature, issuer, audience, expiry, `alg: none`, HS256) |
| REQ-013-4 | `api-gateway/routes_test.go: TestEveryRouteHasPermission`, `TestRolePermissionMatrix` (every route × every role) |
| REQ-013-5 | `api-gateway/scope_test.go: TestOutOfScopeIs404`, `TestListsFiltered` |
| REQ-013-6 | `auth/middleware_test.go: TestCSRFOriginCheck` |
| REQ-013-7 | `store/audit_test.go` (integration, `-tags integration`): `TestAuditAppendOnly`; `api-gateway/audit_test.go: TestSnapshotFailsClosedWithoutAudit`, `TestConfigChangesAudited`; integration: audit records after a snapshot and a calibration |
| REQ-013-8 | `config_test.go: TestOIDCConfigRequired`; integration: `docker compose up` with Keycloak |
| REQ-013-9 | integration in Chrome: one session per dev user, controls match the matrix |
| REQ-013-10 | `auth/logging_test.go: TestNoSecretsInLogs`; review of request and audit logs after the integration run |

## 5. Out of scope
- Authentication between services: NATS, Postgres and MediaMTX (plan §14 mTLS). This needs its own spec before a multi-host deployment. Until then those ports must not be exposed beyond the host.
- User and role administration UI: Keycloak's admin console is used.
- Rate limiting, IP allow-lists, blurring, clip access (M3).
- Restricting the ONVIF probe's target addresses (SSRF, SPEC-008 notes). It becomes admin-only and audited here, and an address allow-list is a follow-up.

## 6. Implementation notes
Differences from the spec and choices it left open:
- **`GET /v1/me` requires the pseudo-permission `authenticated`.** It is met by any signed-in principal, so a user without a role can still see why the UI is empty. It is the only route without a role permission.
- **The audit log also needs scope `*`.** `GET /v1/audit` needs `audit:read` and scope `*`, because its records span all sites; a scoped admin gets 403. The spec did not cover this case.
- **Scope refusals on writes and snapshots are audited.** Out-of-scope attempts to write or take a snapshot are recorded with outcome `denied`, although the caller sees 404. Failed configuration attempts (400, 5xx) are recorded with outcome `error` and an error kind, never the error message.
- **Calibration dry runs are not audited.** They change nothing.
- **Clock skew (go-oidc v3.22):**
  - Expiry gets the 60 s skew through the verifier's clock.
  - go-oidc allows 5 min on `nbf`, and that is not configurable.
- **Keycloak token types:** tokens whose `typ` is `ID`, `Refresh` or `Logout` are refused as bearer tokens. Keycloak ID tokens carry the same audience, so this check is needed.
- **Live stream lifetime:** the stream (SSE) closes when the caller's access token expires. EventSource reconnects, which re-authenticates the session (refresh, re-read roles). The UI signs in again if the reconnect is refused.
- **Concurrent refreshes:** when two requests both find the access token expired, both refresh. Keycloak's dev realm does not rotate refresh tokens, so both succeed, and the last write wins.
- **Session timeouts:** `last_seen_at` is written at most once a minute, so the idle timeout is accurate to ±1 minute.
- **Client IP:** the client IP in the audit log is the connection's address. No proxy header is trusted yet. When a reverse proxy is added, configure trusted proxies.
- **Discovery URL:** `OIDC_DISCOVERY_URL` was added for compose. Browsers reach Keycloak at `localhost:8081`, which is the issuer, and the gateway reaches it at `keycloak:8080` with `KC_HOSTNAME_BACKCHANNEL_DYNAMIC`.
- **Admin-only scope attribute:** in the dev realm, `cv_scope` is a managed user-profile attribute that only admins can view and edit. Users cannot widen their own scope in the account console.
- **Test locations:** the acceptance criteria name `config_test.go`. `TestOIDCConfigRequired` is in `internal/auth/config_test.go`, because the configuration is parsed there.
- **Browser verification (2026-12-08):** each dev user signed in through Keycloak in Chrome, and the controls and API answers matched D4 and D5. The full results are in the CHANGELOG. The run found and fixed two defects:
  - the dev users' last name failed Keycloak's name validation;
  - the UI told a scoped user to run the seed.
- **Browser cache after an upgrade:** the static UI is served without cache headers, so after a gateway upgrade a browser can keep running the old JavaScript until a hard reload. The run hit this. It predates this spec and is left for the M2 UI rewrite.
