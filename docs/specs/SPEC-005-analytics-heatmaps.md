# SPEC-005: Analytics aggregator and heatmap/time-series APIs

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.5 |
| Revisions | 2026-12-07 r1: initial · 2026-12-07 r2: REQ-005-1 counts a track only if its *last* observation in the window is owned (fixes border double counting found in integration) |

## 1. Context
Plan §9 (binning, metrics, tiers, live vs recorded) and §11 (API). ADR-002 (SSE).

## 2. Requirements
- **REQ-005-1**: The aggregator consumes `det.>` through the durable JetStream consumer `aggregator`. It aggregates only `owned` detections, per (floor, job_id), into **1-second event-time windows**. Within a window, each (camera, track) counts once, at its last observed position, **and only if that last observation is owned** (r2: a person whose projection jitters across an ownership border within the second must not be counted by both cameras).
- **REQ-005-2**: Windows close when the per-(floor, job) watermark (max event time seen) is 2 s past the window end. Detections for closed windows are counted as late and dropped. A `job_end` control message force-closes all windows of that job.
- **REQ-005-3**: Each closed window writes:
  - `occupancy_1s(ts, floor_id, job_id, ix, iy, count, vx_sum, vy_sum)` for non-empty cells
  - `zone_occupancy_1s(ts, zone_id, floor_id, job_id, count)` for every zone, including zeros
  - `floor_frames_1s(ts, floor_id, job_id, total)` once per closed second (the denominator for averages)
- **REQ-005-4**: TimescaleDB hypertables, with 1-minute continuous aggregates (`occupancy_1m`, `zone_occupancy_1m`, `floor_frames_1m`) in real-time mode. At `job_end` the aggregator refreshes the aggregates over the job range and marks the job `done`.
- **REQ-005-5**: For live data (`job_id = ''`), each closed window publishes a `LiveFrame` (cells, zone counts with capacity, total) on core NATS `live.<floor>`. The api-gateway streams it as SSE at `GET /v1/floors/{id}/live`.
- **REQ-005-6**: `GET /v1/floors/{id}/heatmap?from&to&metric=occupancy|dwell|flow&job=`:
  - `occupancy` = mean people per cell = Σcount / number of frames in range
  - `dwell` = person-seconds per cell
  - `flow` = mean velocity vector per cell
  - Ranges > 6 h are read from the 1-minute tier.
- **REQ-005-7**: `GET /v1/floors/{id}/timeseries?from&to&step=<seconds>&job=` returns the average total occupancy and the average per-zone occupancy per time bucket.
- **REQ-005-8**: `GET /v1/jobs` lists analysis jobs with status and progress.

## 3. Design
Writer: batched `COPY` (flush at 2,000 rows or 1 s). Messages are acked after they are added to the in-memory window (at-most-once on crash, acceptable in M0).

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-005-1/2 | `aggregate/window_test.go: TestDedupPerTrackPerSecond`, `TestLastObservationDecidesOwnership`, `TestWatermarkClosesWindows`, `TestLateDataDropped`, `TestUnownedIgnored` |
| REQ-005-3 | `TestZoneCountsIncludeZeros` |
| REQ-005-4 | manual: replay job → `done`, 1 m tier returns data for > 6 h range |
| REQ-005-5 | manual: `curl -N /v1/floors/{id}/live` streams 1 Hz frames |
| REQ-005-6/7/8 | manual: curl after live and replay runs |

## 5. Out of scope
Dwell per unique track, line crossing, alerts, Redis cache, ClickHouse.

## 6. Implementation notes
- `dwell` is total person-seconds per cell. Dwell per unique track is M3.
- Raw 1 s tiers keep 7 days. Replays of periods older than that are readable from the 1 m tier only after the job-end refresh, and `floor_frames` follows the same rule.
- A live frame is published for the newest closed second only.
- r2 fix verified live: stored per-second totals agree with the simulator's ground truth to within a few percent (they were about 12% high before).
