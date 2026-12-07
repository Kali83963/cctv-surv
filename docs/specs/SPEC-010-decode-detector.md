# SPEC-010: Decode and Triton person detector

| Field | Value |
|---|---|
| Status | **Draft: blocked on decisions D1–D3** |
| Milestone | M1.4 |
| Revisions | 2026-12-07 r1: initial draft |

## 1. Context
Plan §7. SPEC-009 delivers encoded frames. This spec turns them into `track.Detection`s behind the existing `pipeline.Detector` interface (ADR-004), so the tracker, projection, fusion and aggregation code stays unchanged.

## 2. Open decisions (user)
- **D1: detector model and licence.** Ultralytics YOLOv8/11 is AGPL-3.0, which needs a commercial licence for a closed product. Apache-2.0 alternatives: **YOLOX-s/m**, **RT-DETR-R18**. Recommendation: RT-DETR-R18 or YOLOX-s, fine-tuned later on campus footage (plan §7.4).
- **D2: inference hardware.** NVIDIA L4/A10 server vs Jetson Orin for the pilot. Dev has no GPU, so Triton runs the ONNX model on CPU for functional tests only.
- **D3: decode stack.** `go-astiav` (FFmpeg 7 cgo bindings, NVDEC via `hwaccel cuda`) vs GStreamer `go-gst`. Recommendation: go-astiav (simpler build, one dependency). This also needs a cgo build image (ADR to follow).

## 3. Draft requirements
- **REQ-010-1**: `internal/decode` turns `source.Frame` into RGB at the analytics fps (frame skipping before decode wherever GOP structure allows). cgo is isolated to this package.
- **REQ-010-2**: `internal/infer` is a Triton gRPC client (protos generated with buf), letterbox preprocessing, NMS, person class only. Dynamic batching across cameras.
- **REQ-010-3**: `pipeline.Detector` implementation, `TritonDetector`. The worker uses it for non-simulated cameras.
- **REQ-010-4**: Functional test: a recorded pedestrian clip is published through MediaMTX and must produce detections, tracks and map points.

## 6. Implementation notes
