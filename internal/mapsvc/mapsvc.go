// Package mapsvc holds the map/camera domain logic (SPEC-003). It is hosted by the
// api-gateway in M0 and becomes map-service / camera-registry in M2 (ADR-003).
package mapsvc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"campusvision/internal/geo"
	"campusvision/internal/store"
)

// ErrInvalid marks client errors (HTTP 400).
var ErrInvalid = errors.New("invalid request")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// validID keeps camera IDs safe in NATS subjects and MediaMTX path names (REQ-009-2).
var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Service is the map service.
type Service struct{ st *store.Store }

// New creates the service.
func New(st *store.Store) *Service { return &Service{st: st} }

// CameraInput creates or updates a camera from a pose, or from an explicit homography + position. REQ-003-4
type CameraInput struct {
	ID           string          `json:"id"`
	SiteID       string          `json:"site_id"`
	FloorID      string          `json:"floor_id"`
	Name         string          `json:"name"`
	Vendor       string          `json:"vendor"`
	Model        string          `json:"model"`
	StreamURL    string          `json:"stream_url"`
	AnalyticsFPS float64         `json:"analytics_fps"`
	MaxRangeM    float64         `json:"max_range_m"`
	Simulated    bool            `json:"simulated"`
	Pose         *geo.CameraPose `json:"pose,omitempty"`
	Homography   *geo.Homography `json:"homography,omitempty"`
	Position     *geo.Point      `json:"position,omitempty"`
	ImageW       int             `json:"image_w,omitempty"`
	ImageH       int             `json:"image_h,omitempty"`
}

// Resolve validates the input and derives homography, position and image size.
func (in *CameraInput) Resolve() (store.CameraRow, error) {
	if strings.TrimSpace(in.ID) == "" || strings.TrimSpace(in.FloorID) == "" {
		return store.CameraRow{}, invalid("id and floor_id are required")
	}
	if !validID.MatchString(in.ID) {
		return store.CameraRow{}, invalid("camera id must be 1-64 of A-Z a-z 0-9 _ - (used in NATS subjects and relay paths)")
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

// UpsertCamera validates, computes the FOV and stores the camera.
func (s *Service) UpsertCamera(ctx context.Context, in CameraInput) (*store.Camera, error) {
	row, err := in.Resolve()
	if err != nil {
		return nil, err
	}
	fov := geo.FieldOfView(row.Homography, row.ImageW, row.ImageH, row.Position, row.MaxRangeM)
	wkt := ""
	if fov != nil {
		wkt = fov.WKT()
	}
	if err := s.st.UpsertCamera(ctx, row, wkt); err != nil {
		return nil, err
	}
	return s.st.GetCamera(ctx, row.ID)
}

// CalibrationResult is returned by the calibration API. REQ-003-5
type CalibrationResult struct {
	Homography geo.Homography `json:"homography"`
	RMSErrorM  float64        `json:"rms_error_m"`
	ErrorsM    []float64      `json:"errors_m"`
	FOVWKT     string         `json:"-"`
}

// ComputeCalibration fits a homography from point pairs and derives the new FOV. Pure function.
func ComputeCalibration(points []geo.Correspondence, imageW, imageH int, pos geo.Point, maxRange float64) (CalibrationResult, error) {
	if len(points) < 4 {
		return CalibrationResult{}, invalid("need at least 4 point pairs, got %d", len(points))
	}
	h, err := geo.FitHomography(points)
	if err != nil {
		return CalibrationResult{}, invalid("%v", err)
	}
	errs, rms := geo.ReprojectionErrors(h, points)
	res := CalibrationResult{Homography: h, RMSErrorM: rms, ErrorsM: errs}
	if fov := geo.FieldOfView(h, imageW, imageH, pos, maxRange); fov != nil {
		res.FOVWKT = fov.WKT()
	}
	return res, nil
}

// Calibrate fits and stores a camera's homography.
func (s *Service) Calibrate(ctx context.Context, cameraID string, points []geo.Correspondence) (*CalibrationResult, error) {
	cam, err := s.st.GetCamera(ctx, cameraID)
	if err != nil {
		return nil, err
	}
	res, err := ComputeCalibration(points, cam.ImageW, cam.ImageH, cam.Position, cam.MaxRangeM)
	if err != nil {
		return nil, err
	}
	if err := s.st.UpdateCalibration(ctx, cameraID, res.Homography, res.RMSErrorM, points, res.FOVWKT); err != nil {
		return nil, err
	}
	return &res, nil
}
