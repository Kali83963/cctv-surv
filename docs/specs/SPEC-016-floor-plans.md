# SPEC-016: Floor-plan import, georeferencing and the floor editor

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M2.4 |
| Revisions | 2026-12-08 r1: initial draft; approved 2026-12-08. 2026-12-08 r2: implemented; implementation notes added |

## 1. Context
Floors, walls and zones come only from the seed file today (`deploy/seed/*.json`). A pilot building needs its real plan, and plan §8.1 calls for:
- importing floor plans (DWG/DXF, GeoJSON, or tracing over a PNG);
- georeferencing them with control points into the floor's metric frame.

Plan §5 gives map-service "floor-plan upload and georeferencing". SPEC-015 made walls matter: they clip every FOV and decide ownership. So wrong or missing walls now mean wrong coverage and wrong counts. SPEC-015 left `mapsvc.RecomputeFloor` ready for this spec to call.

Three gaps:
- **No way in.** There is no API to create a site, building or floor, upload a plan, or change walls and zones. Every change is a seed-file edit and a re-seed.
- **No reload.** The analytics-aggregator caches a floor's zones until it restarts. The vision-worker reloads only when a camera changes. An edited zone would be ignored until restart.
- **No picture.** The map draws walls and zones on a blank canvas, so an admin cannot check them against the building's drawing.

## 2. Decisions (ADR-020)
- **D1: three formats, our own readers.**
  - **Raster** (PNG, JPEG): a background image, drawn under the map and traced over in the editor.
  - **GeoJSON**: walls (LineString/MultiLineString) and zones (Polygon with `name`, `kind`, `capacity`).
  - **ASCII DXF**: walls from the layers the admin picks.

  DXF is read by a small pure-Go reader (LINE, LWPOLYLINE, POLYLINE, ARC, CIRCLE, INSERT). GDAL would need cgo, which is kept out of these packages (CLAUDE.md). Adding a DXF module would be a new download. DWG (closed format), PDF and IMDF are converted outside the product: DWG → DXF in any CAD tool, PDF → PNG.
- **D2: the floor frame never moves; the plan is fitted into it.**
  - Every calibration, FOV, grid cell and analytics row is in floor metres. So a plan is mapped *into* the existing frame and does not redefine it.
  - Source coordinates (image pixels, or drawing units for DXF and GeoJSON) are mapped by a **similarity** transform from ≥ 2 control points: uniform scale, rotation, translation, fitted by least squares. An **affine** transform from ≥ 3 points can be chosen for scans with unequal scales.
  - The fit reports per-point errors and the RMS. With ≥ 4 points it also reports the error without each point, as calibration does (REQ-012-2), so a mis-clicked point stands out.
  - For a new floor, the first plan's frame is the floor's: the identity transform, with the floor's size taken from the plan. The admin sets the scale (m per px, or the DXF units).
- **D3: one plan per floor, stored in Postgres.**
  - Table `floor_plans`:
    - one row per floor;
    - the image bytes, at most 20 MB, as `bytea`;
    - content type, pixel size, transform, control points and RMS;
    - who uploaded it, and when.
  - Object storage (MinIO, plan §4) is not in the stack yet, and one image per floor does not justify adding it. Uploading a new plan replaces the old one; the audit log records that it happened.
  - Metadata (EXIF, PNG text chunks) is stripped on upload without decoding the pixels, so no GPS position or author name is kept.
- **D4: geometry is edited as one versioned document.**
  - `GET /v1/floors/{id}/geometry` returns the floor's grid, walls and zones with a `version`.
  - `PUT` replaces them all in one transaction and must send the version it read. A stale version is 409: two admins cannot silently overwrite each other.
  - Import (DXF/GeoJSON) only *converts*: it returns walls and zones in floor metres for the editor to show as a draft. Nothing is stored until the admin saves through `PUT`. So there is one write path, one validation and one audit record per save.
- **D5: the grid is fixed once it has data.**
  - The grid (origin, width, height, cell) can change only while the floor has no analytics rows. Otherwise heatmap cells would silently shift.
  - After that, a plan must be fitted into the existing grid (D2). Re-gridding history is out of scope.
