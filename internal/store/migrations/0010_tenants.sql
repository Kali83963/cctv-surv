-- SPEC-017 (ADR-021): tenants, a tenant_id on every configuration table, row-level security.
-- Existing rows belong to tenant `demo` (REQ-017-1). The gateway runs as cv_app, which RLS
-- restricts to the tenant in the setting app.tenant_id; the other services bypass RLS (D2).
CREATE TABLE IF NOT EXISTS tenants (
    id          text PRIMARY KEY CHECK (id ~ '^[a-z0-9-]{1,32}$'),
    name        text NOT NULL CHECK (name <> ''),
    timezone    text NOT NULL DEFAULT 'UTC',
    created_at  timestamptz NOT NULL DEFAULT now(),
    disabled_at timestamptz
)
--;;
INSERT INTO tenants(id, name, timezone) VALUES ('demo', 'Demo campus', 'UTC') ON CONFLICT (id) DO NOTHING
--;;
-- REQ-017-4, D2: the roles. NOLOGIN: a deployment that wants separate logins adds LOGIN and a
-- password; by default the gateway's login switches to cv_app with SET ROLE.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cv_app') THEN
        CREATE ROLE cv_app NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cv_system') THEN
        CREATE ROLE cv_system NOLOGIN BYPASSRLS;
    END IF;
END
$$
--;;
-- REQ-017-2: existing rows get tenant demo (a constant default does not rewrite the table or fire
-- row triggers, so the append-only audit log accepts it), then the default is dropped.
ALTER TABLE sites ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE sites ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE buildings ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE buildings ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE floors ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE floors ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE zones ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE zones ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE cameras ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE camera_secrets ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE camera_secrets ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE floor_plans ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE floor_plans ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE analysis_jobs ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE analysis_jobs ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE recordings ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE recordings ALTER COLUMN tenant_id DROP DEFAULT
--;;
ALTER TABLE recording_stats ADD COLUMN IF NOT EXISTS tenant_id text NOT NULL DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE recording_stats ALTER COLUMN tenant_id DROP DEFAULT
--;;
-- Sites take the tenant of the connection unless it is given.
ALTER TABLE sites ALTER COLUMN tenant_id SET DEFAULT NULLIF(current_setting('app.tenant_id', true), '')
--;;
-- The audit log: rows without a tenant are platform events (a failed sign-in names no tenant).
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS tenant_id text DEFAULT 'demo' REFERENCES tenants(id)
--;;
ALTER TABLE audit_log ALTER COLUMN tenant_id SET DEFAULT NULLIF(current_setting('app.tenant_id', true), '')
--;;
CREATE INDEX IF NOT EXISTS audit_log_tenant ON audit_log (tenant_id, ts DESC)
--;;
-- SPEC-013 sessions remember the tenant claim, re-read on refresh (REQ-017-6).
ALTER TABLE auth_sessions ADD COLUMN IF NOT EXISTS tenant text NOT NULL DEFAULT ''
--;;
CREATE INDEX IF NOT EXISTS sites_tenant ON sites (tenant_id)
--;;
CREATE INDEX IF NOT EXISTS buildings_tenant ON buildings (tenant_id)
--;;
CREATE INDEX IF NOT EXISTS floors_tenant ON floors (tenant_id)
--;;
CREATE INDEX IF NOT EXISTS cameras_tenant ON cameras (tenant_id)
--;;
CREATE INDEX IF NOT EXISTS analysis_jobs_tenant ON analysis_jobs (tenant_id)
--;;
CREATE INDEX IF NOT EXISTS recordings_tenant ON recordings (tenant_id)
--;;
-- REQ-017-2: a row's tenant is its parent's. Given none, it takes the parent's; given another,
-- the write is refused. SECURITY DEFINER: the parent is read even when RLS hides it from the
-- caller, so a parent of another tenant is refused here or by the policy, never mistaken for
-- missing. TG_ARGV: parent table, foreign-key column, 'skip' to drop rows whose parent is gone.
CREATE OR REPLACE FUNCTION tenant_from_parent() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    fk text;
    parent_tenant text;
