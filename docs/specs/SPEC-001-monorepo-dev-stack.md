# SPEC-001: Monorepo and local dev stack

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.1 |
| Revisions | 2026-12-07 r1: initial · 2026-12-07 r2: REQ-001-7 stream uses interest retention (found in replay integration: limits retention grew the stream to 6.9 GB and stalled publishing) |

## 1. Context
The foundation for every other spec. Plan §4 (technology) and §5 (repository layout). ADR-003, ADR-007.

## 2. Requirements
- **REQ-001-1**: A single Go module (`campusvision`). One binary per service under `cmd/`, shared code under `internal/`.
- **REQ-001-2**: `docker compose up -d` starts PostgreSQL 17 with TimescaleDB and PostGIS (host port 5433) and NATS with JetStream (4222, monitoring on 8222).
- **REQ-001-3**: `docker compose --profile app up --build` also builds and runs api-gateway, analytics-aggregator and vision-worker from one multi-stage Dockerfile (`ARG SERVICE`).
- **REQ-001-4**: Schema migrations are embedded in the binary. They run automatically on api-gateway start and in `tools/seed`, are recorded in `schema_migrations`, and are idempotent (ADR-007).
- **REQ-001-5**: Configuration comes from environment variables with working local defaults: `DATABASE_URL`, `NATS_URL`, `HTTP_ADDR`.
- **REQ-001-6**: `tools/seed` loads a demo campus from `deploy/seed/demo-campus.json`: site, building, floor, walls, zones and simulated cameras.
- **REQ-001-7**: The JetStream stream `DETECTIONS` (subjects `det.>`, file storage, **interest retention**: a message is deleted once every consumer has acked it, with max age 24 h and 4 GiB as safety caps) is created idempotently by its producers and consumers. (r2)

## 3. Design
```
cmd/{api-gateway,vision-worker,analytics-aggregator}
internal/{config,store,bus,events,geo,track,fusion,sim,pipeline,aggregate,mapsvc}
internal/store/migrations/*.sql
tools/seed, deploy/seed/demo-campus.json, web/, compose.yaml, Dockerfile
```
Libraries: `jackc/pgx/v5`, `nats-io/nats.go` (jetstream API). Nothing else outside the standard library.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-001-1 | `go build ./...` |
| REQ-001-2 | manual: `docker compose ps` healthy |
| REQ-001-3 | manual: `docker compose --profile app build` |
| REQ-001-4 | `internal/store/migrate_test.go: TestSplitStatements`; manual: running seed twice succeeds |
| REQ-001-5 | `internal/config` defaults |
| REQ-001-6 | manual: `go run ./tools/seed`, then `GET /v1/sites` lists the demo campus |
| REQ-001-7 | `internal/bus.EnsureStreams` called by both worker and aggregator |

## 5. Out of scope
MinIO, MediaMTX, Triton and Keycloak containers are added in the milestone that first needs them (M1/M2).

## 6. Implementation notes
- `compose.yaml` lives at the repo root (not `deploy/compose/`) so that a plain `docker compose up` works.
- `go mod tidy` raised the Go requirement to 1.26.
- The api-gateway also seeds on first boot when `SEED_FILE` is set (used by the compose `app` profile).
- MinIO, MediaMTX, Triton and Keycloak are deferred to M1/M2 as specified.
- Verified: `UpsertFloor` needed explicit `::float8` casts. First-boot seeding keys on "no floors". The stream moved to interest retention (r2, ADR-008).
- Go cannot compile on the Windows dev host (Smart App Control), so build and test run in Docker: see README "Testing without a local Go toolchain".
