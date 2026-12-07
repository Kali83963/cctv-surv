# Campus Vision: CCTV Coverage Map, Occupancy Heatmaps and Crowd Analytics

**Product and engineering plan, v1.0**

---

## 1. What we are building

A platform that:

1. **Connects directly to the campus IP CCTV cameras** over ONVIF/RTSP, with no VMS in between, for both **live streams** and **recorded footage**. The platform records the streams itself (§6.4). Footage stored on a camera's SD card and uploaded files are also supported. NVR/VMS adapters are an optional extension for later.
2. **Runs computer vision** to detect, track and count people.
3. **Builds a digital map of the campus** (sites → buildings → floors → zones) and draws **each camera's field of view** on it, so you can see coverage, overlaps and blind spots.
4. **Projects every detected person from camera pixels onto the map** and produces:
   - **Occupancy heatmaps** (where people are, over any time window)
   - **Dwell-time heatmaps** (where people stay)
   - **Flow maps** (where they move and in which direction)
   - **Zone occupancy and capacity** (live count against the limit per room or area)
   - **Crowd alerts** (density thresholds, sudden gatherings, overcrowding)
   - **Historical analytics** (peak hours, trends, comparisons, reports)

**Core idea:** each camera is calibrated to the map with a **homography**. After that, every detection becomes a point in campus coordinates (metres). From there, all analytics are plain geospatial and time-series aggregation, and they work the same way for every camera, vendor, and for live or recorded input.

```
 Camera pixels ──► Person detection ──► Tracking ──► Foot point (x,y)px
                                                         │  Homography H (per camera)
                                                         ▼
                                    Map coordinates (metres on floor plan)
                                                         │
                            ┌────────────────────────────┼─────────────────────────┐
                            ▼                            ▼                         ▼
                     Grid/H3 binning              Zone polygons              Track trajectories
                     → Heatmaps                   → Occupancy, capacity      → Flow, dwell
```

---

## 2. Guiding principles

| Principle | What it means in practice |
|---|---|
| **Process at the edge, aggregate centrally** | Video stays on the campus network. Only metadata (detections, tracks, counts) goes to the central platform. This saves bandwidth and helps with privacy compliance. |
| **One pipeline for live and recorded** | A `Source` interface hides where frames come from. Live RTSP, NVR playback and MP4 upload all feed the same perception code. |
| **Go for the system, GPUs for the maths** | Go handles ingest, orchestration, event processing, aggregation and APIs. Neural network inference runs on **TensorRT through NVIDIA Triton**, called from Go over gRPC. Go is not used for tensor math. |
| **Metadata first, pixels on demand** | Store events and aggregates permanently. Store snapshots and clips only when a policy or alert needs them. |
| **Privacy by design** | No face recognition in scope. Person boxes only. Optional blurring. Retention limits. Full audit log. |
| **Horizontal scale** | Stateless services, a partitioned event bus, cameras sharded across GPU workers. |

---

## 3. High-level architecture

