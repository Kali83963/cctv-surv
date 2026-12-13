package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// OccupancyRow is one non-empty cell-second (REQ-005-3).
type OccupancyRow struct {
	TS             time.Time
	FloorID, JobID string
	IX, IY         int
	Count, VX, VY  float64
}

// ZoneRow is one zone-second.
type ZoneRow struct {
	TS                     time.Time
	ZoneID, FloorID, JobID string
	Count                  float64
}

// FrameRow is one floor-second.
type FrameRow struct {
	TS             time.Time
	FloorID, JobID string
	Total          float64
}

// WriteBatch COPYs rows into the 1 s hypertables.
func (s *Store) WriteBatch(ctx context.Context, occ []OccupancyRow, zones []ZoneRow, frames []FrameRow) error {
	if len(occ) > 0 {
		if _, err := s.Pool.CopyFrom(ctx, pgx.Identifier{"occupancy_1s"},
			[]string{"ts", "floor_id", "job_id", "ix", "iy", "count", "vx_sum", "vy_sum"},
			pgx.CopyFromSlice(len(occ), func(i int) ([]any, error) {
				r := occ[i]
				return []any{r.TS, r.FloorID, r.JobID, int32(r.IX), int32(r.IY), float32(r.Count), float32(r.VX), float32(r.VY)}, nil
			})); err != nil {
			return fmt.Errorf("copy occupancy_1s: %w", err)
		}
	}
	if len(zones) > 0 {
		if _, err := s.Pool.CopyFrom(ctx, pgx.Identifier{"zone_occupancy_1s"},
			[]string{"ts", "zone_id", "floor_id", "job_id", "count"},
			pgx.CopyFromSlice(len(zones), func(i int) ([]any, error) {
				r := zones[i]
				return []any{r.TS, r.ZoneID, r.FloorID, r.JobID, float32(r.Count)}, nil
			})); err != nil {
			return fmt.Errorf("copy zone_occupancy_1s: %w", err)
		}
	}
	if len(frames) > 0 {
		if _, err := s.Pool.CopyFrom(ctx, pgx.Identifier{"floor_frames_1s"},
			[]string{"ts", "floor_id", "job_id", "total"},
			pgx.CopyFromSlice(len(frames), func(i int) ([]any, error) {
				r := frames[i]
				return []any{r.TS, r.FloorID, r.JobID, float32(r.Total)}, nil
			})); err != nil {
			return fmt.Errorf("copy floor_frames_1s: %w", err)
		}
	}
	return nil
}

// RefreshRollups materialises the 1 m continuous aggregates over [from, to] (REQ-005-4).
// The CALL must not run in a transaction block, so it is sent without parameters
// (pgx simple protocol); the timestamps are formatted by us, not user input.
func (s *Store) RefreshRollups(ctx context.Context, from, to time.Time) error {
	from = from.UTC().Truncate(time.Minute)
	to = to.UTC().Truncate(time.Minute).Add(2 * time.Minute)
	var errs []error
	for _, view := range []string{"occupancy_1m", "zone_occupancy_1m", "floor_frames_1m"} {
		q := fmt.Sprintf(`CALL refresh_continuous_aggregate('%s', '%s'::timestamptz, '%s'::timestamptz)`,
			view, from.Format(time.RFC3339), to.Format(time.RFC3339))
		if _, err := s.Pool.Exec(ctx, q); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", view, err))
		}
	}
	return errors.Join(errs...)
}

// RollupThreshold: ranges longer than this are served from the 1 m tier (REQ-005-6).
const RollupThreshold = 6 * time.Hour

// HeatCell is one heatmap cell.
type HeatCell struct {
	IX    int     `json:"ix"`
	IY    int     `json:"iy"`
	Value float64 `json:"value"`
	VX    float64 `json:"vx,omitempty"`
	VY    float64 `json:"vy,omitempty"`
}

// Heatmap is the response of the heatmap API.
type Heatmap struct {
	FloorID string     `json:"floor_id"`
	Metric  string     `json:"metric"`
	Unit    string     `json:"unit"`
	From    time.Time  `json:"from"`
	To      time.Time  `json:"to"`
	JobID   string     `json:"job_id"`
	Tier    string     `json:"tier"`
	Frames  int64      `json:"frames"`
	CellM   float64    `json:"cell_m"`
	Max     float64    `json:"max"`
	Cells   []HeatCell `json:"cells"`
}

// GetHeatmap aggregates cell occupancy over [from, to). The floor must be visible in the same
// query: the analytics tables have no tenant, the floors table does (SPEC-017 D4, REQ-017-5).
// occupancy = mean people per cell; dwell = person-seconds; flow = mean velocity.
func (s *Store) GetHeatmap(ctx context.Context, floorID, jobID, metric string, from, to time.Time, cellM float64) (*Heatmap, error) {
	hm := &Heatmap{FloorID: floorID, Metric: metric, From: from, To: to, JobID: jobID, CellM: cellM, Tier: "1s", Cells: []HeatCell{}}
	occQ := `SELECT ix, iy, sum(count)::float8, sum(vx_sum)::float8, sum(vy_sum)::float8 FROM occupancy_1s
		WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND ts >= $3 AND ts < $4 GROUP BY ix, iy`
	frQ := `SELECT count(*) FROM floor_frames_1s WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND ts >= $3 AND ts < $4`
	if to.Sub(from) > RollupThreshold {
		hm.Tier = "1m"
		occQ = `SELECT ix, iy, sum(count_sum)::float8, sum(vx_sum)::float8, sum(vy_sum)::float8 FROM occupancy_1m
			WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND bucket >= $3 AND bucket < $4 GROUP BY ix, iy`
		frQ = `SELECT COALESCE(sum(frames),0)::bigint FROM floor_frames_1m WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND bucket >= $3 AND bucket < $4`
	}
	if err := s.Pool.QueryRow(ctx, frQ, floorID, jobID, from, to).Scan(&hm.Frames); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, occQ, floorID, jobID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c HeatCell
		var sum, vx, vy float64
		if err := rows.Scan(&c.IX, &c.IY, &sum, &vx, &vy); err != nil {
			return nil, err
		}
		switch metric {
		case "dwell":
			c.Value = sum
		case "flow":
			if sum > 0 {
				c.VX, c.VY = vx/sum, vy/sum
			}
			c.Value = sum
		default:
			if hm.Frames > 0 {
				c.Value = sum / float64(hm.Frames)
			}
		}
		if c.Value > hm.Max {
			hm.Max = c.Value
		}
		hm.Cells = append(hm.Cells, c)
	}
	switch metric {
	case "dwell", "flow":
		hm.Unit = "person-seconds"
	default:
		hm.Metric, hm.Unit = "occupancy", "people (mean)"
	}
	return hm, rows.Err()
}

