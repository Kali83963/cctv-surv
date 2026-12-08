# SPEC-012: Calibration studio UI

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M1.6 |
| Revisions | 2026-12-07 r1: initial draft. r2: requirements made testable; snapshot source, synthetic snapshots for simulated cameras, dry-run fitting, ROI storage and live worker reload decided (ADR-016). r3 (during implementation): outliers identified by the RMS of the other pairs without each pair (`without_rms_m`), because per-pair errors of a least-squares fit also blame good pairs |

## 1. Context
Plan §8.2 and §8.3. The calibration API exists (REQ-003-5): it fits a homography from image↔floor point pairs and stores it with the FOV. Installers need a UI to pick those pairs on a camera snapshot and on the floor plan, to see whether the fit is good before saving, and to mask regions the detector must ignore. Until now, a changed camera reached the vision-worker only when it restarted (SPEC-009 and SPEC-010 notes), so a calibration made in the studio would not affect analytics.

## 2. Decisions (ADR-016)
- **D1: snapshot source.** The vision-worker that ingests the camera grabs the frame from the relay stream and returns it over NATS request-reply (`snap.<camera-id>`). The frame is scaled to the camera's calibrated `image_w × image_h`, the pixel space the homography uses. ONVIF `GetSnapshotUri` is not used: it returns the main profile's resolution, not the analytics stream's, and it would need the device address and credentials stored per camera.
- **D2: simulated cameras** get a synthetic snapshot rendered by the api-gateway from the camera's true pose: floor grid, walls and zone outlines. Calibrating against it recovers the pose's homography, which makes the studio testable end to end without hardware.
- **D3: fit preview.** `POST /v1/cameras/{id}/calibration?dry_run=true` fits and returns the result without storing it, so the studio uses the same Go code for preview and save.
- **D4: outliers.** Instead of RANSAC (plan §8.2), the studio shows the error of every point and flags outliers. The installer picked every point by hand and is the right one to remove a bad one.

## 3. Requirements
- **REQ-012-1**: `GET /v1/cameras/{id}/snapshot` returns a JPEG of `image_w × image_h`.
  - Real cameras: the frame is grabbed from the relay by the worker ingesting the camera. Headers `X-Source-Size` (stream `W×H`) and `X-Captured-At` (RFC 3339) are set.
  - Simulated cameras: a synthetic render from the pose (D2).
  - Errors: 404 unknown camera; 409 real camera without a stream or simulated camera without a pose; 503 no worker ingests the camera, or the worker was built without FFmpeg; 504 no picture within 10 s.
  - Snapshots are never stored or logged.
- **REQ-012-2**: The studio page `web/calibrate.html?camera=<id>` shows the snapshot and the floor plan side by side.
  - Point pairs: add (click the image, then the floor), move (drag), delete (select, then Delete or the row button). Existing stored pairs are loaded.
  - With 4 or more pairs, it shows the RMS and per-point error in metres from a dry-run fit. The RMS is rated good (< 0.3 m), acceptable (< 0.5 m) or poor, with a label and not colour alone. When the fit is not good (RMS ≥ 0.3 m), pairs whose removal at least halves the RMS of the others are flagged as outliers, with the RMS the installer would get without them (`without_rms_m` in the fit result).
  - Live reprojection overlay: a 1 m floor grid projected onto the snapshot through the fitted homography, and the fitted FOV on the floor plan.
- **REQ-012-3**: An ROI polygon drawn on the snapshot is stored per camera in image pixels by `PUT /v1/cameras/{id}/roi` (an empty polygon clears it).
  - Validation: 3–64 vertices inside the image and non-zero area.
  - The FOV is the projection of the ROI clipped to the ground-visible half of the image (plan §8.3), so coverage and cell ownership shrink with it.
  - The vision-worker ignores detections whose foot point is outside the ROI, before tracking.
  - A camera update that changes `image_w` or `image_h` clears the ROI.
