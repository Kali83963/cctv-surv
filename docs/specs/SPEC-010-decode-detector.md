# SPEC-010: Decode and Triton person detector

| Field | Value |
|---|---|
| Status | Implemented (CPU dev path verified 2026-12-07; NVDEC, TensorRT and the GPU benchmark are in SPEC-011) |
| Milestone | M1.4 |
| Revisions | 2026-12-07 r1: initial draft. r2: D1–D3 decided (ADR-012, ADR-013, ADR-014); REQ-010-2 NMS replaced by DETR top-k post-processing. r3 (before implementation): dev server is OpenVINO Model Server over the same KServe v2 protocol (ADR-015); REQ-010-3 uses a push API (`Camera.Observe`) because real frames arrive asynchronously; D-FINE-S checkpoint from the official D-FINE release instead of the DEIM-trained one (see notes). r4 (after implementation): the "new camera needs a worker restart" gap was closed by SPEC-012 REQ-012-5 |

## 1. Context
Plan §7. SPEC-009 delivers encoded frames. This spec turns them into `track.Detection`s behind the existing `pipeline.Detector` interface (ADR-004), so the tracker, projection, fusion and aggregation code stays unchanged.

## 2. Decisions (resolved 2026-12-07)
- **D1: detector.** DEIM D-FINE-S, Apache-2.0, COCO-only weights, person class. D-FINE-N is the CPU and Jetson fallback. DEIMv2, Objects365 checkpoints and CrowdHuman/MOT-trained weights are rejected on licence grounds (ADR-012).
- **D2: hardware.** The pilot uses an NVIDIA L4 server with Triton (ADR-013). Dev runs OpenVINO Model Server on CPU for functional tests only (ADR-015).
- **D3: decode.** go-astiav (FFmpeg 7, cgo, NVDEC through `hwaccel cuda`), built in a separate cgo image (ADR-014).

## 3. Requirements
- **REQ-010-1**: `internal/decode` turns `source.Frame` into RGB at the analytics fps (frame skipping before decode wherever GOP structure allows). cgo is isolated to this package.
- **REQ-010-2**: `internal/infer` is a KServe v2 gRPC client, which Triton and OVMS both implement (the protos are vendored and generated with buf), preprocessing to the model input size (640×640, RGB, 0–1), DETR outputs (labels, boxes, scores; top-k queries, **no NMS**) filtered to person with score ≥ threshold, and boxes scaled back to image pixels. Dynamic batching across cameras in Triton.
- **REQ-010-3**: Real cameras push detections into the existing chain through `pipeline.Camera.Observe(ts, dets)`. `Process` (the pull `Detector` path) stays for simulated cameras. With an inference server configured (`INFER_URL`), the worker runs decode → infer → track → project → publish for every non-simulated camera with a stream on a loaded floor. Those cameras own grid cells (REQ-009-7). Only the newest frame waits for inference, so a slow detector drops frames rather than adding latency.
- **REQ-010-4**: Functional test: a recorded pedestrian clip is published through MediaMTX and must produce detections, tracks and map points.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-010-1 | `decode/ffmpeg_test.go: TestDecodeH264ToRGB` (run with `-tags ffmpeg`), `decode/sampler_test.go: TestSamplerKeepsTargetRate` |
| REQ-010-2 | `infer/infer_test.go: TestDetectAgainstFakeServer`, `TestFilterClampsToImage`; integration: the exported model is served by OVMS |
| REQ-010-3 | `pipeline/pipeline_test.go: TestRealDetectorCameraObserves`; integration: worker logs show detect stats |
| REQ-010-4 | integration: `pedcam` (OpenCV `vtest.avi` looped through MediaMTX) → detections with track IDs on the bus → people on the live map |

## 5. Out of scope
NVDEC hardware decode and TensorRT engines (SPEC-011 on the L4), fine-tuning on campus footage (plan §7.4), ROI masks (SPEC-012).

## 6. Implementation notes

Implemented 2026-12-07 on branch `m1-real-cameras`. Differences from the spec and things to know:

- **Frame skipping happens after decode, not before (REQ-010-1).** Camera sub-streams use long GOPs with P-frames that depend on every earlier frame, so dropping undecoded access units would corrupt the picture until the next key frame. Every AU is decoded with slice threads (no added latency). Only frames the `Sampler` keeps are scaled to RGB, and the scale is the expensive step on CPU. NVDEC (SPEC-011) makes decoding every frame cheap on the L4.
- **Checkpoint.** The D-FINE `dfinev1.0` release checkpoint `dfine_s_coco.pth` (48.5 AP) is used instead of the DEIM-trained one (49.0 AP). Same architecture and export path; hashes are in ADR-012.
- **Export fixes in `scripts/export-model.sh`, applied to the pinned D-FINE checkout:**
  - PyTorch 2.15 defaults to the dynamo exporter, so the script selects the TorchScript exporter (`dynamo=False`).
  - The trace batch is 2, not 32: batch 32 was OOM-killed at 6 GB and hung Docker Desktop's VM. It must also not be 1, because tracing freezes `if memory.shape[0] > 1: anchors.repeat(N)` in the decoder, and only a batch above 1 records the dynamic repeat.
  - onnxsim is skipped (OVMS and Triton do not need it).
  - `calflops` is replaced by a stub, because it imports `transformers` and is only used for FLOP profiling.
- **Boxes in calibrated image space.** The worker passes the camera's calibrated `image_w`/`image_h` as `orig_target_sizes`, so boxes come back in the pixel space the homography expects, even when the stream resolution differs.
- **Startup.** Ingest starts before floors load, so health is reported at once. `setTargets` then triggers an immediate reconcile that restarts those cameras with detection, instead of waiting for the 30 s tick.
- **CPU numbers (dev only, not a benchmark):** OVMS with one infer request takes about 0.4 s per inference, and three cameras share it at about 2.4 inferred fps each from 5 sampled fps. Mean capture-to-bus lag was 560 ms, within the aggregator's 2 s lateness.
- **Known gaps:**
  - Detection runs on every real camera on a loaded floor, including the synthetic test patterns (wasted CPU, zero detections). A per-camera analytics on/off switch belongs to SPEC-012.
  - A new camera joins the cell-ownership mask only when the worker restarts (SPEC-009 notes). Closed by SPEC-012 REQ-012-5 (r4).
  - Triton dynamic batching is configured (`config.pbtxt`) but the Go client sends one image per request. Cross-camera batching is measured in SPEC-011.
  - The `pedcam` pose is illustrative: map positions show that the chain works, not where those people were.
