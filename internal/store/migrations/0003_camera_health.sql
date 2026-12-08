-- SPEC-009 REQ-009-5: per-camera stream health, written by the vision-worker every 5 s.
CREATE TABLE IF NOT EXISTS camera_health (
    camera_id     text PRIMARY KEY REFERENCES cameras(id) ON DELETE CASCADE,
    status        text NOT NULL,
    fps           real NOT NULL DEFAULT 0,
    bitrate_kbps  real NOT NULL DEFAULT 0,
    codec         text NOT NULL DEFAULT '',
    width         int  NOT NULL DEFAULT 0,
    height        int  NOT NULL DEFAULT 0,
    last_frame_at timestamptz,
    reconnects    int  NOT NULL DEFAULT 0,
    last_error    text NOT NULL DEFAULT '',
    updated_at    timestamptz NOT NULL DEFAULT now()
)
