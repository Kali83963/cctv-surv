# Architecture Decision Records

Format: context → decision → consequences. Never delete an entry. Supersede it with a new one.

---

## ADR-001: Versioned JSON events in M0, protobuf in M1
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** The plan specifies protobuf/buf for event contracts. The dev machine has no `protoc`/`buf`. M0 needs to move fast.
- **Decision:** Events are Go structs in `internal/events`, serialised as JSON with a `v` schema version field. Subjects are defined only in that package.
- **Consequences:** Messages are about 3–5× larger. This is fine at M0 volumes. Migrating means swapping the codec in one package (SPEC-007).
- **Update 2026-12-07 (SPEC-007, M1.1):**
  - Implemented. Detection and control events are protobuf with integer fixed-point coordinates, sent with header `Content-Type: application/x-protobuf`.
  - A typical batch is 28% of the JSON size.
  - Consumers still accept JSON. `LiveFrame` stays JSON.
  - `buf` and `protoc-gen-go` run in Docker through `scripts/gen-proto.sh`.

## ADR-002: Server-Sent Events for live push in M0
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** The plan specifies WebSocket for live updates. Live data in M0 goes one way only (server → browser) at 1 Hz.
- **Decision:** Use SSE (`text/event-stream`) from the api-gateway, which needs no extra dependency.
- **Consequences:** Move to WebSocket when the UI has to send commands back (e.g. PTZ, alert acknowledgement).

## ADR-003: One api-gateway process hosts the map, camera and heatmap APIs in M0
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** The plan defines map-service, camera-registry and heatmap-service separately. Splitting them now adds deployment overhead with no benefit.
- **Decision:** The domain logic lives in `internal/mapsvc` and `internal/store`, and `cmd/api-gateway` exposes it. The vision worker and aggregator read configuration straight from Postgres.
- **Consequences:** Package boundaries already match the future services, so the split in M2 is mechanical.

## ADR-004: Simulated detector behind a `Detector` interface
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** No GPU or cameras are available in the dev environment. The pipeline after detection (tracking, projection, fusion, aggregation, UI) is most of the product's code and can be fully exercised without them.
- **Decision:** `internal/sim` renders detections from simulated people using each camera's full 3D pose model (perspective projection, person height, miss rate, jitter, low-confidence and false-positive boxes). It implements `pipeline.Detector`. The Triton detector (M1) implements the same interface.
- **Consequences:** Ground truth is known, which allows automated accuracy tests (REQ-004-7). Decode and inference performance are not measured until M1.

## ADR-005: Vanilla JS + canvas prototype UI
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** The target is React + MapLibre + deck.gl. For a single indoor floor in local metres, a map engine is not needed yet.
- **Decision:** A static page (`web/`) served by the api-gateway, with no build step.
- **Consequences:** Throwaway UI. The REST/SSE API it uses is the real API and stays.

## ADR-006: Ownership-mask fusion at grid-cell level
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** Overlapping cameras double count people (plan §9.3).
- **Decision:** Each analytics grid cell is owned by the camera whose FOV contains the cell centre and which is nearest to it (a proxy for pixels per metre). A detection counts only if its camera owns the cell it projects into. The vision worker computes this and sets `owned` on each detection.
- **Consequences:** Deterministic and cheap. People near ownership borders may be missed or double counted for a frame. Spatial-temporal merge comes in M4.

## ADR-007: Migrations as `--;;`-separated statements run outside transactions
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** TimescaleDB continuous aggregates cannot be created inside a transaction block. A multi-statement simple query runs as one implicit transaction.
- **Decision:** An embedded migration runner splits each file on `--;;` lines and runs each statement on its own. Statements must be idempotent (`IF NOT EXISTS`).
- **Consequences:** Migrations are not atomic. Idempotency makes re-running safe.

## ADR-008: Interest retention for the DETECTIONS stream
- **Date:** 2026-12-07 · **Status:** Accepted (refines REQ-001-7)
- **Context:** With limits retention, every detection batch stayed on disk for 24 h after it had been aggregated. An 8 h replay wrote 6.9 GB, and JetStream publish acks stalled.
- **Decision:** `InterestPolicy`. A message is deleted once every consumer (today: the durable `aggregator`) has acked it. The 24 h / 4 GiB caps stay as safety limits. Raw detections are not an archive: the archive is the video recording (plan §6.4) plus the aggregates.
- **Consequences:** The stream holds only the unprocessed backlog (0 B at steady state). A durable consumer still buffers through aggregator downtime. A new consumer (e.g. an alert engine) sees only messages published after it was created. A stream created with another policy must be deleted once (README).

