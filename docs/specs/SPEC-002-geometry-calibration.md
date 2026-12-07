# SPEC-002: Geometry core: homography, camera model, FOV, grid

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.2 |
| Revisions | 2026-12-07 r1: initial |

## 1. Context
Plan §8.2–8.3 and §9.1. Every analytic depends on mapping image pixels to floor metres. Package `internal/geo`, pure Go, no dependencies.

## 2. Requirements
- **REQ-002-1**: `Homography` (3×3, row-major) maps image (u,v) → floor (x,y). It supports `Project`, `Inverse` and `Mul`. `Project` reports `ok=false` when the point is at or beyond the horizon (w ≈ 0).
- **REQ-002-2**: `FitHomography(pairs)` uses ≥ 4 image↔world correspondences with Hartley-normalised DLT and least squares. With exact correspondences from a known H, the reprojection RMS must be < 1e-6 m. With < 4 pairs or a degenerate set (collinear), it returns an error.
- **REQ-002-3**: `ReprojectionErrors(h, pairs)` returns the per-point error in metres and the RMS.
- **REQ-002-4**: `CameraPose` (position, mount height, yaw, tilt, horizontal FOV, resolution) produces `ImageToGround()` homography and `WorldToImage(x,y,z)` projection. A ground point projected to the image and back must round-trip to < 1e-6 m.
- **REQ-002-5**: `FieldOfView(h, w, hgt, pos, maxRange)` returns the ground footprint polygon, found by sampling the image border. Points above the horizon are dropped. Points farther than 3·maxRange are pulled in along their bearing. The final clip to the range disc and floor bounds happens in PostGIS (SPEC-003).
- **REQ-002-6**: `Grid` (origin, cell size, NX, NY) gives `CellOf(point)` and `Center(ix,iy)`. Points outside the grid return `ok=false`.
- **REQ-002-7**: Polygon `Contains` (ray casting), `Area`, `Centroid`, WKT output, and GeoJSON input (Polygon/MultiPolygon, outer rings) for exchange with PostGIS.

## 3. Design
Camera frame: x right, y down, z forward. World: X, Y on the floor, Z up. Yaw 0 points along +X and increases counter-clockwise. Tilt is degrees below horizontal.
Rotation rows: r = (sinψ, −cosψ, 0), d = f × r, f = (cosψ cosθ, sinψ cosθ, −sinθ).
Ground→image: `H_gi = K · [R₀ | R₁ | −R·C]`. Image→ground: `H_gi⁻¹`, normalised so h₂₂ = 1.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-002-1 | `geo_test.go: TestHomographyInverseRoundTrip` |
| REQ-002-2 | `TestFitHomographyExact`, `TestFitHomographyNoisy`, `TestFitHomographyDegenerate` |
| REQ-002-3 | `TestFitHomographyNoisy` |
| REQ-002-4 | `TestCameraPoseRoundTrip` |
| REQ-002-5 | `TestFieldOfViewInFrontOfCamera` |
| REQ-002-6 | `TestGrid` |
| REQ-002-7 | `TestPolygonOps`, `TestParseGeoJSON` |

## 5. Out of scope
Lens distortion, RANSAC outlier rejection, wall occlusion (M2).

## 6. Implementation notes
- The collinearity check is O(n³) over the points. Fine for calibration sets (< 50 points).
- RANSAC is deferred. A single bad click currently skews the fit, and the per-point `errors_m` returned by the API exposes it.
