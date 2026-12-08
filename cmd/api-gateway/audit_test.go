package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"campusvision/internal/geo"
)

// REQ-013-7: a snapshot is withheld (503) when its audit record cannot be written, and is
// recorded with the viewer's identity when it can.
func TestSnapshotFailsClosedWithoutAudit(t *testing.T) {
	g := newGateway(t)
	sec := g.token("security", "*")
	w := g.do(sec, "GET", "/v1/cameras/cam-lib/snapshot", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body.String())
	}
	rec := g.audit.last()
	if rec.Action != "video.snapshot" || rec.Resource != "camera:cam-lib" || rec.Outcome != "ok" ||
		rec.ActorSub != "sub-security" || rec.ActorName != "security" || rec.ClientIP != "198.51.100.7" {
		t.Fatalf("audit %+v", rec)
	}
	g.audit.err = errors.New("database down")
	w = g.do(sec, "GET", "/v1/cameras/cam-lib/snapshot", "")
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") == "image/jpeg" || w.Body.Len() > 200 {
		t.Fatalf("snapshot without audit: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}

// REQ-013-7: configuration changes are recorded after the change, without credentials; dry
// runs change nothing and are not recorded; refused requests are recorded as denied.
func TestConfigChangesAudited(t *testing.T) {
	g := newGateway(t)
	admin := g.token("admin", "*")
	pose := `"pose":{"x":2,"y":3,"height_m":4,"yaw_deg":30,"tilt_deg":25,"hfov_deg":90,"image_w":640,"image_h":360}`
	p := testPose()
	h := p.ImageToGround()
	var pts []string
	for _, px := range []geo.Point{{X: 50, Y: 350}, {X: 600, Y: 340}, {X: 500, Y: 220}, {X: 120, Y: 230}, {X: 320, Y: 300}} {
		wpt, _ := h.Project(px.X, px.Y)
		pts = append(pts, fmt.Sprintf(`{"image":{"x":%g,"y":%g},"world":{"x":%g,"y":%g}}`, px.X, px.Y, wpt.X, wpt.Y))
	}
	calib := `{"points":[` + strings.Join(pts, ",") + `]}`
	steps := []struct {
		method, path, body, action, outcome string
		status                              int
	}{
		{"POST", "/v1/cameras", `{"id":"cam-new","floor_id":"lib-g",` + pose + `}`, "camera.upsert", "ok", 200},
		{"POST", "/v1/cameras", `{"id":"cam-new","floor_id":"lib-g","stream_url":"rtsp://10.0.0.9/s","username":"root","password":"hunter2-secret",` + pose + `}`, "camera.upsert", "error", 400},
		{"POST", "/v1/cameras/cam-new/calibration", calib, "camera.calibration", "ok", 200},
		{"PUT", "/v1/cameras/cam-new/roi", `{"polygon":[{"x":0,"y":200},{"x":639,"y":200},{"x":639,"y":359},{"x":0,"y":359}]}`, "camera.roi", "ok", 200},
		{"POST", "/v1/onvif/probe", `{"address":"http://admin:pw-secret@not a host","username":"u","password":"pw-secret"}`, "onvif.probe", "error", 400},
	}
	for _, s := range steps {
		before := len(g.audit.recs)
		w := g.do(admin, s.method, s.path, s.body)
		if w.Code != s.status {
			t.Fatalf("%s %s: %d %s", s.method, s.path, w.Code, w.Body.String())
		}
		rec := g.audit.last()
		if len(g.audit.recs) != before+1 || rec.Action != s.action || rec.Outcome != s.outcome || rec.ActorSub != "sub-admin" {
			t.Fatalf("%s %s: audit %+v", s.method, s.path, rec)
		}
	}
	// The secret-key-less service refuses credentials (400), but the attempt says only "set".
	for _, rec := range g.audit.recs {
		if strings.Contains(string(rec.Details), "secret") || strings.Contains(rec.Resource, "secret") {
			t.Fatalf("credential in audit: %+v", rec)
		}
	}
	if !strings.Contains(string(g.audit.recs[1].Details), `"credentials":"set"`) {
		t.Fatalf("credential change not described: %s", g.audit.recs[1].Details)
	}
	before := len(g.audit.recs)
	if w := g.do(admin, "POST", "/v1/cameras/cam-new/calibration?dry_run=true", calib); w.Code != 200 || len(g.audit.recs) != before {
		t.Fatalf("dry run: %d, audited %v", w.Code, len(g.audit.recs) != before)
	}
	if w := g.do(g.token("viewer", "*"), "POST", "/v1/cameras/cam-new/calibration", calib); w.Code != http.StatusForbidden ||
		g.audit.last().Action != "access.denied" || g.audit.last().Outcome != "denied" {
		t.Fatalf("viewer calibration: %d %+v", w.Code, g.audit.last())
	}
}
