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
docker compose up -d                       # TimescaleDB+PostGIS :5433, NATS :4222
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

## Testing without a local Go toolchain

If the host cannot run the Go compiler (e.g. Windows Smart App Control), use a container:

```bash
docker run --rm -v "$PWD:/src" -v cv-gomod:/go/pkg/mod -v cv-gobuild:/root/.cache/go-build -w /src golang:1   sh -c 'gofmt -l . ; go vet ./... && go test -race ./...'
```

Replay through the compose image: `docker compose --profile app run --rm vision-worker -replay-from ... -replay-to ...`.

## Upgrading the dev stream

NATS cannot change a stream's retention policy in place. If the aggregator logs a stream error after ADR-008, delete the stream once:

```bash
docker run --rm --network campusvision_default natsio/nats-box nats -s nats://nats:4222 stream rm DETECTIONS -f
```

## API (M0)

| Method | Path | Spec |
|---|---|---|
| GET | `/v1/sites` | REQ-003-2 |
| GET | `/v1/floors/{id}` | REQ-003-3 |
| GET | `/v1/floors/{id}/coverage` | REQ-003-6 |
| POST | `/v1/cameras` | REQ-003-4 |
| POST | `/v1/cameras/{id}/calibration` | REQ-003-5 |
| GET | `/v1/floors/{id}/heatmap?from&to&metric=occupancy\|dwell\|flow&job=` | REQ-005-6 |
| GET | `/v1/floors/{id}/timeseries?from&to&step=&job=` | REQ-005-7 |
| GET | `/v1/floors/{id}/live` (SSE) | REQ-005-5 |
| GET | `/v1/jobs` | REQ-005-8 |
