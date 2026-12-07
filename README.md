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
docker compose up -d                       # TimescaleDB+PostGIS :5433, NATS :4222, MediaMTX relay :8554/:9997
go run ./tools/seed                        # migrations + demo campus (1 floor, 5 zones, 6 cameras)
go run ./cmd/api-gateway                   # http://localhost:8080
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

## Real cameras through the relay (M1, SPEC-009)

MediaMTX relays every camera that has a `stream_url`: the api-gateway creates the path `cam/<camera-id>` through the relay API, and the vision-worker reads `rtsp://<relay>/cam/<camera-id>`. MediaMTX also publishes a synthetic `testcam` (1280×720, 15 fps H.264), so you can try ingest without hardware:

```bash
curl -X POST localhost:8080/v1/cameras -H 'Content-Type: application/json' -d '{
  "id": "cam-testcam", "floor_id": "library-g", "name": "Test pattern (relay)",
  "stream_url": "rtsp://mediamtx:8554/testcam", "max_range_m": 15,
  "pose": {"x": 59, "y": 1, "height_m": 3.5, "yaw_deg": 135, "tilt_deg": 25, "hfov_deg": 90, "image_w": 1280, "image_h": 720}}'
```

Within 30 s, `GET /v1/cameras/cam-testcam` shows `health.status: "online"` at about 15 fps, and the UI camera list shows a status marker. Until the detector lands (SPEC-010), real cameras report health only and own no grid cells (REQ-009-7).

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

## Testing without a local Go toolchain

If the host cannot run the Go compiler (e.g. Windows Smart App Control), use a container:

```bash
docker run --rm -v "$PWD:/src" -v cv-gomod:/go/pkg/mod -v cv-gobuild:/root/.cache/go-build -w /src golang:1   sh -c 'gofmt -l . ; go vet ./... && go test -race ./...'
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

| Method | Path | Spec |
|---|---|---|
| GET | `/v1/sites` | REQ-003-2 |
| GET | `/v1/floors/{id}` (cameras include `health`, REQ-009-5) | REQ-003-3 |
| GET | `/v1/cameras/{id}` | REQ-009-5 |
| POST | `/v1/onvif/probe` `{address, username, password}` | REQ-008-3/4 |
| POST | `/v1/onvif/discover` `{timeout_ms}` | REQ-008-1 |
| GET | `/v1/floors/{id}/coverage` | REQ-003-6 |
| POST | `/v1/cameras` | REQ-003-4 |
| POST | `/v1/cameras/{id}/calibration` | REQ-003-5 |
| GET | `/v1/floors/{id}/heatmap?from&to&metric=occupancy\|dwell\|flow&job=` | REQ-005-6 |
| GET | `/v1/floors/{id}/timeseries?from&to&step=&job=` | REQ-005-7 |
| GET | `/v1/floors/{id}/live` (SSE) | REQ-005-5 |
| GET | `/v1/jobs` | REQ-005-8 |
