-- SPEC-013 REQ-013-2: browser sessions held by the gateway (ADR-017). Only the SHA-256 of the
-- session cookie is stored; the refresh and ID tokens are sealed with AES-256-GCM, bound to the cookie.
CREATE TABLE IF NOT EXISTS auth_sessions (
    id_hash           bytea PRIMARY KEY,
    subject           text NOT NULL,
    username          text NOT NULL DEFAULT '',
    name              text NOT NULL DEFAULT '',
    roles             text[] NOT NULL DEFAULT '{}',
    scope             text[] NOT NULL DEFAULT '{}',
    sealed            bytea NOT NULL,
    seal_nonce        bytea NOT NULL,
    access_expires_at timestamptz NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    last_seen_at      timestamptz NOT NULL DEFAULT now()
)
--;;
CREATE INDEX IF NOT EXISTS auth_sessions_last_seen ON auth_sessions (last_seen_at)
--;;
-- SPEC-013 REQ-013-7: append-only audit log. Retention drops whole chunks (set at gateway start
-- from AUDIT_RETENTION_DAYS); drop_chunks does not fire row triggers.
CREATE TABLE IF NOT EXISTS audit_log (
    ts         timestamptz NOT NULL DEFAULT now(),
    id         bigint GENERATED ALWAYS AS IDENTITY,
    actor_sub  text NOT NULL,
    actor_name text NOT NULL DEFAULT '',
    action     text NOT NULL,
    resource   text NOT NULL DEFAULT '',
    outcome    text NOT NULL CHECK (outcome IN ('ok', 'denied', 'error')),
    client_ip  text NOT NULL DEFAULT '',
    details    jsonb NOT NULL DEFAULT '{}'
)
--;;
SELECT create_hypertable('audit_log', 'ts', chunk_time_interval => INTERVAL '7 days', if_not_exists => TRUE)
--;;
CREATE INDEX IF NOT EXISTS audit_log_actor ON audit_log (actor_sub, ts DESC)
--;;
CREATE INDEX IF NOT EXISTS audit_log_action ON audit_log (action, ts DESC)
--;;
CREATE OR REPLACE FUNCTION audit_log_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only (SPEC-013 REQ-013-7)';
END
$$
--;;
DROP TRIGGER IF EXISTS audit_log_no_change ON audit_log
--;;
CREATE TRIGGER audit_log_no_change BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_append_only()
