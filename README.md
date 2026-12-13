# Campus Vision

A CCTV coverage map with occupancy heatmaps and crowd analytics for a campus, built from directly connected IP cameras. Backend in Go.

- Architecture and product plan: [docs/ARCHITECTURE_PLAN.md](docs/ARCHITECTURE_PLAN.md)
- Roadmap: [docs/ROADMAP.md](docs/ROADMAP.md) · Changelog: [docs/CHANGELOG.md](docs/CHANGELOG.md)
- Specs: [docs/specs/](docs/specs/) · Decisions: [docs/DECISIONS.md](docs/DECISIONS.md)
- How we work (spec-driven): [CLAUDE.md](CLAUDE.md)

## M0 prototype: what it does

```
simulated people ─► 6 simulated cameras (3D pinhole models) ─► ByteTrack-style tracker
   ─► foot point ─► homography ─► floor metres ─► ownership fusion ─► NATS JetStream
   ─► aggregator (1 s windows) ─► TimescaleDB (1 s + 1 min tiers) ─► REST / SSE ─► web map
```

The camera simulator stands in for real cameras and GPU inference (ADR-004). Everything after detection is production code: tracking, projection, fusion, aggregation, storage and the APIs.

## Run it

Requirements: Docker, Go 1.26+.

```bash
docker compose up -d                       # TimescaleDB+PostGIS :5433, NATS :4222, MediaMTX relay :8554/:9997, Keycloak :8081
go run ./tools/seed                        # migrations + demo campus (1 floor, 5 zones, 6 cameras)
AUTH_MODE=off go run ./cmd/api-gateway     # http://localhost:8080 with sign-in OFF (see "Sign-in" below)
go run ./cmd/analytics-aggregator
go run ./cmd/vision-worker                 # live, simulated
```

To run everything in containers, including seeding on first boot:

```bash
docker compose --profile app up -d --build
```

Replay a past period (stands in for recorded footage), then open **History** in the UI and pick the job:

```bash
go run ./cmd/vision-worker -replay-from 2026-12-07T08:00:00Z -replay-to 2026-12-07T18:00:00Z
```

Tests: `go test ./...`. This includes the counting-accuracy gate, REQ-004-7.

## Sign-in, roles and audit log (SPEC-013)

The gateway signs browsers in through Keycloak (OIDC) and keeps the tokens itself; the browser holds only an HttpOnly session cookie. Every `/v1` route requires a role:

| Role | Can |
|---|---|
| `viewer` | maps, coverage, heatmaps, time series, jobs |
| `operator` | + the live stream |
| `security` | + camera snapshots (video) and the list of what was recorded |
| `admin` | + cameras, credentials, calibration, ROI, recording policy and storage, ONVIF, the audit log |

Users are limited to the sites or buildings in their `cv_scope` attribute (`*`, `site:<id>`, `building:<id>`). Anything outside it answers 404.

**Dev Keycloak** (compose, `http://localhost:8081`, realm `campusvision`). These accounts and secrets are **public development values**, defined in [deploy/keycloak/campusvision-realm.json](deploy/keycloak/campusvision-realm.json). Never use them outside a dev machine.

| User | Password | Role | Scope |
|---|---|---|---|
| `viewer` | `viewer-dev` | viewer | `*` |
| `operator` | `operator-dev` | operator | `*` |
| `security` | `security-dev` | security | `*` |
| `admin` | `admin-dev` | admin | `*` |
| `viewer-science` | `viewer-science-dev` | viewer | `building:science` (sees nothing in the demo) |
| `ned-admin` | `ned-admin-dev` | admin, tenant `ned` | `*` |
| `ned-viewer` | `ned-viewer-dev` | viewer, tenant `ned` | `*` |
| `platform` | `platform-dev` | platform-admin and admin, tenant `demo` | `*` |

The users above `ned-admin` belong to tenant `demo`.

Other dev values:
- Keycloak's admin console: `admin` / `admin-dev`.
- The `campus-vision` client secret: `cv-dev-client-secret`.

Roles and scope are changed in the admin console (Clients → campus-vision → Roles; Users → Attributes). A change takes effect at the user's next token refresh, at most 5 minutes later.

**Scripts and curl** use a bearer token. The client's service account has the `viewer` role:

