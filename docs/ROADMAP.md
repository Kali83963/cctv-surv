# Roadmap

Status key: ✅ done · 🚧 in progress · ⬜ planned · ⏸ deferred

The milestones refine the phases in [ARCHITECTURE_PLAN.md §16](ARCHITECTURE_PLAN.md#16-delivery-roadmap). Each task links to its spec. The record of what changed is in [CHANGELOG.md](CHANGELOG.md).

---

## M0: Walking skeleton (simulated cameras), phase 0 ✅

Goal: one command brings up a working end-to-end system on a laptop **without GPU or physical cameras**. It runs camera models → detections → tracking → homography → map → aggregation → heatmap UI.

| # | Task | Spec | Status |
|---|---|---|---|
| 0.1 | Go monorepo, compose stack (TimescaleDB+PostGIS, NATS JetStream), migrations, Dockerfile | [SPEC-001](specs/SPEC-001-monorepo-dev-stack.md) | ✅ |
| 0.2 | Geometry core: homography fit/projection, camera pose model, FOV footprint, grid | [SPEC-002](specs/SPEC-002-geometry-calibration.md) | ✅ |
| 0.3 | Map service: sites/buildings/floors/zones/cameras, calibration API, coverage and blind spots (PostGIS) | [SPEC-003](specs/SPEC-003-map-coverage.md) | ✅ |
| 0.4 | Vision worker: detector interface, camera simulator, ByteTrack-style tracker, ownership fusion, live and replay modes | [SPEC-004](specs/SPEC-004-vision-worker.md) | ✅ |
| 0.5 | Analytics aggregator: event-time 1 s windows, grid and zone occupancy, Timescale tiers, live frames, job completion | [SPEC-005](specs/SPEC-005-analytics-heatmaps.md) | ✅ |
| 0.6 | Prototype web UI: floor map, FOV/coverage/blind spots, live and historical heatmaps, zone occupancy | [SPEC-006](specs/SPEC-006-prototype-ui.md) | ✅ |

> **Completed 2026-12-07:** 30/30 tests green with `-race`. Accuracy gate 7.8% MAE. Full-stack live and replay verified, with UI checked in a browser. Integration testing found and fixed 3 design defects (border double counting, stream retention, message size), recorded in the CHANGELOG.

**Exit criteria:** `go test ./...` green. The simulated pipeline counts within 15% MAE of ground truth (REQ-004-7). The UI shows coverage and live and historical heatmaps.

## M1: Real cameras, phase 0/1 🚧

Branch `m1-real-cameras`. Goal: ingest real IP cameras through a relay, onboard them over ONVIF with encrypted credentials, use compact event contracts, then decode and detect.

| # | Task | Spec | Status |
|---|---|---|---|
| 1.1 | Protobuf contracts with buf, replacing JSON events with legacy JSON still accepted (ADR-001) | [SPEC-007](specs/SPEC-007-protobuf-contracts.md) | ✅ verified 2026-12-07 |
| 1.2 | ONVIF discovery and probe, encrypted camera credentials | [SPEC-008](specs/SPEC-008-onvif-onboarding.md) | ✅ verified 2026-12-07 (fake device; real vendors in SPEC-011) |
| 1.3 | MediaMTX relay + sync, RTSP `Source` with reconnect watchdog, camera health | [SPEC-009](specs/SPEC-009-rtsp-relay-source.md) | ✅ verified 2026-12-07 |
| 1.4 | Decode (go-astiav) + Triton detector, DEIM D-FINE-S (`Detector` impl #2). D1–D3 decided: ADR-012/013/014 | [SPEC-010](specs/SPEC-010-decode-detector.md) | ✅ verified 2026-12-07 (CPU, OVMS; GPU/NVDEC in SPEC-011) |
| 1.5 | Benchmark on real cameras and a GPU node. **Needs hardware** | [SPEC-011](specs/SPEC-011-benchmark.md) | ⏸ |
| 1.6 | Calibration studio UI | [SPEC-012](specs/SPEC-012-calibration-studio.md) | ✅ verified 2026-12-07 |

## M2: MVP for one pilot building, phase 1 🚧

Branches `m2-auth` (merged, PR #2), `m2-recording` (merged, PR #3), `m2-coverage-quality` (merged, PR #4), `m2-floor-plans`, `m2-tenants-ned`, `m2-webapp`.

| # | Task | Spec | Status |
|---|---|---|---|
| 2.1 | Keycloak (OIDC) sign-in, roles and site/building scope, audit log (ADR-017) | [SPEC-013](specs/SPEC-013-auth-rbac-audit.md) | ✅ verified 2026-12-08 |
| 2.2 | Recording service: MediaMTX fMP4 segments, `recorder-index`, retention, per-camera policy (ADR-018) | [SPEC-014](specs/SPEC-014-recording-service.md) | ✅ verified 2026-12-08 |
| 2.3 | Wall occlusion in the FOV, detection-quality layer, ownership by image detail (ADR-019) | [SPEC-015](specs/SPEC-015-occlusion-quality.md) | ✅ implemented 2026-12-08 |
| 2.4 | Floor-plan import (PNG/JPEG, GeoJSON, DXF), georeferencing, floor editor (ADR-020) | [SPEC-016](specs/SPEC-016-floor-plans.md) | ✅ implemented 2026-12-08 |
| 2.5 | Multi-tenancy: `tenant_id`, row-level security, tenant claim (ADR-021, brought forward from M5) | [SPEC-017](specs/SPEC-017-multi-tenancy.md) | ✅ implemented 2026-12-13 (branch `m2-tenants-ned`) |
| 2.6 | React + MapLibre + deck.gl web app, replacing the prototype UI (ADR-021) | [SPEC-018](specs/SPEC-018-web-app.md) | ✅ implemented 2026-12-14 (branch `m2-webapp`); campus map and footage pages ship with SPEC-019 |
| 2.7 | NED University tenant: campus map from OSM, footage index, analysis jobs and playback (ADR-021, file import brought forward from M3) | [SPEC-019](specs/SPEC-019-ned-campus-footage.md) | 📝 spec drafted 2026-12-13 |

Remaining M2 work:

- Split api-gateway into map-service / camera-registry / heatmap-service (ADR-003)
- Helm charts, k3s edge bundle

## M3: Recorded footage and history, phase 2 ⬜

- `recording.Source` + batch-orchestrator (chunked jobs, priority, idempotent writes)
- ONVIF Profile G / vendor SD-card retrieval, file upload
- Dwell (per unique track), flow maps, period comparison, PDF/CSV reports

## M4: Crowd intelligence and alerts, phase 3 ⬜

- Density-map model for dense crowds, line crossing, capacity alerts, anomaly baselines
- Spatial-temporal multi-camera merge, PTZ presets, notifications

## M5: Scale and enterprise, phase 4 ⬜

- Multi-site and multi-tenant, ClickHouse tier, HA, camera planning mode, BMS and booking integrations