```
┌──────────────────────────────────── CAMPUS / EDGE (per site or building) ─────────────────────────────────────┐
│                                                                                                               │
│  IP Cameras ──RTSP──┐                                                                                         │
│  NVR / VMS ─────────┼──► [stream-gateway] ──frames──► [vision-worker × N] ──gRPC──► [Triton + TensorRT (GPU)] │
│  Uploaded files ────┘     (Go, gortsplib,             (Go: decode via NVDEC,                                  │
│                            ONVIF, VMS adapters)        batch, track, project)                                 │
│                                                              │                                                │
│                                                              ▼ detections/tracks (protobuf)                   │
│                                                     [NATS JetStream leaf node]  ◄── buffers if WAN goes down  │
└──────────────────────────────────────────────────────────────┼────────────────────────────────────────────────┘
                                                               │  (mTLS, metadata only)
┌──────────────────────────────────── CENTRAL PLATFORM (cloud or on-prem K8s) ─────────────────────────────────┐
│                                                              ▼                                                │
│                                              [NATS JetStream cluster]                                         │
│                     ┌───────────────────┬──────────────┼───────────────┬─────────────────────┐               │
│                     ▼                   ▼              ▼               ▼                     ▼               │
│            [analytics-aggregator] [zone-engine]  [alert-engine]  [track-store]      [batch-orchestrator]     │
│             grid/H3 binning,       live counts,   rules, CEP,     trajectories       recorded-footage jobs   │
│             1s→1m→1h rollups       capacity       notifications                                              │
│                     │                   │              │               │                                     │
│                     ▼                   ▼              ▼               ▼                                     │
│      ┌───────────────────────────────────────────────────────────────────────────────┐                       │
│      │ PostgreSQL + PostGIS + TimescaleDB  │  Redis (live state)  │  S3/MinIO (media) │                       │
│      │ (ClickHouse later for very large analytics volumes)                            │                       │
│      └───────────────────────────────────────────────────────────────────────────────┘                       │
│                     ▲                                                                                        │
│  [map-service]  [camera-registry]  [heatmap-service]  [report-service]  [auth (Keycloak/OIDC)]               │
│                     ▲                                                                                        │
│               [api-gateway]  REST + gRPC + WebSocket (live push)                                             │
│                     ▲                                                                                        │
│        Web app: React + MapLibre GL + deck.gl (map, heatmaps, coverage editor, dashboards)                    │
└──────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 4. Technology choices

| Layer | Choice | Why |
|---|---|---|
| Language (services) | **Go 1.23+** | Fast, simple concurrency (goroutines and channels fit frame pipelines well), small static binaries, good gRPC support. |
| RTSP client | `github.com/bluenviron/gortsplib` | Pure Go, production grade, supports H.264 and H.265. |
| Stream relay (optional) | **MediaMTX** (Go) | Re-streams cameras so the UI and many consumers share one camera connection. Many cameras allow only 2–4 sessions. |
| ONVIF | `github.com/use-go/onvif` (or a small in-house client) | Discovery, profiles, stream URIs, PTZ position, device time. |
| Video decode | **GStreamer through `go-gst`** with `nvv4l2decoder`/`nvh264dec` (NVDEC), or FFmpeg/libav through cgo. **Decided: go-astiav / FFmpeg 7 (ADR-014)** | Hardware decode is required at scale. Software decode of 1080p H.264 uses a CPU core per few streams. |
| Inference server | **NVIDIA Triton Inference Server** with **TensorRT** FP16/INT8 engines | Dynamic batching across cameras, model versioning, metrics. Go client over gRPC with CUDA shared memory. |
| Detection model | **YOLO-family person detector** (e.g. YOLOv8/v11-s/m) or **RT-DETR**, fine-tuned on overhead CCTV angles | Good accuracy/speed trade-off. Check licences: Ultralytics YOLO is AGPL, so for a commercial product buy their licence or use Apache-licensed alternatives such as RT-DETR or YOLOX. **Decided: DEIM D-FINE-S, Apache-2.0, COCO weights; D-FINE-N for edge (ADR-012)** |
| Dense-crowd model | **Density-map counting** (e.g. DM-Count, P2PNet-style) | Box detectors miss people in heavy occlusion (> ~3–4 people/m²). Switch per camera or zone. |
| Tracker | **ByteTrack** (or OC-SORT), **implemented in Go** | CPU-light (Kalman filter + Hungarian matching). Needs no GPU and fits in the worker. |
| Event bus | **NATS JetStream** (Kafka at very large scale) | Simple to run, has leaf nodes for edge-to-core with store-and-forward, and subject-based sharding. |
| Operational DB | **PostgreSQL 16 + PostGIS** | Geometry for floor plans, FOV polygons, zones, and spatial queries. |
| Time series | **TimescaleDB** (on the same Postgres) | Hypertables and continuous aggregates for 1s→1m→1h→1d rollups. One database at the start. |
| Large-scale analytics (phase 4) | **ClickHouse** | For hundreds of cameras over years of history and ad-hoc analytics. |
| Cache / live state | **Redis** | Live zone counts and the latest heatmap frames for WebSocket fan-out. |
| Object storage | **MinIO** (on-prem) / S3 | Snapshots, alert clips, floor-plan images, model artifacts, exported reports. |
| Spatial index | **Uber H3** (`github.com/uber/h3-go`) *or* a fixed metric grid | H3 works for outdoor campus-wide maps. A 0.5 m square grid per floor suits indoors. Plan to support both. |
| Frontend | **React + TypeScript + MapLibre GL JS + deck.gl** | Vector maps, indoor floor plans as GeoJSON, GPU-rendered HeatmapLayer/H3HexagonLayer, time slider. |
| Auth | **Keycloak** (OIDC) + RBAC/ABAC in the gateway | SSO with the university or enterprise IdP (SAML/AD). |
| Deploy | **Kubernetes** (central), **k3s** on edge GPU nodes, Helm, Argo CD | GitOps for both edge and core. |
| Observability | OpenTelemetry → Prometheus + Grafana + Loki + Tempo | Per-camera FPS, latency, drop rate, GPU usage. |
| Contracts | **Protobuf + buf** | One schema for events on NATS and for gRPC APIs. |

> **Alternative for very large edge deployments (more than about 100 cameras per node):** run the perception stage on **NVIDIA DeepStream**, which handles decode, inference and tracking in one GPU pipeline, and keep everything after it in Go. Start with Go + GStreamer + Triton, and make the perception stage swappable behind the same protobuf output contract.

---

## 5. Services (Go monorepo)

| Service | Responsibility | State | Scales by |
|---|---|---|---|
| **camera-registry** | Camera CRUD, ONVIF discovery, credentials (in Vault/KMS), health, stream profiles, assignment to workers | Postgres | – |
| **stream-gateway** | Connects to RTSP/VMS/NVR. Handles reconnects with backoff and time sync. Exposes frames to workers. Records nothing unless configured. | stateless | cameras |
| **recorder-index** | Records through MediaMTX (fMP4 segments). Indexes segments, enforces retention, moves old segments to MinIO, serves time-range reads to recorded jobs (§6.4). | Postgres + disk/MinIO | cameras / disk |
| **vision-worker** | Decode → sample FPS → pre-process → batch → Triton → NMS → track → foot point → homography → publish `Detections`/`TrackUpdate` | in-memory tracks | GPU |
| **analytics-aggregator** | Consumes detections. Bins them into grid/H3 cells per floor. Writes 1 s occupancy frames and rolls them up. Fuses overlapping cameras. | Timescale | NATS partitions (by floor) |
| **zone-engine** | Live per-zone counts, entries and exits (line crossing), dwell, capacity % | Redis + Timescale | zones |
| **alert-engine** | Rule evaluation (threshold, rate-of-change, anomaly against baseline). Notifications by email, SMS, webhook, Teams/Slack. | Postgres | rules |
| **map-service** | Sites, buildings, floors, floor-plan upload and georeferencing, zones, camera placement, **calibration (homography)**, **coverage computation** | PostGIS | – |
| **heatmap-service** | Query API: heatmap for (floor, time range, metric, resolution). Serves GeoJSON/H3/raster tiles. Caches hot ranges. | Redis cache | read replicas |
| **batch-orchestrator** | Recorded-footage jobs: split by camera and time chunk, schedule onto workers, track progress, retries, idempotent writes | Postgres | jobs |
| **report-service** | Scheduled PDF/CSV reports, peak hours, utilisation, comparisons | Postgres | – |
| **api-gateway** | AuthN/Z, REST (OpenAPI), WebSocket live channels, rate limiting, audit log | stateless | requests |

### Repository layout

```
cctv-survaliance/
├── cmd/                         # one main per service
│   ├── api-gateway/
│   ├── camera-registry/
│   ├── stream-gateway/
│   ├── recorder-index/
│   ├── vision-worker/
│   ├── analytics-aggregator/
│   ├── zone-engine/
│   ├── alert-engine/
│   ├── map-service/
│   ├── heatmap-service/
│   ├── batch-orchestrator/
│   └── report-service/
├── internal/
│   ├── source/          # Source interface: rtsp, onvif (live + Profile G replay), recording (own fMP4 segments), file; vms/ later
│   ├── decode/          # GStreamer/NVDEC wrappers (cgo isolated here)
│   ├── infer/           # Triton gRPC client, pre/post-processing, NMS
│   ├── track/           # ByteTrack in Go (Kalman, Hungarian)
│   ├── geo/             # homography, projection, polygons, H3/grid binning
│   ├── fusion/          # multi-camera overlap handling
│   ├── aggregate/       # windowing, rollups
│   ├── zones/           # zone membership, line crossing, dwell
│   ├── rules/           # alert rule DSL and evaluation
│   ├── bus/             # NATS JetStream wrappers
│   ├── store/           # Postgres/Timescale/PostGIS repositories (sqlc)
│   ├── auth/            # OIDC, RBAC
│   └── telemetry/       # OTel, metrics, logging (slog)
├── api/
│   ├── proto/           # protobuf contracts (buf)
│   └── openapi/         # REST spec
├── models/              # Triton model repository (configs and versioned TensorRT engines)
├── web/                 # React + MapLibre + deck.gl frontend
├── deploy/
│   ├── helm/            # charts per service
│   ├── k3s-edge/        # edge node bundle
│   └── compose/         # local dev stack
├── migrations/          # SQL migrations (goose/atlas)
├── tools/
│   ├── calibrator/      # CLI/utility for homography fitting and validation
│   └── loadgen/         # fake RTSP streams and detection replay for load tests
└── docs/
```

---

## 6. Camera integration (live and recorded)

### 6.1 Source abstraction (the key contract)

```go
// internal/source/source.go
type Frame struct {
    CameraID   string
    PTS        time.Time      // wall-clock capture time (NTP-synced or derived from recording)
    Seq        uint64
    Width      int
    Height     int
    GPUPtr     uintptr        // when decoded on GPU (zero-copy to Triton via CUDA shm)
    Data       []byte         // CPU fallback
    Recorded   bool           // live vs. historical
}