## ADR-009: MediaMTX as the per-site RTSP relay, configured through its API
- **Date:** 2026-12-07 · **Status:** Accepted (SPEC-009)
- **Context:** IP cameras accept only a few RTSP sessions, and analytics, recording and live view all need the stream (plan §6.4).
- **Decision:** One MediaMTX per edge site. Each camera is one path named after its camera ID. Paths are created and updated through the MediaMTX control API (`/v3/config/paths/*`) by an idempotent reconcile loop (`internal/relay`). They are not written into a static config file. Consumers always read `rtsp://<relay>:8554/<camera-id>`.
- **Consequences:** Adding a camera takes effect without a restart. The relay is the single place that holds camera credentials at runtime. MediaMTX recording (M2) attaches to the same paths.

## ADR-010: Open MediaMTX API inside the compose network (dev only)
- **Date:** 2026-12-07 · **Status:** Accepted for dev; **must be replaced before any deployment**
- **Context:** By default, MediaMTX allows the control API from localhost only. The api-gateway reaches it from another container.
- **Decision:** In `deploy/mediamtx/mediamtx.yml` (dev), `authInternalUsers` grants `any` user publish/read/playback/api. Ports 8554 and 9997 are published only for local debugging.
- **Consequences:** Anyone on the dev host network can reconfigure the relay and read the streams. The M2 hardening task: a dedicated API user/password from a secret, read-only users per consumer, and no host port for :9997.
- **Update 2026-12-07 (SPEC-008):**
  - Read access is now per path: `any` may read `testcam` and `~^cam/`. The synthetic `securecam` needs the dev-only user `camuser`.
  - MediaMTX v1.22 redacts source credentials in `/v3/config/paths` responses (`rtsp://<redacted>:<redacted>@…`), so the API does not leak camera passwords. Relay sync compensates for the redaction (it remembers the source it last applied).

## ADR-011: Camera credentials encrypted at rest with AES-256-GCM (env key)
- **Date:** 2026-12-07 · **Status:** Accepted (SPEC-008), interim until Vault/KMS (M2)
- **Context:** The relay needs camera usernames and passwords. Plaintext in `cameras.stream_url` would leak through API responses, logs and backups.
- **Decision:** A `camera_secrets` table holds AES-256-GCM ciphertext. The key comes from `CV_SECRET_KEY` (base64, 32 bytes), and the camera ID is bound as additional authenticated data. Without a key, credentials are refused rather than stored in plaintext. `stream_url` must not contain user info.
- **Consequences:** Rotating the key needs a re-encryption tool (M2). A DB dump alone does not reveal credentials. The decrypted URL exists in memory and in the MediaMTX runtime config (ADR-010 scope).

## ADR-012: Person detector is DEIM D-FINE-S (Apache-2.0, COCO weights), with D-FINE-N as the light fallback
- **Date:** 2026-12-07 · **Status:** Accepted (decision D1 in SPEC-010; the user accepted the recommendation and asked for a lightweight model)
- **Context:**
  - The product is closed-source. Ultralytics YOLOv8/11 is AGPL-3.0.
  - CCTV person detection needs good small-object and crowd recall at 720p sub-stream resolution, at about 5 fps on many cameras per GPU.
  - Candidates checked on 2026-12-07 (READMEs of the official repos):

    | Model | Licence | Params | COCO AP | T4 latency (TRT FP16) |
    |---|---|---|---|---|
    | DEIM D-FINE-S | Apache-2.0 | 10M | 49.0 | 3.49 ms |
    | D-FINE-N | Apache-2.0 | 4M | 42.8 | 2.12 ms |
    | DEIMv2-S | custom "DEIMv2 License" (commercial terms on request); backbone distilled from DINOv3 | 9.7M | 50.9 | 5.78 ms |
    | YOLOX-s | Apache-2.0 | 9M | 40.5 | n/a |
    | RT-DETR-R18 | Apache-2.0 | 20M | 46.5 | n/a |
