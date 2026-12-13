# SPEC-019: NED University tenant, campus map and recorded-footage analysis

| Field | Value |
|---|---|
| Status | Approved |
| Milestone | M2.7 |
| Owner | |
| Revisions | 2026-12-13 r1: initial draft. 2026-12-13 r2: camera import from CSV, KML or GeoJSON (REQ-019-11) and the NED template; camera id rule in REQ-019-6; approved 2026-12-13 |

## 1. Context
- NED University of Engineering & Technology (Karachi) is the first customer tenant (SPEC-017). Its main campus is on University Road, Gulshan-e-Iqbal. In OpenStreetMap the campus outline is way 288310364, with bounds 24.92899–24.93645 N and 67.10922–67.11759 E (about 840 × 830 m).
- **OpenStreetMap coverage of the campus is thin.** The extract taken on 2026-12-13 has:
  - 13 building footprints, 9 of them named: NED University (Admin Block), NED University (Library), CSIT Labs, CSIT Offices, Computer System & Information Technology, Civil Engg. Class Rooms, Department of Urban & Infrastructure Engineering, Survey Lab, and Social Junction Agency & Media House;
  - 30 paths and roads, NED Ground, 3 pitches and 2 parking areas;
  - points of interest: the Engr Abul Kamal Library, two bank branches (National Bank of Pakistan, Habib Metro Bank) and the boys' hostel.

  Most departments, hostels and halls are missing. The product must let NED's admins add and correct buildings, rather than depend on OSM.
- NED supplied recorded footage. It stays on the host at `D:\07-12-2026` and `D:\Tiandy`: 54 MP4 files, about 25 GB, from 12 sources.

  | Source | Files | Recorded | Size |
  |---|---|---|---|
  | NED-KHI-P27 | 2 | 2026-12-07 07:00–09:30 | 0.7 GB |
  | NED-KHI-P30 | 9 | 2026-12-03 08:00–17:00 | 6.4 GB |
  | NED-KHI-P42 | 3 | 2026-12-07 07:30–09:30 | 1.1 GB |
  | NED-KHI-P43 | 3 | 2026-12-07 07:30–09:30 | 1.1 GB |
  | NED-KHI-P57 | 3 | 2026-12-07 07:00–12:30 | 0.9 GB |
  | NED-KHI-P58 | 2 | 2026-12-07 11:40–12:50 | 0.6 GB |
  | NED-KHI-P73 | 3 | 2026-12-07 07:00–14:30 | 1.1 GB |
  | NED-KHI-P78 | 1 | 2026-12-09 08:25–08:50 | 0.3 GB |
  | 192.168.104.211 Environment-1 | 16 timed + 8 untimed | 2026-11-10 08:30–16:30 | 5.5 GB |
  | 192.168.104.211 Environment-2 | 1 | 2025-12-22 09:00–09:20 | 0.2 GB |
  | 192.168.104.211 Maskan-1 | 2 (overlapping) | 2026-08-29, full day | 7.3 GB |
  | 192.168.104.211 Maskan-2 | 1 | 2026-04-21 11:10–11:30 | 0.2 GB |

  The footage is not yet probed for codec, resolution or frame rate: Docker was down while this spec was drafted.
- Where each camera is on campus is not known yet. NED staff will fill in `deploy/seed/ned/cameras-template.csv` (REQ-019-11), or place cameras on the map in the web app.

