# Architecture Decision Records

Format: context → decision → consequences. Never delete an entry. Supersede it with a new one.

---

## ADR-001: Versioned JSON events in M0, protobuf in M1
- **Date:** 2026-12-07 · **Status:** Accepted
- **Context:** The plan specifies protobuf/buf for event contracts. The dev machine has no `protoc`/`buf`. M0 needs to move fast.
- **Decision:** Events are Go structs in `internal/events`, serialised as JSON with a `v` schema version field. Subjects are defined only in that package.
- **Consequences:** Messages are about 3–5× larger. This is fine at M0 volumes. Migrating means swapping the codec in one package (SPEC-007).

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

## ADR-011: Camera credentials encrypted at rest with AES-256-GCM (env key)
- **Date:** 2026-12-07 · **Status:** Accepted (SPEC-008), interim until Vault/KMS (M2)
- **Context:** The relay needs camera usernames and passwords. Plaintext in `cameras.stream_url` would leak through API responses, logs and backups.
- **Decision:** A `camera_secrets` table holds AES-256-GCM ciphertext. The key comes from `CV_SECRET_KEY` (base64, 32 bytes), and the camera ID is bound as additional authenticated data. Without a key, credentials are refused rather than stored in plaintext. `stream_url` must not contain user info.
- **Consequences:** Rotating the key needs a re-encryption tool (M2). A DB dump alone does not reveal credentials. The decrypted URL exists in memory and in the MediaMTX runtime config (ADR-010 scope).
