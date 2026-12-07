-- SPEC-001 / SPEC-003 / SPEC-005: core schema.
-- Statements are separated by `--;;` lines and run individually (ADR-007).

CREATE EXTENSION IF NOT EXISTS postgis
--;;
CREATE EXTENSION IF NOT EXISTS timescaledb
--;;
CREATE TABLE IF NOT EXISTS sites (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    timezone   text NOT NULL DEFAULT 'UTC',
    created_at timestamptz NOT NULL DEFAULT now()
)
--;;
CREATE TABLE IF NOT EXISTS buildings (
    id         text PRIMARY KEY,
    site_id    text NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
)
--;;
CREATE TABLE IF NOT EXISTS floors (
    id          text PRIMARY KEY,
    building_id text NOT NULL REFERENCES buildings(id) ON DELETE CASCADE,
    name        text NOT NULL,
    level       int  NOT NULL DEFAULT 0,
    origin_x    double precision NOT NULL DEFAULT 0,
    origin_y    double precision NOT NULL DEFAULT 0,
    width_m     double precision NOT NULL,
    height_m    double precision NOT NULL,
    cell_m      double precision NOT NULL DEFAULT 0.5,
    bounds      geometry(Polygon, 0) NOT NULL,
    walkable    geometry(MultiPolygon, 0),
    walls       geometry(MultiLineString, 0),
    created_at  timestamptz NOT NULL DEFAULT now()
)
--;;
CREATE TABLE IF NOT EXISTS zones (
    id       text PRIMARY KEY,
    floor_id text NOT NULL REFERENCES floors(id) ON DELETE CASCADE,
    name     text NOT NULL,
    kind     text NOT NULL DEFAULT 'other',
    capacity int  NOT NULL DEFAULT 0,
    geom     geometry(Polygon, 0) NOT NULL
)
--;;
CREATE INDEX IF NOT EXISTS zones_floor_idx ON zones (floor_id)
--;;
CREATE TABLE IF NOT EXISTS cameras (
    id                  text PRIMARY KEY,
    site_id             text NOT NULL REFERENCES sites(id),
    floor_id            text NOT NULL REFERENCES floors(id) ON DELETE CASCADE,
    name                text NOT NULL,
    vendor              text NOT NULL DEFAULT '',
    model               text NOT NULL DEFAULT '',
    stream_url          text NOT NULL DEFAULT '',
    status              text NOT NULL DEFAULT 'unknown',
    analytics_fps       real NOT NULL DEFAULT 5,
    pos_x               double precision NOT NULL,
    pos_y               double precision NOT NULL,
    pose                jsonb,
    homography          float8[] NOT NULL,
    image_w             int NOT NULL,
    image_h             int NOT NULL,
    max_range_m         double precision NOT NULL DEFAULT 20,
    fov                 geometry(MultiPolygon, 0),
    calibration         jsonb,
    calibration_error_m double precision,
    simulated           boolean NOT NULL DEFAULT false,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
)
--;;
CREATE INDEX IF NOT EXISTS cameras_floor_idx ON cameras (floor_id)
--;;
CREATE TABLE IF NOT EXISTS analysis_jobs (
    id          text PRIMARY KEY,
    kind        text NOT NULL DEFAULT 'replay',
    site_id     text NOT NULL,
    floor_id    text NOT NULL,
    t_from      timestamptz NOT NULL,
    t_to        timestamptz NOT NULL,
    status      text NOT NULL DEFAULT 'running',
    progress    real NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
)
--;;
CREATE TABLE IF NOT EXISTS occupancy_1s (
    ts       timestamptz NOT NULL,
    floor_id text NOT NULL,
    job_id   text NOT NULL DEFAULT '',
    ix       int  NOT NULL,
    iy       int  NOT NULL,
    count    real NOT NULL,
    vx_sum   real NOT NULL DEFAULT 0,
    vy_sum   real NOT NULL DEFAULT 0
)
--;;
SELECT create_hypertable('occupancy_1s', 'ts', chunk_time_interval => INTERVAL '1 hour', if_not_exists => TRUE)
--;;
CREATE INDEX IF NOT EXISTS occupancy_1s_floor_idx ON occupancy_1s (floor_id, job_id, ts DESC)
--;;
CREATE TABLE IF NOT EXISTS zone_occupancy_1s (
    ts       timestamptz NOT NULL,
    zone_id  text NOT NULL,
    floor_id text NOT NULL,
    job_id   text NOT NULL DEFAULT '',
    count    real NOT NULL
)
--;;
SELECT create_hypertable('zone_occupancy_1s', 'ts', chunk_time_interval => INTERVAL '1 day', if_not_exists => TRUE)
--;;
CREATE INDEX IF NOT EXISTS zone_occupancy_1s_idx ON zone_occupancy_1s (floor_id, job_id, ts DESC)
--;;
CREATE TABLE IF NOT EXISTS floor_frames_1s (
    ts       timestamptz NOT NULL,
    floor_id text NOT NULL,
    job_id   text NOT NULL DEFAULT '',
    total    real NOT NULL
)
--;;
SELECT create_hypertable('floor_frames_1s', 'ts', chunk_time_interval => INTERVAL '1 day', if_not_exists => TRUE)
--;;
CREATE INDEX IF NOT EXISTS floor_frames_1s_idx ON floor_frames_1s (floor_id, job_id, ts DESC)