type Source interface {
    Open(ctx context.Context) error
    Frames() <-chan Frame        // closed on EOF (recorded) or ctx cancel
    Seek(t time.Time) error      // recorded only; ErrNotSeekable for live
    Close() error
}

// Implementations:
//   rtsp.Source      – live IP camera / MediaMTX relay
//   onvif.Source     – discovers profile → wraps rtsp.Source; adds ONVIF Replay for NVRs
//   vms.Milestone    – MIP SDK / Milestone API Gateway (live and playback)
//   vms.Genetec      – Genetec Web SDK / Media Gateway
//   hik.ISAPI, dahua.HTTPAPI – NVR playback by time range
//   file.Source      – MP4/MKV/AVI uploads (needs start timestamp + camera binding)
```

### 6.2 Integration matrix (deployment: direct IP cameras, no VMS)

| Input | Protocol | Priority | Notes |
|---|---|---|---|
| **IP camera live** | RTSP (H.264/H.265), ONVIF Profile S/T | **MVP** | Use the **sub-stream** (e.g. 720p) for analytics when it is good enough. It costs much less to decode. Keep the main stream for recording and viewing. |
| **Platform's own recordings** | RTSP → MediaMTX segment recorder (§6.4) | **MVP** | The main source of "recorded footage". Covers every camera the same way. |
| **Camera SD-card (edge) storage** | ONVIF Profile G (Recording Search + Replay), vendor HTTP APIs (Hikvision ISAPI, Dahua CGI, Axis VAPIX) | Phase 2 | Gets back footage recorded *before* the platform was installed, or during an outage. Throttle pulls, because camera CPUs are weak. |
| **Manual upload** | HTTP multipart / S3 pre-signed URL | Phase 2 | User binds the file to a camera and a start time, so it can be projected onto the map. |
| NVR / VMS | ONVIF Profile G, Milestone/Genetec SDKs | Later, optional | Only if a site has, or later adds, an NVR or VMS. The adapter pattern keeps this a plug-in. |

### 6.2.1 Camera onboarding (ONVIF)

1. **Discovery:** WS-Discovery multicast on the camera VLAN, plus manual IP or CSV import for subnets where multicast is blocked.
2. **Probe:** `GetDeviceInformation` (vendor, model, firmware), `GetProfiles`, `GetStreamUri` (main and sub), `GetVideoEncoderConfigurations` (codec, resolution, fps, bitrate), `GetSystemDateAndTime` (clock drift), and the capability check (Profile G/T, PTZ).
3. **Normalise:** where allowed, set the sub-stream to H.264 or H.265 at 720p, 10–15 fps, with a fixed GOP (e.g. 2 s), so decoding and recording are predictable. Turn on NTP pointing at the campus NTP server.
4. **Snapshot** (`GetSnapshotUri`) for the calibration studio.
5. **Health:** RTSP session state, fps and bitrate, ONVIF ping, and stalls are tracked per camera. Alert when a camera is offline or its view has been tampered with (lens covered or camera moved, detected by comparing snapshots).
6. **Non-ONVIF cameras:** add a manual RTSP URL template per vendor (e.g. `rtsp://ip:554/Streaming/Channels/101` for Hikvision).

