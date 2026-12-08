// Package mapsvc holds the map/camera domain logic (SPEC-003). It is hosted by the
// api-gateway in M0 and becomes map-service / camera-registry in M2 (ADR-003).
package mapsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"campusvision/internal/geo"
	"campusvision/internal/recording"
	"campusvision/internal/secrets"
	"campusvision/internal/store"
)

// ErrInvalid marks client errors (HTTP 400).
var ErrInvalid = errors.New("invalid request")

// ErrConflict marks requests the camera's state does not allow (HTTP 409).
var ErrConflict = errors.New("conflict")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// validID keeps camera IDs safe in NATS subjects and MediaMTX path names (REQ-009-2).
var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Store is the persistence the service needs; *store.Store implements it.
type Store interface {
	GetCamera(ctx context.Context, id string) (*store.Camera, error)
	ListCameras(ctx context.Context, floorID string) ([]store.Camera, error)
	UpsertCamera(ctx context.Context, c store.CameraRow, fov store.RawFOV) error
	SetCameraSecret(ctx context.Context, cameraID string, s store.SealedSecret) error
	DeleteCameraSecret(ctx context.Context, cameraID string) error
	UpdateCalibration(ctx context.Context, camID string, h geo.Homography, rms float64, points []geo.Correspondence, fov store.RawFOV) error
	SetROI(ctx context.Context, camID string, roi geo.Polygon, fov store.RawFOV) error
	ClipFOV(ctx context.Context, floorID string, fov store.RawFOV, pos geo.Point, maxRange float64) (json.RawMessage, error)
	SetRecordingPolicy(ctx context.Context, camID string, p recording.Policy) error
	FloorWalls(ctx context.Context, floorID string) ([]geo.Segment, error)
	SetFOV(ctx context.Context, camID string, fov store.RawFOV) error
	StaleFOVCameras(ctx context.Context) ([]string, error)
}

// Service is the map service.
type Service struct {
	st  Store
	box *secrets.Box // nil: camera credentials are refused (ADR-011)
}

// New creates the service.
func New(st Store) *Service { return &Service{st: st} }

// WithSecrets enables storing camera credentials with box.
func (s *Service) WithSecrets(box *secrets.Box) *Service { s.box = box; return s }

// CameraInput creates or updates a camera from a pose, or from an explicit homography + position. REQ-003-4
type CameraInput struct {
	ID           string  `json:"id"`
	SiteID       string  `json:"site_id"`
	FloorID      string  `json:"floor_id"`
	Name         string  `json:"name"`
	Vendor       string  `json:"vendor"`
	Model        string  `json:"model"`
	StreamURL    string  `json:"stream_url"`
	AnalyticsFPS float64 `json:"analytics_fps"`
	MaxRangeM    float64 `json:"max_range_m"`
	Simulated    bool    `json:"simulated"`
	// Credentials for the camera's RTSP stream; write-only, sealed at rest (REQ-008-5).
	// Empty username keeps any stored credentials; ClearCredentials removes them.
	Username         string          `json:"username,omitempty"`
	Password         string          `json:"password,omitempty"`
	ClearCredentials bool            `json:"clear_credentials,omitempty"`
	Pose             *geo.CameraPose `json:"pose,omitempty"`
	Homography       *geo.Homography `json:"homography,omitempty"`
	Position         *geo.Point      `json:"position,omitempty"`
	ImageW           int             `json:"image_w,omitempty"`
	ImageH           int             `json:"image_h,omitempty"`
}

