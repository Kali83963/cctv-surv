-- SPEC-008 REQ-008-5, ADR-011: camera credentials, AES-256-GCM sealed (camera id as AAD). Never plaintext.
CREATE TABLE IF NOT EXISTS camera_secrets (
    camera_id  text PRIMARY KEY REFERENCES cameras(id) ON DELETE CASCADE,
    ciphertext bytea NOT NULL,
    nonce      bytea NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
)
