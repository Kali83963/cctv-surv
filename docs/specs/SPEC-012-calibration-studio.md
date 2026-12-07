# SPEC-012: Calibration studio UI

| Field | Value |
|---|---|
| Status | Draft |
| Milestone | M1.6 |
| Revisions | 2026-12-07 r1: initial draft |

## 1. Context
Plan §8.2. The calibration API exists (REQ-003-5). Installers need a UI to pick matching points on a camera snapshot and on the floor plan.

## 2. Draft requirements
- **REQ-012-1**: `GET /v1/cameras/{id}/snapshot` returns a JPEG, from ONVIF `GetSnapshotUri` (SPEC-008) or a frame grabbed from the relay (SPEC-009).
- **REQ-012-2**: A side-by-side view (snapshot | floor plan) for adding, moving and deleting point pairs. Once 4 or more pairs exist it shows the RMS and per-point error, plus a live reprojection overlay (floor grid drawn on the snapshot).
- **REQ-012-3**: An ROI mask painted on the snapshot, stored as an image-space polygon. Detections outside the ROI are ignored (vision-worker).
- **REQ-012-4**: Save applies `POST /v1/cameras/{id}/calibration` and refreshes coverage.

## 6. Implementation notes