// Resolve validates the input and derives homography, position and image size.
func (in *CameraInput) Resolve() (store.CameraRow, error) {
	if strings.TrimSpace(in.ID) == "" || strings.TrimSpace(in.FloorID) == "" {
		return store.CameraRow{}, invalid("id and floor_id are required")
	}
	if !validID.MatchString(in.ID) {
		return store.CameraRow{}, invalid("camera id must be 1-64 of A-Z a-z 0-9 _ - (used in NATS subjects and relay paths)")
	}
	if err := ValidateStreamURL(in.StreamURL); err != nil {
		return store.CameraRow{}, err
	}
	if in.Username == "" && in.Password != "" {
		return store.CameraRow{}, invalid("password given without username")
	}
	row := store.CameraRow{
		ID: in.ID, SiteID: in.SiteID, FloorID: in.FloorID, Name: in.Name, Vendor: in.Vendor, Model: in.Model,
		StreamURL: in.StreamURL, AnalyticsFPS: in.AnalyticsFPS, MaxRangeM: in.MaxRangeM, Simulated: in.Simulated, Pose: in.Pose,
	}
	if row.Name == "" {
		row.Name = in.ID
	}
	if row.AnalyticsFPS <= 0 {
		row.AnalyticsFPS = 5
	}
	if row.MaxRangeM <= 0 {
		row.MaxRangeM = 20
	}
	switch {
	case in.Pose != nil:
		p := *in.Pose
		if p.ImageW <= 0 || p.ImageH <= 0 || p.HFOVDeg <= 0 || p.HFOVDeg >= 180 || p.HeightM <= 0 {
			return row, invalid("pose needs image_w, image_h, 0<hfov_deg<180 and height_m>0")
		}
		row.Homography, row.Position, row.ImageW, row.ImageH = p.ImageToGround(), p.Position(), p.ImageW, p.ImageH
	case in.Homography != nil && in.Position != nil && in.ImageW > 0 && in.ImageH > 0:
		row.Homography, row.Position, row.ImageW, row.ImageH = *in.Homography, *in.Position, in.ImageW, in.ImageH
	default:
		return row, invalid("provide either pose, or homography + position + image_w + image_h")
	}
	return row, nil
}

// ValidateStreamURL accepts an empty URL or an rtsp(s) URL without user info. REQ-008-5
func ValidateStreamURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "rtsp" && u.Scheme != "rtsps") {
		return invalid("stream_url must be an rtsp:// or rtsps:// URL")
	}
	if u.User != nil {
		// The error never repeats the URL: it holds a credential.
		return invalid("stream_url must not contain credentials; send username and password fields instead")
	}
	return nil
}

