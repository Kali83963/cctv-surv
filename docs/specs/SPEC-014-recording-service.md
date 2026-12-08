# SPEC-014: Recording service

| Field | Value |
|---|---|
| Status | Implemented |
| Milestone | M2.2 |
| Revisions | 2026-12-08 r1: initial draft; approved and implemented 2026-12-08 |

## 1. Context
The campus cameras connect directly over ONVIF/RTSP, with no NVR or VMS, so nothing on campus records them (plan §6.4). Analysing past footage (plan §9.5, M3) and re-analysing a period with a new model need video, and only video recorded from the day the pilot starts can ever be analysed (plan §12 risks: "start the recording service on day one").

The relay already pulls every real camera once into the MediaMTX path `cam/<camera-id>` (SPEC-009, ADR-009). Plan §6.4 says:
- MediaMTX records each stream to fragmented-MP4 segments without re-encoding.
- A Go `recorder-index` service indexes the segments in Postgres and enforces retention.
- Recording policy is set per camera.

This spec covers recording, indexing, retention, policy and health for one pilot node. Reading the recordings back for analysis (`recording.Source`, batch jobs) is M3. It builds on this index.

## 2. Decisions (ADR-018)
- **D1: MediaMTX records, stream copy.**
  - Recording is turned on per relay path. The format is fMP4, with 60 s segments and 1 s parts, so a crash loses at most about a second.
  - Nothing is re-encoded, so recording costs almost no CPU.
  - MediaMTX's own deletion (`recordDeleteAfter`) is off: deletion belongs to the index (D4), so no file disappears without its index row.
- **D2: what is recorded.** The relayed stream is recorded: the camera's `stream_url`, normally the analytics sub-stream (720p, about 11 GB per camera per day at 1 Mbps). Recording the main stream as well needs a second stream URL per camera and is a later spec. Plan §6.4 notes that the sub-stream keeps enough detail for heatmaps at about a quarter of the storage.
- **D3: the files are the source of truth.**
  - `recorder-index` is a new service that shares the recordings volume with MediaMTX.
  - It scans the directory every 10 s, reads each completed segment's duration from the fMP4 itself (mediacommon's fMP4 reader, already a dependency), and upserts an index row.
  - A rescan rebuilds the index from the files, so there are no lost events. MediaMTX's segment-complete hook is not used, because a hook missed during a restart would leave a segment unindexed.
- **D4: retention belongs to the index.**
  - Segments are deleted when they are older than the camera's retention (default 14 days, `RECORDING_RETENTION_DAYS`), whole segments at a time.
  - Free-space guard: when free space on the volume falls below `RECORDING_MIN_FREE_PCT` (default 10%), the oldest segments across all cameras are deleted until it is back above, and a warning is logged.
  - Each run that deletes anything writes one audit record (actor `system`).