### 6.3 Practical requirements

- **Time sync:** all cameras and NVRs on NTP. Store a clock-drift offset per camera. Without this, multi-camera fusion and recorded-footage alignment fail.
- **Connection budget:** many cameras accept 2–4 RTSP sessions. Use MediaMTX as a relay so analytics, the UI and recording share one upstream connection.
- **Resilience:** exponential backoff reconnect, stall watchdog (no frames for N seconds → reconnect), health status reported to the registry.
- **Credentials:** stored in HashiCorp Vault or cloud KMS, never in plain DB columns, and rotatable.
- **Network:** cameras usually sit on an isolated VLAN. Edge nodes are dual-homed: camera VLAN on one side, outbound-only mTLS to the core on the other.

### 6.4 Recording service (needed because there is no NVR or VMS)

With direct IP cameras, nothing else on campus is recording, so the platform must record.

```
Camera ──RTSP (1 session)──► MediaMTX (edge) ──┬──► vision-worker (live analytics, sub-stream)
                                              ├──► recorder: fMP4 segments (60 s) ──► local disk / MinIO
                                              └──► WebRTC/HLS to the web UI (live view, playback)
```

- **MediaMTX** pulls each stream once and records it to **fragmented-MP4 segments** without re-encoding (stream copy, so almost no CPU).
- A Go **`recorder-index`** service lists the segments in Postgres as `recordings(camera_id, stream, t_start, t_end, path, bytes)`, enforces retention, and moves older segments from edge disk to MinIO/S3 if needed.
- `file.Source` / `recording.Source` read segments by time range. That is how **recorded analysis** works: pick cameras and a time range, and the batch orchestrator replays the segments through the normal vision pipeline, faster than real time.
- **Recording policy per camera:** continuous, scheduled (e.g. opening hours only), or **sub-stream only**. Recording only the sub-stream keeps enough detail for heatmaps at about 1/4 of the storage.
- **Storage sizing:** 1080p H.264 at ~4 Mbps ≈ **43 GB/camera/day**. H.265 ≈ about half. A 720p sub-stream at ~1 Mbps ≈ **11 GB/camera/day**. Example: 100 cameras × 30 days × sub-stream only ≈ **33 TB**. With the main stream in H.265 it is about 65 TB. Size each edge node's disks (RAID) from this.
- **Alternative to recording everything:** keep only the analytics metadata for long periods (very small) and video for a short window (e.g. 7–14 days). Heatmaps for any past period still work, because they come from metadata. Video is needed only to *re-analyse* a period with a new model.

---

## 7. Computer vision pipeline (vision-worker)

### 7.1 Stages (Go goroutines and bounded channels)

```
Source ─► [decode (NVDEC)] ─► [sampler: N fps] ─► [preprocess: resize/letterbox on GPU]
      ─► [batcher: collect frames across cameras, max B or T ms] ─► [Triton gRPC infer]
      ─► [postprocess: NMS, class=person, conf>θ] ─► [per-camera tracker (ByteTrack)]
      ─► [foot point + ROI mask + homography → map coords] ─► [publish protobuf to NATS]
```

```go
// Simplified pipeline wiring
func (w *Worker) Run(ctx context.Context, cams []Camera) error {
    g, ctx := errgroup.WithContext(ctx)
    batchIn := make(chan Frame, 256)            // bounded → backpressure
    for _, c := range cams {
        c := c
        g.Go(func() error { return w.ingest(ctx, c, batchIn) }) // decode + sample; drop-oldest on overload
    }
    results := make(chan BatchResult, 64)
    g.Go(func() error { return w.batchAndInfer(ctx, batchIn, results) })
    g.Go(func() error { return w.trackProjectPublish(ctx, results) })
    return g.Wait()
}
```

**Backpressure rule:** for **live** sources, when overloaded, *drop the oldest frames* (freshness matters more than completeness). For **recorded** sources, *block* (completeness matters and there is no real-time deadline).

### 7.2 Frame rate

Heatmaps and occupancy do not need 25–30 fps. Use **5 fps for detection and tracking** by default (configurable per camera, 2–10 fps). That gives roughly 5× more cameras per GPU. Line-crossing counts at busy doorways may need 10 fps.

### 7.3 Outputs (protobuf)