## 2. Decisions
- **D1: site frame.** A site gets a WGS84 origin. Outdoor geometry is in site metres: x east and y north of the origin (equirectangular projection, ADR-021). The NED origin is the south-west corner of the campus bounds.
- **D2: the campus is a ground-level floor.** The outdoor area is floor `ned-main-grounds`, so heatmaps, zones, coverage and cameras work outdoors with no new analytics code. Its grid covers the campus bounds with 1 m cells: 840 × 830 m is about 0.7 M cells, under SPEC-016's 4 M limit. Building interiors become their own floors when NED supplies plans.
- **D3: OSM is imported once into seed files.** A tool (`tools/osm2seed`) converts an Overpass JSON extract into `deploy/seed/ned/campus.json`. The raw extract is committed under `deploy/seed/ned/osm/` with its ODbL attribution. From then on, the product's own data is edited; there is no live sync with OSM.
- **D4: footage stays in place.** A read-only volume is mounted at `/footage` (`FOOTAGE_DIR`, a comma-separated list of host folders in compose). The product indexes the files and reads them; it never copies, moves or deletes them.
- **D5: footage cameras.** Each source is a camera of kind `footage`, with no stream URL and the same placement, calibration and ROI as any camera. When NED connects the live camera later, the footage camera can be linked to it (same id or a `same_as` field), so history and live share zones and coverage.
- **D6: analysis runs the real pipeline.** A footage job decodes each file (`internal/decode`, FFmpeg), samples frames at the camera's analytics FPS, detects people (`internal/infer`, the existing OpenVINO model server), tracks, fuses and aggregates exactly as for live video. Output uses the file's own timestamps and the job id, as replay jobs already do.

## 3. Requirements
- **REQ-019-1: NED tenant seed.**
  - `deploy/seed/ned/` creates tenant `ned` ("NED University of Engineering & Technology", Asia/Karachi), site `ned-main` ("Main Campus", origin per D1) and floor `ned-main-grounds`.
  - Each OSM building with a footprint becomes a building record. Unnamed ones are called "Building <n>" and flagged `needs_name`.
  - Seeding is idempotent and goes through the SPEC-016 write path.
- **REQ-019-2: site geometry and placement.**
  - Sites gain `origin_lat`, `origin_lon` and an outline. Buildings gain a footprint polygon in site metres.
  - Floors gain a placement: a similarity transform from floor metres to site metres (identity for `ned-main-grounds`).
  - The API exposes them: `GET /v1/sites/{id}/map` returns GeoJSON in WGS84 for the web app, and `PUT /v1/sites/{id}/map` takes a versioned document, like SPEC-016's geometry.
- **REQ-019-3: campus editing.** Admins can add, rename, reshape and delete building footprints, outdoor paths and points of interest. Outdoor zones are edited as zones of `ned-main-grounds`. All of it goes through the versioned save with validation and audit (`site.map`).
- **REQ-019-4: OSM import tool.**
  - `tools/osm2seed` reads Overpass JSON and keeps buildings, `highway` ways, `leisure` and `amenity` areas, and named nodes inside the campus outline. It writes site metres rounded to 1 cm.
  - It refuses input without the outline way, and reports what it skipped.
  - The README and the map's attribution control show "© OpenStreetMap contributors".
- **REQ-019-5: footage index.**
  - The recorder-index service scans `/footage` at start and every 10 minutes.
  - Per file it stores tenant, path relative to its root, size, mtime, a SHA-256 of the first and last 1 MB, and source id. From ffprobe it stores codec, width, height, fps and duration.
  - Start and end come from the file name. Two patterns are known: `NED-KHI-<cam>_<ch>_<YYYY-MM-DD-hh-mm-ss>_<end>.mp4` and Tiandy `<ip>_<channel>_<YYYYMMDDhhmmss>_<end>_….mp4`. Times are in the tenant's zone.
  - Files without a time in the name are listed as `untimed` and are not analysed until an admin enters a start time (`PUT /v1/footage/{id}` `{start}`).
  - A file that is unreadable, or whose duration differs from its name's range by more than 2 % (allowing for the extra second some files carry), is flagged with the reason.
  - Root folders are mapped to tenants in configuration: `FOOTAGE_ROOTS=ned:/footage/ned-2026-12,ned:/footage/tiandy`.
