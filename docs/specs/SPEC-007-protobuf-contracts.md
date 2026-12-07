# SPEC-007: Protobuf event contracts

| Field | Value |
|---|---|
| Status | Approved |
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
