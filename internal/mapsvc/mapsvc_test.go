package mapsvc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"campusvision/internal/geo"
	"campusvision/internal/recording"
	"campusvision/internal/store"
)

var pose = geo.CameraPose{X: 1, Y: 39, HeightM: 4, YawDeg: -45, TiltDeg: 25, HFOVDeg: 90, ImageW: 1280, ImageH: 720}

// REQ-003-5: four clicked point pairs reproduce the camera's true mapping.
func TestCalibrationFromPoints(t *testing.T) {
	truth := pose.ImageToGround()
	var pts []geo.Correspondence
	for _, px := range []geo.Point{{X: 200, Y: 650}, {X: 1100, Y: 640}, {X: 900, Y: 420}, {X: 350, Y: 430}} {
		w, _ := truth.Project(px.X, px.Y)
		pts = append(pts, geo.Correspondence{Image: px, World: w})
	}
	res, err := ComputeCalibration(pts, pose.ImageW, pose.ImageH, nil, pose.Position(), 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RMSErrorM > 1e-6 || len(res.ErrorsM) != 4 || res.RawFOV.FOV == "" || res.RawFOV.Visibility != "" {
		t.Fatalf("unexpected result %+v", res)
	}
	if _, err := ComputeCalibration(pts[:3], 1280, 720, nil, pose.Position(), 22, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for 3 points, got %v", err)
	}
}

// REQ-003-4: camera input validation and derivation from a pose.
func TestCameraInputResolve(t *testing.T) {
	p := pose
	in := CameraInput{ID: "cam-1", FloorID: "f", Pose: &p}
	row, err := in.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if row.Position != p.Position() || row.ImageW != 1280 || row.AnalyticsFPS != 5 || row.MaxRangeM != 20 || row.Name != "cam-1" {
		t.Fatalf("defaults not applied: %+v", row)
	}
	for _, bad := range []CameraInput{
		{FloorID: "f", Pose: &p},
		{ID: "cam.1", FloorID: "f", Pose: &p},
		{ID: "cam/1", FloorID: "f", Pose: &p}, // REQ-009-2: would escape the relay's cam/ prefix
		{ID: "cam-1", FloorID: "f"},
	} {
		if _, err := bad.Resolve(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("want ErrInvalid for %+v, got %v", bad, err)
		}
	}
}

// REQ-008-5: credentials in stream_url are rejected without echoing them; only rtsp(s) is accepted.
func TestStreamURLWithUserInfoRejected(t *testing.T) {
	p := pose
	in := CameraInput{ID: "cam-1", FloorID: "f", Pose: &p, StreamURL: "rtsp://admin:hunter2@10.0.0.5/stream1"}
	_, err := in.Resolve()
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("got %v", err)
	}
	for _, bad := range []string{"http://10.0.0.5/x", "rtsp:///nohost", "not a url"} {
		in.StreamURL = bad
		if _, err := in.Resolve(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q accepted", bad)
		}
	}
	in.StreamURL = "rtsp://10.0.0.5:554/Streaming/Channels/102"
	if _, err := in.Resolve(); err != nil {
		t.Fatal(err)
	}
	in.Password = "x"
	if _, err := in.Resolve(); !errors.Is(err, ErrInvalid) {
		t.Fatal("password without username accepted")
	}
}