```bash
TOKEN=$(curl -s -u campus-vision:cv-dev-client-secret -d grant_type=client_credentials   http://localhost:8081/realms/campusvision/protocol/openid-connect/token | jq -r .access_token)
curl -H "Authorization: Bearer $TOKEN" localhost:8080/v1/sites
```

The `curl` examples below call admin routes. Either give the service account the `admin` role in the console and send `-H "Authorization: Bearer $TOKEN"`, or run a local gateway with `AUTH_MODE=off`.

**Configuration** (api-gateway):
- `AUTH_MODE=oidc` (the default) needs `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` and `PUBLIC_URL`, and `CV_SECRET_KEY`, which seals the session tokens. Without them the gateway refuses to start.
- `OIDC_DISCOVERY_URL` is optional: the gateway uses it when it reaches the provider by another name than browsers do.
- `AUTH_MODE=off` is for tests and tools only. Everyone becomes `dev-anonymous` with every role, and the gateway logs a warning every 10 minutes.
- `AUDIT_RETENTION_DAYS` defaults to 365.

**Audit log** (`GET /v1/audit?from&to&actor&action&limit`, admin with scope `*`). It records:
- every snapshot (`video.snapshot`)
- every camera change, calibration, ROI and recording policy (`camera.*`)
- every retention run that deleted recordings (`recording.retention`, actor `system`)
- every ONVIF probe and discovery (`onvif.*`)
- every sign-in, sign-out and failed sign-in (`auth.*`)
- every refused request (`access.denied`)

The log is append-only: a database trigger refuses UPDATE and DELETE.

## Real cameras through the relay (M1, SPEC-009)

MediaMTX relays every camera that has a `stream_url`: the api-gateway creates the path `cam/<camera-id>` through the relay API, and the vision-worker reads `rtsp://<relay>/cam/<camera-id>`. MediaMTX also publishes a synthetic `testcam` (1280×720, 15 fps H.264), so you can try ingest without hardware:

```bash
curl -X POST localhost:8080/v1/cameras -H 'Content-Type: application/json' -d '{
  "id": "cam-testcam", "floor_id": "library-g", "name": "Test pattern (relay)",
  "stream_url": "rtsp://mediamtx:8554/testcam", "max_range_m": 15,
  "pose": {"x": 59, "y": 1, "height_m": 3.5, "yaw_deg": 135, "tilt_deg": 25, "hfov_deg": 90, "image_w": 1280, "image_h": 720}}'
```

Within 30 s, `GET /v1/cameras/cam-testcam` shows `health.status: "online"` at about 15 fps, and the UI camera list shows a status marker. Without an inference server (`INFER_URL` unset), real cameras report health only and own no grid cells (REQ-009-7). See SPEC-010 below for detection.

| Variable | Service | Default | Purpose |
|---|---|---|---|
| `RELAY_API_URL` | api-gateway | `http://localhost:9997` | MediaMTX control API for path sync (`off` disables) |
| `RELAY_RTSP_URL` | vision-worker | `rtsp://localhost:8554` | Where the worker reads cameras (`off` disables ingest) |

### Camera credentials and ONVIF (SPEC-008)

Never put credentials in `stream_url` (rejected with 400). Send them as fields instead. They are sealed with AES-256-GCM (`CV_SECRET_KEY`, ADR-011), never returned, and only decrypted to build the relay source. The dev stack has a credential-protected synthetic camera:

```bash
curl -X POST localhost:8080/v1/cameras -H 'Content-Type: application/json' -d '{
  "id": "cam-securecam", "floor_id": "library-g", "stream_url": "rtsp://mediamtx:8554/securecam",
  "username": "camuser", "password": "campass", "max_range_m": 12,
  "pose": {"x": 1, "y": 1, "height_m": 3.5, "yaw_deg": 45, "tilt_deg": 25, "hfov_deg": 90, "image_w": 640, "image_h": 360}}'
```

Probe a real camera for its model, profiles and stream URIs (the password is used once and not stored):

```bash
curl -X POST localhost:8080/v1/onvif/probe -H 'Content-Type: application/json' \
  -d '{"address": "192.168.1.64", "username": "admin", "password": "..."}'
```