- **Decision:**
  - Use **DEIM D-FINE-S** with **COCO-only** pretrained weights, keeping class 0 (person).
  - **D-FINE-N** is the fallback for CPU (dev functional tests) and for Jetson-class edge nodes.
  - Export with the repos' `tools/deployment/export_onnx.py`, then build TensorRT FP16 engines with `trtexec` and serve them from Triton.
  - The model is a DETR, so its output is NMS-free (top-k queries). Go post-processing is a score threshold plus class filter, with no NMS.
- **Rejected:**
  - Ultralytics YOLO: AGPL.
  - DEIMv2: not Apache. Its weights inherit DINOv3 terms.
  - Objects365-pretrained checkpoints (`*_obj365`, `*_obj2coco`): the D-FINE README warns they carry Objects365 dataset terms.
  - Off-the-shelf CrowdHuman/MOT-trained person weights: those datasets are licensed for non-commercial use.
- **Consequences:**
  - The 300-query DETR decoder caps detections per frame at 300, far above one camera's crowd.
  - Accuracy on overhead CCTV angles must be measured on campus footage (SPEC-011). Fine-tuning uses our own labelled footage (plan §7.4), never non-commercial datasets.
  - Before production, read the repos' LICENSE files and record the exact checkpoint hashes here.
  - **Artifacts used (2026-12-07):**
    - D-FINE repo commit `956d1709314c2c6a4df6f34de232054578a7449f`.
    - `dfine_s_coco.pth` from the D-FINE `dfinev1.0` release: sha256 `48a6c8cc43eb57186843f752e2e8461ddd3326e0d3c575e71e6e960844683e89`.
    - Exported `model.onnx` (opset 16, TorchScript exporter, dynamic batch): sha256 `e44a19d026ad66f2fbf883da2dab05fe4f04069b1a12a81a9701d88596a97ec8`. Re-exporting can change this hash; the checkpoint hash is the one that matters.
    - The DEIM-trained D-FINE-S checkpoint (49.0 AP) is not used yet. The D-FINE release checkpoint (48.5 AP) has the same architecture and export path. Switching is a weights swap, to be decided in SPEC-011 by accuracy on campus footage.

## ADR-013: Pilot inference hardware is an NVIDIA L4 server; Jetson Orin for remote buildings later
- **Date:** 2026-12-07 · **Status:** Accepted (decision D2 in SPEC-010)
- **Context:**
  - Cameras connect directly with no NVR, so streams converge on the campus network anyway.
  - Plan §15 estimates 40–80 streams at 5 fps per L4, against 8–40 per Jetson Orin.
- **Decision:**
  - The pilot uses one rack server with an **NVIDIA L4** (24 GB, 72 W, NVDEC/NVENC, FP8/INT8) running Triton and the vision-workers.
  - Jetson Orin NX/AGX is reserved for buildings whose uplink cannot carry their streams, using D-FINE-N.
  - Dev and CI have no GPU. Triton runs the ONNX model on its CPU backend for functional tests only, and no performance is measured there.
- **Consequences:** SPEC-011 benchmarks on an L4. The worker must also run with CPU decode and CPU Triton so the whole pipeline is testable without a GPU.

## ADR-014: Video decode with go-astiav (FFmpeg 7, cgo) in `internal/decode`
- **Date:** 2026-12-07 · **Status:** Accepted (decision D3 in SPEC-010). This supersedes plan §3's GStreamer-first suggestion.
- **Context:**
  - SPEC-009 already delivers depacketised H.264/H.265 access units from gortsplib. The decoder only has to decode, not demux or network.
  - GStreamer (`go-gst`) brings a large plugin runtime and pipeline strings.
  - FFmpeg is a single dependency with NVDEC through `hwaccel cuda`.
- **Decision:**
  - Use `github.com/asticode/go-astiav` against FFmpeg 7. cgo is confined to `internal/decode` (CLAUDE.md conventions).
  - Frame skipping happens before decode where the GOP allows. Otherwise frames are decoded and dropped after decode.
  - Builds use a separate cgo image (Debian + FFmpeg dev libraries). The existing static distroless images stay for the services that do not decode.
- **Consequences:**
  - vision-worker gets its own Dockerfile stage with FFmpeg shared libraries, so the image is larger.
  - DeepStream remains the scale-out option (plan §3 note) behind the same `Detector` interface.

