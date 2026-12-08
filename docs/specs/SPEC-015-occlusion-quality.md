# SPEC-015: Wall occlusion and detection-quality layer

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M2.3 |
| Revisions | 2026-12-08 r1: initial draft; approved 2026-12-08<br>2026-12-08 r2: D3 and REQ-015-5 changed during implementation: 1.7 m × the Jacobian's scale was up to 63% off, so the camera is recovered from H and the person projected; the Jacobian is the fallback. The REQ-015-2 example camera is `cam-cafe`, not `cam-hall-nw` (see §6)<br>2026-12-08: implemented |

## 1. Context
A camera's field of view (FOV) today is its image footprint on the floor, clipped to its range and the floor's bounds (SPEC-002 REQ-002-5, SPEC-003 REQ-003-6). Walls are stored with each floor but ignored, which causes three errors:
- **Coverage is wrong.** A camera in the reading hall "covers" the study rooms behind the wall, so coverage is overstated and blind spots are hidden. Plan §8.3 asks for FOVs clipped by walls.
- **Ownership is wrong.** A cell behind a wall can be owned by a camera that cannot see it, so the camera that can see it never counts the people there. Ownership also goes to the *nearest* camera, whereas plan §9.3 says *the camera with the best pixels-per-metre*: a far zoomed camera may see a spot better than a near wide-angle one.
- **Image detail is not shown.** A spot can be in view and still too small in the image to detect people. Plan §8.3 and §12 call for a pixels-per-metre "detection quality" layer, and plan §17 (risks) relies on it to flag shallow or distant views.

This spec adds line-of-sight clipping, the image-detail measure, ownership by that measure, and the quality layer.

## 2. Decisions (ADR-019)
- **D1: walls are opaque and full height.** A wall segment blocks the view entirely; doors are the gaps between segments, as the seed already draws them. Glass, low partitions and wall heights are a later spec.
- **D2: visibility is computed in Go, clipping stays in PostGIS.**
  - `geo.Visibility` computes the camera's visibility polygon by ray casting against the floor's wall segments.
  - The FOV sent to PostGIS is the ROI footprint intersected with that polygon. PostGIS still clips it to the range disc and the floor bounds.
  - The result is one stored FOV, which coverage, ownership, the vision-worker and the UI already read.
- **D3: image detail comes from the homography.**
  - At a floor point, the Jacobian of the floor→image mapping (the inverse of H) gives pixels per metre. Its largest singular value is the scale across the view.
  - ~~A person's height in the image is estimated as 1.7 m × that scale.~~ (r2) The floor-plane scale says nothing about how a *vertical* person is foreshortened: tested against exact projection it was up to 63% off. So the camera is recovered from H instead: with the principal point at the image centre and square pixels, H = K·[r1 r2 t] fixes the focal length, the rotation and the camera position. The person's feet and head (1.7 m up) are projected through that camera. This works for every calibrated camera, which has H but not always a 3D pose. When H does not fit such a camera (looking straight down, a badly inconsistent calibration), 1.7 m × the largest singular value is the fallback.
  - What counts for detection is that height **at the detector's input**: stream pixels × `DETECTOR_INPUT_PX` / the stream's longer side (default 640, the model input of SPEC-010).
- **D4: bands.** At the detector's input, a person:
  - **good:** ≥ 64 px tall;
  - **fair:** 32–64 px;
  - **poor:** < 32 px.

  COCO-trained detectors lose most recall below about 32 px (plan §8.3: "~40 px tall" in stream pixels at 720p).
- **D5: ownership by image detail.**
  - Each cell belongs to the camera that shows a person there tallest at the detector's input.
  - When the two best cameras are within 10% of each other, the nearer one wins, as it does today.
  - The ownership mask and the quality layer come from the same function, so they always agree.
- **D6: coverage stays geometric.** Coverage % counts every cell in view, poor or not, as now. The quality split (good/fair/poor area) is reported next to it, so existing numbers keep their meaning.

## 3. Requirements
- **REQ-015-1: visibility polygon.** `geo.Visibility(pos, walls, radius)` returns the area visible from `pos` within `radius`: a polygon that every straight line from `pos` reaches without crossing a wall.
  - Rays go through each wall endpoint (and just either side of it) and at least every 1° on the boundary circle, so corners are exact and the range arc is smooth.
  - A wall whose segment passes within 0.1 m of the camera is ignored. A camera is mounted on a wall and looks away from it, so that wall must not hide everything.
  - Doors (gaps between segments) are seen through.