// REQ-008-5: with no key configured, credentials are refused before anything is stored.
func TestCredentialsWithoutKeyRejected(t *testing.T) {
	p := pose
	svc := New(nil) // no store: must fail before touching it
	_, err := svc.UpsertCamera(context.Background(), CameraInput{ID: "cam-1", FloorID: "f", Pose: &p,
		StreamURL: "rtsp://10.0.0.5/s", Username: "admin", Password: "pw"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "CV_SECRET_KEY") {
		t.Fatalf("got %v", err)
	}
}

// fakeStore records writes; it holds one camera.
type fakeStore struct {
	cam    store.Camera
	walls  []geo.Segment
	writes []string
	fovs   []store.RawFOV // every FOV written
	stale  []string
}

func (f *fakeStore) ListCameras(_ context.Context, floorID string) ([]store.Camera, error) {
	if f.cam.FloorID != floorID {
		return []store.Camera{}, nil
	}
	return []store.Camera{f.cam}, nil
}
func (f *fakeStore) FloorWalls(context.Context, string) ([]geo.Segment, error) { return f.walls, nil }
func (f *fakeStore) SetFOV(_ context.Context, _ string, fov store.RawFOV) error {
	f.writes = append(f.writes, "fov")
	f.fovs = append(f.fovs, fov)
	return nil
}
func (f *fakeStore) StaleFOVCameras(context.Context) ([]string, error) { return f.stale, nil }

func (f *fakeStore) GetCamera(_ context.Context, id string) (*store.Camera, error) {
	if id != f.cam.ID {
		return nil, store.ErrNotFound
	}
	c := f.cam
	return &c, nil
}
func (f *fakeStore) UpsertCamera(_ context.Context, _ store.CameraRow, fov store.RawFOV) error {
	f.writes = append(f.writes, "upsert")
	f.fovs = append(f.fovs, fov)
	return nil
}
func (f *fakeStore) SetCameraSecret(context.Context, string, store.SealedSecret) error {
	f.writes = append(f.writes, "secret")
	return nil
}
func (f *fakeStore) DeleteCameraSecret(context.Context, string) error {
	f.writes = append(f.writes, "delsecret")
	return nil
}
func (f *fakeStore) UpdateCalibration(_ context.Context, _ string, h geo.Homography, _ float64, _ []geo.Correspondence, fov store.RawFOV) error {
	f.writes = append(f.writes, "calibration")
	f.fovs = append(f.fovs, fov)
	f.cam.Homography = h
	return nil
}
func (f *fakeStore) SetROI(_ context.Context, _ string, roi geo.Polygon, fov store.RawFOV) error {
	f.writes = append(f.writes, "roi")
	f.fovs = append(f.fovs, fov)
	f.cam.ROI = roi
	return nil
}
func (f *fakeStore) ClipFOV(context.Context, string, store.RawFOV, geo.Point, float64) (json.RawMessage, error) {
	return json.RawMessage(`{"type":"MultiPolygon","coordinates":[]}`), nil
}
func (f *fakeStore) SetRecordingPolicy(_ context.Context, _ string, p recording.Policy) error {
	f.writes = append(f.writes, "recording")
	f.cam.Recording = &recording.CameraInfo{Policy: p}
	return nil
}

func truePoints() []geo.Correspondence {
	truth := pose.ImageToGround()
	var pts []geo.Correspondence
	for _, px := range []geo.Point{{X: 200, Y: 650}, {X: 1100, Y: 640}, {X: 900, Y: 420}, {X: 350, Y: 430}, {X: 640, Y: 500}} {
		w, _ := truth.Project(px.X, px.Y)
		pts = append(pts, geo.Correspondence{Image: px, World: w})
	}
	return pts
}

// REQ-012-2: a dry run returns the fit and the clipped FOV but writes nothing; a real run stores.
func TestDryRunDoesNotStore(t *testing.T) {
	fs := &fakeStore{cam: store.Camera{ID: "cam-1", FloorID: "f", ImageW: 1280, ImageH: 720, Position: pose.Position(), MaxRangeM: 22}}
	svc := New(fs)
	res, err := svc.Calibrate(context.Background(), "cam-1", truePoints(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.RMSErrorM > 1e-6 || len(res.ErrorsM) != 5 || len(res.FOV) == 0 || len(fs.writes) != 0 {
		t.Fatalf("dry run: %+v, writes %v", res, fs.writes)
	}
	if _, err := svc.Calibrate(context.Background(), "cam-1", truePoints(), false); err != nil || strings.Join(fs.writes, ",") != "calibration" {
		t.Fatalf("real run: err %v, writes %v", err, fs.writes)
	}
	if _, err := svc.Calibrate(context.Background(), "nope", truePoints(), true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown camera: %v", err)
	}
}

// REQ-012-3: ROI validation.
func TestValidateROI(t *testing.T) {
	ok := []geo.Polygon{nil, {{X: 0, Y: 0}, {X: 1280, Y: 0}, {X: 640, Y: 720}}}
	for _, r := range ok {
		if err := ValidateROI(r, 1280, 720); err != nil {
			t.Fatalf("%v rejected: %v", r, err)
		}
	}
	many := make(geo.Polygon, MaxROIVertices+1)
	for i := range many {
		many[i] = geo.Point{X: float64(i), Y: float64(i % 2 * 10)}
	}
	bad := []geo.Polygon{
		{{X: 0, Y: 0}, {X: 10, Y: 10}}, // too few
		many,                           // too many
		{{X: 0, Y: 0}, {X: 1300, Y: 0}, {X: 640, Y: 720}},  // outside the image
		{{X: 0, Y: 0}, {X: 100, Y: 100}, {X: 200, Y: 200}}, // no area
		{{X: -1, Y: 0}, {X: 100, Y: 0}, {X: 100, Y: 100}},  // negative
	}
	for _, r := range bad {
		if err := ValidateROI(r, 1280, 720); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%v accepted (%v)", r, err)
		}
	}
	fs := &fakeStore{cam: store.Camera{ID: "cam-1", FloorID: "f", ImageW: 1280, ImageH: 720, Homography: pose.ImageToGround(), Position: pose.Position(), MaxRangeM: 22}}
	if _, err := New(fs).SetROI(context.Background(), "cam-1", bad[2]); !errors.Is(err, ErrInvalid) || len(fs.writes) != 0 {
		t.Fatalf("invalid ROI stored: %v %v", err, fs.writes)
	}
	if c, err := New(fs).SetROI(context.Background(), "cam-1", ok[1]); err != nil || len(c.ROI) != 3 {
		t.Fatalf("valid ROI: %v %+v", err, c)
	}
}

// REQ-012-2: with one wrong pair among good ones, only removing that pair makes the others fit
// well, although the least-squares fit spreads its error over the good pairs too.
func TestWithoutRMSIsolatesOutlier(t *testing.T) {
	truth := pose.ImageToGround()
	var pts []geo.Correspondence
	for _, px := range []geo.Point{{X: 200, Y: 650}, {X: 1100, Y: 640}, {X: 900, Y: 420}, {X: 350, Y: 430},
		{X: 640, Y: 500}, {X: 500, Y: 300}, {X: 800, Y: 300}, {X: 640, Y: 600}} {
		w, _ := truth.Project(px.X, px.Y)
		pts = append(pts, geo.Correspondence{Image: px, World: w})
	}
	pts[6].World.X += 3 // the outlier: a far, high-leverage point
	res, err := ComputeCalibration(pts, 1280, 720, nil, pose.Position(), 22, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WithoutRMSM) != len(pts) {
		t.Fatalf("without-RMS %v", res.WithoutRMSM)
	}
	for i, r := range res.WithoutRMSM {
		if i == 6 && r > 1e-6 {
			t.Fatalf("without the outlier the others should fit exactly, RMS %.3f", r)
		}
		if i != 6 && r < res.RMSErrorM/2 {
			t.Fatalf("removing good pair %d drops the RMS to %.2f (full %.2f)", i, r, res.RMSErrorM)
		}
	}
	if few, _ := ComputeCalibration(pts[:4], 1280, 720, nil, pose.Position(), 22, nil); few.WithoutRMSM != nil {
		t.Fatal("needs 5 pairs")
	}
}

// REQ-015-2: the FOV sent to the store carries the camera's visibility polygon, so the room
// behind a wall drops out; a camera facing a wall it cannot see past is still saved.
func TestFOVOccluded(t *testing.T) {
	wall := []geo.Segment{{A: geo.Point{X: -50, Y: 10}, B: geo.Point{X: 50, Y: 10}}}
	look := geo.CameraPose{X: 5, Y: 2, HeightM: 4, YawDeg: 90, TiltDeg: 20, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
	fs := &fakeStore{cam: store.Camera{ID: "cam-1", FloorID: "f"}, walls: wall}
	if _, err := New(fs).UpsertCamera(context.Background(), CameraInput{ID: "cam-1", FloorID: "f", Pose: &look, MaxRangeM: 25}); err != nil {
		t.Fatal(err)
	}
	vis := geo.Visibility(look.Position(), wall, 25)
	if len(fs.fovs) != 1 || fs.fovs[0].FOV == "" || fs.fovs[0].Visibility != vis.WKT() {
		t.Fatalf("store got %+v", fs.fovs)
	}
	fov := geo.FieldOfViewROI(look.ImageToGround(), look.ImageW, look.ImageH, nil, look.Position(), 25)
	in, behind := geo.Point{X: 5, Y: 8}, geo.Point{X: 5, Y: 15}
	if !fov.Contains(in) || !fov.Contains(behind) {
		t.Fatal("test geometry: footprint should reach past the wall")
	}
	if !vis.Contains(in) || vis.Contains(behind) {
		t.Fatal("visibility polygon does not stop at the wall")
	}

	// Facing the wall from 0.5 m: everything the camera images is behind it.
	blocked := geo.CameraPose{X: 5, Y: 9.5, HeightM: 4, YawDeg: 90, TiltDeg: 10, HFOVDeg: 60, ImageW: 1280, ImageH: 720}
	raw := RawFOV(blocked.ImageToGround(), blocked.ImageW, blocked.ImageH, nil, blocked.Position(), 25, wall)
	fb := geo.FieldOfViewROI(blocked.ImageToGround(), blocked.ImageW, blocked.ImageH, nil, blocked.Position(), 25)
	vb := geo.Visibility(blocked.Position(), wall, 25)
	if raw.Visibility != vb.WKT() {
		t.Fatal("visibility not passed")
	}
	for x := -20.0; x <= 30; x += 0.5 {
		for y := -20.0; y <= 40; y += 0.5 {
			if p := (geo.Point{X: x, Y: y}); fb.Contains(p) && vb.Contains(p) {
				t.Fatalf("%v visible through the wall", p)
			}
		}
	}
	fs = &fakeStore{cam: store.Camera{ID: "cam-2", FloorID: "f"}, walls: wall}
	if _, err := New(fs).UpsertCamera(context.Background(), CameraInput{ID: "cam-2", FloorID: "f", Pose: &blocked, MaxRangeM: 25}); err != nil || len(fs.writes) != 1 {
		t.Fatalf("blocked camera not saved: %v %v", err, fs.writes)
	}
}

// REQ-015-3: RecomputeFloor and RecomputeStale rewrite FOVs with the floor's walls.
func TestRecomputeFOV(t *testing.T) {
	p := pose
	wall := []geo.Segment{{A: geo.Point{X: 0, Y: 30}, B: geo.Point{X: 20, Y: 30}}}
	cam := store.Camera{ID: "cam-1", FloorID: "f", Homography: p.ImageToGround(), ImageW: p.ImageW, ImageH: p.ImageH,
		Position: p.Position(), MaxRangeM: 20}
	fs := &fakeStore{cam: cam, walls: wall, stale: []string{"cam-1", "gone"}}
	svc := New(fs)
	n, err := svc.RecomputeFloor(context.Background(), "f")
	if err != nil || n != 1 || len(fs.fovs) != 1 || fs.fovs[0].Visibility == "" || fs.fovs[0].FOV == "" {
		t.Fatalf("floor: %d %v %+v", n, err, fs.fovs)
	}
	if n, err := svc.RecomputeFloor(context.Background(), "other"); err != nil || n != 0 {
		t.Fatalf("other floor: %d %v", n, err)
	}
	n, err = svc.RecomputeStale(context.Background())
	if err != nil || n != 1 || len(fs.fovs) != 2 || fs.fovs[1] != fs.fovs[0] {
		t.Fatalf("stale: %d %v %+v", n, err, fs.fovs)
	}
}