## ADR-015: OpenVINO Model Server in dev, Triton in production, via the KServe v2 gRPC protocol
- **Date:** 2026-12-07 · **Status:** Accepted (the user chose it). This amends ADR-013's "Triton on CPU in dev".
- **Context:**
  - The official Triton container (`nvcr.io/nvidia/tritonserver:*-py3`) is several GB compressed. It is built for GPUs, and the dev host has none.
  - OpenVINO Model Server (`openvino/model_server`, about 215 MB) serves ONNX on CPU. It implements the same KServe v2 / Open Inference Protocol gRPC API (`inference.GRPCInferenceService`) as Triton.
- **Decision:**
  - The Go client (`internal/infer`) is written against the vendored KServe v2 proto (`api/third_party/kserve`, Apache-2.0, unmodified).
  - Dev runs OVMS `2026.0` on the compose service `inference:9000`. Production runs Triton on the L4.
  - Both read the same model repository (`models/person_detector/{config.pbtxt,1/model.onnx}`). `config.pbtxt` is Triton's and OVMS ignores it.
- **Consequences:**
  - Dev measures function, not performance. Latency and throughput are measured on Triton/TensorRT on an L4 (SPEC-011).
  - The two servers differ in features the client does not use: Triton's dynamic batching and CUDA shared memory. The client sends one frame per request and relies on server-side dynamic batching in production.
  - A CI job against Triton (CPU build) is an M2 task, to catch protocol drift.

## ADR-016: Calibration snapshots come from the relay through the vision-worker; the worker reloads camera changes live
- **Date:** 2026-12-07 · **Status:** Accepted (SPEC-012 D1–D4)
- **Context:**
  - The calibration studio needs a still image in the same pixel space as the homography: the analytics stream scaled to the camera's calibrated `image_w × image_h`.
  - The api-gateway is a static, cgo-free binary. Only the vision-worker image has FFmpeg (ADR-014), and it already reads every camera from the relay (ADR-009).
  - ONVIF `GetSnapshotUri` returns the main profile's resolution, often a different aspect ratio from the analytics sub-stream. Using it would require storing each device's ONVIF address and credentials, which SPEC-008 deliberately avoids.
  - Until now the worker loaded cameras only at start-up, so calibrations and new cameras did not reach analytics until a restart.
- **Decision:**
  - The gateway asks for a snapshot over NATS request-reply on `snap.<camera-id>`. Only the runner ingesting that camera subscribes, so with several workers exactly one answers, and "no responders" means nobody ingests the camera. The runner decodes until it has a picture (starting a decoder on demand for health-only cameras), scales it to the requested size and replies with a JPEG. Nothing is stored.
  - Simulated cameras get a synthetic render from their true pose, drawn by the gateway in pure Go.
  - `POST /v1/cameras/{id}/calibration?dry_run=true` returns the fit without storing it.
  - The plan's RANSAC fit (§8.2) is replaced by explicit outlier hints in the studio. The fit returns, for each pair, the RMS of the other pairs fitted without it (`without_rms_m`). A pair whose removal makes the rest fit is flagged with that RMS. The installer picks every point, so removing a bad one is quick and explicit; RANSAC would silently discard points.
  - The worker polls a camera-configuration fingerprint (count and latest `updated_at`) every 15 s. When it changes, the worker rebuilds the floors and restarts the detecting cameras whose pipeline changed.
- **Consequences:**
  - A snapshot costs one key-frame interval of decoding on a health-only camera (typically 1–4 s).
  - NATS's default 1 MB message limit bounds the JPEG. The worker lowers the JPEG quality until the image fits.
  - Rebuilding a floor restarts its trackers and the simulated world (dev only). Track IDs of the affected cameras restart after a calibration change. Tracks are anonymous and per-camera, so the aggregator does not notice.
  - The snapshot endpoint exposes camera images. It needs authentication and audit logging with the rest of the API in M2.

## ADR-017: OIDC through Keycloak, sessions held by the gateway, permission-per-route RBAC with site/building scope
- **Date:** 2026-12-08 · **Status:** Accepted (SPEC-013 D1–D5, approved by the user)
- **Context:**
  - Every API route, including camera snapshots (video) and the ONVIF probe, is open to anyone who can reach the gateway (ADR-016 consequences).
  - Plan §3 and §14 call for Keycloak (OIDC), RBAC/ABAC in the gateway, the roles Viewer, Operator, Security and Admin scoped by site or building, and an audit log of every video view and configuration change.
  - The prototype UI is vanilla JS with no build step. Storing tokens in browser storage would expose them to any script injection.