// SeriesPoint is a time-series sample.
type SeriesPoint struct {
	T     time.Time `json:"t"`
	Value float64   `json:"value"`
}

// TimeSeries is the response of the time-series API (REQ-005-7).
type TimeSeries struct {
	FloorID string                   `json:"floor_id"`
	StepS   int                      `json:"step_s"`
	Tier    string                   `json:"tier"`
	Total   []SeriesPoint            `json:"total"`
	Zones   map[string][]SeriesPoint `json:"zones"`
}

// GetTimeSeries returns average total and per-zone occupancy per bucket, for a visible floor
// only (REQ-017-5).
func (s *Store) GetTimeSeries(ctx context.Context, floorID, jobID string, from, to time.Time, stepS int) (*TimeSeries, error) {
	ts := &TimeSeries{FloorID: floorID, StepS: stepS, Tier: "1s", Total: []SeriesPoint{}, Zones: map[string][]SeriesPoint{}}
	totQ := `SELECT time_bucket(make_interval(secs => $5), ts) AS b, avg(total)::float8 FROM floor_frames_1s
		WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND ts >= $3 AND ts < $4 GROUP BY b ORDER BY b`
	zQ := `SELECT time_bucket(make_interval(secs => $5), ts) AS b, zone_id, avg(count)::float8 FROM zone_occupancy_1s
		WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND ts >= $3 AND ts < $4 GROUP BY b, zone_id ORDER BY b`
	if to.Sub(from) > RollupThreshold {
		ts.Tier = "1m"
		if stepS < 60 {
			stepS, ts.StepS = 60, 60
		}
		totQ = `SELECT time_bucket(make_interval(secs => $5), bucket) AS b, (sum(total_sum)/NULLIF(sum(frames),0))::float8
			FROM floor_frames_1m WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b ORDER BY b`
		zQ = `SELECT time_bucket(make_interval(secs => $5), bucket) AS b, zone_id, (sum(count_sum)/NULLIF(sum(samples),0))::float8
			FROM zone_occupancy_1m WHERE floor_id=$1 AND EXISTS (SELECT 1 FROM floors fo WHERE fo.id=$1) AND job_id=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b, zone_id ORDER BY b`
	}
	step := float64(stepS)
	rows, err := s.Pool.Query(ctx, totQ, floorID, jobID, from, to, step)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p SeriesPoint
		var v *float64
		if err := rows.Scan(&p.T, &v); err != nil {
			rows.Close()
			return nil, err
		}
		if v != nil {
			p.Value = *v
		}
		ts.Total = append(ts.Total, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.Pool.Query(ctx, zQ, floorID, jobID, from, to, step)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p SeriesPoint
		var zone string
		var v *float64
		if err := rows.Scan(&p.T, &zone, &v); err != nil {
			return nil, err
		}
		if v != nil {
			p.Value = *v
		}
		ts.Zones[zone] = append(ts.Zones[zone], p)
	}
	return ts, rows.Err()
}

// Job is an analysis job (REQ-005-8).
type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	SiteID     string     `json:"site_id"`
	FloorID    string     `json:"floor_id"`
	From       time.Time  `json:"from"`
	To         time.Time  `json:"to"`
	Status     string     `json:"status"`
	Progress   float64    `json:"progress"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// CreateJob records a new running job.
func (s *Store) CreateJob(ctx context.Context, j Job) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO analysis_jobs(id,kind,site_id,floor_id,t_from,t_to,status,progress)
		VALUES ($1,$2,$3,$4,$5,$6,'running',0)`, j.ID, j.Kind, j.SiteID, j.FloorID, j.From, j.To)
	return err
}

// SetJobProgress updates progress (0..1) and optionally the status.
func (s *Store) SetJobProgress(ctx context.Context, id string, progress float64, status string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE analysis_jobs SET progress=$2, status=COALESCE(NULLIF($3,''), status),
		finished_at = CASE WHEN $3 IN ('done','failed') THEN now() ELSE finished_at END WHERE id=$1`,
		id, float32(progress), status)
	return err
}

// ListJobs returns recent jobs.
func (s *Store) ListJobs(ctx context.Context) ([]Job, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, kind, site_id, floor_id, t_from, t_to, status, progress, created_at, finished_at
		FROM analysis_jobs ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		var j Job
		var p float32
		if err := rows.Scan(&j.ID, &j.Kind, &j.SiteID, &j.FloorID, &j.From, &j.To, &j.Status, &p, &j.CreatedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		j.Progress = float64(p)
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
