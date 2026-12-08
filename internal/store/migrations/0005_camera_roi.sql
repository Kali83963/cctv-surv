-- SPEC-012 REQ-012-3: region of interest in calibrated image pixels, a JSON array of {x, y}.
-- NULL means the whole image. Cleared when the camera's image size changes.
ALTER TABLE cameras ADD COLUMN IF NOT EXISTS roi jsonb