```protobuf
message Detection {
  string camera_id = 1;
  int64  ts_unix_ms = 2;
  uint64 track_id = 3;          // stable per camera
  BBox   bbox_px = 4;
  float  confidence = 5;
  Point  foot_px = 6;           // bottom-centre of bbox
  Point  world_m = 7;           // floor-plan metres (after homography)
  string floor_id = 8;
  bool   in_coverage_owner = 9; // see fusion, §9.3
}
message DetectionBatch { repeated Detection detections = 1; string camera_id = 2; int64 ts_unix_ms = 3; int32 frame_person_count = 4; float density_estimate = 5; }
```

NATS subjects: `det.<site>.<floor>.<camera>`. Aggregators subscribe per floor, which partitions work naturally.

### 7.4 Model strategy

1. **Baseline:** a pre-trained COCO person detector, exported to ONNX and then TensorRT FP16.
2. **Fine-tune** on your own campus footage: overhead or steep angles, night IR, rain, glare. Label 3–5k frames across camera types with CVAT. This step gives the largest accuracy gain.
3. **Dense crowds:** per camera, if the person count goes above a threshold or occlusion is high, add or switch to a **density-map** model for counts. Density maps give counts per region, not identities.
4. **Evaluation set:** a held-out set per camera with hand counts. Track count **MAE**, **MAPE**, and tracking **IDF1/HOTA**. These go into CI for every model release.
5. **Model registry:** Triton model repository in S3, versioned. Canary rollout per edge site.

---

## 8. Campus map, calibration and coverage

### 8.1 Spatial hierarchy

```
Site (campus) ─► Building ─► Floor (level, elevation, floor-plan image/vector)
                    │               └─► Zones (rooms, corridors, halls, entrances; polygons, capacity)
                    └─► Outdoor areas (paths, plazas, parking; georeferenced to WGS84)
Camera ─► mounted on Floor or Outdoor area; has calibration + FOV polygon
```

- **Outdoor:** WGS84 coordinates on a base map (OSM vector tiles or a satellite layer).
- **Indoor:** each floor plan (PDF/DWG/PNG → GeoJSON) is **georeferenced** with 3+ control points to a local metric frame (metres), which is also aligned to WGS84. All analytics run in **metres** in a per-site local projection (e.g. a local UTM zone).
- **Import paths:** DWG/DXF (using GDAL/ODR converter), IMDF (Apple Indoor Mapping Data Format), GeoJSON, or tracing over a PNG in the built-in editor.

### 8.2 Camera calibration (homography)

For each fixed camera, an installer or admin uses the **Calibration UI**:

1. Shows the camera snapshot next to the floor plan.
2. User clicks **≥4 matching points** (floor tile corners, door edges, markings) on both. More than 4 is better (RANSAC fit).
3. `geo.FitHomography` computes the 3×3 matrix **H** (DLT + RANSAC), and the reprojection error (in metres) is shown to the user. Accept if < ~0.5 m.
4. User draws the **ROI mask** (ignore sky, walls, reflections, TV screens).
5. Lens distortion: for wide-angle or fisheye cameras, undistort points first with intrinsics (checkerboard calibration, or approximate presets per camera model).

```go
// internal/geo/homography.go
type Homography [9]float64

func (h Homography) Project(px, py float64) (x, y float64, ok bool) {
    w := h[6]*px + h[7]*py + h[8]
    if math.Abs(w) < 1e-9 { return 0, 0, false }
    return (h[0]*px + h[1]*py + h[2]) / w, (h[3]*px + h[4]*py + h[5]) / w, true
}
```

The **foot point** (bottom centre of the box) is projected, not the box centre, because only the feet lie on the ground plane the homography models. For partly occluded people, estimate the foot from the head position using an average height prior.

**PTZ cameras:** a homography is valid only for one preset. Calibrate per preset, read the current preset/position over ONVIF, and pause analytics while the camera is moving.

### 8.3 Coverage computation

For each camera, the **FOV polygon** on the map = the image's ground-visible region (ROI mask ∩ image bounds below the horizon), projected through H, clipped by:
- a **maximum useful distance** (beyond which a person is smaller than ~40 px tall and detection is unreliable), and
- **walls/occluders** from the floor plan (2D line-of-sight clipping in PostGIS, or a visibility polygon computed in Go).

Then in PostGIS:

| Output | How |
|---|---|
| Coverage per floor | `ST_Union(fov)` |
| **Blind spots** | `ST_Difference(floor_walkable_area, coverage)` |
| **Coverage %** per zone | `ST_Area(ST_Intersection(zone, coverage)) / ST_Area(zone)` |
| Overlap areas | pairwise `ST_Intersection`, used for fusion |
| Pixels-per-metre quality map | sampled from the Jacobian of H, shown as a "detection quality" layer |

**Planning mode** (a selling point on its own): drag a virtual camera onto the map, set its height, tilt, focal length and resolution, and see the predicted FOV and coverage gain *before buying hardware*. This uses the same geometry with a synthetic camera model.

---

## 9. Analytics engine

### 9.1 Spatial binning

- **Indoor:** a fixed square grid per floor, **0.5 m** cells (configurable 0.25–2 m). Cell ID = `(floor_id, ix, iy)`.
- **Outdoor / campus-wide:** **H3** resolution 11–12 (~25 m² / ~3.5 m² hexagons).
- Each detection adds to its cell's counters for the current **1-second window**.

### 9.2 Metrics