- **REQ-019-6: footage sources become cameras.**
  - `GET /v1/footage/sources` lists sources with file counts, time span and linked camera. `POST /v1/footage/sources/{id}/camera` creates a `footage` camera. Its id is `ned-` plus the source name in lower case, without a leading `NED-KHI-`, and with dots and slashes turned into hyphens: `ned-p27`, `ned-192-168-104-211-environment-1`. A camera imported under REQ-019-11 with a `footage_source` is linked instead of creating a new one.
  - A snapshot of a footage camera is a frame from its footage (`?at=` a time inside a file; default the middle of the first file). The calibration studio uses that frame.
- **REQ-019-7: analysis jobs.**
  - `POST /v1/footage/jobs` `{files[] | source + from + to, fps}` creates a job. It needs `config:write`, the camera must be placed and calibrated, and it is audited as `footage.analyse`.
  - The vision-worker runs jobs one at a time per GPU or CPU budget. It reports progress (processed media time / total) and status: queued, running, done, failed, cancelled.
  - Overlapping files of one source are analysed once for each moment: the longer file wins, and the other's overlap is skipped and reported.
  - Re-running a file replaces that job's rows for its time range (idempotent writes).
  - `DELETE /v1/footage/jobs/{id}` cancels.
  - A job's output appears in history under the job selector. Heatmaps, time series and zone counts match a live run of the same video within the tolerance of SPEC-010's functional test.
- **REQ-019-8: playback.**
  - `GET /v1/footage/{id}/video` streams the file with HTTP range requests and `Content-Type: video/mp4`. It needs `video:view` and footage of the caller's tenant.
  - The first request of a viewing session is audited as `footage.view`, with the file and its time range.
  - Files whose codec browsers cannot play (for example H.265 in some browsers) are reported as such. Transcoding is out of scope.
- **REQ-019-9: live NED cameras.**
  - Live cameras connect as in SPEC-008 and SPEC-009: ONVIF discovery and probe, then RTSP through the relay. Credentials are sealed and never returned.
  - The Tiandy device at 192.168.104.211 suggests the camera network is 192.168.104.0/24. The gateway must reach that network for discovery: either the stack runs on a host inside it or an edge node is placed there. The README gets a "connecting NED cameras" section with the firewall ports: RTSP 554, ONVIF HTTP 80, and WS-Discovery UDP 3702.
  - Vendor `Tiandy` is accepted. Stream URIs come from ONVIF, not from guessed vendor URL patterns.
