-- SPEC-005 REQ-005-4: 1-minute continuous aggregates (real-time mode) and retention.
-- Each statement runs outside a transaction (ADR-007).

CREATE MATERIALIZED VIEW IF NOT EXISTS occupancy_1m WITH (timescaledb.continuous) AS
SELECT time_bucket(INTERVAL '1 minute', ts) AS bucket,
       floor_id, job_id, ix, iy,
       sum(count)  AS count_sum,
       sum(vx_sum) AS vx_sum,
       sum(vy_sum) AS vy_sum
FROM occupancy_1s
GROUP BY bucket, floor_id, job_id, ix, iy
WITH NO DATA
--;;
ALTER MATERIALIZED VIEW occupancy_1m SET (timescaledb.materialized_only = false)
--;;
SELECT add_continuous_aggregate_policy('occupancy_1m',
    start_offset => INTERVAL '2 days', end_offset => INTERVAL '1 minute',
    schedule_interval => INTERVAL '1 minute', if_not_exists => TRUE)
--;;
CREATE MATERIALIZED VIEW IF NOT EXISTS zone_occupancy_1m WITH (timescaledb.continuous) AS
SELECT time_bucket(INTERVAL '1 minute', ts) AS bucket,
       zone_id, floor_id, job_id,
       sum(count) AS count_sum,
       count(*)   AS samples
FROM zone_occupancy_1s
GROUP BY bucket, zone_id, floor_id, job_id
WITH NO DATA
--;;
ALTER MATERIALIZED VIEW zone_occupancy_1m SET (timescaledb.materialized_only = false)
--;;
SELECT add_continuous_aggregate_policy('zone_occupancy_1m',
    start_offset => INTERVAL '2 days', end_offset => INTERVAL '1 minute',
    schedule_interval => INTERVAL '1 minute', if_not_exists => TRUE)
--;;
CREATE MATERIALIZED VIEW IF NOT EXISTS floor_frames_1m WITH (timescaledb.continuous) AS
SELECT time_bucket(INTERVAL '1 minute', ts) AS bucket,
       floor_id, job_id,
       sum(total) AS total_sum,
       count(*)   AS frames
FROM floor_frames_1s
GROUP BY bucket, floor_id, job_id
WITH NO DATA
--;;
ALTER MATERIALIZED VIEW floor_frames_1m SET (timescaledb.materialized_only = false)
--;;
SELECT add_continuous_aggregate_policy('floor_frames_1m',
    start_offset => INTERVAL '2 days', end_offset => INTERVAL '1 minute',
    schedule_interval => INTERVAL '1 minute', if_not_exists => TRUE)
--;;
-- Raw 1 s tiers are kept 7 days (plan §9.4). Rollups are kept.
SELECT add_retention_policy('occupancy_1s', INTERVAL '7 days', if_not_exists => TRUE)
--;;
SELECT add_retention_policy('zone_occupancy_1s', INTERVAL '7 days', if_not_exists => TRUE)
--;;
SELECT add_retention_policy('floor_frames_1s', INTERVAL '7 days', if_not_exists => TRUE)