BEGIN
    EXECUTE format('SELECT ($1).%I::text', TG_ARGV[1]) INTO fk USING NEW;
    EXECUTE format('SELECT tenant_id FROM %I WHERE id = $1', TG_ARGV[0]) INTO parent_tenant USING fk;
    IF parent_tenant IS NULL THEN
        IF TG_ARGV[2] = 'skip' THEN
            RETURN NULL;
        END IF;
        RETURN NEW; -- the foreign key or NOT NULL reports it
    END IF;
    IF NEW.tenant_id IS NULL THEN
        NEW.tenant_id := parent_tenant;
    ELSIF NEW.tenant_id <> parent_tenant THEN
        RAISE EXCEPTION 'tenant mismatch: % row and its % parent belong to different tenants', TG_TABLE_NAME, TG_ARGV[0]
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END
$$
--;;
DROP TRIGGER IF EXISTS buildings_tenant ON buildings
--;;
CREATE TRIGGER buildings_tenant BEFORE INSERT OR UPDATE OF site_id, tenant_id ON buildings
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('sites', 'site_id', 'error')
--;;
DROP TRIGGER IF EXISTS floors_tenant ON floors
--;;
CREATE TRIGGER floors_tenant BEFORE INSERT OR UPDATE OF building_id, tenant_id ON floors
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('buildings', 'building_id', 'error')
--;;
DROP TRIGGER IF EXISTS zones_tenant ON zones
--;;
CREATE TRIGGER zones_tenant BEFORE INSERT OR UPDATE OF floor_id, tenant_id ON zones
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('floors', 'floor_id', 'error')
--;;
DROP TRIGGER IF EXISTS cameras_tenant ON cameras
--;;
CREATE TRIGGER cameras_tenant BEFORE INSERT OR UPDATE OF floor_id, tenant_id ON cameras
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('floors', 'floor_id', 'error')
--;;
DROP TRIGGER IF EXISTS camera_secrets_tenant ON camera_secrets
--;;
CREATE TRIGGER camera_secrets_tenant BEFORE INSERT OR UPDATE OF camera_id, tenant_id ON camera_secrets
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('cameras', 'camera_id', 'error')
--;;
DROP TRIGGER IF EXISTS floor_plans_tenant ON floor_plans
--;;
CREATE TRIGGER floor_plans_tenant BEFORE INSERT OR UPDATE OF floor_id, tenant_id ON floor_plans
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('floors', 'floor_id', 'error')
--;;
DROP TRIGGER IF EXISTS analysis_jobs_tenant ON analysis_jobs
--;;
CREATE TRIGGER analysis_jobs_tenant BEFORE INSERT OR UPDATE OF floor_id, tenant_id ON analysis_jobs
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('floors', 'floor_id', 'error')
--;;
DROP TRIGGER IF EXISTS recordings_tenant ON recordings
--;;
CREATE TRIGGER recordings_tenant BEFORE INSERT OR UPDATE OF camera_id, tenant_id ON recordings
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('cameras', 'camera_id', 'skip')
--;;
DROP TRIGGER IF EXISTS recording_stats_tenant ON recording_stats
--;;
CREATE TRIGGER recording_stats_tenant BEFORE INSERT OR UPDATE OF camera_id, tenant_id ON recording_stats
    FOR EACH ROW EXECUTE FUNCTION tenant_from_parent('cameras', 'camera_id', 'skip')
--;;
-- REQ-017-3: RLS, forced, one policy for cv_app. Without the setting no row matches.
ALTER TABLE sites ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE sites FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON sites
--;;
CREATE POLICY tenant_isolation ON sites TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE buildings ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE buildings FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON buildings
--;;
CREATE POLICY tenant_isolation ON buildings TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE floors ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE floors FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON floors
--;;
CREATE POLICY tenant_isolation ON floors TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE zones ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE zones FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON zones
--;;
CREATE POLICY tenant_isolation ON zones TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE cameras ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE cameras FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON cameras
--;;
CREATE POLICY tenant_isolation ON cameras TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE camera_secrets ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE camera_secrets FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON camera_secrets
--;;
CREATE POLICY tenant_isolation ON camera_secrets TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE floor_plans ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE floor_plans FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON floor_plans
--;;
CREATE POLICY tenant_isolation ON floor_plans TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE analysis_jobs ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE analysis_jobs FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON analysis_jobs
--;;
CREATE POLICY tenant_isolation ON analysis_jobs TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE recordings ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE recordings FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON recordings
--;;
CREATE POLICY tenant_isolation ON recordings TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE recording_stats ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE recording_stats FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON recording_stats
--;;
CREATE POLICY tenant_isolation ON recording_stats TO cv_app USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE audit_log FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON audit_log
--;;
CREATE POLICY tenant_isolation ON audit_log FOR SELECT TO cv_app USING (tenant_id = current_setting('app.tenant_id', true))
--;;
ALTER TABLE tenants ENABLE ROW LEVEL SECURITY
--;;
ALTER TABLE tenants FORCE ROW LEVEL SECURITY
--;;
DROP POLICY IF EXISTS tenant_isolation ON tenants
--;;
CREATE POLICY tenant_isolation ON tenants FOR SELECT TO cv_app USING (id = current_setting('app.tenant_id', true))
--;;
-- Privileges of cv_app: configuration read and write; analytics, audit log and its own tenant
-- read only; no sessions (the gateway keeps those on its system connection).
GRANT USAGE ON SCHEMA public TO cv_app
--;;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO cv_app
--;;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO cv_app
--;;
REVOKE ALL ON auth_sessions, schema_migrations FROM cv_app
--;;
REVOKE INSERT, UPDATE, DELETE ON audit_log, tenants, recording_storage, occupancy_1s, zone_occupancy_1s, floor_frames_1s,
    occupancy_1m, zone_occupancy_1m, floor_frames_1m FROM cv_app
--;;
-- Continuous aggregates: granting the view also grants its materialization hypertable.
GRANT SELECT ON occupancy_1m, zone_occupancy_1m, floor_frames_1m TO cv_app
--;;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO cv_app
--;;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO cv_app