- **D6: edits reach running services within 15 s.**
  - `CameraConfigVersion` becomes `ConfigVersion` and covers floors and zones too.
  - The vision-worker already polls it (REQ-012-5).
  - The analytics-aggregator starts polling it and drops its cached floor definitions when it changes.
  - A save also calls `RecomputeFloor` (REQ-015-3), so FOVs follow new walls.
- **D7: an editor page in the prototype UI.** `web/floor.html`, vanilla JS like the calibration studio (ADR-005). The React rewrite (a later M2 item) reuses the same API.

## 3. Requirements
- **REQ-016-1: sites, buildings and floors can be created and renamed.**
  - Endpoints, all `config:write` and audited (`site.upsert`, `building.upsert`, `floor.upsert`):
    - `PUT /v1/sites/{id}` takes name and time zone, and needs scope `*`;
    - `PUT /v1/buildings/{id}` takes site and name, and needs the site in scope;
    - `PUT /v1/floors/{id}` takes building, name, level and the grid (origin, width, height, cell), and needs the building in scope.
  - IDs match `^[a-z0-9-]{1,64}$`.
  - Grid changes follow REQ-016-7.
  - Moving a building to another site, or a floor to another building, is refused (409).
- **REQ-016-2: raster plan upload.**
  - `POST /v1/floors/{id}/plan` takes the raw body as `image/png` or `image/jpeg`, at most 20 MB and at most 10 000 px per side. It needs `config:write` and the building in scope.
  - The content is sniffed: a body that is not a PNG or JPEG of that size is 400. SVG is refused (scripts).
  - EXIF/XMP/ICC/comment segments (JPEG) and ancillary chunks other than `tRNS`/`PLTE` (PNG) are removed before storing.
  - The new plan starts with no transform. It is drawn only after REQ-016-3. Audited as `floor.plan`.
- **REQ-016-3: georeferencing.**
  - `PUT /v1/floors/{id}/plan/georef` takes `{transform: similarity|affine, points: [{source: {x,y}, floor: {x,y}}], dry_run}`. Similarity needs ≥ 2 points and affine ≥ 3.
  - It returns the 2×3 matrix, `rms_error_m`, `errors_m[]` and, with ≥ 4 points, `without_rms_m[]` (as REQ-012-2).
  - Degenerate input is 400: coincident points, collinear points for affine, or a scale ≤ 0.
  - Unless `dry_run`, it stores the transform with the plan (audited as `floor.georef`).
  - The same fit is used by import (REQ-016-4).
