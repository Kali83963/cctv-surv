package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"time"

	"github.com/nats-io/nats.go"

	"campusvision/internal/events"
	"campusvision/internal/geo"
	"campusvision/internal/render"
	"campusvision/internal/store"
)

// snapshotTimeout bounds a relay snapshot: one key-frame interval plus decoding (ADR-016).
const snapshotTimeout = 10 * time.Second

// requester is the part of *nats.Conn a snapshot needs.
type requester interface {
	RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}

// snapshotError carries the HTTP status for a failed snapshot.
type snapshotError struct {
	status int
	msg    string
}

func (e *snapshotError) Error() string { return e.msg }

// snapshot is one JPEG frame with its metadata.
type snapshot struct {
	jpeg       []byte
	sourceSize string
	capturedAt string
}

// fetchSnapshot asks the worker ingesting the camera for a frame at w×h. REQ-012-1
func fetchSnapshot(ctx context.Context, nc requester, cameraID string, w, h int) (*snapshot, error) {
	body, _ := json.Marshal(events.SnapshotRequest{W: w, H: h})
	ctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	defer cancel()
	reply, err := nc.RequestMsgWithContext(ctx, &nats.Msg{Subject: events.SnapshotSubject(cameraID), Data: body})
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, &snapshotError{http.StatusServiceUnavailable, "no vision-worker is ingesting this camera"}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout):
		return nil, &snapshotError{http.StatusGatewayTimeout, "no picture from the camera within 10 s"}
	case err != nil:
		return nil, err
	}
	if code := reply.Header.Get(events.HeaderSnapshotError); code != "" {
		msg := reply.Header.Get(events.HeaderSnapshotMessage)
		switch code {
		case events.SnapshotErrUnavailable:
			return nil, &snapshotError{http.StatusServiceUnavailable, msg}
		case events.SnapshotErrTimeout:
			return nil, &snapshotError{http.StatusGatewayTimeout, msg}
		default:
			return nil, &snapshotError{http.StatusBadGateway, msg}
		}
	}
	return &snapshot{jpeg: reply.Data, sourceSize: reply.Header.Get(events.HeaderSourceSize), capturedAt: reply.Header.Get(events.HeaderCapturedAt)}, nil
}

// syntheticSnapshot renders a simulated camera's view of its floor (ADR-016 D2).
func syntheticSnapshot(fl *store.Floor, pose geo.CameraPose) ([]byte, error) {
	sc := render.Scene{Origin: geo.Point{X: fl.OriginX, Y: fl.OriginY}, WidthM: fl.WidthM, HeightM: fl.HeightM}
	var walls struct {
		Coordinates [][][2]float64 `json:"coordinates"`
	}
	if len(fl.Walls) > 0 && json.Unmarshal(fl.Walls, &walls) == nil {
		for _, line := range walls.Coordinates {
			for i := 0; i+1 < len(line); i++ {
				sc.Walls = append(sc.Walls, [2]geo.Point{{X: line[i][0], Y: line[i][1]}, {X: line[i+1][0], Y: line[i+1][1]}})
			}
		}
	}
	for _, z := range fl.Zones {
		if p := z.Polygon(); len(p) >= 3 {
			sc.Zones = append(sc.Zones, p)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, render.Snapshot(pose, sc), &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// REQ-012-1: GET /v1/cameras/{id}/snapshot. Snapshots are never stored or logged.
func (a *API) snapshot(w http.ResponseWriter, r *http.Request) {
	cam, err := a.st.GetCamera(r.Context(), r.PathValue("id"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	var snap *snapshot
	switch {
	case cam.Simulated && cam.Pose != nil:
		fl, err := a.st.GetFloor(r.Context(), cam.FloorID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		pose := *cam.Pose
		pose.ImageW, pose.ImageH = cam.ImageW, cam.ImageH
		data, err := syntheticSnapshot(fl, pose)
		if err != nil {
			respond(w, nil, err)
			return
		}
		snap = &snapshot{jpeg: data, sourceSize: fmt.Sprintf("%dx%d", cam.ImageW, cam.ImageH), capturedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		w.Header().Set("X-Synthetic", "true")
	case cam.Simulated || cam.StreamURL == "":
		writeJSON(w, http.StatusConflict, map[string]string{"error": "camera has no stream (or is simulated without a pose)"})
		return
	case a.snap == nil:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "snapshots need NATS"})
		return
	default:
		snap, err = fetchSnapshot(r.Context(), a.snap, cam.ID, cam.ImageW, cam.ImageH)
		var se *snapshotError
		if errors.As(err, &se) {
			writeJSON(w, se.status, map[string]string{"error": se.msg})
			return
		}
		if err != nil {
			respond(w, nil, err)
			return
		}
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Source-Size", snap.sourceSize)
	w.Header().Set("X-Captured-At", snap.capturedAt)
	_, _ = w.Write(snap.jpeg)
}
