# SPEC-004: Vision worker: detector, tracker, projection, ownership fusion

| Field | Value |
|---|---|
| Status | Implemented — verified 2026-12-07 (see CHANGELOG) |
| Milestone | M0.4 |
| Revisions | 2026-12-07 r1: initial · 2026-12-07 r2: REQ-004-8 event value precision |

## 1. Context
Plan §7 (pipeline) and §9.3 (fusion). ADR-004 (simulated detector), ADR-006 (ownership mask), ADR-001 (JSON events).

## 2. Requirements
- **REQ-004-1**: `pipeline.Detector` interface: `Detect(ts time.Time) ([]track.Detection, error)`. The simulated implementation comes in M0. Triton (M1) implements the same interface.
- **REQ-004-2**: Simulator (`internal/sim`): agents walk between zones with time-of-day attraction profiles (cafeteria peaks at midday). The population follows a daily curve. Each simulated camera renders a person box from the camera pose (foot at z = 0, head at z = 1.7 m). It applies a miss rate, positional jitter and low-confidence detections, and adds random false positives. People whose feet fall outside the image, or who appear smaller than 20 px, are not detected.
- **REQ-004-3**: Tracker (ByteTrack-style): high-confidence detections (≥ 0.5) are matched first by IoU (≥ 0.3) against tracks predicted with constant velocity. Low-confidence detections (0.1–0.5) are then matched to the remaining confirmed tracks (IoU ≥ 0.5). A track is confirmed after 3 hits and dropped after 10 missed frames. New tracks are created only from unmatched high-confidence detections. Only confirmed tracks matched in the current frame are output.
- **REQ-004-4**: For each output track, the foot point (bottom centre of the box) is projected to floor metres through the camera homography. Velocity (m/s) is estimated from the track's previous world position.
- **REQ-004-5**: Ownership: each analytics grid cell (floor cell size) is owned by the camera whose FOV contains the cell centre and is nearest to it. Detections are marked `owned` only if their camera owns the cell they project into.
- **REQ-004-6**: Every frame publishes one `DetectionBatch` per camera (even when empty) to JetStream subject `det.<site>.<floor>.<camera>`. **Live** mode ticks at the configured analytics FPS (default 5) on wall-clock time. **Replay** mode (`-replay-from/-replay-to`) steps simulated time as fast as possible. Its batches carry a `job_id`, it records an `analysis_jobs` row with progress, and it finishes with a `job_end` control message on `det.<site>.<floor>._ctl`.
- **REQ-004-8**: Event values are rounded to their physical precision before publishing: pixels to 0.1 px, metres to 1 mm, velocity to 1 mm/s, confidence to 0.001. (r2: unrounded floats made messages about 3× larger.)
- **REQ-004-7 (accuracy gate)**: With the demo floor and cameras, the per-frame count of owned confirmed tracks must be within **15% MAE** (relative to the mean ground truth) of the number of simulated people inside camera coverage, over 120 s of simulation after a 10 s warm-up.

## 3. Design
```
floor loop (tick) ─► world.Step(t) ─► for each camera:
     Detector.Detect(t) ─► Tracker.Update ─► foot→H→world ─► velocity ─► ownership ─► DetectionBatch
```
Track IDs are unique per camera (`uint64`). Event schema `events.DetectionBatch{v:1}`.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-004-2 | `sim/sim_test.go: TestCameraRendersVisiblePeople`, `TestWorldPopulationFollowsTarget` |
| REQ-004-3 | `track/bytetrack_test.go: TestTrackConfirmAndPersist`, `TestLowConfidenceKeepsTrack`, `TestFalsePositivesNotConfirmed` |
| REQ-004-4 | `pipeline_test.go: TestProjectionMatchesTruth` |
| REQ-004-5 | `fusion/ownership_test.go: TestNearestCameraOwnsOverlap` |
| REQ-004-6 | manual: `nats stream info DETECTIONS` / aggregator receives; replay job reaches `done` |
| REQ-004-7 | `pipeline_test.go: TestCountAccuracyGate` |
| REQ-004-8 | `pipeline_test.go: TestEventPrecision` |

## 5. Out of scope
Real RTSP sources, decoding, inference (M1). Cross-camera merge (M4).

## 6. Implementation notes
- Velocity is smoothed with an EMA (0.7 previous / 0.3 new).
- Tentative tracks are dropped after 2 consecutive misses.
- In live mode the simulated daily curve uses the `-tz` time zone (default: machine local).
- Ownership uses distance to the camera as the proxy for pixels per metre (ADR-006).
- Live and replay verified end to end. Replay runs at about 156× real time on a laptop CPU (6 cameras, 5 fps).
