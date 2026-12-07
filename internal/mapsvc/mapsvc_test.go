package mapsvc

import (
	"context"
	"errors"
	"strings"
	"testing"

	"campusvision/internal/geo"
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
	res, err := ComputeCalibration(pts, pose.ImageW, pose.ImageH, pose.Position(), 22)
	if err != nil {
		t.Fatal(err)
	}
	if res.RMSErrorM > 1e-6 || len(res.ErrorsM) != 4 || res.FOVWKT == "" {
		t.Fatalf("unexpected result %+v", res)
	}
	if _, err := ComputeCalibration(pts[:3], 1280, 720, pose.Position(), 22); !errors.Is(err, ErrInvalid) {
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
