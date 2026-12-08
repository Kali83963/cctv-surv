-- SPEC-015 REQ-015-3: the rules a stored FOV was computed with. 1: image footprint, range and
-- floor bounds; 2: also clipped by the floor's walls. The api-gateway recomputes older versions.
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS fov_version int NOT NULL DEFAULT 1