- **Decision:**
  - Keycloak is the identity provider and brokers the institution's IdP. The gateway uses only standard OIDC (discovery, JWKS), so another provider can replace Keycloak.
  - The gateway is the OIDC client for browsers (backend for frontend): authorization code with PKCE, tokens kept server-side in Postgres (the refresh token sealed), and an opaque HttpOnly `SameSite=Lax` cookie in the browser, plus an Origin check on state-changing requests.
  - API clients use bearer JWTs, validated locally (RS256/ES256 only, issuer, audience `campus-vision`, expiry).
  - Roles map to five permissions; every route declares exactly one in a single table, and a test fails for any route without one. Scope comes from the `cv_scope` claim; out-of-scope resources are 404.
  - The audit log is an append-only hypertable (trigger blocks UPDATE/DELETE; retention drops chunks). Snapshots fail closed when the audit write fails.
- **Consequences:**
  - Dev compose gains a Keycloak container and a checked-in dev realm with test users (dev-only passwords).
  - The gateway becomes stateful (sessions), shared through Postgres so replicas still scale out.
  - A revoked role takes effect within one access-token lifetime, not instantly.
  - Service-to-service authentication (NATS, Postgres, MediaMTX) is not covered and needs its own spec before a multi-host deployment.

## ADR-018: MediaMTX records fMP4 segments; recorder-index owns the index and retention; relay sync applies the policy
- **Date:** 2026-12-08 · **Status:** Accepted (SPEC-014 D1–D7)
- **Context:**
  - The cameras are direct IP cameras with no NVR or VMS (plan §6.4), so the platform must record them itself. Only footage recorded from the first pilot day can ever be analysed.
  - MediaMTX already pulls every real camera once (ADR-009), and it can record each path to fMP4 by stream copy.
- **Decision:**
  - MediaMTX records a camera's relay path to 60 s fMP4 segments (1 s parts) on a shared volume, with its own deletion off.
  - A new `recorder-index` service treats the files as the source of truth. It scans every 10 s, reads each segment's duration from the fMP4, and keeps `recordings` in Postgres. A rescan rebuilds the index, so there are no hooks to miss.
  - Retention belongs to the index: by age per camera (default 14 days), plus a free-space guard. Deletions are audited as `system`.
  - The recording policy (`off`, `continuous`, `scheduled`; default `off`) is stored on the camera. The api-gateway's relay sync, which already owns each path's configuration, applies it and wakes at schedule boundaries.
  - The recorded stream is the relayed (analytics) stream. No HTTP endpoint serves recordings yet.
- **Consequences:**
  - One node, one volume. Tiering to MinIO/S3 needs a later spec.
  - Segment times are the relay's clock, not the camera's.
  - Recorded detail is that of the analytics sub-stream (about 11 GB per camera per day at 1 Mbps). Main-stream recording needs a second stream URL per camera.
  - Clip viewing and `recording.Source` (M3) build on this index.

## ADR-019: Walls clip the field of view; ownership and the quality layer use image detail from the homography
- **Date:** 2026-12-08 · **Status:** Accepted (SPEC-015 D1–D6)
- **Context:**
  - FOVs ignore walls, so coverage is overstated and cells behind a wall can be owned by a camera that cannot see them (plan §8.3).
  - Ownership goes to the nearest camera, but plan §9.3 says the camera with the best pixels-per-metre should own a cell.
  - Nothing shows where people are too small in the image to be detected (plan §8.3, §12, §17).
- **Decision:**
  - Walls are opaque and full height; doors are gaps. A visibility polygon is computed in Go by ray casting and intersected with the FOV before PostGIS clips it to range and bounds. The stored FOV stays the single source for coverage, ownership and the UI.
  - Image detail comes from H. A person's height is the projection of a 1.7 m person through the camera recovered from H (principal point at the image centre, square pixels). When H fits no such camera, the fallback is 1.7 m × the larger singular value of the floor→image Jacobian. (Amended 2026-12-08, SPEC-015 r2: the Jacobian alone was up to 63% off.) The height is expressed at the detector's input (`DETECTOR_INPUT_PX`, default 640). Bands: good ≥ 64 px, fair 32–64 px, poor < 32 px.
  - Each cell is owned by the camera showing a person tallest at the detector's input; within 10%, the nearer camera. The ownership mask and the quality layer come from the same function.
  - Coverage % stays geometric; the quality split is reported beside it.
