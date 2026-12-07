# SPEC-009: MediaMTX relay, RTSP source and camera health

| Field | Value |
|---|---|
| Status | Implemented: verified 2026-12-07 |
| Milestone | M1.3 |
| Revisions | 2026-12-07 r1: initial. r2 (before implementation): relay paths named `cam/<camera-id>`, added REQ-009-7 |

## 1. Context
Plan §6.1–6.4. Cameras allow only 2–4 RTSP sessions, so one relay (MediaMTX) pulls each camera once. Analytics, recording (M2) and live view all read from the relay. This spec covers **ingest only**: receiving encoded frames and tracking camera health. Decoding and inference are SPEC-010.

## 2. Requirements
- **REQ-009-1**: `compose.yaml` runs MediaMTX (`deploy/mediamtx/mediamtx.yml`) with RTSP on :8554 and its control API on :9997, reachable inside the compose network. A synthetic camera path `testcam` publishes a 1280×720, 15 fps H.264 test pattern (ffmpeg `runOnInit`), so ingest can be tested without hardware.
- **REQ-009-2**: Relay sync (`internal/relay`). For every camera with a `stream_url`, a MediaMTX path `cam/<camera-id>` exists, with that URL (credentials injected, SPEC-008) as its source. Paths for deleted cameras are removed. Sync is idempotent. The api-gateway runs it at start-up, after every camera upsert, and every 30 s. Only paths under the `cam/` prefix are managed. Other paths (e.g. `testcam`) are never touched.
- **REQ-009-3**: `internal/source` defines `Source` (`Run(ctx, out chan<- Frame) error`) and `Frame{CameraID, PTS time.Time, Codec, KeyFrame, AU [][]byte}`. The RTSP implementation (gortsplib v5) reads H.264 or H.265 over TCP from the relay and converts RTP timestamps to wall-clock time (RTCP NTP when available, otherwise first-packet arrival plus RTP offset). It drops access units until the first random-access unit.
- **REQ-009-4**: Resilience. Reconnect with exponential backoff (1 s doubling to 30 s, reset after 30 s of healthy streaming). A stall watchdog reconnects when no frame arrives for 5 s. Errors never crash the worker.
- **REQ-009-5**: Health. Per camera: status (`online` / `connecting` / `offline`), measured fps, bitrate (kbit/s), codec, resolution (from SPS), last frame time, reconnect count, last error. The vision-worker writes these every 5 s to the `camera_health` table. `GET /v1/floors/{id}` returns each camera's health, and the UI shows a status dot.
- **REQ-009-6**: The vision-worker ingests every non-simulated camera that has a `stream_url`, through the relay URL `rtsp://<relay>/cam/<camera-id>`. Until SPEC-010 lands, those frames update health only and produce no detections.
- **REQ-009-7**: Grid-cell ownership (ADR-006) counts only cameras that produce detections. An ingest-only camera must not take cells from a detecting camera.

## 3. Design
```
camera ──RTSP──► MediaMTX path cam/<camera-id> ──RTSP/TCP──► vision-worker source.RTSP ──► Frame chan ──► (SPEC-010 decode) / health
api-gateway ──relay.Sync──► MediaMTX /v3/config/paths/{add,patch,delete}
```
Codec parameters (SPS/PPS/VPS) from the SDP are prepended to the first key frame, so a decoder can start.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-009-2 | `relay/relay_test.go: TestSyncAddsPatchesDeletes` (fake MediaMTX API); manual: `GET :9997/v3/config/paths/list` |
| REQ-009-3 | `source/rtsp_test.go: TestBackoff`, `TestH264Resolution`; integration: worker reads `testcam` at about 15 fps |
| REQ-009-4 | integration: restart MediaMTX → camera goes `offline`/`connecting` → `online` without restarting the worker |
| REQ-009-7 | `pipeline_test.go: TestIngestOnlyCameraOwnsNothing` |
| REQ-009-5/6 | integration: `GET /v1/floors/{id}` shows `cam-testcam` online, about 15 fps, 1280×720, h264 |

## 5. Out of scope
Decoding and inference (SPEC-010), recording (M2), WebRTC live view (M2), MediaMTX authentication hardening (see ADR-010).

## 6. Implementation notes
- **Relay:** MediaMTX v1.22 (`bluenviron/mediamtx:1-ffmpeg`). Camera paths are always-on (`sourceOnDemand: false`) and pull over TCP (`rtspTransport: tcp`). MoQ, HLS, WebRTC, RTMP and SRT are turned off until M2 needs them.
- **Paths added through the API are not persisted.** After a MediaMTX restart they are gone (readers get `400 Bad Request`) until the next 30 s sync re-creates them. Measured recovery after a restart: about 30 s. A persistent config, or a sync triggered by MediaMTX coming back, can shorten this if it matters (M2).
- **Camera IDs** are now restricted to `[A-Za-z0-9_-]{1,64}`, so an ID cannot escape the `cam/` prefix or break NATS subjects (REQ-009-2). This is stricter than M0, which only rejected `. * >` and spaces. All seeded IDs already comply.
- **Health:** `failed` sets `offline` immediately, and a reconnect attempt sets `connecting`. An `online` stream with no frame for 5 s is reported as `connecting`. If no worker reports for 15 s, the API shows `offline` with the error "no health report for 15 s". `stream_url` is no longer shown in the map tooltip.
- **Ingest:** the worker reconciles the camera set every 30 s, so a new camera starts streaming within 30 s. Frames go into a 64-frame channel and are dropped when the consumer is behind (no back-pressure onto RTSP reading). Until SPEC-010, the consumer only drains the channel.
- **Ownership (REQ-009-7)** applies when the worker loads a floor (at start-up). A camera added later is ingested, but it only enters the ownership mask (once it can detect) after a worker restart. Live floor reload is M2 work.
- **Verified** (Docker, full stack): `cam-testcam` was registered and the relay path created right after the upsert. Health showed `online`, 15 fps, 1280×720, h264, about 4.5 Mbit/s. MediaMTX restart: `offline`, then `online` without restarting the worker (5 reconnects, about 30 s). MediaMTX stopped: UI shows ▲ Connecting with the DNS error in the tooltip, then recovered after a start. Ownership cells were unchanged with cam-testcam present. No console errors in the UI.
