package store

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"campusvision/internal/recording"
)

// CameraHealth is the latest stream health of a camera. REQ-009-5
type CameraHealth struct {
	Status      string     `json:"status"` // online | connecting | offline
	FPS         float64    `json:"fps"`
	BitrateKbps float64    `json:"bitrate_kbps"`
	Codec       string     `json:"codec"`
	Width       int        `json:"width"`
	Height      int        `json:"height"`
	LastFrameAt *time.Time `json:"last_frame_at"`
	Reconnects  int        `json:"reconnects"`
	LastError   string     `json:"last_error"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// HealthReport is one camera's health as written by the vision-worker.
type HealthReport struct {
	CameraID string
	CameraHealth
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// WriteCameraHealth upserts health reports in one round trip. Reports for cameras that no
// longer exist are ignored. REQ-009-5
func (s *Store) WriteCameraHealth(ctx context.Context, reports []HealthReport) error {
	if len(reports) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, r := range reports {
		b.Queue(`INSERT INTO camera_health(camera_id,status,fps,bitrate_kbps,codec,width,height,last_frame_at,reconnects,last_error,updated_at)
			SELECT $1::text,$2::text,$3::real,$4::real,$5::text,$6::int,$7::int,$8::timestamptz,$9::int,$10::text,now()
			WHERE EXISTS (SELECT 1 FROM cameras WHERE id=$1)
			ON CONFLICT (camera_id) DO UPDATE SET status=EXCLUDED.status, fps=EXCLUDED.fps, bitrate_kbps=EXCLUDED.bitrate_kbps,
			  codec=EXCLUDED.codec, width=EXCLUDED.width, height=EXCLUDED.height, last_frame_at=EXCLUDED.last_frame_at,
			  reconnects=EXCLUDED.reconnects, last_error=EXCLUDED.last_error, updated_at=now()`,
			r.CameraID, r.Status, r.FPS, r.BitrateKbps, r.Codec, r.Width, r.Height, r.LastFrameAt, r.Reconnects, r.LastError)
	}
	return s.Pool.SendBatch(ctx, b).Close()
}

// StreamCamera is a camera that is ingested over RTSP, with its recording policy and its
// site's time zone (SPEC-014 REQ-014-3).
type StreamCamera struct {
	ID, FloorID, StreamURL string
	Recording              recording.Policy
	Timezone               string
}

// ListStreamCameras returns every non-simulated camera with a stream URL, except those of
// disabled tenants. REQ-009-2, REQ-009-6, REQ-017-1
func (s *Store) ListStreamCameras(ctx context.Context) ([]StreamCamera, error) {
	rows, err := s.Pool.Query(ctx, `SELECT c.id, c.floor_id, c.stream_url, c.recording_mode, c.recording_schedule,
			c.recording_retention_days, COALESCE(s.timezone, 'UTC')
		FROM cameras c LEFT JOIN sites s ON s.id = c.site_id JOIN tenants t ON t.id = c.tenant_id AND t.disabled_at IS NULL
		WHERE NOT c.simulated AND c.stream_url <> '' ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StreamCamera, error) {
		var c StreamCamera
		var mode string
		var sched []byte
		var days *int
		err := r.Scan(&c.ID, &c.FloorID, &c.StreamURL, &mode, &sched, &days, &c.Timezone)
		c.Recording = policyFrom(mode, sched, days)
		return c, err
	})
}