- **REQ-016-4: vector import (convert only).**
  - `POST /v1/floors/{id}/import?format=geojson|dxf` takes the file as the body, at most 20 MB. Query or header options:
    - for DXF: `layers` (which layers are walls) and `units` (overrides the drawing's `$INSUNITS`);
    - for both: control points and transform, as in REQ-016-3; the default is the identity.
  - It returns, in floor metres:
    - walls `[[x1,y1,x2,y2],…]` and, for GeoJSON, zones;
    - counts of entities by type and by layer, the layers found, and what was ignored and why;
    - any part lying outside the floor's bounds.
  - It stores nothing (D4). Needs `config:write` and the floor in scope.
- **REQ-016-5: DXF reader.** `internal/floorplan` reads ASCII DXF (R12 to current).
  - Entities read:
    - LINE;
    - LWPOLYLINE and POLYLINE/VERTEX, including the closed flag; bulges become arcs;
    - ARC and CIRCLE, as segments with a chord error ≤ 0.05 m;
    - INSERT, with block translation, rotation and scale, nested to depth 8.
  - Other entities are counted as ignored. Binary DXF is 400 with a message to save as ASCII.
  - The result is cleaned:
    - segments shorter than 0.01 m are dropped;
    - collinear overlapping segments on the same layer are merged;
    - more than 5 000 wall segments after cleaning is 422, with per-layer counts so the admin can pick fewer layers.
  - Malformed input never panics, and it is bounded in time and memory. A fuzz test checks both.
- **REQ-016-6: geometry document.**
  - `GET /v1/floors/{id}/geometry` (aggregates:read, scope) returns `{version, grid, walls, zones: [{id, name, kind, capacity, polygon}]}`.
  - `PUT` (config:write, scope) takes the same with the version it read. The server first checks the version (a different version is 409, and nothing is written). It then validates:
    - at most 5 000 walls and 500 zones, and at most 1 000 vertices per zone;
    - walls are inside the bounds, with 0.5 m tolerance;
    - zones are simple polygons of ≥ 3 vertices and ≥ 1 m², inside the bounds;
    - zone ids are unique and match the id pattern;
    - zone `kind` is one of `entrance, corridor, hall, cafeteria, study, office, other`;
    - capacity is between 0 and 100 000.
  - Every problem is reported in one 400, each with its index.
  - Then, in one transaction, it:
    - replaces walls and zones;
    - recomputes `walkable` (the union of zones, REQ-003-1);
    - bumps `version` and `updated_at`.
  - After commit it calls `RecomputeFloor`.
  - It returns the new version, the number of FOVs recomputed, and warnings for cameras outside the new bounds or behind a wall that hides their whole view.
  - Audited as `floor.geometry`, with walls and zones added/removed/changed counts.
- **REQ-016-7: grid stability.**
  - A change of origin, width, height or cell is refused (409) when the floor has rows in `occupancy_1s` or its rollups, or zone rows, for any time.
  - The response names the oldest and newest data.
  - A floor without data may change its grid freely.
- **REQ-016-8: live reload.**
  - `ConfigVersion` (formerly `CameraConfigVersion`) changes when any camera, floor or zone changes.
  - The vision-worker reloads on it as before (REQ-012-5).
  - The analytics-aggregator polls it every 15 s and drops cached floor definitions when it changes, so zone counts use the new zones within 15 s. The quality cache (REQ-015-7) is keyed by it too.
- **REQ-016-9: plan in the floor response.**
  - `GET /v1/floors/{id}` adds `plan: {content_type, width_px, height_px, transform, rms_error_m, updated_at}`, or null.
  - `GET /v1/floors/{id}/plan/image` (aggregates:read, scope) serves the bytes, with an `ETag` and `Cache-Control: private, max-age=300`.
- **REQ-016-10: floor editor (`web/floor.html`, admin only).**
  - **Plan:** upload a raster plan, or import DXF/GeoJSON (with a layer picker for DXF).
  - **Georeference:** click a point on the plan and type, or click, its floor position. Show per-point error and RMS. Flag the worst point. Preview the result before saving.
  - **Walls:** draw (click-click, snapping to endpoints, and to 0°/90° with Shift), select, move endpoints, delete, and cut a door gap of a given width out of a wall.
  - **Zones:** draw a polygon, then edit vertices, name, kind and capacity, or delete it.
  - **Save** sends the geometry document. A 409 shows that someone else saved and offers to reload. Validation errors point at the offending wall or zone.
  - Cameras and their FOVs are shown. After saving, the FOVs are refetched, so the effect of a wall on coverage is visible at once.
  - Unsaved changes are kept until the page is left, and leaving asks for confirmation.
- **REQ-016-11: plan on the map.** The main map draws the georeferenced plan under zones and walls, behind a **Floor plan** layer toggle and at reduced opacity.
- **REQ-016-12: the seed still works.**
  - The seed tool writes walls and zones through the same validation and transaction as REQ-016-6.
  - Re-seeding the demo campus yields the same geometry as today.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-016-1 | `api-gateway`: `TestHierarchyUpsert` (scope per level, audit, id pattern, no moves); route matrix updated |
| REQ-016-2 | `floorplan/strip_test.go`: `TestStripJPEG`, `TestStripPNG` (metadata gone, pixels unchanged); `api-gateway`: `TestPlanUpload` (size, sniffing, SVG refused) |
| REQ-016-3 | `floorplan/georef_test.go`: `TestSimilarityFit`, `TestAffineFit`, `TestOutlierPoint`, `TestDegenerate` |
| REQ-016-4 | `api-gateway`: `TestImportStoresNothing`; `floorplan`: `TestGeoJSONImport` |
| REQ-016-5 | `floorplan/dxf_test.go`: fixtures (R12 and R2018 ASCII, polyline bulges, nested INSERT, units), `TestBinaryDXFRefused`, `TestTooManySegments`, `FuzzDXF` |
| REQ-016-6 | `mapsvc`: `TestGeometryValidation`, `TestGeometryVersionConflict`; store integration: save → walkable and FOVs recomputed, version bumped |
| REQ-016-7 | store integration: grid change refused with data, allowed without |
| REQ-016-8 | store integration: `ConfigVersion` changes on a zone edit; live: aggregator zone counts follow an edited zone within 15 s |
| REQ-016-9 | `api-gateway`: `TestPlanImage` (scope, ETag, 304) |
| REQ-016-10 | browser check: upload, georeference, draw a wall, cut a door, draw a zone, save, conflict on a second tab |
| REQ-016-11 | browser check: layer toggle, plan aligned with walls |
| REQ-016-12 | `seed` test: the demo campus round-trips through the geometry document; live re-seed |

## 5. Out of scope
- DWG, PDF, IMDF and SVG import (convert outside the product, D1).
- Automatic wall detection from raster plans.
- WGS84 alignment of floors and outdoor areas: needs the MapLibre UI.
- Deleting sites, buildings or floors.
- Version history or undo of geometry beyond the editor session.
- Re-gridding a floor that has analytics data (D5).
- Wall properties (glass, height): SPEC-015 D1.
- Counting lines (`lines`, plan §10): M4.
- Splitting map-service out of the api-gateway: a separate M2 item.

## 6. Implementation notes
Implemented 2026-12-08 on branch `m2-floor-plans`. Where it differs from or adds to the spec:
- **Packages.** `internal/floorplan` holds the pure-Go readers and fits; `mapsvc.Floors` holds validation and the save flow; `store/floors.go` holds persistence. The JPEG/PNG strip tests are in `floorplan/image_test.go`, not `strip_test.go`.
- **Raster y axis (REQ-016-3).** Image pixels are y-down and the floor frame is y-up, so for a raster plan y is flipped before the fit. A similarity therefore maps the image without mirroring it. Imports (DXF, GeoJSON) are already y-up and are fitted without the flip.
- **Worst point (REQ-016-3).** The editor flags the point whose leave-one-out RMS (`without_rms_m`) is lowest, when the RMS is at least 0.05 m.
- **Bounds (REQ-016-6).** The 0.5 m tolerance applies to zone vertices as well as walls. A floor also has a limit of 20 000 zone vertices in total, so one request cannot carry 500 × 1000 vertices.
- **Validation order (REQ-016-6).** A stale version is reported (409) before validation problems (400): there is no point fixing a document that cannot be saved.
- **Scope (REQ-016-1).** A building can be renamed by a user scoped to that building; creating one needs its site in scope. A floor that exists out of scope answers 404, like any out-of-scope target.
- **Grid stability (REQ-016-7).** `FloorDataRange` reads the raw 1 s tables as well as the 1-minute rollups. Raw rows with old timestamps (a replay) reach the rollups only when the refresh policy covers them, so the rollups alone missed them; the store integration test found this.
- **ConfigVersion (REQ-016-8).** `CameraConfigVersion` became `ConfigVersion` and also covers floors (count and latest `updated_at`), which a geometry save bumps. The aggregator polls it every 15 s and, on a change, reloads its floor definitions and applies them to open windows (`FloorAgg.SetDef`).
- **Import options (REQ-016-4).** `points` is a JSON array in the query string. The editor offers units and a layer picker; control points for DXF imports are API-only.
- **Editor (REQ-016-10).** Zones get the id `zone-N` when drawn and can be renamed. Changing an id starts a new zone, and the editor says so. A double-click on a zone edge adds a corner. The wheel zooms and dragging on empty space pans.
- **Plan image (REQ-016-9).** The plan image is also served with `X-Content-Type-Options: nosniff`.