The response names a `main_profile` and an `analytics_profile`. Register the analytics profile's `stream_uri`, rewritten to an address the relay can reach. `POST /v1/onvif/discover {"timeout_ms": 3000}` needs layer-2 access to the camera network, so it finds nothing inside Docker Desktop. For real deployments, set your own key: `CV_SECRET_KEY=$(openssl rand -base64 32)`.

## Person detection on real streams (SPEC-010)

Real cameras are decoded with FFmpeg (go-astiav, cgo, `-tags ffmpeg`) and run through D-FINE-S (Apache-2.0, COCO weights, ADR-012) on an inference server that speaks the KServe v2 gRPC protocol: OpenVINO Model Server on CPU in dev (ADR-015), Triton on the GPU in production (ADR-013).

1. Export the model once (it downloads the official D-FINE checkpoint and CPU PyTorch into a throwaway container; the ONNX file lands in `models/person_detector/1/`, which is gitignored):

   ```bash
   docker run --rm --memory 6g -v cv-modelbuild:/work -v "$PWD/models:/models" \
     -v "$PWD/scripts:/scripts:ro" python:3.11-slim sh /scripts/export-model.sh
   ```

   Git Bash on Windows needs `MSYS_NO_PATHCONV=1` in front and `$(pwd -W)` instead of `$PWD`. The export needs about 3 GB of RAM. The memory cap makes an overrun kill the container instead of hanging Docker Desktop.

2. `docker compose --profile app up -d --build` starts the `inference` service, and the vision-worker gets `INFER_URL=inference:9000`. Every non-simulated camera with a stream on a loaded floor is then decoded, detected, tracked and published like a simulated one. Its worker log prints `detect` stats every 10 s.

**Pedestrian test camera.** Put OpenCV's sample clip into the `clips` volume (8 MB, official opencv/opencv repo; never committed) and register `pedcam`, which MediaMTX loops on demand:

```bash
docker run --rm -v campusvision_clips:/clips python:3.11-slim python -c "import urllib.request as u; u.urlretrieve('https://raw.githubusercontent.com/opencv/opencv/4.x/samples/data/vtest.avi', '/clips/vtest.avi')"
```

Then register it (the pose is illustrative: the clip is not of this floor, so map positions show that the chain works, not where those people really are):

```bash
curl -X POST localhost:8080/v1/cameras -H 'Content-Type: application/json' -d '{
  "id": "cam-pedcam", "floor_id": "library-g", "name": "Pedestrian clip (relay)",
  "stream_url": "rtsp://mediamtx:8554/pedcam", "max_range_m": 25, "analytics_fps": 5,
  "pose": {"x": 32, "y": 2, "height_m": 6, "yaw_deg": 90, "tilt_deg": 35, "hfov_deg": 60, "image_w": 768, "image_h": 576}}'
# the vision-worker picks up the new camera within 15 s (SPEC-012 REQ-012-5)
```

Detection variables (vision-worker): `INFER_URL` (empty or `off` = health only), `INFER_MODEL` (default `person_detector`), `DETECT_MIN_SCORE` (default 0.45).

Decoder tests need FFmpeg headers: `docker build --target gobuild-ffmpeg -t cv-gobuild-ffmpeg .` then run the test command below in `cv-gobuild-ffmpeg` with `go test -tags ffmpeg ./...`.

## Calibration studio (SPEC-012)

Open the map, then **Calibrate** next to a camera (or `http://localhost:8080/calibrate.html?camera=<id>`).

- **Snapshot.** Real cameras show a frame grabbed from the relay by the vision-worker, at the camera's calibrated size. Simulated cameras show a synthetic render from their pose: floor grid, zones, walls 2.5 m high and red markers at wall ends.
- **Point pairs.** Click a floor feature on the snapshot, then the same feature on the floor plan (or the other way round). Drag markers to move them; select a pair and press Delete to remove it. From 4 pairs on, the fit is computed as a dry run. It shows the RMS (good < 0.3 m, acceptable < 0.5 m), the error of each pair, a reprojected 1 m grid on the snapshot, and the fitted field of view on the plan. If a pair looks wrong, the studio says which one and what the RMS would be without it.
- **Region of interest.** Outline the floor area to analyse. Detections with feet outside are ignored, and the field of view, coverage and cell ownership shrink to match.
- **Save** stores the calibration and the ROI and shows coverage before and after. The vision-worker picks up camera changes, including new cameras, within 15 s without a restart.