- **D5: policy per camera, applied by relay sync.**
  - The modes are `off`, `continuous` and `scheduled` (weekly windows in the site's time zone).
  - The api-gateway's relay sync (SPEC-009) already owns each path's configuration. It now also sets `record` from the policy and the current time, and it wakes at each schedule boundary, so one writer owns the path configuration.
- **D6: default policy.** New real cameras start with mode `off`, and an administrator turns recording on, because recording video is a privacy decision (plan §11). The pilot runbook turns it on for every pilot camera on day one.
- **D7: no video over HTTP yet.**
  - Recordings are not served by the gateway or MediaMTX. The MediaMTX playback server stays off, and the dev relay config loses its `playback` permission.
  - Viewing and exporting clips needs the audit trail of SPEC-013 and its own spec (M3).

## 3. Requirements
- **REQ-014-1: recording on the relay.**
  - When a camera's policy says record, its relay path records with these settings:
    - format `fmp4`, 60 s segments, 1 s parts;
    - files at `/recordings/cam/<camera-id>/<UTC start time>.mp4`, with the start time in microseconds;
    - MediaMTX's own deletion off.
  - When the policy says not to record, `record` is false.
  - Simulated cameras and cameras without a stream are never recorded.
- **REQ-014-2: policy.**
  - `PUT /v1/cameras/{id}/recording {mode, schedule, retention_days}` sets the policy. It needs `config:write` and the camera in scope, and it is audited as `camera.recording`.
  - `mode` is one of `off`, `continuous` or `scheduled`.
  - `schedule` is a list of `{days: ["mon".."sun"], from: "HH:MM", to: "HH:MM"}` in the site's time zone. A window may cross midnight. The schedule is required for `scheduled` and rejected otherwise.
  - `retention_days` is 1–365 and defaults to `RECORDING_RETENTION_DAYS`.
  - Invalid input gets 400. A simulated camera, or one without a stream, gets 409 for any mode except `off`.
- **REQ-014-3: schedules are applied on time.** Relay sync turns `record` on or off within 5 s of each window boundary. It is woken at the next boundary, in addition to its 30 s cycle. At the end of a window the current 60 s segment is closed when recording stops, so at most one partial segment exists per window.
- **REQ-014-4: index.**
  - `recordings(camera_id, t_start, t_end, path, bytes, indexed_at)` gets one row per completed segment. `path` is unique.
  - `t_start` comes from the file name, which is MediaMTX's wall clock (UTC).
  - `t_end` is `t_start` plus the duration of the samples in the file.
  - A segment counts as complete when a newer segment exists in the same directory, or when it has not been modified for 2× the segment duration (the stream stopped).
  - A file that does not parse is logged, recorded as `corrupt`, and never retried until it changes.
  - Files outside `cam/<id>/` and files of unknown cameras are ignored and logged once.
  - After a restart, a full rescan reconciles the index with the files: rows without files are removed, and files without rows are added.
- **REQ-014-5: retention.**
  - Segments whose `t_end` is older than the camera's retention are deleted. The file is deleted first, then the row.
  - The free-space guard of D4 applies. A camera's newest segment is never deleted by the free-space guard.
  - Each run that deletes anything writes one audit record: actor `system`, action `recording.retention`, details `{deleted, bytes, reason: "age"|"disk"}`.
  - Retention runs every 10 minutes and at start-up.
- **REQ-014-6: status.**
  - `GET /v1/cameras/{id}` gains `recording: {mode, schedule, retention_days, status, last_segment_end, oldest_segment_start, bytes, bytes_per_day}`.
  - `status` is one of:
    - `off`;
    - `idle`: scheduled, outside a window;
    - `recording`: the last segment ended less than 2 min ago;
    - `stalled`: should be recording, but no segment ended in the last 2 min;
    - `error`: the last segment is corrupt.
  - `bytes_per_day` is the average of the last 7 days that have segments.
  - The UI's camera list shows the status with the reserved status colours, each with an icon and label.
- **REQ-014-7: what was recorded.**
  - `GET /v1/cameras/{id}/recordings?from&to` returns the recorded intervals: segments merged where the gap is under 2 s. It needs `video:view` and the camera in scope; listing what exists is the first step to viewing it.
  - `GET /v1/recording/storage` returns the volume's size, free space and bytes per camera, and the projected days until full at the current rate. It needs `config:write` and scope `*`.
- **REQ-014-8: segments are usable.** A completed segment decodes with `internal/decode` (cgo, FFmpeg) from its first frame to its last. Consecutive segments of an uninterrupted stream are contiguous: the gap is under 1 s, and they do not overlap.
- **REQ-014-9: privacy and security.**
  - Recordings are reachable only on the recordings volume. No HTTP endpoint serves them (D7).
  - The recorder-index logs and records camera IDs and file names, never stream URLs or credentials.
  - Encryption at rest is the deployment's disk encryption (documented, out of scope here).
- **REQ-014-10: dev stack.**
  - Compose adds a `recordings` volume, mounted read-write in `mediamtx` and `recorder-index`.
  - It also adds the `recorder-index` service (profile `app`).
  - The README documents turning recording on for the test camera and checking segments, status and retention.

## 4. Acceptance criteria
| ID | Verified by |
|---|---|
| REQ-014-1 | `relay/relay_test.go: TestRecordConfig` (path config for record on and off); integration: segment files appear under `cam/<id>/` |
| REQ-014-2 | `mapsvc/recording_test.go: TestRecordingPolicyValidation`; `api-gateway/recording_test.go: TestRecordingPolicyAPI` (scope, permission, audit, 409 for simulated) |
| REQ-014-3 | `recording/schedule_test.go: TestScheduleWindows` (crossing midnight, time zones, DST), `TestNextBoundary`; integration: a window of 2 min |
| REQ-014-4 | `recording/index_test.go: TestCompleteness`, `TestDurationFromFMP4`, `TestRescanReconciles`, `TestCorruptSegment`, using fMP4 fixtures |
| REQ-014-5 | `recording/retention_test.go: TestRetentionByAge`, `TestFreeSpaceGuard` (fake clock and fake disk); integration: a copied segment renamed to 20 days ago is deleted, with an audit record |
| REQ-014-6 | `recording/status_test.go: TestStatus`; integration: stop the test camera and see `stalled` within 2 min |
| REQ-014-7 | `api-gateway/recording_test.go: TestRecordedIntervals`, `TestStorageNeedsGlobalAdmin` |
| REQ-014-8 | `decode/recording_test.go` (`-tags ffmpeg`): `TestSegmentDecodes`; integration: 3 consecutive segments contiguous |
| REQ-014-9 | review: MediaMTX playback off, no route serves files; `recording/logging_test.go: TestNoStreamURLsInLogs` |
| REQ-014-10 | integration: `docker compose --profile app up`, testcam recorded for 5 min |

## 5. Out of scope
- Reading recordings for analysis: `recording.Source` and the batch orchestrator (M3).
- Clip viewing and export in the UI, and MediaMTX playback (M3, with audit).
- Tiering to MinIO/S3 and multi-node storage. This needs a later spec before a deployment beyond one node.
- Main-stream recording (a second stream URL per camera).
- Camera SD-card retrieval (ONVIF Profile G, M3).
- Camera clock-drift correction: times are the relay's clock (plan §6.3).
- Encryption of segment files by the application.

## 6. Implementation notes

Implemented 2026-12-08 on branch `m2-recording`. Differences from the text above, and what the live run found:

- **File names (REQ-014-1).** The record path is `/recordings/%path/%Y-%m-%d_%H-%M-%S-%f_%z`. MediaMTX writes the zone as `_Z` in UTC, so a name carries its own zone and does not depend on the container's clock settings. Names without a zone are read as UTC.
- **fMP4 reader (D3, REQ-014-4).** mediacommon's fMP4 reader needs `github.com/abema/go-mp4`, which was not in the module cache, so it would have meant a new module download. Instead, `internal/recording/fmp4.go` is a small box reader for what MediaMTX writes. The index reads only box headers, `moov` and `moof`, and skips the media data (one read of about 30 KB for a 34 MB segment). A segment cut short keeps its complete fragments, so only one with no complete fragment counts as `corrupt`. The decode check reads payloads with the same reader.
- **Stats and storage (REQ-014-6, REQ-014-7).** The gateway does not mount the recordings volume. Instead, recorder-index writes per-camera summaries to `recording_stats` and the volume's size to `recording_storage`. It writes them on each change and at least once a minute. recorder-index does not migrate: it waits until the gateway has applied `0007_recording`.
- **`bytes_per_day` (REQ-014-6).** This is the storage rate over the last 7 days: the bytes of segments that started in that window, divided by the time since the oldest of them. It is not "the average of the last 7 days that have segments", which undercounts a camera that records part-time and cannot be computed on the first day. The live run caught a first version that floored the elapsed time at one hour: it reported 11.8 GB/day for a camera writing 49 GB/day.
- **Status (REQ-014-6).** `recording` also covers the first 2 minutes after recording should have started (a policy change or a window opening), because the first segment is complete only after 60 s. A camera that cannot record shows `off`.
- **API.** `GET /v1/cameras/{id}/recordings` defaults to the last 24 hours. Intervals are clipped to the requested range. `GET /v1/recording/storage` returns `total_bytes`, `free_bytes`, `updated_at` (all null before recorder-index first reports), `recordings_bytes`, `bytes_per_day`, `days_until_full` and per-camera bytes.
- **Tests.** The tests are as listed in §4, with these differences: `TestNoStreamURLsInLogs` is in `recording/status_test.go`, and there are also `TestComputeStats`, `TestMerge` and the store integration test `TestRecordingStore`. The fixtures are three 2 s segments recorded by MediaMTX v1.22 from a 320×240 test pattern (`internal/recording/testdata`, 76 KB).
- **Compose.** recorder-index runs as root, because MediaMTX writes the volume as root. The README says to run both as one service user in production.
- **Live run (dev stack).**
  - Relay paths carry the record settings, and paths from before SPEC-014 were patched, which replaced MediaMTX's default 1-day deletion.
  - A PUT applied in the same second.
  - A Tuesday 10:17–10:19 window: MediaMTX started recording at 10:17:00 and stopped at 10:19:00 (REQ-014-3). That left two full segments and one of 1.4 s, indexed once stale.
  - A segment copied to a name 20 days old was deleted at start-up, with one `recording.retention` audit record from `system` (REQ-014-5).
  - With MediaMTX paused, the camera showed `stalled` in the API and the UI within 2 min of its last segment, and recording resumed 10 s after unpausing (REQ-014-6).
  - The UI camera list showed Recording, Recording off and Recording stalled, each with an icon.
  - The API answered 409 for a simulated camera and 400 for a schedule without windows, and audited both.
- **Contiguity (REQ-014-8), and two dev-environment effects:**
  - While inference loaded the CPU (6 of 12 cores), the ffmpeg test sources fell behind and caught up at 1.05×, ffmpeg's default `readrate_catchup`. Their media clock ran 5% fast, so consecutive segments overlapped by up to 2.9 s, and MediaMTX restarted the recording when the drift grew ("detected drift between recording duration and absolute time").
  - With inference stopped, consecutive 60 s segments were contiguous to the millisecond (gaps 0.000 s and −0.001 s).
  - During a `docker build`, disk contention made MediaMTX drop recorder frames ("reader is too slow"), and a real 6.7 s gap followed. The recorded-intervals API shows it as two intervals.
  - **Conclusion:** times are the relay's wall clock (as in §5), and overlaps are merged. Production recordings need a disk that nothing else writes heavily to. A source's clock drift is a hardware question for SPEC-011.