| Metric | Definition | Use |
|---|---|---|
| **Occupancy (instantaneous)** | number of unique tracks in a cell or zone at time t | live map, capacity |
| **Occupancy heatmap** | per-cell mean (or p95) occupancy over [t0, t1] | where people are |
| **Density** | people / m² per cell or zone | crowd safety (green < 1, amber 1–2, red > 2–4 /m², configurable) |
| **Dwell heatmap** | Σ seconds tracks spent in a cell / number of unique tracks | where people linger |
| **Flow field** | per-cell mean velocity vector from track deltas | movement direction, bottlenecks |
| **Footfall** | unique tracks entering a zone, line crossings in/out | entrances, utilisation |
| **Utilisation** | occupancy / capacity over opening hours | space planning (rooms, cafeterias, libraries) |
| **Peak and trend** | max/p95 per hour, day of week, against baseline | reports, anomaly alerts |

### 9.3 Multi-camera fusion (avoid double counting)

Where FOVs overlap, the same person appears in two cameras. Strategy by phase:

1. **Ownership mask (MVP, robust):** each map cell is owned by *one* camera, the one with the best pixels-per-metre at that point. A detection counts only if its world point falls in a cell its camera owns (`in_coverage_owner`). This is simple and deterministic, and handles most of the problem.
2. **Spatial-temporal merge (phase 3):** within the same 1 s window, detections from different cameras closer than ~0.75 m on the map are merged (greedy clustering).
3. **Cross-camera re-ID (optional, phase 4):** appearance embeddings to stitch tracks across cameras for campus-wide journeys. This raises privacy questions; make it opt-in and off by default.

### 9.4 Aggregation tiers (TimescaleDB)

```
occupancy_1s   (raw cell frames)    retention: 7 days
occupancy_1m   continuous aggregate retention: 90 days
occupancy_1h   continuous aggregate retention: 3 years
occupancy_1d   continuous aggregate retention: forever
zone_counts_* same tiers
```

The heatmap API automatically picks the coarsest tier that still gives at least ~200 time buckets for the requested range.

### 9.5 Live versus recorded

| | Live | Recorded |
|---|---|---|
| Source | RTSP/VMS live | NVR/VMS playback, uploaded files |
| Pacing | real-time, drop on overload | faster than real time, block on overload |
| Timestamps | capture time (NTP) | recording timestamps (+ drift correction) |
| Output | NATS → aggregator → Redis (live) + Timescale | same events, tagged `job_id`, written into the same tables (or a separate "analysis run" namespace when re-analysing periods that already have data) |
| Idempotency | – | writes keyed by (camera, ts, job). Re-running a job replaces its rows. |
| Scheduling | permanent assignment | `batch-orchestrator` splits each job into 5–15 min chunks per camera and runs them on idle GPU capacity (low priority, preemptible) |

Example use cases for recorded footage: "Show the occupancy heatmap of the main hall during last Friday's event", "Backfill 30 days for a utilisation study", "Analyse footage handed over from an incident."

---

## 10. Data model (Postgres + PostGIS + Timescale)

```sql
-- Spatial hierarchy
sites(id, name, timezone, origin geography(Point), local_srid)
buildings(id, site_id, name, footprint geometry(Polygon))
floors(id, building_id, level int, name, elevation_m, plan_asset_url,
       georef_transform jsonb, walkable_area geometry(MultiPolygon), walls geometry(MultiLineString))
zones(id, floor_id, name, kind, geom geometry(Polygon), capacity int, tags jsonb)
lines(id, floor_id, name, geom geometry(LineString), in_direction)   -- counting lines

-- Cameras
cameras(id, site_id, floor_id, name, vendor, model, onvif_url, stream_url_main, stream_url_sub,
        credentials_ref, mount_height_m, ptz bool, status, analytics_fps, edge_node_id)
camera_calibrations(id, camera_id, preset_id, homography float8[9], intrinsics jsonb,
        roi_mask geometry, reproj_error_m, fov geometry(Polygon), ownership geometry(MultiPolygon),
        valid_from, valid_to, created_by)

-- Processing
edge_nodes(id, site_id, name, gpu_model, capacity_streams, last_heartbeat)
analysis_jobs(id, kind 'live'|'recorded', camera_ids uuid[], t_start, t_end, status, progress, requested_by)
job_chunks(id, job_id, camera_id, t_start, t_end, status, attempts, worker_id)

-- Analytics (hypertables)
occupancy_1s(ts timestamptz, floor_id, cell_id bigint, count real, dwell_s real, vx real, vy real, job_id)
zone_occupancy_1s(ts, zone_id, count, entries, exits, job_id)
line_crossings(ts, line_id, camera_id, track_id, direction, job_id)
tracks(id, camera_id, start_ts, end_ts, path geometry(LineStringM), job_id)   -- optional, short retention

-- Alerts and audit
alert_rules(id, scope_type, scope_id, metric, op, threshold, window_s, schedule, channels jsonb, enabled)
alerts(id, rule_id, ts, value, state, snapshot_url, acked_by, acked_at)
audit_log(id, ts, user_id, action, resource, details jsonb)
```

---

## 11. API surface (selected)

