package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"campusvision/internal/recording"
)

// ---- policy (SPEC-014 REQ-014-2) ----

// SetRecordingPolicy stores a camera's recording policy. RetentionDays 0 stores NULL (default).
func (s *Store) SetRecordingPolicy(ctx context.Context, camID string, p recording.Policy) error {
	sched, err := json.Marshal(nonNilWindows(p.Schedule))
	if err != nil {
		return err
	}
	var days *int
	if p.RetentionDays > 0 {
		days = &p.RetentionDays
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE cameras SET recording_mode=$2, recording_schedule=$3, recording_retention_days=$4,
		recording_updated_at=now() WHERE id=$1`, camID, string(p.Mode), sched, days)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func nonNilWindows(w []recording.Window) []recording.Window {
	if w == nil {
		return []recording.Window{}
	}
	return w
}

func policyFrom(mode string, sched []byte, days *int) recording.Policy {
	p := recording.Policy{Mode: recording.Mode(mode)}
	_ = json.Unmarshal(sched, &p.Schedule)
	if len(p.Schedule) == 0 {
		p.Schedule = nil
	}
	if days != nil {
		p.RetentionDays = *days
	}
	return p
}

// RecordingPolicies returns every camera's recording policy by camera ID. REQ-014-5
func (s *Store) RecordingPolicies(ctx context.Context) (map[string]recording.Policy, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, recording_mode, recording_schedule, recording_retention_days FROM cameras`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]recording.Policy{}
	for rows.Next() {
		var id, mode string
		var sched []byte
		var days *int
		if err := rows.Scan(&id, &mode, &sched, &days); err != nil {
			return nil, err
		}
		out[id] = policyFrom(mode, sched, days)
	}
	return out, rows.Err()
}

// ---- segment index (REQ-014-4) ----

// ListSegments returns every indexed segment.
func (s *Store) ListSegments(ctx context.Context) ([]recording.Segment, error) {
	rows, err := s.Pool.Query(ctx, `SELECT camera_id, path, t_start, t_end, bytes, mtime, corrupt FROM recordings ORDER BY t_start`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanSegment)
}

func scanSegment(r pgx.CollectableRow) (recording.Segment, error) {
	var g recording.Segment
	err := r.Scan(&g.CameraID, &g.Path, &g.TStart, &g.TEnd, &g.Bytes, &g.ModTime, &g.Corrupt)
	return g, err
}

// UpsertSegment writes a segment's row.
func (s *Store) UpsertSegment(ctx context.Context, g recording.Segment) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO recordings(path, camera_id, t_start, t_end, bytes, mtime, corrupt, indexed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,now())
		ON CONFLICT (path) DO UPDATE SET camera_id=EXCLUDED.camera_id, t_start=EXCLUDED.t_start, t_end=EXCLUDED.t_end,
		  bytes=EXCLUDED.bytes, mtime=EXCLUDED.mtime, corrupt=EXCLUDED.corrupt, indexed_at=now()`,
		g.Path, g.CameraID, g.TStart, g.TEnd, g.Bytes, g.ModTime, g.Corrupt)
	return err
}

// DeleteSegments removes segment rows.
func (s *Store) DeleteSegments(ctx context.Context, paths []string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM recordings WHERE path = ANY($1)`, paths)
	return err
}

// CameraSegments returns a camera's segments overlapping [from, to), oldest first. REQ-014-7
func (s *Store) CameraSegments(ctx context.Context, camID string, from, to time.Time) ([]recording.Segment, error) {
	// A segment lasts about a minute, so one starting up to a day before from can still overlap.
	rows, err := s.Pool.Query(ctx, `SELECT camera_id, path, t_start, t_end, bytes, mtime, corrupt FROM recordings
		WHERE camera_id=$1 AND t_start < $3 AND t_start > $2::timestamptz - interval '1 day' AND t_end > $2
		ORDER BY t_start`, camID, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanSegment)
}

// ---- stats and storage (REQ-014-6, REQ-014-7) ----

// WriteStats replaces the per-camera recording summaries.
func (s *Store) WriteStats(ctx context.Context, stats []recording.Stats) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		ids := make([]string, len(stats))
		for i, st := range stats {
			ids[i] = st.CameraID
			if _, err := tx.Exec(ctx, `INSERT INTO recording_stats(camera_id, last_segment_end, last_corrupt, oldest_segment_start,
					bytes, bytes_per_day, updated_at) VALUES ($1,$2,$3,$4,$5,$6,now())
				ON CONFLICT (camera_id) DO UPDATE SET last_segment_end=EXCLUDED.last_segment_end, last_corrupt=EXCLUDED.last_corrupt,
				  oldest_segment_start=EXCLUDED.oldest_segment_start, bytes=EXCLUDED.bytes, bytes_per_day=EXCLUDED.bytes_per_day,
				  updated_at=now()`,
				st.CameraID, st.LastSegmentEnd, st.LastCorrupt, st.OldestSegmentStart, st.Bytes, st.BytesPerDay); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM recording_stats WHERE NOT (camera_id = ANY($1))`, ids)
		return err
	})
}

// WriteStorage records the recordings volume's size.
func (s *Store) WriteStorage(ctx context.Context, st recording.Storage) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO recording_storage(id, total_bytes, free_bytes, updated_at) VALUES (1,$1,$2,$3)
		ON CONFLICT (id) DO UPDATE SET total_bytes=EXCLUDED.total_bytes, free_bytes=EXCLUDED.free_bytes, updated_at=EXCLUDED.updated_at`,
		int64(st.TotalBytes), int64(st.FreeBytes), st.UpdatedAt)
	return err
}

// RecordingStorage returns the volume's size (nil before recorder-index first reports) and every
// camera's summary.
func (s *Store) RecordingStorage(ctx context.Context) (*recording.Storage, []recording.Stats, error) {
	var st recording.Storage
	var total, free int64
	err := s.Pool.QueryRow(ctx, `SELECT total_bytes, free_bytes, updated_at FROM recording_storage WHERE id=1`).
		Scan(&total, &free, &st.UpdatedAt)
	var stp *recording.Storage
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, nil, err
	default:
		st.TotalBytes, st.FreeBytes = uint64(total), uint64(free)
		stp = &st
	}
	rows, err := s.Pool.Query(ctx, `SELECT camera_id, last_segment_end, last_corrupt, oldest_segment_start, bytes, bytes_per_day
		FROM recording_stats ORDER BY camera_id`)
	if err != nil {
		return nil, nil, err
	}
	stats, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (recording.Stats, error) {
		var x recording.Stats
		err := r.Scan(&x.CameraID, &x.LastSegmentEnd, &x.LastCorrupt, &x.OldestSegmentStart, &x.Bytes, &x.BytesPerDay)
		return x, err
	})
	return stp, stats, err
}

// AuditRetention writes the audit record of a retention run, as the system. REQ-014-5
func (s *Store) AuditRetention(ctx context.Context, details map[string]any) error {
	d, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return s.WriteAudit(ctx, AuditRecord{ActorSub: "system", ActorName: "recorder-index", Action: "recording.retention",
		Resource: "recordings", Outcome: OutcomeOK, Details: d})
}

// HasMigration reports whether a migration has been applied (recorder-index waits for the
// gateway to migrate rather than migrating concurrently).
func (s *Store) HasMigration(ctx context.Context, version string) (bool, error) {
	var table bool
	if err := s.Pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&table); err != nil || !table {
		return false, err
	}
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version=$1)`, version).Scan(&ok)
	return ok, err
}