// UpsertCamera validates, computes the FOV and stores the camera and its sealed credentials.
func (s *Service) UpsertCamera(ctx context.Context, in CameraInput) (*store.Camera, error) {
	row, err := in.Resolve()
	if err != nil {
		return nil, err
	}
	var sealed *store.SealedSecret
	if in.Username != "" {
		ct, nonce, err := s.box.Seal(row.ID, secrets.Credentials{Username: in.Username, Password: in.Password})
		if errors.Is(err, secrets.ErrNoKey) {
			return nil, invalid("%v", err) // refuse rather than store plaintext (ADR-011)
		}
		if err != nil {
			return nil, err
		}
		sealed = &store.SealedSecret{Ciphertext: ct, Nonce: nonce}
	}
	// The store keeps the ROI when the image size is unchanged (REQ-012-3); the FOV must use it too.
	var roi geo.Polygon
	if old, err := s.st.GetCamera(ctx, row.ID); err == nil && old.ImageW == row.ImageW && old.ImageH == row.ImageH {
		roi = old.ROI
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	walls, err := s.walls(ctx, row.FloorID)
	if err != nil {
		return nil, err
	}
	fov := RawFOV(row.Homography, row.ImageW, row.ImageH, roi, row.Position, row.MaxRangeM, walls)
	if err := s.st.UpsertCamera(ctx, row, fov); err != nil {
		return nil, err
	}
	switch {
	case sealed != nil:
		if err := s.st.SetCameraSecret(ctx, row.ID, *sealed); err != nil {
			return nil, err
		}
	case in.ClearCredentials:
		if err := s.st.DeleteCameraSecret(ctx, row.ID); err != nil {
			return nil, err
		}
	}
	return s.st.GetCamera(ctx, row.ID)
}

// CalibrationResult is returned by the calibration API. REQ-003-5, REQ-012-2
type CalibrationResult struct {
	Homography geo.Homography `json:"homography"`
	RMSErrorM  float64        `json:"rms_error_m"`
	ErrorsM    []float64      `json:"errors_m"`
	// WithoutRMSM[i] is the RMS of the other pairs under a fit that excludes pair i (null for
	// fewer than 5 pairs; -1 when the others are degenerate). Removing a wrong pair makes the
	// rest fit well, so it identifies the culprit even when the full least-squares fit spreads
	// its error over good pairs. REQ-012-2
	WithoutRMSM []float64       `json:"without_rms_m"`
	FOV         json.RawMessage `json:"fov"` // clipped like the stored FOV
	DryRun      bool            `json:"dry_run"`
	RawFOV      store.RawFOV    `json:"-"`
}

// RawFOV is a camera's unclipped FOV over the ROI (nil: the whole image) and, when the floor has
// walls, its visibility polygon within maxRange; the store intersects them and clips to the range
// disc and the floor bounds. REQ-015-2
func RawFOV(h geo.Homography, imageW, imageH int, roi geo.Polygon, pos geo.Point, maxRange float64, walls []geo.Segment) store.RawFOV {
	var out store.RawFOV
	fov := geo.FieldOfViewROI(h, imageW, imageH, roi, pos, maxRange)
	if fov == nil {
		return out
	}
	out.FOV = fov.WKT()
	if len(walls) > 0 {
		out.Visibility = geo.Visibility(pos, walls, maxRange).WKT()
	}
	return out
}

// walls returns a floor's walls (none for an unknown floor: the store then refuses the camera).
func (s *Service) walls(ctx context.Context, floorID string) ([]geo.Segment, error) {
	w, err := s.st.FloorWalls(ctx, floorID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return w, err
}

// ComputeCalibration fits a homography from point pairs and derives the new FOV over the ROI
// (nil: the whole image), occluded by walls. Pure function.
func ComputeCalibration(points []geo.Correspondence, imageW, imageH int, roi geo.Polygon, pos geo.Point, maxRange float64, walls []geo.Segment) (CalibrationResult, error) {
	if len(points) < 4 {
		return CalibrationResult{}, invalid("need at least 4 point pairs, got %d", len(points))
	}
	h, err := geo.FitHomography(points)
	if err != nil {
		return CalibrationResult{}, invalid("%v", err)
	}
	errs, rms := geo.ReprojectionErrors(h, points)
	res := CalibrationResult{Homography: h, RMSErrorM: rms, ErrorsM: errs, WithoutRMSM: withoutEach(points),
		RawFOV: RawFOV(h, imageW, imageH, roi, pos, maxRange, walls)}
	return res, nil
}

// withoutEach returns, for each pair, the RMS of the other pairs fitted without it (5+ pairs).
func withoutEach(points []geo.Correspondence) []float64 {
	if len(points) < 5 {
		return nil
	}
	out := make([]float64, len(points))
	others := make([]geo.Correspondence, 0, len(points)-1)
	for i := range points {
		others = append(append(others[:0], points[:i]...), points[i+1:]...)
		h, err := geo.FitHomography(others)
		if err != nil {
			out[i] = -1
			continue
		}
		_, out[i] = geo.ReprojectionErrors(h, others)
	}
	return out
}

// Calibrate fits a camera's homography and, unless dryRun, stores it. REQ-003-5, REQ-012-2
func (s *Service) Calibrate(ctx context.Context, cameraID string, points []geo.Correspondence, dryRun bool) (*CalibrationResult, error) {
	cam, err := s.st.GetCamera(ctx, cameraID)
	if err != nil {
		return nil, err
	}
	walls, err := s.walls(ctx, cam.FloorID)
	if err != nil {
		return nil, err
	}
	res, err := ComputeCalibration(points, cam.ImageW, cam.ImageH, cam.ROI, cam.Position, cam.MaxRangeM, walls)
	if err != nil {
		return nil, err
	}
	if res.FOV, err = s.st.ClipFOV(ctx, cam.FloorID, res.RawFOV, cam.Position, cam.MaxRangeM); err != nil {
		return nil, err
	}
	res.DryRun = dryRun
	if dryRun {
		return &res, nil
	}
	if err := s.st.UpdateCalibration(ctx, cameraID, res.Homography, res.RMSErrorM, points, res.RawFOV); err != nil {
		return nil, err
	}
	return &res, nil
}

// MaxROIVertices bounds an ROI polygon. REQ-012-3
const MaxROIVertices = 64

// ValidateROI accepts an empty ROI (whole image) or 3–64 vertices inside the image with
// non-zero area. REQ-012-3
func ValidateROI(roi geo.Polygon, imageW, imageH int) error {
	if len(roi) == 0 {
		return nil
	}
	if len(roi) < 3 || len(roi) > MaxROIVertices {
		return invalid("roi needs 3 to %d vertices, got %d", MaxROIVertices, len(roi))
	}
	for i, p := range roi {
		if p.X < 0 || p.Y < 0 || p.X > float64(imageW) || p.Y > float64(imageH) {
			return invalid("roi vertex %d (%.0f, %.0f) is outside the %dx%d image", i, p.X, p.Y, imageW, imageH)
		}
	}
	if roi.Area() < 1 {
		return invalid("roi has no area")
	}
	return nil
}

// SetROI validates and stores a camera's region of interest and recomputes its FOV. REQ-012-3
func (s *Service) SetROI(ctx context.Context, cameraID string, roi geo.Polygon) (*store.Camera, error) {
	cam, err := s.st.GetCamera(ctx, cameraID)
	if err != nil {
		return nil, err
	}
	if err := ValidateROI(roi, cam.ImageW, cam.ImageH); err != nil {
		return nil, err
	}
	walls, err := s.walls(ctx, cam.FloorID)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetROI(ctx, cameraID, roi, RawFOV(cam.Homography, cam.ImageW, cam.ImageH, roi, cam.Position, cam.MaxRangeM, walls)); err != nil {
		return nil, err
	}
	return s.st.GetCamera(ctx, cameraID)
}

// recompute stores a camera's FOV under the current rules (walls, version). REQ-015-3
func (s *Service) recompute(ctx context.Context, c *store.Camera, walls []geo.Segment) error {
	return s.st.SetFOV(ctx, c.ID, RawFOV(c.Homography, c.ImageW, c.ImageH, c.ROI, c.Position, c.MaxRangeM, walls))
}

// RecomputeFloor recomputes the FOVs of a floor's cameras after its walls changed, and returns
// how many. Each bumps the camera's updated_at, so the vision-worker reloads. REQ-015-3
func (s *Service) RecomputeFloor(ctx context.Context, floorID string) (int, error) {
	walls, err := s.walls(ctx, floorID)
	if err != nil {
		return 0, err
	}
	cams, err := s.st.ListCameras(ctx, floorID)
	if err != nil {
		return 0, err
	}
	for i := range cams {
		if err := s.recompute(ctx, &cams[i], walls); err != nil {
			return i, fmt.Errorf("camera %s: %w", cams[i].ID, err)
		}
	}
	return len(cams), nil
}

// RecomputeStale recomputes every camera whose FOV predates the current rules (fov_version),
// and returns how many. The api-gateway calls it at start-up. REQ-015-3
func (s *Service) RecomputeStale(ctx context.Context) (int, error) {
	ids, err := s.st.StaleFOVCameras(ctx)
	if err != nil {
		return 0, err
	}
	walls := map[string][]geo.Segment{}
	n := 0
	for _, id := range ids {
		c, err := s.st.GetCamera(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue // deleted meanwhile
		}
		if err != nil {
			return n, err
		}
		w, ok := walls[c.FloorID]
		if !ok {
			if w, err = s.walls(ctx, c.FloorID); err != nil {
				return n, err
			}
			walls[c.FloorID] = w
		}
		if err := s.recompute(ctx, c, w); err != nil {
			return n, fmt.Errorf("camera %s: %w", id, err)
		}
		n++
	}
	return n, nil
}

// SetRecordingPolicy validates and stores a camera's recording policy. Only a real camera with
// a stream can record: any other mode than off is a conflict for the others. REQ-014-2
func (s *Service) SetRecordingPolicy(ctx context.Context, cameraID string, p recording.Policy) (*store.Camera, error) {
	cam, err := s.st.GetCamera(ctx, cameraID)
	if err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, invalid("%v", strings.TrimPrefix(err.Error(), recording.ErrInvalidPolicy.Error()+": "))
	}
	if p.Mode != recording.Off && (cam.Simulated || cam.StreamURL == "") {
		return nil, fmt.Errorf("%w: only a real camera with a stream can record", ErrConflict)
	}
	if err := s.st.SetRecordingPolicy(ctx, cameraID, p); err != nil {
		return nil, err
	}
	return s.st.GetCamera(ctx, cameraID)
}