API: `GET /v1/cameras/{id}/snapshot`, `POST /v1/cameras/{id}/calibration?dry_run=true`, `PUT /v1/cameras/{id}/roi {"polygon": [{"x":0,"y":360}, ...]}` (an empty polygon means the whole image).

## Recording (SPEC-014)

MediaMTX records cameras to the `recordings` volume as fMP4 segments of 60 s, by stream copy (no re-encoding): `/recordings/cam/<camera-id>/<UTC start>_Z.mp4`. The `recorder-index` service lists completed segments in Postgres every 10 s, deletes old ones and watches free space. Recordings are never served over HTTP.

Recording is **off** for every camera until an admin turns it on (recording people is a privacy decision). Only real cameras with a stream can record. Turn it on for the test camera:

```bash
curl -X PUT localhost:8080/v1/cameras/cam-testcam/recording -H 'Content-Type: application/json' -d '{"mode": "continuous"}'
# or on a weekly schedule, in the site's time zone (a window may cross midnight), keeping 30 days:
curl -X PUT localhost:8080/v1/cameras/cam-testcam/recording -H 'Content-Type: application/json' -d '{
  "mode": "scheduled", "retention_days": 30,
  "schedule": [{"days": ["mon","tue","wed","thu","fri"], "from": "07:00", "to": "19:00"}]}'
```

Then check it:
- **Segments:** `docker compose exec mediamtx ls -l /recordings/cam/cam-testcam` shows a new file every minute.
- **Status:** `GET /v1/cameras/cam-testcam` has a `recording` block. Its `status` is `recording` (a segment ended in the last 2 min), `stalled` (should record, nothing for 2 min), `idle` (outside the schedule), `error` (newest segment corrupt) or `off`. The UI's camera list shows it too.
- **What was recorded:** `GET /v1/cameras/cam-testcam/recordings?from&to` (security, admin) returns the recorded intervals.
- **Storage:** `GET /v1/recording/storage` (admin, scope `*`) returns the volume's size and free space, bytes per camera and the days until full at the current rate.
- **Retention:** every 10 minutes, segments older than the camera's retention are deleted, and the run is recorded in the audit log (`recording.retention`). To try it, copy a segment to a name 20 days old (`.../2026-11-18_10-00-00-000000_Z.mp4`) and restart `recorder-index`.

| Variable | Service | Default | Purpose |
|---|---|---|---|
| `RECORDING_RETENTION_DAYS` | api-gateway, recorder-index | `14` | Retention of cameras without their own |
| `RECORDING_MIN_FREE_PCT` | recorder-index | `10` | Below this, the oldest segments are deleted (each camera keeps its newest); `0` turns it off |
| `RECORDINGS_DIR` | recorder-index | `/recordings` | The volume MediaMTX records to |
| `RECORDING_SCAN_INTERVAL` | recorder-index | `10s` | How often new segments are indexed |

Encryption at rest is the deployment's disk encryption. In compose, `recorder-index` runs as root because MediaMTX writes the volume as root; in production, run both as one service user that owns the volume.

## Walls and detection quality (SPEC-015)

Walls are opaque: a camera's stored field of view stops at them, and doors are the gaps between wall segments. The FOV is recomputed when the camera, its calibration or its ROI changes. The api-gateway also recomputes, once at start-up, any FOV stored before walls were taken into account. `go run ./tools/seed` recomputes a floor's cameras after loading its walls.

The **Detection quality** layer in the UI shows how tall a standing person (1.7 m) appears at the detector's input:
- **good** is 64 px or more;
- **fair** is 32 to 64 px;
- **poor** is under 32 px, where most people are missed.

Each cell belongs to the camera that shows it best, and the vision-worker counts people with the same ownership.
- `GET /v1/floors/{id}/quality` returns the cells.
- `GET /v1/floors/{id}/coverage` adds the area in each band and, per camera, `suggested_max_range_m`: how far it still detects people. You can apply that value as the camera's `max_range_m` by hand.

| Variable | Service | Default | Purpose |
|---|---|---|---|
| `DETECTOR_INPUT_PX` | api-gateway, vision-worker | `640` | The detector's input size. Set it in the shared environment so ownership and the quality layer agree |