- **REQ-015-2: occluded FOV.**
  - The stored FOV is the ROI footprint ∩ the visibility polygon ∩ the range disc ∩ the floor bounds.
  - This applies to camera create and update, calibration (including dry runs) and ROI changes.
  - A camera whose FOV is entirely blocked stores an empty FOV, and the camera is still saved.
- **REQ-015-3: existing FOVs are recomputed.**
  - The cameras table gains `fov_version`, and FOVs computed under this spec are version 2.
  - At start-up, the api-gateway recomputes every camera with an older version.
  - `mapsvc.RecomputeFloor(floorID)` recomputes a floor's cameras after its walls change. The seed tool calls it, and floor-plan upload (a later spec) will too.
  - A recompute updates `updated_at`, so the vision-worker reloads within 15 s (REQ-012-5). It is logged with the number of cameras. It is not audited: it is not a user's change.
- **REQ-015-4: the simulator respects walls.**
  - A simulated camera detects a person only when the straight line from the camera to the person's feet crosses no wall (with the same 0.1 m rule).
  - The accuracy gate (REQ-004-7, count MAE ≤ 15%) still passes, and its value is recorded.
- **REQ-015-5: image detail.** (r2) `geo.NewScaler(H, imageW, imageH)` gives, at floor point `p`, the floor→image Jacobian's singular values (`At`: pixels per metre, across and in depth) and a person's height in pixels (`PersonHeightPx`, D3), or ok=false where `p` is behind the camera.
  - For posed demo cameras, the person height is within 25% of the exact projected height of a 1.7 m person at every point in view whose depression angle is ≤ 45°; so is it for a calibration fitted from clicks with ±2 px error.
- **REQ-015-6: quality and ownership grid.** `fusion.Assess(grid, cameras, detectorInputPx)` returns, for each cell centre:
  - the owning camera (D5);
  - its estimated person height in stream pixels and at the detector's input;
  - its band (D4).

  Cells outside every FOV have no owner. `fusion.Build` (the ownership mask of the vision-worker and the simulator) is computed from it.
- **REQ-015-7: quality API.** `GET /v1/floors/{id}/quality` needs `aggregates:read` and the floor in scope. It returns:
  - the grid (origin, cell size, size) and `detector_input_px`;
  - the band thresholds;
  - the covered cells as `[ix, iy, camera_id, person_px_detector, band]`;
  - the area in each band.

  The grid is the floor's analytics grid, or 1 m when that would exceed 50 000 cells. The result is cached per camera configuration version.
- **REQ-015-8: coverage gains quality.**
  - `GET /v1/floors/{id}/coverage` adds `quality_area_m2 {good, fair, poor}` for the floor and for each zone.
  - It adds, per camera, `suggested_max_range_m`: the distance of the farthest cell the camera owns that is not poor, rounded down to 0.5 m. An admin can apply it as the camera's `max_range_m`; it is never applied automatically.
- **REQ-015-9: UI.**
  - The map gains a **Detection quality** layer: the three bands as three steps of one hue, with a legend that names each band and its person height.
  - Hovering a cell shows the band, the owning camera and the person height in pixels.
  - The coverage panel shows good, fair and poor % for the floor, and each camera's suggested range when it is shorter than its configured range.
- **REQ-015-10: configuration.** `DETECTOR_INPUT_PX` (default 640) is read by the api-gateway and the vision-worker from the shared environment, so ownership in the worker and in the API agree.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-015-1 | `geo/visibility_test.go`: `TestVisibilityRoom` (wall with a door: the room behind is visible only through the door), `TestVisibilityCorners` (exact at endpoints), `TestCameraOnWall` |
| REQ-015-2 | `mapsvc/mapsvc_test.go`: `TestFOVOccluded`; integration: the demo `cam-hall-nw` no longer covers the study rooms |
| REQ-015-3 | `store` integration test: old-version cameras are recomputed once and `updated_at` changes; live: the vision-worker reloads |
| REQ-015-4 | `sim/camera_test.go`: `TestOcclusion`; `pipeline/pipeline_test.go`: `TestCountAccuracyGate` (value recorded) |
| REQ-015-5 | `geo/scale_test.go`: `TestGroundScaleMatchesPose`, `TestGroundScaleBehindCamera` |
| REQ-015-6 | `fusion/assess_test.go`: `TestOwnershipByDetail` (a far zoomed camera beats a near wide one; within 10%: the nearer), `TestOwnershipMatchesQuality`, `TestNoOwnerBehindWall` |
| REQ-015-7 | `api-gateway/quality_test.go`: `TestQualityAPI` (bands, scope, coarse grid over 50 000 cells) |
| REQ-015-8 | `store` integration and `api-gateway` tests: per-zone band areas sum to the covered area; suggested range |
| REQ-015-9 | browser check: layer, legend, tooltip, coverage panel |
| REQ-015-10 | review: both services read the variable; `TestOwnershipMatchesQuality` with a non-default value |