- **Consequences:**
  - Existing FOVs are recomputed once at gateway start (`fov_version`), and the vision-worker reloads.
  - Coverage % of the demo campus drops where cameras looked through walls; counts change slightly where ownership moves.
  - The simulator stops seeing through walls.
  - Glass and low partitions need a later spec (per-wall properties).


## ADR-020: Floor plans are fitted into the fixed floor frame; geometry is one versioned document
- **Date:** 2026-12-08 · **Status:** Accepted (SPEC-016 D1–D7)
- **Context:**
  - Floors, walls and zones come only from the seed file. A pilot building needs its real plan, imported and georeferenced (plan §8.1).
  - Since SPEC-015, walls drive coverage and ownership.
  - The aggregator caches zones until restart.
- **Decision:**
  - Read PNG/JPEG (background), GeoJSON and ASCII DXF with pure-Go readers: no GDAL/cgo, and no new module. DWG, PDF and IMDF are converted outside the product.
  - The floor frame never moves. A plan is mapped into it by a similarity transform (≥ 2 control points) or an affine one (≥ 3), with per-point errors and leave-one-out RMS.
  - One plan image per floor in Postgres (`bytea`, ≤ 20 MB, metadata stripped). Object storage is not justified yet.
  - Walls and zones are edited as one document with optimistic concurrency (`version`, 409 on conflict). Import only converts; saving is the single write path, validated, audited, and followed by `RecomputeFloor`.
  - A floor's grid is fixed once it has analytics data.
  - `ConfigVersion` covers floors and zones. The vision-worker and the aggregator reload on it.
- **Consequences:**
  - Admins can onboard a building without editing seed files.
  - Calibrations and history stay valid across plan changes.
  - A badly drawn plan cannot shift existing data; it can only be refitted.
  - A floor whose drawing is larger than its grid needs a new floor (or a later re-grid spec).

## ADR-021: Tenancy, the React web app and recorded-footage analysis come forward for the NED University pilot
- **Date:** 2026-12-13 · **Status:** Accepted (SPEC-017, SPEC-018, SPEC-019)
- **Context:**
  - The first real customer is NED University of Engineering & Technology, Karachi. It has its own staff, cameras and footage, and further campuses or customers will follow. The roadmap had multi-tenancy in M5 and file import of recorded footage in M3.
  - NED supplied about 25 GB of recorded footage (54 MP4 files from 12 camera sources: 8 `NED-KHI-P*` exports and 4 Tiandy channels). The fastest way to show value is to analyse that footage before live cameras are connected.
  - The prototype UI (vanilla JS, ADR-005) cannot carry a campus map, per-tenant administration and footage review. The architecture plan already names React, MapLibre GL and deck.gl.
  - OpenStreetMap is the only campus map available; it maps 13 of NED's buildings.
- **Decision:**
  - **Tenancy (SPEC-017):** a `tenants` table and `tenant_id` on every configuration table, enforced by Postgres row-level security for the API's database role. Analytics rows are reached only through a floor or job the tenant owns. The user's tenant is a Keycloak claim (`cv_tenant`); a platform-admin role manages tenants. NATS accounts per tenant stay in M5.
  - **Web app (SPEC-018):** React + TypeScript + Vite, built to static files inside Docker and served by the api-gateway. Next.js is not used: there is no server rendering need, and a second server process would add a runtime and a second auth path. MapLibre GL draws vector data only (no tile server, offline). deck.gl draws heatmaps. The prototype UI stays at `/classic/` until the new app reaches parity, then it is removed.
  - **Campus map (SPEC-019):** each site gets a WGS84 origin. Outdoor geometry is stored in site metres (an equirectangular projection about the origin; error under 1 cm across 1 km). Each building's floors are placed into site metres by a similarity transform. OSM data is imported once into seed files, with ODbL attribution, and is then edited in the product.
  - **Footage (SPEC-019):** footage stays where the customer keeps it, mounted read-only into the stack. The product indexes the files, runs them through the real detection pipeline as analysis jobs with the files' own timestamps, and serves playback to authorised roles with an audit record. It does not copy the files.
- **Consequences:**
  - The store changes everywhere: every query runs on a connection that carries the tenant. Background services use a separate role that bypasses RLS.
  - Global text ids stay, so an id taken in another tenant is refused (409). Ids should carry a tenant prefix (`ned-…`).
  - M3's file-import item is partly done; scheduled pulls from NVRs and SD cards remain in M3.
  - New build dependency: Node.js and npm packages, in a Docker build stage only.
