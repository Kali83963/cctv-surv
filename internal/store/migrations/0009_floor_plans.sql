-- SPEC-016 REQ-016-6: floors carry a geometry version (optimistic concurrency) and the time of
-- their last change, which ConfigVersion includes (REQ-016-8).
ALTER TABLE floors ADD COLUMN IF NOT EXISTS version int NOT NULL DEFAULT 1
--;;
ALTER TABLE floors ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now()
--;;
-- SPEC-016 REQ-016-2, REQ-016-3: one raster plan per floor, metadata stripped, with the transform
-- from its pixels to floor metres (null until georeferenced).
CREATE TABLE IF NOT EXISTS floor_plans (
    floor_id     text PRIMARY KEY REFERENCES floors(id) ON DELETE CASCADE,
    content_type text NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg')),
    width_px     int NOT NULL CHECK (width_px > 0),
    height_px    int NOT NULL CHECK (height_px > 0),
    data         bytea NOT NULL,
    etag         text NOT NULL,
    transform    float8[] CHECK (transform IS NULL OR cardinality(transform) = 6),
    kind         text,
    points       jsonb,
    rms_error_m  float8,
    uploaded_by  text NOT NULL DEFAULT '',
    uploaded_at  timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
)
