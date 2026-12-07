# SPEC-003: Map service, calibration API, coverage and blind spots

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.3 |
| Revisions | 2026-12-07 r1: initial |

## 1. Context
Plan §8 (spatial hierarchy, calibration, coverage) and §11 (API). ADR-003: hosted in api-gateway, logic in `internal/mapsvc`.

## 2. Requirements
- **REQ-003-1**: Data model: `sites → buildings → floors → zones`, and `cameras` linked to a floor. Geometry in PostGIS, SRID 0, metres in the floor-local frame. A floor has `bounds`, `walkable` (default: union of zones) and `walls`.
- **REQ-003-2**: `GET /v1/sites` returns sites with nested buildings and floors.
- **REQ-003-3**: `GET /v1/floors/{id}` returns bounds, walls, zones (GeoJSON geometry, capacity, kind) and cameras (position, pose, FOV GeoJSON, calibration error).
- **REQ-003-4**: `POST /v1/cameras` creates or updates a camera from either a `pose` (homography derived from it) or an explicit `homography` + `position`. The FOV is computed on save: `FieldOfView` (SPEC-002), then clipped in PostGIS to the range disc (`max_range_m`) and the floor bounds.
- **REQ-003-5**: `POST /v1/cameras/{id}/calibration` takes `{points:[{image:{x,y},world:{x,y}}]}` (≥ 4). It fits the homography, stores it with the RMS error and the points, recomputes the FOV, and returns `{rms_error_m, errors_m[], homography}`. Fewer than 4 points or a degenerate set gives HTTP 400.
- **REQ-003-6**: `GET /v1/floors/{id}/coverage` returns walkable area, covered area, coverage %, the coverage union, blind spots (walkable − union) as GeoJSON, overlap area (Σ FOV areas − union area), and coverage % per zone.

## 3. Design
Coverage SQL: `ST_UnaryUnion(ST_Collect(fov))` for the union, `ST_Difference(walkable, union)` for blind spots, `ST_Area(ST_Intersection(zone, union)) / ST_Area(zone)` per zone. The FOV is stored as `MultiPolygon` (`ST_Multi(ST_CollectionExtract(…, 3))`).

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-003-1 | migration `0001_init.sql` |
| REQ-003-2/3 | manual: curl after seed |
| REQ-003-4 | manual: seed creates 6 cameras with non-empty FOV |
| REQ-003-5 | `mapsvc_test.go: TestCalibrationFromPoints` (logic); manual: curl with 4 points |
| REQ-003-6 | manual: coverage % between 0 and 100, blind spots visible in UI |

## 5. Out of scope
Floor-plan upload and georeferencing, wall occlusion, PTZ presets, authentication (M2).

## 6. Implementation notes
- `walkable` defaults to the union of zones (`RecomputeWalkable`). Floor-plan import replaces this in M2.
- Calibration keeps the camera's `pose` (the simulator still uses it). Only the homography and FOV are replaced.
- FOV ignores walls (occlusion is M2), so a camera's footprint can extend into neighbouring rooms.
- Saving a camera (pose or homography) clears any previous calibration and its error.
