package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// SealedSecret is an encrypted camera credential (ADR-011). The store never sees plaintext.
type SealedSecret struct {
	Ciphertext, Nonce []byte
}

// SetCameraSecret stores sealed credentials for a camera. REQ-008-5
func (s *Store) SetCameraSecret(ctx context.Context, cameraID string, sec SealedSecret) error {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO camera_secrets(camera_id, ciphertext, nonce, updated_at)
		SELECT $1::text, $2::bytea, $3::bytea, now() WHERE EXISTS (SELECT 1 FROM cameras WHERE id=$1)
		ON CONFLICT (camera_id) DO UPDATE SET ciphertext=EXCLUDED.ciphertext, nonce=EXCLUDED.nonce, updated_at=now()`,
		cameraID, sec.Ciphertext, sec.Nonce)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteCameraSecret removes a camera's credentials.
func (s *Store) DeleteCameraSecret(ctx context.Context, cameraID string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM camera_secrets WHERE camera_id=$1`, cameraID)
	return err
}

// CameraSecrets returns all sealed credentials by camera ID (for relay sync).
func (s *Store) CameraSecrets(ctx context.Context) (map[string]SealedSecret, error) {
	rows, err := s.Pool.Query(ctx, `SELECT camera_id, ciphertext, nonce FROM camera_secrets`)
	if err != nil {
		return nil, err
	}
	out := map[string]SealedSecret{}
	var id string
	var sec SealedSecret
	_, err = pgx.ForEachRow(rows, []any{&id, &sec.Ciphertext, &sec.Nonce}, func() error {
		out[id] = SealedSecret{Ciphertext: append([]byte(nil), sec.Ciphertext...), Nonce: append([]byte(nil), sec.Nonce...)}
		return nil
	})
	return out, err
}