## 5. Out of scope
- Glass, low partitions, wall heights and furniture (D1).
- Planning mode (virtual cameras before purchase): a later spec, which will reuse `Visibility` and `Assess`.
- Floor-plan upload and editing walls in the UI: the next M2 item, which calls `RecomputeFloor`.
- Changing `max_range_m` automatically.
- Lens distortion: H is a plane-to-plane mapping, as in SPEC-002.
- Detection quality from lighting, motion blur or compression.

## 6. Implementation notes
- **REQ-015-5 / D3 (r2).**
  - `1.7 × σmax` of the floor→image Jacobian missed the exact projected person height by up to 63% at depression ≤ 45°. The scale perpendicular to the ray was no better. The Jacobian measures the floor plane, not how a vertical person is foreshortened.
  - `geo.NewScaler` therefore recovers the camera from H instead. It assumes the principal point is at the image centre and pixels are square. It takes f from r1 ⟂ r2 and |r1| = |r2| (least squares in 1/f²), then R and t. It projects feet and head.
  - Results: exact for posed H (0.00%), and 0.9% worst for an H fitted from 6 clicks with ±2 px noise.
  - When the decomposition is inconsistent (|r1|, |r2| differ by more than 20%, or f² ≤ 0, e.g. a camera looking straight down), the Jacobian estimate is used.
  - The API is `geo.NewScaler(H, w, h)` with `At` and `PersonHeightPx`, not `Homography.GroundScale`: the image size is needed to tell front from back.
- **REQ-015-2 acceptance.**
  - The spec named `cam-hall-nw`, but its footprint never reached the study rooms.
  - The integration test uses `cam-cafe` instead: 98.6 m² of the study rooms unoccluded, 6.5 m² stored (through the door), and no stored point hidden by the study-room wall.
  - It also uses a test camera that looks through the reading-hall wall.
- **REQ-015-2 clipping.**
  - `fovClipSQL` intersects the footprint with the visibility WKT, which is empty when the floor has no walls.
  - The visibility radius is the camera's `max_range_m`.
  - `store.RawFOV` carries both WKTs to `UpsertCamera`, `UpdateCalibration`, `SetROI`, `ClipFOV` and the new `SetFOV`.
- **REQ-015-3.** `mapsvc.RecomputeStale` (gateway start-up) counts only cameras it recomputed, skipping any deleted meanwhile. A failure is logged, and the gateway still starts.
- **REQ-015-4.** The accuracy gate measures 8.4% MAE (7.8% at M1).
- **REQ-015-6.**
  - Cameras without an image size or a usable H show 0 px and win only ties (within 10% of the best, the nearer wins). Without H anywhere, this is the old nearest-camera rule.
  - `CameraView.Walls` also checks line of sight per cell, on top of the already clipped stored FOV.
  - The api-gateway assesses every camera on the floor. The vision-worker assesses only cameras that detect (REQ-009-7). They agree when every camera detects, as on the demo floor.
- **REQ-015-7.**
  - Displayed px values are rounded **down** to 0.1, so a value shown never falls in a better band than the one given.
  - The response's `area_m2` counts every covered cell in the grid. Coverage's `quality_area_m2` counts only walkable cells.
  - The cache key is `CameraConfigVersion`. A walls change reaches it through `RecomputeFloor`, which bumps `updated_at`.
- **REQ-015-8.**
  - Band areas are cell counts × cell area, using cell centres. Per zone, they matched PostGIS's covered area to within 1.7 m² on the demo floor.
  - The suggested range is the distance to the farthest non-poor owned cell centre, rounded down to 0.5 m. It is `null` when the camera owns no such cell.
- **REQ-015-9.**
  - Violet (`#4b2fa8` / `#9580dc` / `#d6ccf4`) is used because blue is the heatmap's and green/amber/red are reserved for status.
  - The quality layer and the heatmap are mutually exclusive checkboxes.
  - The panel lists a camera's suggested range only when it is at least 1 m shorter than the configured range. With rounding down to 0.5 m, a smaller difference is just rounding.
  - The palette validator script was not available in this session; contrast of the lightest step against the floor fill is low, so the tooltip and legend carry the band name.