```
# Map and coverage
GET  /v1/sites/{id}/map                         → buildings, floors, zones (GeoJSON)
GET  /v1/floors/{id}/coverage                   → coverage polygons, blind spots, coverage %
POST /v1/cameras/{id}/calibrations              → fit homography from point pairs; returns error and FOV
POST /v1/planning/simulate-camera               → predicted FOV/coverage for a virtual camera

# Heatmaps and analytics
GET  /v1/floors/{id}/heatmap?metric=occupancy|density|dwell|flow&from=&to=&res=0.5&agg=mean|p95|max
GET  /v1/zones/{id}/occupancy?from=&to=&bucket=1m
GET  /v1/sites/{id}/summary?from=&to=           → peaks, utilisation, busiest zones
GET  /v1/reports/{id}/export?format=pdf|csv

# Live
WS   /v1/live?floor={id}                        → live heatmap frames (1 Hz), zone counts, alerts

# Recorded
POST /v1/analysis-jobs  {camera_ids, from, to}   → job id
GET  /v1/analysis-jobs/{id}                      → progress, ETA
POST /v1/uploads                                 → pre-signed URL; bind to camera and start time
```

---

## 12. Frontend (web app)

| Screen | Key features |
|---|---|
| **Campus map** | MapLibre base map, building footprints, floor switcher, camera icons with FOV cones, colour-coded health |
| **Coverage view** | coverage union, blind spots (hatched), overlap, coverage % per zone, pixels-per-metre quality layer, **planning mode** |
| **Live heatmap** | deck.gl HeatmapLayer / grid / H3 layer, 1 Hz updates over WebSocket, zone count badges, capacity bars |
| **Historical heatmap** | time-range picker, **time-slider playback** (animate the day), metric switcher, compare A vs B |
| **Zone dashboard** | occupancy over time, entries and exits, dwell distribution, peak hours |
| **Calibration studio** | camera snapshot and floor plan side by side, point picking, live reprojection preview, ROI painting |
| **Recorded analysis** | pick cameras and time range or upload files, job progress, results opened in the heatmap view |
| **Alerts** | rule builder, live alert feed, snapshot, acknowledge, escalate |
| **Admin** | users, roles, sites, edge nodes, models, retention policies, audit log |

Live video tiles (optional): WebRTC through MediaMTX for sub-second viewing next to the map, permission-gated.

---

## 13. Scalability and capacity planning

### 13.1 Rough sizing (validate with a benchmark in phase 0)

| Item | Estimate |
|---|---|
| One detection at 640×640, small YOLO-class model, TensorRT FP16 | ~1–2 ms per image batched on an NVIDIA L4/A10-class GPU |
| Streams per **L4** at 5 fps analytics (720p sub-stream) | **~40–80** (often limited by decode, not inference) |
| Streams per **Jetson Orin NX/AGX** | ~8–16 / ~20–40 at 5 fps |
| Detection events | 300 cameras × 5 fps × ~10 people ≈ **15k detections/s**, which NATS handles easily |
| Aggregated writes | grid cells change per second per floor; after binning, **~1–5k rows/s** into Timescale |

**Decode is usually the limit.** Count NVDEC sessions per GPU and use sub-streams when possible.

### 13.2 Scaling levers

- **Worker sharding:** `camera-registry` assigns cameras to workers (consistent hashing plus GPU-capacity weights). Rebalance on node failure.
- **Partitioned aggregation:** NATS subjects by `site.floor`, with a consumer group per floor partition.
- **Read path:** precomputed rollups plus a Redis cache for popular heatmap queries. Downsample on the server to a fixed grid size before sending to the browser.
- **Recorded jobs:** use spare GPU capacity at night. Priority queue, so live work always comes first.
- **Multi-tenant (SaaS option):** `tenant_id` in every table plus Postgres row-level security, NATS accounts per tenant, and separate edge credentials.

### 13.3 Reliability targets

