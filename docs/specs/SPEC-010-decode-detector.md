# SPEC-010: Decode and Triton person detector

| Field | Value |
|---|---|
| Status | Approved (decisions resolved; GPU benchmark still needs hardware, SPEC-011) |
| Milestone | M1.4 |
| Revisions | 2026-12-07 r1: initial draft. r2: D1–D3 decided (ADR-012, ADR-013, ADR-014); REQ-010-2 NMS replaced by DETR top-k post-processing |

## 1. Context
Plan §7. SPEC-009 delivers encoded frames. This spec turns them into `track.Detection`s behind the existing `pipeline.Detector` interface (ADR-004), so the tracker, projection, fusion and aggregation code stays unchanged.

## 2. Decisions (resolved 2026-12-07)
- **D1: detector.** DEIM D-FINE-S, Apache-2.0, COCO-only weights, person class. D-FINE-N is the CPU and Jetson fallback. DEIMv2, Objects365 checkpoints and CrowdHuman/MOT-trained weights are rejected on licence grounds (ADR-012).
- **D2: hardware.** The pilot uses an NVIDIA L4 server. Dev runs Triton on CPU for functional tests only (ADR-013).
- **D3: decode.** go-astiav (FFmpeg 7, cgo, NVDEC through `hwaccel cuda`), built in a separate cgo image (ADR-014).

## 3. Requirements
- **REQ-010-1**: `internal/decode` turns `source.Frame` into RGB at the analytics fps (frame skipping before decode wherever GOP structure allows). cgo is isolated to this package.
- **REQ-010-2**: `internal/infer` is a Triton gRPC client (protos generated with buf), preprocessing to the model input size (640×640, RGB, 0–1), DETR outputs (labels, boxes, scores; top-k queries, **no NMS**) filtered to person with score ≥ threshold, and boxes scaled back to image pixels. Dynamic batching across cameras in Triton.
- **REQ-010-3**: `pipeline.Detector` implementation, `TritonDetector`. The worker uses it for non-simulated cameras.
- **REQ-010-4**: Functional test: a recorded pedestrian clip is published through MediaMTX and must produce detections, tracks and map points.

## 6. Implementation notes
