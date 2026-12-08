package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"campusvision/internal/recording"
	"campusvision/internal/store"
)

// addRealCamera adds a non-simulated camera with a stream to the fake campus.
func (g *gw) addRealCamera(id, floor string) {
	g.st.mu.Lock()
	defer g.st.mu.Unlock()
	g.st.cameras[id] = store.Camera{ID: id, FloorID: floor, StreamURL: "rtsp://10.0.0.20/s",
		Recording: &recording.CameraInfo{Policy: recording.Policy{Mode: recording.Off}, Timezone: "UTC", CanRecord: true}}
}

// REQ-014-2: config:write and scope are required; invalid input is 400; a simulated camera
// cannot record (409); every attempt is audited as camera.recording; the response carries the
// resolved policy and status (REQ-014-6).
func TestRecordingPolicyAPI(t *testing.T) {
	g := newGateway(t)
	g.addRealCamera("cam-real", "lib-g")
	g.addRealCamera("cam-south", "hall-1")
	admin := g.token("admin", "*")

	w := g.do(admin, "PUT", "/v1/cameras/cam-real/recording", `{"mode":"continuous"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("continuous: %d %s", w.Code, w.Body.String())
	}
	var cam store.Camera
	if err := json.Unmarshal(w.Body.Bytes(), &cam); err != nil {
		t.Fatal(err)
	}
	if cam.Recording == nil || cam.Recording.Mode != recording.Continuous || cam.Recording.RetentionDays != 14 ||
		cam.Recording.Status != recording.StatusRecording {
		t.Fatalf("recording block %+v", cam.Recording)
	}
	rec := g.audit.last()
	if rec.Action != "camera.recording" || rec.Resource != "camera:cam-real" || rec.Outcome != "ok" ||
		!strings.Contains(string(rec.Details), `"mode":"continuous"`) {
		t.Fatalf("audit %+v %s", rec, rec.Details)
	}

	steps := []struct {
		tok, path, body, outcome string
		status                   int
	}{
		{admin, "/v1/cameras/cam-real/recording", `{"mode":"scheduled","schedule":[{"days":["mon"],"from":"22:00","to":"06:00"}],"retention_days":30}`, "ok", 200},
		{admin, "/v1/cameras/cam-real/recording", `{"mode":"scheduled"}`, "error", 400},
		{admin, "/v1/cameras/cam-real/recording", `{"mode":"continuous","retention_days":400}`, "error", 400},
		{admin, "/v1/cameras/cam-real/recording", `{"mode":"continuous","extra":1}`, "", 400}, // not decoded: not audited
		{admin, "/v1/cameras/cam-lib/recording", `{"mode":"continuous"}`, "error", 409},       // simulated
		{admin, "/v1/cameras/cam-lib/recording", `{"mode":"off"}`, "ok", 200},
		{g.token("admin", "site:south"), "/v1/cameras/cam-real/recording", `{"mode":"off"}`, "denied", 404},
		{admin, "/v1/cameras/nope/recording", `{"mode":"off"}`, "denied", 404},
	}
	for i, s := range steps {
		before := len(g.audit.recs)
		w := g.do(s.tok, "PUT", s.path, s.body)
		if w.Code != s.status {
			t.Errorf("step %d: %d %s", i, w.Code, w.Body.String())
		}
		if s.outcome == "" {
			if len(g.audit.recs) != before {
				t.Errorf("step %d audited", i)
			}
			continue
		}
		if len(g.audit.recs) != before+1 {
			t.Errorf("step %d: %d audit records", i, len(g.audit.recs)-before)
			continue
		}
		if r := g.audit.last(); r.Action != "camera.recording" || r.Outcome != s.outcome {
			t.Errorf("step %d: audit %+v", i, r)
		}
	}
	if w := g.do(g.token("operator", "*"), "PUT", "/v1/cameras/cam-real/recording", `{"mode":"off"}`); w.Code != http.StatusForbidden {
		t.Errorf("operator: %d", w.Code)
	}
	c, _ := g.st.GetCamera(t.Context(), "cam-real")
	if c.Recording.Mode != recording.Scheduled || c.Recording.RetentionDays != 30 {
		t.Fatalf("stored policy %+v", c.Recording.Policy)
	}
}

// REQ-014-7: recorded intervals merge segments across gaps under 2 s, skip corrupt segments,
// are clipped to the range, and need video:view and scope.
func TestRecordedIntervals(t *testing.T) {
	g := newGateway(t)
	g.addRealCamera("cam-real", "lib-g")
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	seg := func(startS, endS int, corrupt bool) recording.Segment {
		return recording.Segment{CameraID: "cam-real", TStart: t0.Add(time.Duration(startS) * time.Second),
			TEnd: t0.Add(time.Duration(endS) * time.Second), Corrupt: corrupt}
	}
	g.st.segs = []recording.Segment{
		seg(0, 60, false), seg(60, 120, false), seg(121, 180, false), // contiguous, then a 1 s gap: one interval
		seg(300, 360, false),                      // after a 2 min gap: a new interval
		seg(360, 360, true), seg(420, 480, false), // corrupt segment skipped; 60 s gap: new interval
	}
	path := "/v1/cameras/cam-real/recordings?from=" + t0.Add(30*time.Second).Format(time.RFC3339) + "&to=" + t0.Add(time.Hour).Format(time.RFC3339)
	w := g.do(g.token("security", "*"), "GET", path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var res struct {
		Intervals []recording.Interval `json:"intervals"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	iv := func(a, b int) recording.Interval {
		return recording.Interval{Start: t0.Add(time.Duration(a) * time.Second), End: t0.Add(time.Duration(b) * time.Second)}
	}
	want := []recording.Interval{iv(30, 180), iv(300, 360), iv(420, 480)}
	if len(res.Intervals) != len(want) {
		t.Fatalf("intervals %+v", res.Intervals)
	}
	for i := range want {
		if !res.Intervals[i].Start.Equal(want[i].Start) || !res.Intervals[i].End.Equal(want[i].End) {
			t.Fatalf("interval %d: %+v, want %+v", i, res.Intervals[i], want[i])
		}
	}
	if w := g.do(g.token("security", "site:south"), "GET", path, ""); w.Code != http.StatusNotFound {
		t.Errorf("out of scope: %d", w.Code)
	}
	if w := g.do(g.token("operator", "*"), "GET", path, ""); w.Code != http.StatusForbidden {
		t.Errorf("operator: %d", w.Code)
	}
	if w := g.do(g.token("security", "*"), "GET", "/v1/cameras/cam-real/recordings?from=yesterday", ""); w.Code != http.StatusBadRequest {
		t.Errorf("bad from: %d", w.Code)
	}
}

// REQ-014-7: storage needs config:write and scope *; it sums cameras and projects days to full.
func TestStorageNeedsGlobalAdmin(t *testing.T) {
	g := newGateway(t)
	if w := g.do(g.token("admin", "site:north"), "GET", "/v1/recording/storage", ""); w.Code != http.StatusForbidden {
		t.Fatalf("scoped admin: %d", w.Code)
	}
	w := g.do(g.token("admin", "*"), "GET", "/v1/recording/storage", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total_bytes":null`) {
		t.Fatalf("before the first report: %d %s", w.Code, w.Body.String())
	}
	g.st.storage = &recording.Storage{TotalBytes: 1000e9, FreeBytes: 220e9, UpdatedAt: time.Now()}
	g.st.stats = []recording.Stats{{CameraID: "a", Bytes: 50e9, BytesPerDay: 11e9}, {CameraID: "b", Bytes: 30e9, BytesPerDay: 11e9}}
	w = g.do(g.token("admin", "*"), "GET", "/v1/recording/storage", "")
	var rep storageReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.UsedBytes != 80e9 || rep.BytesPerDay != 22e9 || rep.DaysToFull == nil || *rep.DaysToFull != 10 || len(rep.Cameras) != 2 {
		t.Fatalf("report %s", w.Body.String())
	}
}