## Tenants (SPEC-017)

One deployment serves several organisations. Each user belongs to one tenant: the Keycloak user attribute `cv_tenant`, which reaches the token as the claim `cv_tenant`. A user sees and changes only its tenant's sites, buildings, floors, cameras, recordings, jobs and audit records. Another tenant's ids answer 404. Writing an id that another tenant already uses answers 409 `id taken`, so prefix ids per tenant (`ned-…`).
- **Database.** Every configuration table has a `tenant_id`, and Postgres row-level security enforces it. The gateway's requests run as the role `cv_app` with the request's tenant in the setting `app.tenant_id`. Migrations, the seed, sessions, the audit log, the relay sync and the workers use the system connection, which serves every tenant.
- **Configuration.** `DATABASE_URL` is the connection for requests. The gateway switches it to `DB_APP_ROLE` (default `cv_app`). `SYSTEM_DATABASE_URL` (default `DATABASE_URL`) is the system connection. In production, give `cv_app` its own login without superuser rights.
- **Platform admins** (role `platform-admin`) manage tenants with `GET /v1/tenants` and `PUT /v1/tenants/{id}` (`{"name", "timezone", "disabled"}`). They act in another tenant by sending `X-CV-Tenant: <id>`. That tenant's audit log then records the request with `details.acting_from`. Anyone else sending the header gets 403.
- **Disabled tenants.** A disabled tenant's users get 403 `tenant disabled`, at once on the gateway that made the change and within 30 s on the others. Its cameras stop being processed and recorded at the workers' next configuration poll (15 s).
- **Seed files** name their tenant: `"tenant": {"id", "name", "timezone"}`. A file without one belongs to `demo`.

## Floor plans and the floor editor (SPEC-016)

Admins edit a floor at `floor.html` (the **Edit floor** link on the map):
- **Plan image.** Upload a PNG or JPEG (up to 20 MB and 10 000 px a side; SVG is refused). EXIF, text and comment metadata are removed before it is stored. Georeference it by clicking recognisable points on the plan and giving their floor position in metres, typed or clicked. Two points fix a similarity (scale, rotation, shift); use affine with three or more for a stretched scan. Each point shows its error, and the one whose removal improves the fit most is flagged. **Preview on the floor** shows the fit before you save it. The main map then shows the plan under the walls (**Floor plan** layer).
- **Import.** A DXF (ASCII; LINE, LWPOLYLINE, POLYLINE, ARC, CIRCLE and blocks) or GeoJSON file is converted to floor metres and shown; nothing is stored until you add its walls or zones and save. By default DXF layers whose name contains `WALL` are used; pick others from the layer list. Units come from `$INSUNITS` unless you choose them.
- **Walls and zones.** Draw walls (ends snap to corners, Shift keeps 0°/90°), cut door gaps of a given width, draw zones and set their name, kind and capacity.
- **Save** sends the whole geometry with the version it was read at. If someone else saved first you get a conflict and can reload; validation problems point at the wall or zone concerned. Saving recomputes the cameras' views at once, and the vision-worker and analytics-aggregator pick up the new zones within 15 s.

The floor frame never moves: the plan is fitted into it. A floor's grid (origin, size, cell) cannot change once it has analytics data, so heatmaps stay comparable.

## Web app (SPEC-018)

