-- SPEC-014 REQ-014-2: per-camera recording policy. Off by default (ADR-018 D6).
-- recording_retention_days NULL follows RECORDING_RETENTION_DAYS.
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS recording_mode text NOT NULL DEFAULT 'off'
    CHECK (recording_mode IN ('off', 'continuous', 'scheduled'))
--;;
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS recording_schedule jsonb NOT NULL DEFAULT '[]'
--;;
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS recording_retention_days int
    CHECK (recording_retention_days BETWEEN 1 AND 365)
--;;
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS recording_updated_at timestamptz
--;;
-- SPEC-014 REQ-014-4: one row per completed segment file, written by recorder-index. The files
-- are the source of truth: a rescan rebuilds this table. path is relative to the recordings volume.
CREATE TABLE IF NOT EXISTS recordings (
    path       text PRIMARY KEY,
    camera_id  text NOT NULL,
    t_start    timestamptz NOT NULL,
    t_end      timestamptz NOT NULL,
    bytes      bigint NOT NULL,
    mtime      timestamptz NOT NULL,
    corrupt    boolean NOT NULL DEFAULT false,
    indexed_at timestamptz NOT NULL DEFAULT now(),
    CHECK (t_end >= t_start)
)
--;;
CREATE INDEX IF NOT EXISTS recordings_camera_time ON recordings (camera_id, t_start)
--;;
-- SPEC-014 REQ-014-6: per-camera summary, recomputed by recorder-index after each change.
CREATE TABLE IF NOT EXISTS recording_stats (
    camera_id            text PRIMARY KEY,
    last_segment_end     timestamptz,
    last_corrupt         boolean NOT NULL DEFAULT false,
    oldest_segment_start timestamptz,
    bytes                bigint NOT NULL DEFAULT 0,
    bytes_per_day        bigint NOT NULL DEFAULT 0,
    updated_at           timestamptz NOT NULL DEFAULT now()
)
--;;
-- SPEC-014 REQ-014-7: the recordings volume's size, as last seen by recorder-index.
CREATE TABLE IF NOT EXISTS recording_storage (
    id          int PRIMARY KEY CHECK (id = 1),
    total_bytes bigint NOT NULL,
    free_bytes  bigint NOT NULL,
    updated_at  timestamptz NOT NULL
)
