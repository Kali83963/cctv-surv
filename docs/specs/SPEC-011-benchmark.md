# SPEC-011: Real-camera benchmark

| Field | Value |
|---|---|
| Status | **Draft: needs a GPU node and pilot cameras** |
| Milestone | M1.5 |
| Revisions | 2026-12-07 r1: initial draft |

## 1. Context
Plan §16 phase 0 exit criteria: at least 90% count accuracy on sample cameras, projection error under 0.5 m, and measured streams per GPU.

## 2. Draft requirements
- **REQ-011-1**: `tools/bench` runs N streams through ingest → decode → infer and reports per-stage throughput, p50/p95 latency, dropped frames, and GPU/NVDEC utilisation.
- **REQ-011-2**: Accuracy. A labelled clip per camera (CVAT), with count MAE/MAPE and tracking IDF1 against labels.
- **REQ-011-3**: Projection. At least 5 surveyed floor points per calibrated camera, with RMS error reported in metres.
- **REQ-011-4**: Results are written to `docs/benchmarks/<date>-<hardware>.md`.

## 6. Implementation notes