- **REQ-019-11: camera import from a file.**
  - `POST /v1/sites/{id}/cameras/import?format=csv|kml|geojson&dry_run=true|false` takes the raw file (at most 1 MB and 1000 cameras). It needs `config:write`, and a real import is audited as `camera.import` with counts.
  - **CSV** (UTF-8, comma-separated, header row; an Excel sheet saved as "CSV UTF-8"). The columns:

    | Column | Required | Meaning | Valid |
    |---|---|---|---|
    | `camera_id` | yes | id of the camera | `^[a-z0-9-]{1,64}$` |
    | `footage_source` | no | source name in the footage index, to link the camera to its footage | an indexed source of the tenant |
    | `name` | no | display name; defaults to the id | ≤ 200 characters |
    | `latitude`, `longitude` | yes | WGS84 decimal degrees, the camera's position | within the site outline plus 20 m |
    | `building`, `floor` | no | building and floor ids for an indoor camera; empty means outdoor (`ned-main-grounds`) | must exist; the floor must have a placement |
    | `indoor_outdoor` | no | `indoor` or `outdoor` | `outdoor` with a `floor` is a problem. `indoor` without a `floor` is placed on the grounds floor with the warning "indoor camera without a floor", until its building's floor exists |
    | `mount_height_m` | for a view cone | height of the lens above the floor | 0.5–50 |
    | `heading_deg` | for a view cone | compass direction the camera faces: 0 north, 90 east | 0–360 |
    | `tilt_deg` | for a view cone | downward angle below horizontal | 0–90 |
    | `lens_hfov_deg` | no | horizontal field of view; defaults to 90 with a warning | 10–180 |
    | `notes` | no | free text, stored with the camera | ≤ 1000 characters |
  - **KML** (for example from Google Earth): each Placemark with a Point is a camera. The Placemark name is `camera_id`; the other columns may be given as `ExtendedData` fields with the same names.
  - **GeoJSON:** Point features whose `properties` use the same names as the CSV columns.
  - Positions are converted to site metres by the site projection (D1), and for an indoor camera on into the floor's metres by the inverse of its placement. A compass heading becomes the pose yaw as `yaw = 90 − heading` (yaw is counter-clockwise from east).
  - With height, heading and tilt present, the camera gets an approximate pose, and so a view cone and coverage, before calibration. Without them it is placed as a point, with no FOV, and is flagged `needs_pose`.
  - A row with both `latitude` and `longitude` empty is skipped with the warning "not filled in yet", so a partly completed template can be imported. A row with only one of them is a problem.
  - A file whose header is separated by semicolons (Excel in some regional settings) is refused with a hint to save as "CSV UTF-8 (comma delimited)".
  - The import validates every row and reports problems per row and column. A dry run returns the parsed cameras, problems and warnings without storing anything. A real import stores nothing if any row has a problem (all or nothing).
  - Existing cameras with the same id are updated: position, pose fields given and name. Their calibration (homography) is kept, and the response lists them as `updated` so the admin can recalibrate if the camera moved. Credentials and stream URLs are never part of this file.
  - The web app (SPEC-018 REQ-018-4) shows the dry run as a table and a map preview before the admin confirms.
  - `deploy/seed/ned/cameras-template.csv` holds the header and one row per NED footage source with `camera_id` and `footage_source` filled in. `deploy/seed/ned/CAMERAS.md` tells NED staff how to fill it in.
- **REQ-019-10: privacy.**
  - Footage and its derived frames are personal data. Snapshots and playback need `video:view` and are audited.
  - Analytics output keeps only counts and positions, as for live video (plan §13).
  - The footage volume is read-only, and no footage leaves the host.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-019-1 | seed test: tenant, site, grounds floor and 13 buildings; idempotent |
| REQ-019-2 | `geo`: `TestSiteProjection` (round trip under 1 cm across 2 km); `api-gateway`: `TestSiteMap` |
| REQ-019-3 | `mapsvc`: `TestSiteMapValidation`, version conflict; browser check |
| REQ-019-4 | `tools/osm2seed`: golden test on the committed extract; attribution visible in the browser |
| REQ-019-5 | `footage`: `TestParseNames` (both patterns, untimed, `_part1`, end second of `…-01`); store integration of the index; live: all 54 files indexed with codec and duration |
| REQ-019-6 | `api-gateway`: `TestFootageSourceCamera`; browser check: calibrate a NED camera on a footage frame |
| REQ-019-7 | worker test with the sample clip as footage: job output matches the live run; overlap test; cancel test; live: one NED-KHI file analysed end to end |
| REQ-019-8 | `api-gateway`: `TestFootageRange` (206, ranges, tenant isolation, audit once per session) |
| REQ-019-9 | README section; on-site check when the network is reachable (not in CI) |
| REQ-019-11 | `campusimport`: `TestCameraCSV` (every column rule, the template parses with only its filled rows, a semicolon-separated Excel export is refused with a hint), `TestCameraKML`, `TestCameraGeoJSON`, `TestHeadingToYaw`; `api-gateway`: `TestCameraImportDryRun` (stores nothing), `TestCameraImportAllOrNothing`, update keeps calibration, audit |
| REQ-019-10 | route matrix: footage routes need `video:view` or `config:write`; mount is `:ro` in compose |

## 5. Out of scope
- Pulling footage from NVRs or SD cards (ONVIF Profile G): M3.
- Transcoding footage for the browser.
- Building interiors of NED: they need floor plans from NED (SPEC-016 then applies).
- Face, plate or identity recognition: never (plan §13).
- Live sync with OpenStreetMap.

## 6. Implementation notes
