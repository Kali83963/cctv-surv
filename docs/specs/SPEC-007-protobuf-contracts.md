# SPEC-007: Protobuf event contracts

| Field | Value |
|---|---|
| Status | Implemented: verified 2026-12-07 |
| Milestone | M1.1 |
| Revisions | 2026-12-07 r1: initial |

## 1. Context
ADR-001 deferred protobuf. Real cameras multiply the event volume, and M0 showed that message size matters (SPEC-004 r2, ADR-008).

## 2. Requirements
- **REQ-007-1**: `api/proto/campusvision/events/v1/events.proto` defines `DetectionBatch`, `Detection` and `Control`. `buf.yaml` lint (STANDARD) passes. Go code is generated into `internal/gen/eventsv1` with `buf generate`, run in Docker (no local toolchain needed), and committed.
- **REQ-007-2**: Codec boundary. `internal/events` exposes `EncodeBatch/DecodeBatch` and `EncodeControl/DecodeControl`. The domain structs stay unchanged, so the pipeline and aggregator code does not change.
- **REQ-007-3**: Publishers send protobuf with NATS header `Content-Type: application/x-protobuf`. Consumers decode by header and **still accept JSON** (no header or `application/json`), so a mixed fleet keeps working during a rolling upgrade.
- **REQ-007-4**: A round trip preserves every field. For a typical batch (15 detections), the protobuf payload is at most 50% of the JSON payload.
- **REQ-007-5**: `LiveFrame` (gateway → browser over SSE) stays JSON. Browsers consume it directly.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-007-1 | `buf lint` in Docker; generated code builds |
| REQ-007-2/4 | `events/codec_test.go: TestBatchRoundTrip`, `TestControlRoundTrip`, `TestProtobufSmallerThanJSON` |
| REQ-007-3 | `events/codec_test.go: TestDecodeAcceptsLegacyJSON`; integration: live pipeline unchanged after upgrade |

## 5. Out of scope
Schema registry, `buf breaking` in CI (M2 with CI).

## 6. Implementation notes
- **Wire encoding.**
  - Coordinates are fixed-point integers at the REQ-004-8 precision, using zig-zag `sint32`:
    - bbox and foot point in 0.1 px
    - world position in mm, velocity in mm/s
    - confidence ×1000
  - This is lossless for pipeline output, which is already rounded. A value that is not rounded loses whatever lies beyond that precision.
  - The fixed-point form is why a typical 15-detection batch is **656 B against 2,315 B of JSON (28%)**. The test gate is 50%.
- **Generation and tooling.**
  - `scripts/gen-proto.sh` installs pinned `buf` v1.76.0 and `protoc-gen-go` v1.36.12 (matching `google.golang.org/protobuf` in go.mod) inside `golang:1`.
  - It runs `buf lint` (STANDARD), `buf format --exit-code` and `buf generate`.
  - Generated code goes in `internal/gen/eventsv1` and is committed.
  - `buf breaking` belongs in CI (M2).
- **Control messages.** `Control.kind` is a `ControlKind` enum (`CONTROL_KIND_JOB_END`), as STANDARD lint requires. The domain struct keeps the string `"job_end"`, and the codec maps between them. Unknown kinds fail to encode or decode.
- **Fallback format.**
  - The vision-worker has `-event-format proto|json` (env `EVENT_FORMAT`, default `proto`) for rollback.
  - Rolling upgrade order: aggregators first (they read both formats), then workers.
- **Content-Type** is decided by header only. Protobuf bytes under no header or a JSON header fail as JSON, by design, rather than being sniffed.
- **Verified** (Docker, full stack):
  - Live messages carry `Content-Type: application/x-protobuf`, and live totals match ground truth (65 = 65).
  - The same hour was replayed twice with seed 42, once as legacy JSON and once as protobuf. Both jobs finished `done`, and their 1-minute time series were **byte-identical** (same SHA-1).
  - Replay wall time fell from 36.9 s to 25.5 s (98× → 141× real time).
