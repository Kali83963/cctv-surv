# Changelog

Every change is recorded here, citing its spec and requirement IDs (see [CLAUDE.md](../CLAUDE.md)).
Format: [Keep a Changelog](https://keepachangelog.com/). Dates are ISO 8601.

## [Unreleased]

### 2026-12-14: M2.6 React web app (SPEC-018, ADR-021)

#### Added
- `webapp/`: a React 19 + TypeScript + Vite single-page app, built in a Docker stage and served by the gateway at `/` (REQ-018-1, REQ-018-11).
- Shell (REQ-018-1):
  - Top bar with tenant, site switcher, user and sign-out.
  - Navigation filtered by permission.
  - Deep links, and a sign-in round trip on 401.
  - Platform admins can act in another tenant (`X-CV-Tenant`).
- Floor view on MapLibre + deck.gl (REQ-018-3):
  - Every classic layer.
  - Live and history modes, presets, a job selector, a time slider and a tooltip.
  - Zone states with icon and label, and a chart with a table view.
  - Coverage with quality bands and suggested ranges.
- Cameras (REQ-018-4):
  - A table filtered by site, floor and state.
  - The camera page: health, snapshot, recording timeline with mode and retention, calibration.
  - Add camera: ONVIF discovery, then probe, then place on the map. The password field is cleared after use.
- Calibration studio (REQ-018-5) and floor editor (REQ-018-6), ported from the prototype.
- Analytics job list (REQ-018-7, part).
- Admin pages: audit log, tenants and sites (REQ-018-8).
- Gateway SPA fallback (`cmd/api-gateway/spa.go`, REQ-018-11): it never shadows `/v1/*` or `/auth/*`, and hashed assets are cached as immutable.
- Tests (REQ-018-10, REQ-018-11): 37 Vitest tests and `TestSPAFallback`.

#### Changed
- The prototype UI moved to `/classic/` (D5) and stays there until parity is confirmed (REQ-018-9).
- `Dockerfile`: a new `webapp` stage.
- `.dockerignore` and `.gitignore` exclude `webapp/node_modules` and `webapp/dist`.

### 2026-12-13: M2.5 Multi-tenancy (SPEC-017, ADR-021)

#### Added
- Tenants (REQ-017-1):
  - Migration `0010_tenants.sql` adds the table `tenants` and tenant `demo`, which owns every existing row.
  - Platform admins use `GET /v1/tenants` and `PUT /v1/tenants/{id}` (create, rename, disable), audited as `tenant.upsert` in that tenant's log.
  - A disabled tenant's users get 403 `tenant disabled`. Its cameras leave `ListStreamCameras` and its floors leave `ActiveFloorIDs`, and `ConfigVersion` changes so the workers reload.
- Tenant columns (REQ-017-2): `tenant_id` on sites, buildings, floors, zones, cameras, camera_secrets, floor_plans, analysis_jobs, recordings, recording_stats and audit_log.
  - The trigger `tenant_from_parent` gives each row its parent's tenant and refuses another.
  - Recording segments of unknown cameras are no longer indexed.
- Row-level security (REQ-017-3): enabled and forced on those tables and on `tenants`, with the policy `tenant_id = current_setting('app.tenant_id', true)` for role `cv_app`.
  - `cv_app` may only read the audit log, the analytics tables and its own tenant row, and has no access to sessions.
  - Roles `cv_app` and `cv_system` (BYPASSRLS) are created when missing.
- Tenant-bound connections (REQ-017-4):
  - `store.WithTenant` binds a tenant to a context. Pool hooks set `app.tenant_id` on acquire and reset it on release.
  - `store.OpenApp` runs the pool as `cv_app`.
  - The gateway serves requests on `DATABASE_URL` as `DB_APP_ROLE` and does system work on `SYSTEM_DATABASE_URL`.
- Analytics through owned floors (REQ-017-5): heatmap, time-series and data-range queries require the floor to be visible in the same query.
- Identity (REQ-017-6):
  - The claim `cv_tenant` (one value) and the role `platform-admin` with the permission `tenants:admin`.
  - The guard resolves the tenant: `X-CV-Tenant` for platform admins only, otherwise the claim. A missing, unknown or disabled tenant is a 403 with its reason.
  - Sessions keep the tenant and re-read it on refresh.
  - `GET /v1/me` adds `tenant`, `acting_from`, and `tenants` for platform admins.
- Audit per tenant (REQ-017-8): every record carries `tenant_id`, and `GET /v1/audit` shows the caller's tenant. A platform admin acting in another tenant is recorded there with `details.acting_from`.
- Events (REQ-017-9): `tenant_id` (field 8) on `DetectionBatch` and `Control`, set by the vision-worker. Older JSON and protobuf messages still decode.
- Seed and dev realm (REQ-017-10):
  - Seed files have a `tenant`, and `seed.Apply` refuses a site that belongs to another tenant.
  - The realm gains the `cv_tenant` attribute and mapper, the role `platform-admin`, and the users `ned-admin`, `ned-viewer` and `platform`.
- 409 `id taken` for a write to an id that another tenant uses (D5).
- Tests:
  - `TestTenantClaim`, `TestTenantHeaderOnlyPlatformAdmin`, `TestTenantCacheTTL` and `TestSessionKeepsTenant` (auth).
  - `TestTenantAdmin`, `TestCrossTenant404`, `TestAuditPerTenant` and `TestMeTenant` (gateway).
  - `TestTenantColumns`, `TestRLSIsolation` and `TestTenantConnReset` (store integration).
  - `TestTenantIDRoundTrip` (events).

### 2026-12-08: M2.4 Floor-plan import, georeferencing and the floor editor (SPEC-016)

#### Added
- Hierarchy writes (REQ-016-1): `PUT /v1/sites/{id}` (scope `*`), `PUT /v1/buildings/{id}` and `PUT /v1/floors/{id}`.
  - Ids match `^[a-z0-9-]{1,64}$`.
  - Moving a building or floor to another parent is a 409.
  - Audited as `site.upsert`, `building.upsert` and `floor.upsert`.
- Plan images (REQ-016-2, REQ-016-9):
  - `POST /v1/floors/{id}/plan` takes a raw PNG/JPEG of at most 20 MB and 10 000 px a side. The content is sniffed, SVG is refused, and EXIF, text and comment metadata are stripped (`floorplan.ReadImage`). Audited as `floor.plan`.
  - Migration `0009_floor_plans.sql` stores the plan in `floor_plans` and adds `floors.version` and `floors.updated_at`.
  - `GET /v1/floors/{id}/plan/image` serves it with an ETag (304) and `Cache-Control: private, max-age=300`.
  - The floor response gains `plan` and `version`.
- Georeferencing (REQ-016-3): `PUT /v1/floors/{id}/plan/georef`.
  - A similarity needs 2+ points, an affine 3+.
  - Returns per-point errors, RMS and leave-one-out RMS.
  - `dry_run` stores nothing; a real save is audited as `floor.georef`.
- Import (REQ-016-4, REQ-016-5): `POST /v1/floors/{id}/import?format=dxf|geojson` converts to floor metres and stores nothing.
  - The pure-Go ASCII DXF reader handles LINE, LWPOLYLINE/POLYLINE with bulges, ARC, CIRCLE, and INSERT to depth 8, plus units.
  - Cleaning drops short segments and merges collinear overlaps.
  - More than 5000 walls is a 422 with counts per layer.
  - `FuzzDXF` covers the reader.
- Geometry document (REQ-016-6): `GET`/`PUT /v1/floors/{id}/geometry` with `{version, walls, zones}`.
  - The save checks the version (409 when stale), validates every wall and zone (400 with `problems`), and stores walls, zones and walkable in one transaction.
  - It then recomputes the floor's FOVs and returns warnings for cameras that are outside the floor or see nothing.
  - Audited as `floor.geometry` with change counts.
- Grid stability (REQ-016-7): a floor's grid cannot change once it has analytics data (409 naming the oldest and newest data).
- Live reload (REQ-016-8): `ConfigVersion` covers floors. The analytics-aggregator polls it every 15 s and applies new zone definitions to open windows.
- Floor editor `web/floor.html` (REQ-016-10), for admins:
  - plan upload, and georeferencing with preview and a worst-point flag;
  - DXF/GeoJSON import with a layer picker;
  - wall drawing with snapping and 0°/90°, door cutting;
  - zone drawing and editing;
  - save with conflict and problem handling, then a FOV refresh;
  - an unsaved-changes guard.
- Main map (REQ-016-11): a **Floor plan** layer draws the georeferenced plan under the walls, and there is an **Edit floor** link for admins.

#### Changed
- The seed tool (REQ-016-12) writes floors, walls and zones through the same validation and transaction as the editor. The old `UpsertFloor`, `UpsertZone` and `RecomputeWalkable` store functions are gone.
- `store.CameraConfigVersion` is renamed `ConfigVersion` (REQ-016-8).

### 2026-12-08: M2.3 Wall occlusion and detection quality (SPEC-015)

#### Added
- `geo.Visibility` and `geo.Blocked` (REQ-015-1):
  - The visibility polygon is ray-cast against wall segments, with rays through every endpoint and at least every 1°.
  - Doors are seen through.
  - Walls within 0.1 m of the camera are ignored.
- Occluded FOVs (REQ-015-2): the store intersects the ROI footprint with the visibility polygon before clipping to range and floor bounds. This applies to camera upsert, calibration (dry runs too) and ROI changes. A fully blocked camera is saved with an empty FOV.
- Recompute (REQ-015-3):
  - Migration `0008_fov_version.sql` adds `cameras.fov_version`.
  - The api-gateway recomputes older FOVs once at start-up, and logs how many.
  - `mapsvc.RecomputeFloor`, which the seed tool calls after loading walls.
  - A recompute bumps `updated_at`, so the vision-worker reloads.
- `geo.NewScaler(H, w, h)` (REQ-015-5): Jacobian singular values (`At`) and a person's height in pixels (`PersonHeightPx`), projected through the camera recovered from H.
- `fusion.Assess` (REQ-015-6): per cell, the owner, the person height in stream and detector pixels, and the band. Good is ≥ 64 px, fair 32–64 px and poor < 32 px.
- `GET /v1/floors/{id}/quality` (REQ-015-7):
  - Needs `aggregates:read` and the floor in scope.
  - Returns cells `[ix, iy, camera_id, person_px_detector, band]` and the area in each band.
  - Uses a 1 m grid when the floor grid exceeds 50 000 cells.
  - Is cached per camera configuration version.
- Coverage (REQ-015-8) gains `quality_area_m2` for the floor (walkable) and per zone, and per camera `cameras[].suggested_max_range_m`.
- UI (REQ-015-9):
  - A **Detection quality** layer: three violet steps, legend, and a tooltip with band, camera and px. It is exclusive with the heatmap.
  - The coverage panel shows good/fair/poor % and cameras whose detection range is at least 1 m shorter than their range.
- `DETECTOR_INPUT_PX` (default 640) in the shared compose environment, read by the api-gateway and vision-worker through `config.DetectorInputPx` (REQ-015-10).
- Tests:
  - `geo`: `TestVisibilityRoom`, `TestVisibilityCorners`, `TestCameraOnWall`, `TestWallsFromGeoJSON`, `TestGroundScaleMatchesPose`, `TestGroundScaleNoisyCalibration` and `TestGroundScaleBehindCamera`.
  - `mapsvc`: `TestFOVOccluded` and `TestRecomputeFOV`.
  - `sim`: `TestOcclusion`.
  - `fusion`: `TestOwnershipByDetail`, `TestOwnershipMatchesQuality` and `TestNoOwnerBehindWall`.
  - Gateway: `TestQualityAPI` and `TestCoverageQuality`.
  - Store integration: `TestFOVRecomputedWithWalls`.

#### Changed
- Ownership (REQ-015-6, ADR-019 D5):
  - A cell goes to the camera showing a person tallest at the detector's input; within 10%, to the nearer camera.
  - Cameras' line of sight respects walls.
  - `fusion.Build` takes the detector input size and is derived from `Assess`.
- The simulator does not see people behind walls (REQ-015-4). The accuracy gate measures **8.4% MAE** (gate 15%; 7.8% at M1).
- `mapsvc.Store` and the FOV store writes take a `store.RawFOV` (footprint plus visibility WKT).
- ADR-019 D3 was amended (SPEC-015 r2): the person height is projected through the camera recovered from H, because 1.7 m × the Jacobian's scale was up to 63% off.

#### Verified
- Unit: `go vet` clean and `go test -race ./...` passes in Docker. Store integration tests pass against the dev Postgres.
- Live on the dev stack:
  - Marking `cam-cafe` stale and restarting the api-gateway logged `recomputed camera FOVs … cameras=1`. The vision-worker reloaded 8 s later.
  - `cam-cafe` dropped from 99 m² to 6.5 m² of the study rooms; the rest is seen through the door.
  - Floor coverage is 66.9%: good 17%, fair 38%, poor 11% of the walkable area.
  - Each zone's band areas match its PostGIS-covered area within 0.1–1.7 m² (grid discretisation).
- Browser, as the dev admin: the layer, legend, tooltip ("Detection quality: Fair · Reading Hall NW · 51 px") and coverage panel work, with no console errors.

### 2026-12-08: M2.2 Recording service (SPEC-014)

#### Added
- Relay recording (REQ-014-1, ADR-018):
  - Every `cam/<id>` path carries fMP4 recording settings: 60 s segments, 1 s parts, files at `/recordings/cam/<id>/<UTC start>_Z.mp4`.
  - MediaMTX's own deletion is off.
  - `record` follows the camera's policy.
- Per-camera policy `off` / `continuous` / `scheduled`, with weekly windows in the site's time zone that may cross midnight, and `retention_days` from 1 to 365. Recording is off by default.
  - `PUT /v1/cameras/{id}/recording` needs admin and scope, and is audited as `camera.recording`. It answers 400 for an invalid policy and 409 for a camera that cannot record (REQ-014-2).
  - Relay sync wakes at each schedule boundary (REQ-014-3).
- `recorder-index` service and `internal/recording` (REQ-014-4, REQ-014-5):
  - It indexes completed segments every 10 s. A segment counts as complete when a newer one exists or it is unmodified for 2 min.
  - It reads durations from the fMP4 boxes without reading the media data.
  - Corrupt files are recorded once. After a restart, a full rescan reconciles the index with the files.
  - Retention deletes by age (`RECORDING_RETENTION_DAYS`, default 14) and by free space (`RECORDING_MIN_FREE_PCT`, default 10%). The free-space guard keeps each camera's newest segment, and each run that deletes anything writes one `recording.retention` audit record.
- Status (REQ-014-6):
  - Cameras gain a `recording` block with policy, `status` (`off`, `idle`, `recording`, `stalled`, `error`), last and oldest segment, bytes and bytes per day.
  - The UI camera list and tooltip show it, with icon and label.
- `GET /v1/cameras/{id}/recordings?from&to` returns the recorded intervals, for security and admin (REQ-014-7).
- `GET /v1/recording/storage` returns volume size, free space, bytes per camera and days until full, for admin with scope `*` (REQ-014-7).
- Migration `0007_recording.sql` adds the policy columns, `recordings`, `recording_stats` and `recording_storage`.
- Compose (REQ-014-10): a `recordings` volume, the `recorder-index` service, and `RECORDING_RETENTION_DAYS` in the shared environment.
- Tests:
  - `relay` `TestRecordConfig`, `mapsvc` `TestRecordingPolicyValidation`, and the gateway's `TestRecordingPolicyAPI`, `TestRecordedIntervals` and `TestStorageNeedsGlobalAdmin`.
  - The `recording` package: schedules with DST, completeness, durations, rescan, corrupt segments, retention, free-space guard, status, stats, merging, and no stream URLs in logs.
  - `decode` `TestSegmentDecodes` (`-tags ffmpeg`, REQ-014-8) and the store integration test `TestRecordingStore`.
  - Fixtures: three MediaMTX segments.

#### Changed
- MediaMTX playback is off, and the dev relay config loses its `playback` permission (REQ-014-9).
- `relay.Client.Sync` takes a `Want` per camera (source and record).
- The api-gateway embeds `time/tzdata` for site time zones.

#### Verified
- Live on the dev stack:
  - Continuous recording of the test camera, indexed by recorder-index.
  - A 2-minute schedule window started and stopped at the exact second.
  - The policy applied in the same second as the PUT.
  - A 20-day-old segment was deleted with an audit record.
  - The camera showed `stalled` within 2 min of pausing the relay, then recovered.
  - The UI statuses checked in a browser as admin.
- Defect found and fixed: `bytes_per_day` floored the elapsed time at an hour, which understated a new camera's rate (11.8 instead of 49 GB/day).
- Contiguity (REQ-014-8) holds to the millisecond on a real-time source. In the dev stack, the ffmpeg test sources drift 5% under CPU load, and a `docker build` made MediaMTX drop recorder frames. Both are recorded in the SPEC-014 implementation notes.

### 2026-12-08: M2.1 Sign-in, roles, scope and audit log (SPEC-013)

#### Added
- `internal/auth` (ADR-017):
  - OIDC sign-in held by the gateway (REQ-013-2):
    - `/auth/login` uses the authorization code with PKCE S256, a state and a nonce, kept in a sealed, short-lived cookie.
    - `/auth/callback` verifies the ID token and its nonce.
    - `/auth/logout` is POST, same-origin only, and ends the session at the provider too.
    - Sessions live in Postgres: the database stores only the cookie's SHA-256, and the refresh and ID tokens are sealed with AES-256-GCM, bound to the cookie.
    - The access token is refreshed when it expires; roles and scope are re-read each time.
    - Sessions end after 30 min idle or 12 h in total.
  - Bearer JWTs for API clients (REQ-013-3): RS256 or ES256 only, issuer, audience `campus-vision`, expiry with 60 s skew. Keycloak ID and refresh tokens are refused as bearer tokens.
  - Permissions `aggregates:read`, `live:read`, `video:view`, `config:write` and `audit:read`, mapped from the roles viewer, operator, security and admin (REQ-013-4). Scope comes from the `cv_scope` claim (REQ-013-5).
  - `Guard`: 401 with a `login_url`; 403 naming the missing permission; Origin/Referer CSRF check on cookie-authenticated state changes (REQ-013-6).
  - `AUTH_MODE=off` for tests and tools, with a warning every 10 minutes (REQ-013-8).
  - `authtest`: an in-process OIDC provider for tests.
- api-gateway (REQ-013-4, REQ-013-5):
  - A single route table gives each `/v1` route one permission.
  - `GET /v1/me` and `GET /v1/audit`.
  - Out-of-scope floors, cameras and jobs answer 404, and lists are filtered. Moving a camera needs scope over both floors.
- Audit log, migration `0006_auth_audit.sql` (REQ-013-7):
  - `audit_log` is a hypertable with an append-only trigger. Retention comes from `AUDIT_RETENTION_DAYS` (default 365) and drops whole chunks.
  - It records snapshots, camera, calibration and ROI changes, ONVIF probe and discovery, sign-in, sign-out, failed sign-in, and refused requests.
  - A snapshot is withheld (503) if its audit record cannot be written.
  - The migration also adds `auth_sessions`.
- Compose:
  - Keycloak 26.4 (`start-dev`) on :8081.
  - Realm `deploy/keycloak/campusvision-realm.json`: the `campus-vision` client with an audience mapper and a `cv_scope` mapper; `cv_scope` is an admin-only user-profile attribute; dev users for each role plus a scoped user; a service account (REQ-013-8).
- UI (REQ-013-9):
  - `web/session.js`: sign in again on 401; the header shows the name and roles, with a Sign out button.
  - Live mode is hidden without `live:read`, and Calibrate links and the studio without `config:write`.
- Tests:
  - `TestLoginCallbackCreatesSession`, `TestStateAndNonceChecked`, `TestReturnToMustBeRelative`, `TestSessionExpiry`, `TestRefreshRereadsRoles`, `TestLogout`
  - `TestBearerValidation`, `TestPermissionsAndScope`, `TestUnauthenticatedGets401`, `TestGuardPermission`, `TestCSRFOriginCheck`, `TestModeOff`, `TestOIDCConfigRequired`, `TestNoSecretsInLogs`
  - `TestEveryRouteHasPermission`, `TestRolePermissionMatrix`, `TestOutOfScopeIs404`, `TestListsFiltered`, `TestSnapshotFailsClosedWithoutAudit`, `TestConfigChangesAudited`
  - `-tags integration`: `TestAuditAppendOnly`, `TestSessionStore`

#### Changed
- `secrets.Box` gains `SealBytes`/`OpenBytes`. `CV_SECRET_KEY` is now also required for `AUTH_MODE=oidc`.
- Compose: the shared app environment moved to a top-level `x-appenv` anchor.
- README: new section "Sign-in, roles and audit log". The API table now notes the permissions.

#### Verified
- Docker: gofmt and vet are clean, and `go test ./...` passes. The `-tags integration` store tests pass against the compose Postgres.
- Live stack, without signing in:
  - Keycloak imports the realm.
  - The gateway discovers the provider through `keycloak:8080` while keeping the public issuer.
  - `/v1/sites` answers 401 with `login_url`.
  - `/auth/login` redirects to Keycloak with PKCE S256, state and nonce.
- Browser sign-in in Chrome against Keycloak, once per dev user (REQ-013-2, REQ-013-9):
  - `viewer`:
    - The Live tab is hidden and the page opens in History.
    - There are no Calibrate links.
    - The live stream, snapshot, ROI and audit routes each answer 403.
    - The session cookie is not readable from JavaScript.
  - `operator`: the live stream runs; snapshot and ROI answer 403.
  - `security`: snapshots are served (and audited); ROI and the audit log answer 403.
  - `admin`:
    - Calibrate links appear.
    - The studio loads, and its snapshot is audited.
    - `/v1/audit` lists every login, logout, denial and snapshot of the run, with actor and client IP, in order.
  - `viewer-science` (scope `building:science`):
    - `/v1/sites` is empty.
    - An existing floor and a missing one both answer 404.
  - Sign-out ends the Keycloak session too: the next visit asks for credentials again.
  - A session survived a gateway restart, because sessions are kept in Postgres.
  - No session is left after signing out.
  - The gateway log has no tokens, codes, cookies or client secret (REQ-013-10).

#### Fixed (during verification)
- Dev realm: the users' last name `(dev)` failed Keycloak's person-name validation, which forced an "Update Account Information" step at sign-in. It is now `Dev`.
- UI: a scoped user whose scope matches no floor was told to run the seed. The UI now names the user's scope instead.

### 2026-12-07: M1.1 Protobuf event contracts (SPEC-007)

#### Added
- `api/proto/campusvision/events/v1/events.proto`: `DetectionBatch`, `Detection` (fixed-point integer coordinates), `Control` (with a `ControlKind` enum). Also `buf.yaml` (STANDARD lint), `buf.gen.yaml`, and `scripts/gen-proto.sh`, which runs pinned buf and protoc-gen-go in Docker. Generated code is in `internal/gen/eventsv1` (REQ-007-1).
- `internal/events/codec.go`: `EncodeBatch/DecodeBatch` and `EncodeControl/DecodeControl`. The domain structs are unchanged (REQ-007-2).
- vision-worker `-event-format proto|json` (env `EVENT_FORMAT`).
- Tests: `TestBatchRoundTrip`, `TestControlRoundTrip`, `TestProtobufSmallerThanJSON` (28%), `TestDecodeAcceptsLegacyJSON`.

#### Changed
- The vision-worker publishes protobuf with NATS header `Content-Type: application/x-protobuf`. The aggregator decodes by header and still accepts JSON (REQ-007-3). `LiveFrame` stays JSON (REQ-007-5).
- ADR-001 is updated, and CLAUDE.md conventions now point to the proto file.

#### Verified
- Docker: gofmt, vet and buf lint clean; all tests pass with `-race`.
- Full stack:
  - Live totals still match ground truth.
  - A JSON replay and a protobuf replay of the same hour (seed 42) produced byte-identical analytics.
  - Replay throughput rose from 98× to 141× real time (REQ-007-4).

### 2026-12-07: M1.2 ONVIF onboarding and encrypted camera credentials (SPEC-008); detector decisions

#### Decided
- **D1:** person detector DEIM D-FINE-S, Apache-2.0 with COCO-only weights (10M params, 49.0 COCO AP, 3.49 ms on a T4). D-FINE-N (4M) is the CPU/Jetson fallback. DEIMv2 (custom licence, DINOv3-derived), Objects365 checkpoints and CrowdHuman/MOT-trained weights are rejected on licence grounds (ADR-012).
- **D2:** an NVIDIA L4 server for the pilot; CPU Triton for dev functional tests (ADR-013).
- **D3:** go-astiav / FFmpeg 7 for decoding, in a separate cgo image (ADR-014).
- SPEC-010 r2 is approved: DETR top-k post-processing replaces NMS.

#### Added
- **`internal/onvif`:**
  - SOAP 1.2 client with WS-Security PasswordDigest and device clock-offset correction (REQ-008-2).
  - Device probe: device info, capabilities, profiles, stream and snapshot URIs, and main/analytics recommendation (REQ-008-3).
  - WS-Discovery probe and parser with dedupe (REQ-008-1).
- **`internal/secrets`:** AES-256-GCM camera credentials keyed by `CV_SECRET_KEY`, with the camera ID as additional authenticated data. Migration `0004_camera_secrets` (REQ-008-5, ADR-011).
- **`POST /v1/onvif/probe`** (401 / 422 / 502 mapping) and **`POST /v1/onvif/discover`** (REQ-008-4).
- **`POST /v1/cameras`:**
  - accepts write-only `username`/`password` and `clear_credentials`
  - responses carry `has_credentials`
  - relay sync injects decrypted credentials into the source URL (REQ-008-5)
- **Dev MediaMTX:** a credential-protected synthetic camera `securecam`, with per-path read permissions (ADR-010 update).
- Tests:
  - `onvif`: `TestPasswordDigest`, `TestProbeAgainstFakeDevice`, `TestClockOffsetApplied`, `TestProbeWrongPassword`, `TestDeviceURL`, `TestParseProbeMatches`, `TestRecommendFallsBackToMain`
  - `secrets`: `TestSealOpen`, `TestNoKeyRejects`
  - `mapsvc`: `TestStreamURLWithUserInfoRejected`, `TestCredentialsWithoutKeyRejected`
  - `relay`: `TestSyncWithRedactedCredentials`

#### Changed
- `stream_url` must be `rtsp(s)://` without user info (REQ-008-5).

#### Fixed
- Relay sync re-patched credentialed paths every 30 s, because MediaMTX redacts credentials when listing. Sync now remembers the applied source.

#### Verified
- Docker: gofmt and vet clean, all tests pass with `-race`.
- Full stack: the credentialed camera streams through the relay. Wrong and corrected passwords behave as expected. No secrets appear in API responses, logs or the DB. See the SPEC-008 implementation notes for details and known gaps (relay 401 shown as 404, probe SSRF before auth).

### 2026-12-07: M1.3 RTSP relay, source and camera health (SPEC-009)

#### Added
- **MediaMTX relay** in `compose.yaml` (`deploy/mediamtx/mediamtx.yml`), with RTSP on :8554, the API on :9997, and a synthetic `testcam` path (1280×720, 15 fps H.264) (REQ-009-1, ADR-009, ADR-010).
- **`internal/relay`:** sync from the camera registry to MediaMTX paths `cam/<camera-id>` (add, patch, delete; unmanaged paths untouched; idempotent). The api-gateway runs it at start-up, after each camera upsert, and every 30 s. Errors never include the source URL (REQ-009-2, REQ-008-5).
- **`internal/source`:**
  - `Source`/`Frame` and the gortsplib v5 RTSP/TCP client for H.264 and H.265, with wall-clock PTS (RTCP NTP, else arrival plus RTP offset).
  - Waits for a random-access unit, then prepends SDP parameter sets.
  - Backoff from 1 s doubling to 30 s, a 5 s stall watchdog, and health statistics (REQ-009-3/4/5).
- **Camera health:**
  - Migration `0003_camera_health`. The vision-worker writes health every 5 s.
  - `GET /v1/floors/{id}` and `GET /v1/cameras/{id}` include `health`. A report older than 15 s is shown as `offline`.
  - The UI shows a status marker (● Online / ▲ Connecting / ■ Offline, reserved colours plus shape and label) on the map, in the camera list and in the tooltip, refreshed every 5 s (REQ-009-5).
- **Vision-worker ingest** of every non-simulated camera with a `stream_url`, through the relay (REQ-009-6).
- Tests:
  - `relay`: `TestSyncAddsPatchesDeletes`, `TestSyncErrorDoesNotLeakSource`
  - `source`: `TestBackoff`, `TestH264Resolution`, `TestWithParams`, `TestHealthSnapshot`, `TestRunRetriesUntilCancelled`
  - `pipeline`: `TestIngestOnlyCameraOwnsNothing`

#### Changed
- Grid ownership counts only cameras that produce detections (REQ-009-7).
- Camera IDs must match `[A-Za-z0-9_-]{1,64}` (REQ-009-2).
- New specs: SPEC-007, SPEC-008 and SPEC-009 approved; SPEC-010, SPEC-011 and SPEC-012 drafted. New ADRs: ADR-009 (MediaMTX relay), ADR-010 (dev relay API open), ADR-011 (AES-GCM camera secrets).

#### Verified
- Docker: gofmt and vet clean, all tests pass with `-race`.
- Full stack: `cam-testcam` online at 15 fps, 1280×720, h264. It recovered from a MediaMTX restart without restarting the worker, and the UI was checked in Chrome. See the SPEC-009 implementation notes.

### 2026-12-07: M1.6 Calibration studio (SPEC-012)

#### Decided
- ADR-016:
  - Calibration snapshots are grabbed from the relay by the vision-worker over NATS request-reply (`snap.<camera>`); simulated cameras get a synthetic render.
  - Fits can be dry runs.
  - Outlier hints replace RANSAC.
  - The worker reloads camera changes live.

#### Added
- `GET /v1/cameras/{id}/snapshot`: a JPEG at the calibrated image size, with `X-Source-Size` and `X-Captured-At`. 409, 503 and 504 for a camera without a stream, no worker and no picture (REQ-012-1).
- `internal/render`: synthetic snapshots for simulated cameras (floor grid, zones, 2.5 m walls, wall-end markers).
- `decode.Decoder.Snapshot`: scales the newest decoded picture to any size with its own scaler. Worker runners subscribe to their camera's snapshot subject; health-only cameras decode on demand.
- `POST /v1/cameras/{id}/calibration?dry_run=true`, plus `fov` (clipped GeoJSON) and `without_rms_m` in the result (REQ-012-2).
- `PUT /v1/cameras/{id}/roi` and migration `0005_camera_roi`. The ROI shrinks the FOV (`geo.FieldOfViewROI` clips the region to the ground-visible half-plane) and filters detections by foot point before tracking. It is cleared when the image size changes (REQ-012-3). Cameras now return `roi` and `calibration_points`.
- `web/calibrate.html` with `calibrate.js`, the studio:
  - Snapshot and floor plan side by side; add, move and delete point pairs.
  - Live RMS with a status label, per-pair errors and an outlier hint.
  - Reprojected 1 m grid on the snapshot and the fitted FOV on the plan.
  - ROI tool; save with coverage before and after (REQ-012-2..4).
  - The map's camera list links to it.
- The vision-worker polls a camera-configuration fingerprint every 15 s and rebuilds floors and detecting cameras on change, with no restart (REQ-012-5). This also closes the SPEC-009/010 gap where a new camera joined only after a restart.
- Tests: `TestFieldOfViewROI`, `TestDryRunDoesNotStore`, `TestValidateROI`, `TestWithoutRMSIsolatesOutlier`, `TestROIFiltersDetections`, `TestSyntheticSnapshotDrawsFloor`, `TestSnapshotErrors`, `TestSnapshot` (`-tags ffmpeg`).

#### Changed
- `geo.FieldOfView` clips the image to the horizon exactly instead of dropping samples above it, so footprints reach the range limit along the horizon.
- `mapsvc.Service` depends on a narrow `Store` interface (`*store.Store` implements it).
- `vision-worker` merges detection and snapshots into one frame loop per camera.

#### Verified
- Docker: gofmt and vet clean; all tests pass with `-race`, and with `-tags ffmpeg`.
- Chrome: calibrating `cam-entrance` against its synthetic snapshot (8 clicked pairs) gave ±0.03 m RMS and matched the pose homography within 4.4 cm. A 5 m outlier was flagged alone.
- An ROI cut the camera's owned cells from 238 to 114 (coverage 85.2% → 84.9%), and the worker reloaded within 15 s.
- Snapshots work from a detecting camera, from health-only cameras (0.46–1.16 s), and return 503 with no worker.

### 2026-12-07: M1.4 Decode and person detector on real streams (SPEC-010)

#### Decided
- ADR-015: the dev inference server is OpenVINO Model Server 2026.0 on CPU and production is Triton (ADR-013). Both speak the KServe v2 / Open Inference Protocol gRPC API, so the Go client is the same.
- SPEC-010 r3: real cameras push frames through `Camera.Observe`. The checkpoint is D-FINE-S COCO from the official D-FINE release.

#### Added
- `internal/decode` (cgo, build tag `ffmpeg`): go-astiav v0.39.0 on FFmpeg 7.1 decodes H.264/H.265 access units with slice threads and scales the sampled frames to RGB24 at the model size. Without the tag, a stub returns `ErrUnavailable`. `Sampler` limits conversion to the analytics fps (REQ-010-1).
- `internal/infer`: KServe v2 gRPC client. The proto is vendored in `api/third_party/kserve` and generated into `internal/gen/inferencepb`. The client preprocesses to FP32 CHW, accepts raw or typed output contents, and filters to person with score ≥ threshold, clamping boxes to the image; there is no NMS (REQ-010-2).
- `pipeline.Camera.Observe` and `pipeline.Batch` (push path), plus `CameraSpec.RealDetector` (REQ-010-3).
- vision-worker: with `INFER_URL`, every non-simulated camera with a stream on a loaded floor runs decode → infer → track → project → publish. Only the newest frame waits for inference. A `detect` stats line is logged every 10 s.
- `scripts/export-model.sh` exports the pinned D-FINE commit and the D-FINE-S COCO checkpoint to `models/person_detector/1/model.onnx` (gitignored). `models/person_detector/config.pbtxt` configures Triton.
- Compose: an `inference` service (OVMS); the vision-worker is built from the cgo `vision-worker` Dockerfile target (Debian trixie with FFmpeg 7.1 runtime libraries). A MediaMTX `pedcam` path loops OpenCV's `vtest.avi` from the `clips` volume (REQ-010-4).
- Tests: `TestDecodeH264ToRGB` and `TestUnsupportedCodec` (`-tags ffmpeg`), `TestSamplerKeepsTargetRate`, `TestAnnexB`, `TestDetectAgainstFakeServer`, `TestDetectRejectsWrongSize`, `TestFilterClampsToImage`, `TestRealDetectorCameraObserves`.

#### Verified
- Docker: gofmt and vet clean. All tests pass with `-race`, and with `-tags ffmpeg` in the `gobuild-ffmpeg` toolchain image.
- OVMS loads the exported model with a dynamic batch axis: `images` FP32 [N,3,640,640] and `orig_target_sizes` INT64 [N,2] in; `labels`, `boxes` and `scores` (300 queries) out.
- Full stack, `cam-pedcam` (REQ-010-4):
  - 4.5–8 persons per frame. The two test-pattern cameras show 0.
  - In 20 s on the bus: 45 protobuf batches, 141 detections, all owned, with world coordinates. 14 tracks, 8 of them seen in 10 or more frames.
  - Mean capture-to-bus lag is 560 ms, and the aggregator's late-drop counter did not rise.
- CPU numbers (OVMS, 1 infer request, 3 cameras sharing it): about 0.4 s per inference and about 2.4 inferred fps per camera at a 5 fps sampled rate. The rest are dropped as stale, by design.

### 2026-12-07: M0 verified (build, tests, end-to-end integration)

Verified in Docker (the Go toolchain is blocked on the Windows host): `gofmt` clean, `go vet` clean, **30/30 tests pass with `-race`**. The counting-accuracy gate measures **7.8% MAE** against simulated ground truth (gate 15%, REQ-004-7). Full stack via `docker compose --profile app up --build`:
- **Seed and coverage:** 5 zones, 6 cameras, 76.2% walkable coverage, 227 m² overlap. Re-running the seed is idempotent (REQ-001-4/6, REQ-003-6).
- **Live:** 5 fps worker → aggregator → SSE at 1 Hz. Stored per-second totals (78–83) match people in coverage (77–82). Zero late drops (REQ-005-1/2/5).
- **Replay:** 8 h of footage in 3 min 5 s (156× real time). Job `done`, 1 s tier (2 h range: 7,200 frames) and 1 m tier (8 h range: 28,800 frames) both serve it. The daily profile shows (cafeteria peak 12–13h, study rooms 14h) (REQ-004-6, REQ-005-4/6/7/8).
- **APIs:** calibration with a 30 cm bad click gives RMS 0.118 m and the per-point error flags it. Fewer than 4 points → 400. Camera create adds coverage (76.2 → 77.3%). Bad metric → 400, unknown floor → 404 (REQ-003-4/5).
- **UI:** live and history modes, layers, tooltip, chart and table checked in Chrome, with no console errors (REQ-006-1…6).

#### Fixed
- **SPEC-005 r2, REQ-005-1:** a track counts in a second only if its *latest* observation is owned. Before, a person whose projection jittered across an ownership border was counted by both cameras, inflating totals about 12%. Test `TestLastObservationDecidesOwnership`.
- **SPEC-001 r2, REQ-001-7 / ADR-008:** the `DETECTIONS` stream uses interest retention (4 GiB / 24 h caps). Limits retention grew it to 6.9 GB during an 8 h replay and stalled publishing ("publish acks timed out").
- **SPEC-004 r2, REQ-004-8:** event values are rounded to physical precision (0.1 px, 1 mm, 0.001). Messages had been about 3× larger. Test `TestEventPrecision`. The publish-ack timeout went from 10 s to 60 s.
- `UpsertFloor`: added explicit parameter casts (`operator is not unique: unknown + unknown`).
- Gateway first-boot seeding now checks for floors rather than sites, so an interrupted seed is retried.
- `UpsertCamera` clears `calibration` and `calibration_error_m`, because a new homography invalidates the old calibration (REQ-003-5).
- UI: the history toolbar showed in Live mode (`[hidden]` overridden by `display:flex`).
- `go vet`: unkeyed `geo.Point` literals in tests. Added the `geo.Poly(x1,y1, …)` helper.

### 2026-12-07: M0 walking skeleton (code complete, **verification pending**)

> The code is written but **not yet compiled or tested**. Windows Smart App Control on the dev machine blocks the Go toolchain's unsigned `compile.exe`, and Docker Desktop was not running. Done so far: `go mod tidy` and `go list ./...` succeed (all imports resolve), library APIs checked against nats.go v1.56.0 and pgx v5.13.0 source, and `node --check web/app.js` passes. Next step: run `go vet ./... && go test ./...` and the manual checks in each spec.

#### Added
- **Docs and process:** `CLAUDE.md` (spec-driven workflow), `docs/ROADMAP.md`, `docs/DECISIONS.md` (ADR-001…007), spec template, SPEC-001…006.
- **SPEC-001:** Go module `campusvision`. `compose.yaml` (TimescaleDB-HA pg17 with PostGIS on :5433, NATS JetStream on :4222, `app` profile for services). Multi-service `Dockerfile`. Embedded `--;;`-split migration runner (REQ-001-4, ADR-007). Env config (REQ-001-5). `tools/seed` with `deploy/seed/demo-campus.json` (REQ-001-6). `DETECTIONS` stream bootstrap (REQ-001-7).
- **SPEC-002:** `internal/geo`. Homography project/inverse/mul (REQ-002-1). Normalised-DLT `FitHomography` + reprojection errors (REQ-002-2/3). `CameraPose` pinhole model (REQ-002-4). `FieldOfView` footprint (REQ-002-5). Analytics `Grid` (REQ-002-6). Polygon ops, WKT, GeoJSON (REQ-002-7).
- **SPEC-003:** schema for sites/buildings/floors/zones/cameras. `internal/mapsvc` camera upsert with PostGIS FOV clipping (REQ-003-4), calibration from point pairs (REQ-003-5). Coverage, blind spots and overlap via PostGIS (REQ-003-6). Endpoints REQ-003-2/3.
- **SPEC-004:** `pipeline.Detector` interface (REQ-004-1). `internal/sim` people and camera simulator (REQ-004-2). `internal/track` ByteTrack-style tracker (REQ-004-3). Foot-point projection and velocity (REQ-004-4). `internal/fusion` ownership mask (REQ-004-5, ADR-006). `cmd/vision-worker` live and replay modes with `analysis_jobs` and the `job_end` control message (REQ-004-6). Accuracy-gate test (REQ-004-7).
- **SPEC-005:** `internal/aggregate` event-time 1 s windows with watermark and lateness (REQ-005-1/2). `cmd/analytics-aggregator` with batched COPY writes (REQ-005-3), 1 m continuous aggregates and post-job refresh (REQ-005-4), live frames over NATS → SSE (REQ-005-5). Heatmap, time-series and jobs APIs (REQ-005-6/7/8).
- **SPEC-006:** `web/` prototype UI. Floor canvas with walls, zones, cameras, FOV and hatched blind spots. Live 30 s-average heatmap. Zone capacity status (icon + label). History mode with presets, metric, replay-job source, line chart with crosshair and table view.

#### Changed
- `go.mod` now requires Go 1.26 (raised by `go mod tidy` for nats.go v1.56 / pgx v5.13).