| SLO | Target |
|---|---|
| Live heatmap latency (camera → map) | p95 < 3 s |
| Camera analytics uptime | 99.5% per camera (excluding the camera's own outages) |
| Edge to core outage | edge buffers ≥ 24 h of metadata in JetStream and replays when the link returns |
| Data loss on worker crash | ≤ 10 s of a camera's analytics; worker restarts and the tracker re-initialises |

---

## 14. Security, privacy and compliance

- **No biometrics** in the base product: no face recognition and no identification. Only anonymous person boxes and track IDs, which are rotated per camera per day.
- **Video stays at the edge.** Only metadata leaves the site. Snapshots and clips are stored only for alerts and only if the policy allows.
- **Optional on-the-fly blurring** of people in any clip or snapshot the platform shows.
- **Retention policies** per data class (raw detections, tracks, snapshots, aggregates), enforced by scheduled jobs.
- **RBAC/ABAC:** roles such as Viewer (aggregates only), Operator (live + alerts), Security (video access), Admin. Scope by site or building.
- **Audit log** for every video view, export and configuration change.
- **Transport:** mTLS between edge and core, TLS 1.3 to clients, secrets in Vault, signed container images, SBOMs.
- **Legal:** carry out a DPIA (GDPR or local equivalent), put up signage, and get approval from the institution's privacy office. Aggregate-only heatmaps make this much easier.

---

## 15. Testing and quality

| Layer | Approach |
|---|---|
| Go unit tests | homography maths, binning, tracker, rule engine. Property tests for geometry. |
| Pipeline integration | `tools/loadgen` serves recorded MP4s as fake RTSP cameras. Golden-output tests compare detections and aggregates with expected values. |
| CV accuracy | per-camera labelled evaluation set. CI gate on count MAE, tracking IDF1, and projection error (metres) against surveyed ground points. |
| Load | 2× target camera count with synthetic streams. Measure FPS, drop rate, latency, DB write rate. |
| Chaos | kill workers, cut the edge WAN link, NATS failover, camera flapping. |
| Frontend | Playwright E2E for the calibration flow and heatmap rendering. |

---

## 16. Delivery roadmap

### Phase 0: Discovery and proof of concept (3–4 weeks)
- Inventory of cameras (vendors, models, codecs, VMS/NVR), network layout, floor plans available.
- Benchmark: decode + detect + track on 10 real cameras on one GPU node, written in Go.
- Calibrate 3 cameras by hand and validate projection error on the map.
- **Exit criteria:** ≥ 90% count accuracy on sample cameras, projection error < 0.5 m, measured streams per GPU.

### Phase 1: MVP, live occupancy on one building (8–10 weeks)
- camera-registry (ONVIF discovery, RTSP), stream-gateway, vision-worker (Triton + ByteTrack), NATS.
- map-service: floor-plan upload, georeferencing, zones, **calibration studio**, **coverage + blind spots**.
- analytics-aggregator (grid binning, ownership-mask fusion), Timescale tiers.
- Web: campus map, coverage view, **live heatmap**, zone counts, basic dashboard.
- Auth (Keycloak), deployment with Docker Compose for dev and k3s edge + K8s core.

### Phase 2: Recorded footage and historical analytics (6–8 weeks)
- Recorded sources: the platform's own MediaMTX recordings + `recorder-index` (basic continuous recording should already start in phase 1, so footage exists to analyse), camera SD-card retrieval over ONVIF Profile G and vendor APIs, and file upload.
- batch-orchestrator with chunking, priority and idempotent writes.
- Historical heatmaps, time-slider playback, dwell and flow maps, compare periods.
- report-service (PDF/CSV), scheduled reports.

### Phase 3: Crowd intelligence and alerts (6–8 weeks)
- Density-map model for dense areas, automatic switching.
- Line-crossing counts, capacity management, alert-engine (thresholds, rate-of-change, anomaly against baseline by hour of week).
- Spatial-temporal multi-camera merge, PTZ preset support.
- Notifications: email, SMS, webhook, Teams/Slack.

### Phase 4: Scale and enterprise (ongoing)
- Multi-site / multi-tenant, ClickHouse analytics tier, HA everywhere.
- Camera **planning mode** (virtual cameras, coverage what-if).
- Optional opt-in cross-camera re-ID for journey analytics.
- Integrations: BMS/HVAC (occupancy-driven ventilation), room booking (no-show detection), BI export.
- Model fine-tuning loop: active learning from low-confidence frames.

### Team (core)

| Role | Count |
|---|---|
| Product manager / owner | 1 |
| Tech lead / architect (Go, distributed systems) | 1 |
| Backend Go engineers | 3 |
| CV / ML engineer (models, TensorRT, evaluation) | 1–2 |
| Frontend engineer (React, MapLibre/deck.gl) | 2 |
| DevOps / SRE (K8s, edge, GPU) | 1 |
| QA / field integration engineer (cameras, calibration) | 1 |

---

## 17. Key risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Camera angles too shallow or too far for accurate counting | poor accuracy | coverage-quality layer flags poor areas. Recommend repositioning. Use density models. |
| Inaccurate homography (uneven floors, stairs, lens distortion) | heatmap smearing | per-floor-region calibration, undistortion, reprojection error gate, periodic re-check with drift detection (snapshot comparison) |
| Double counting in overlaps | inflated occupancy | ownership mask (MVP), then spatial-temporal merge |
| Mixed IP camera brands and firmware (incomplete ONVIF support, odd RTSP URLs) | integration delays | ONVIF-first with per-vendor RTSP URL templates, a compatibility test per camera model in phase 0, firmware updates where needed |
| No existing recorder, so no history before go-live | recorded analysis only from install date | start the recording service on day one of the pilot. Pull camera SD-card footage over Profile G where available. |
| Recording storage cost | hardware budget | record the sub-stream only, use H.265, keep video short-term and metadata long-term |
| Decode bottleneck | fewer cameras per GPU | sub-streams, NVDEC, lower analytics fps, DeepStream for the perception stage if needed |
| Privacy or legal pushback | blocked deployment | metadata-only, no biometrics, DPIA, blurring, retention, audit. Involve the privacy office in phase 0. |
| Night, IR, weather | missed detections | fine-tune on campus night and IR footage. Per-camera confidence thresholds. |
| Model licence (AGPL) | legal exposure | commercial licence or Apache-licensed models, decided in phase 0 |

---

## 18. Immediate next steps

1. Collect the **camera inventory** and **floor plans** for one pilot building.
2. Set up the Go monorepo skeleton, protobuf contracts, and the local dev stack (Docker Compose: NATS, Postgres/PostGIS/Timescale, MinIO, Triton, MediaMTX, Keycloak).
3. Build the **phase 0 PoC**: `vision-worker` reading 10 RTSP streams → Triton → ByteTrack → homography → printing map coordinates. Measure FPS per GPU and accuracy.
4. Build the **calibration studio** prototype, because calibration quality determines how useful every heatmap will be.
5. Decide the detection model licence, the edge hardware (L4 server vs. Jetson), and the **video retention policy and storage budget** (§6.4).
6. Run an **ONVIF compatibility check** on each camera model on campus: discovery, profiles, sub-stream, NTP, Profile G support.