- **REQ-012-4**: Save stores the calibration and the ROI, then shows the floor's coverage before and after.
- **REQ-012-5**: The vision-worker applies camera changes (added, removed, re-posed, calibrated, ROI) within 30 s without a restart. It rebuilds the affected floors and restarts the affected detecting cameras.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-012-1 | `render/render_test.go: TestSyntheticSnapshotDrawsFloor`; `decode/ffmpeg_test.go: TestSnapshot` (`-tags ffmpeg`); `api-gateway/snapshot_test.go: TestSnapshotErrors`; integration: snapshots of `cam-pedcam` and a simulated camera |
| REQ-012-2 | `mapsvc/mapsvc_test.go: TestDryRunDoesNotStore`, `TestWithoutRMSIsolatesOutlier`; integration: studio in Chrome, calibrating a simulated camera against its synthetic snapshot recovers its pose homography (RMS < 0.3 m) |
| REQ-012-3 | `geo/geo_test.go: TestFieldOfViewROI`; `mapsvc/mapsvc_test.go: TestValidateROI`; `pipeline/pipeline_test.go: TestROIFiltersDetections`; integration: coverage shrinks after an ROI is saved |
| REQ-012-4 | integration: studio save shows coverage before and after |
| REQ-012-5 | integration: worker log shows the reload and the new ownership after a save, with no restart |

## 5. Out of scope
Lens undistortion (plan §8.2 step 5), PTZ presets, wall occlusion of the FOV (plan §8.3), floor-plan import, authentication of the studio and its snapshot endpoint (M2, with the rest of the API), Playwright E2E (plan §10: added with the M2 frontend).

## 6. Implementation notes

Implemented 2026-12-07 on branch `m1-real-cameras`. Differences from the spec and things to know:

- **Outlier detection (r3).** The first version flagged pairs whose error was large relative to the median. In the Chrome test, one floor point dragged 5 m off produced three flags, and a correct far pair had a larger error (2.55 m) than the wrong one (2.47 m): least squares spreads a bad pair's error, mostly onto other high-leverage points. Leave-one-out errors (each pair against a fit of the others) failed the same way (5.72 m for the correct far pair, 7.8 m for the wrong one), because every fit that drops a good pair still contains the bad one. The fit now returns `without_rms_m`: the RMS of the other pairs when pair *i* is excluded. Only excluding the wrong pair makes the rest fit (0.03 m against 0.8–1.7 m), so the studio flags exactly that pair and says what the RMS would be without it. It flags only when the fit is not good (RMS ≥ 0.3 m) and removing the pair at least halves the RMS.
- **Verified in Chrome** (`cam-entrance`, synthetic snapshot):
  - 8 pairs clicked on wall corners and grid intersections gave ±0.03 m RMS (rated Good). The fitted homography matches the pose homography within 0.7–4.4 cm across the image (3–7 m range).
  - The reprojected grid lies on the rendered grid. Dragging and Delete work, and the outlier case behaves as above.
  - A bottom-band ROI cut `cam-entrance`'s owned cells from 238 to 114, and neighbouring cameras took over the overlap. Coverage went from 85.2% to 84.9%.
  - The worker reloaded within 15 s, without a restart.
- **Snapshots.** `cam-pedcam` (detecting) returns a relay frame at once. Health-only cameras (worker with `INFER_URL=off`) start a decoder on demand and answered in 0.46–1.16 s. With no worker running, the gateway returns 503. Synthetic renders are drawn per pixel in pure Go, which takes about 100 ms for 1280×720.
- **Dry runs do not preview an unsaved ROI.** The fitted FOV uses the stored ROI, and the studio refits after saving so the preview then includes the new ROI. The ROI overlay on the snapshot is the live preview.
- **Reload granularity.** Any camera change rebuilds every floor and restarts the detecting cameras of the rebuilt floors, so their trackers restart (ADR-016). Per-floor or per-camera reloads are an optimisation for M2, with many floors per worker.
- **Not done:** keyboard-only placement of points (points need a pointer; the table is the accessible view of the pairs) and Playwright tests (M2, plan §10).
