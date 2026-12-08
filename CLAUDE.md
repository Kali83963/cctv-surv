# Campus Vision: working rules

Product: CCTV integration plus computer vision. It produces a campus coverage map, occupancy heatmaps and crowd analytics from live and recorded footage. The cameras are **IP cameras connected directly (ONVIF/RTSP), with no VMS or NVR**. Backend in Go. Full design: [docs/ARCHITECTURE_PLAN.md](docs/ARCHITECTURE_PLAN.md).

## Spec-driven development (mandatory)

Every change follows this loop. No code without a spec, and no merged change without a record.

1. **Spec first.** Find or write the spec in `docs/specs/` (copy [SPEC-000-template.md](docs/specs/SPEC-000-template.md)). Requirements get stable IDs (`REQ-<spec>-<n>`). Acceptance criteria must be testable. Set the status to `Approved` before implementing.
2. **Decisions.** Any architectural choice or deviation from the architecture plan gets an ADR entry in [docs/DECISIONS.md](docs/DECISIONS.md).
3. **Implement and test.** Tests name the requirement they verify in a comment (`// REQ-004-3`). `go vet ./...` and `go test ./...` must pass.
4. **Record.**
   - Add an entry to [docs/CHANGELOG.md](docs/CHANGELOG.md) under `Unreleased`, citing the spec and requirement IDs.
   - Update milestone and task status in [docs/ROADMAP.md](docs/ROADMAP.md).
   - Set the spec status to `Implemented`, and fill in its "Implementation notes" with anything that differs from the spec.
5. A spec that changes after implementation gets a new revision line in its header. Do not silently rewrite history.

## Layout

- `cmd/<service>`: one `main` per service (api-gateway, vision-worker, analytics-aggregator).
- `internal/`: domain packages (geo, track, fusion, sim, pipeline, aggregate, events, bus, store, mapsvc, config).
- `tools/seed`: loads `deploy/seed/*.json` demo data.
- `web/`: prototype UI (vanilla JS + canvas, no build step).
- `compose.yaml`: local stack (TimescaleDB-HA with PostGIS, NATS JetStream).

## Commands

```
docker compose up -d                      # postgres (5433) + nats (4222)
go run ./tools/seed                       # migrate + load demo campus
go run ./cmd/api-gateway                  # http://localhost:8080
go run ./cmd/analytics-aggregator
go run ./cmd/vision-worker                # live simulated cameras
go run ./cmd/vision-worker -replay-from 2026-12-01T08:00:00Z -replay-to 2026-12-01T12:00:00Z
go test ./...
```

On this Windows host the Go compiler is blocked by Smart App Control. Build and test inside Docker instead (README, "Testing without a local Go toolchain").

## Conventions

- Map coordinates are **metres in a per-floor local frame** (SRID 0 in PostGIS). The homography maps image pixels to floor metres.
- Event contracts live in `api/proto/campusvision/events/v1/events.proto`. After editing them, regenerate with `scripts/gen-proto.sh` in Docker (README). Only `internal/events/codec.go` touches the generated `internal/gen/eventsv1` code. The rest of the code uses the domain structs. On the wire, events are protobuf and consumers still accept JSON (SPEC-007).
- Keep cgo out of every package except future `internal/decode` and `internal/infer`.