The gateway image serves the React app at `/` (http://localhost:8080). The prototype UI stays at `/classic/` until parity.

To develop with hot reload, run Vite in Docker. It proxies `/v1`, `/auth` and `/classic` to the gateway on the host:

```
cd webapp
docker run --rm -it -p 5173:5173 -v "$(pwd -W):/app" -w /app -e GATEWAY=http://host.docker.internal:8080 node:22-alpine sh -c 'npm ci && npx vite --host'
```

Checks (strict TypeScript, ESLint, Vitest, build):

```
docker run --rm -v "$(pwd -W):/app" -w /app node:22-alpine sh -c 'npm ci && npm run check'
```

## Testing without a local Go toolchain

If the host cannot run the Go compiler (e.g. Windows Smart App Control), use a container:

```bash
docker run --rm -v "$PWD:/src" -v cv-gomod:/go/pkg/mod -v cv-gobuild:/root/.cache/go-build -w /src golang:1 \
  sh -c 'gofmt -l . ; go vet ./... && go test -race ./...'
```

Replay through the compose image: `docker compose --profile app run --rm vision-worker -replay-from ... -replay-to ...`.

## Event contracts (protobuf)

Events are defined in [events.proto](api/proto/campusvision/events/v1/events.proto). After editing it, lint and regenerate `internal/gen/eventsv1` in Docker:

```bash
docker run --rm -v "$PWD:/src" -v cv-gomod:/go/pkg/mod -w /src golang:1 sh scripts/gen-proto.sh
```

Workers publish protobuf by default. `EVENT_FORMAT=json` (or `-event-format json`) falls back to JSON. Aggregators read both formats, so upgrade aggregators before workers.

## Upgrading the dev stream

NATS cannot change a stream's retention policy in place. If the aggregator logs a stream error after ADR-008, delete the stream once:

```bash
docker run --rm --network campusvision_default natsio/nats-box nats -s nats://nats:4222 stream rm DETECTIONS -f
```

## API

Every `/v1` route needs a signed-in user with the permission shown (SPEC-013). `/healthz` and `/auth/*` are public.

| Method | Path | Spec |
|---|---|---|
| GET | `/v1/me`: the caller's name, roles, permissions and scope | REQ-013-4 |
| GET | `/v1/audit?from&to&actor&action&limit` (admin) | REQ-013-7 |
| GET | `/v1/cameras/{id}/snapshot` (security, admin; audited) | REQ-012-1 |
| PUT | `/v1/cameras/{id}/roi` (admin) | REQ-012-3 |
| PUT | `/v1/cameras/{id}/recording` `{mode, schedule, retention_days}` (admin; audited) | REQ-014-2 |
| GET | `/v1/cameras/{id}/recordings?from&to` (security, admin) | REQ-014-7 |
| GET | `/v1/recording/storage` (admin, scope `*`) | REQ-014-7 |
| GET | `/v1/sites` | REQ-003-2 |
| GET | `/v1/floors/{id}` (cameras include `health`, REQ-009-5) | REQ-003-3 |
| GET | `/v1/cameras/{id}` (includes `recording`, REQ-014-6) | REQ-009-5 |
| POST | `/v1/onvif/probe` `{address, username, password}` | REQ-008-3/4 |
| POST | `/v1/onvif/discover` `{timeout_ms}` | REQ-008-1 |
| GET | `/v1/floors/{id}/coverage` | REQ-003-6 |
| POST | `/v1/cameras` | REQ-003-4 |
| POST | `/v1/cameras/{id}/calibration` | REQ-003-5 |
| GET | `/v1/floors/{id}/heatmap?from&to&metric=occupancy\|dwell\|flow&job=` | REQ-005-6 |
| GET | `/v1/floors/{id}/timeseries?from&to&step=&job=` | REQ-005-7 |
| GET | `/v1/floors/{id}/live` (SSE) | REQ-005-5 |
| GET | `/v1/jobs` | REQ-005-8 |
| PUT | `/v1/sites/{id}` `{name, timezone}` (admin, scope `*`; audited) | REQ-016-1 |
| PUT | `/v1/buildings/{id}` `{site_id, name}` (admin; audited) | REQ-016-1 |
| PUT | `/v1/floors/{id}` `{building_id, name, level, origin_x, origin_y, width_m, height_m, cell_m}` (admin; audited) | REQ-016-1, REQ-016-7 |
| GET | `/v1/floors/{id}/geometry` | REQ-016-6 |
| PUT | `/v1/floors/{id}/geometry` `{version, walls, zones}` (admin; audited; 409 when stale) | REQ-016-6 |
| POST | `/v1/floors/{id}/plan` (admin; raw PNG/JPEG body; audited) | REQ-016-2 |
| PUT | `/v1/floors/{id}/plan/georef` `{transform, points, dry_run}` (admin; audited unless a dry run) | REQ-016-3 |
| GET | `/v1/floors/{id}/plan/image` (ETag) | REQ-016-9 |
| POST | `/v1/floors/{id}/import?format=dxf\|geojson&layers&units&transform&points` (admin; raw body; stores nothing) | REQ-016-4 |
