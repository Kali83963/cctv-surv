package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"campusvision/internal/auth"
	"campusvision/internal/auth/authtest"
	"campusvision/internal/geo"
	"campusvision/internal/mapsvc"
	"campusvision/internal/recording"
	"campusvision/internal/secrets"
	"campusvision/internal/store"
)

// fakeStore is an in-memory campus: site north (buildings lib, gym) and site south (building hall).
type fakeStore struct {
	mu      sync.Mutex
	floors  map[string]store.Floor
	cameras map[string]store.Camera
	segs    []recording.Segment
	storage *recording.Storage
	stats   []recording.Stats
	version int // bumped by every camera write (ConfigVersion)
	// coverZones are the zones GetCoverage reports (the fake has no PostGIS).
	coverZones []store.ZoneCoverage
	fl         *fakeFloors // SPEC-016 (fakefloors_test.go)
}

// fakeFOV is the camera's unoccluded footprint clipped to its range, as GeoJSON (the fake has
// no PostGIS; walls are applied by the quality assessment's line-of-sight check).
func fakeFOV(c store.Camera) json.RawMessage {
	p := geo.FieldOfViewROI(c.Homography, c.ImageW, c.ImageH, c.ROI, c.Position, c.MaxRangeM)
	if len(p) < 3 {
		return json.RawMessage("null")
	}
	ring := make([][2]float64, 0, len(p)+1)
	for _, v := range append(p, p[0]) {
		ring = append(ring, [2]float64{v.X, v.Y})
	}
	b, _ := json.Marshal(map[string]any{"type": "MultiPolygon", "coordinates": [][][][2]float64{{ring}}})
	return b
}

func (f *fakeStore) ConfigVersion(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strconv.Itoa(f.version), nil
}

func newFakeStore() *fakeStore {
	f := &fakeStore{floors: map[string]store.Floor{}, cameras: map[string]store.Camera{}}
	for _, fl := range []store.Floor{
		{ID: "lib-g", BuildingID: "lib", SiteID: "north", Name: "Library G", WidthM: 40, HeightM: 30, CellM: 0.5},
		{ID: "gym-1", BuildingID: "gym", SiteID: "north", Name: "Gym 1", WidthM: 40, HeightM: 30, CellM: 0.5},
		{ID: "hall-1", BuildingID: "hall", SiteID: "south", Name: "Hall 1", WidthM: 40, HeightM: 30, CellM: 0.5},
	} {
		f.floors[fl.ID] = fl
	}
	for id, floor := range map[string]string{"cam-lib": "lib-g", "cam-gym": "gym-1", "cam-hall": "hall-1"} {
		p := testPose()
		row, _ := (&mapsvc.CameraInput{ID: id, FloorID: floor, Pose: &p, Simulated: true}).Resolve()
		_ = f.UpsertCamera(context.Background(), row, store.RawFOV{})
	}
	return f
}

func testPose() geo.CameraPose {
	return geo.CameraPose{X: 2, Y: 3, HeightM: 4, YawDeg: 30, TiltDeg: 25, HFOVDeg: 90, ImageW: 640, ImageH: 360}
}

func (f *fakeStore) ListSites(context.Context) ([]store.Site, error) {
	return []store.Site{
		{ID: "north", Name: "North", Buildings: []store.Building{
			{ID: "gym", Name: "Gym", Floors: []store.FloorSummary{{ID: "gym-1"}}},
			{ID: "lib", Name: "Library", Floors: []store.FloorSummary{{ID: "lib-g"}}}}},
		{ID: "south", Name: "South", Buildings: []store.Building{{ID: "hall", Name: "Hall", Floors: []store.FloorSummary{{ID: "hall-1"}}}}},
	}, nil
}

func (f *fakeStore) GetFloor(_ context.Context, id string) (*store.Floor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.floors[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	fl.Cameras = []store.Camera{}
	for _, c := range f.cameras {
		if c.FloorID == id {
			fl.Cameras = append(fl.Cameras, c)
		}
	}
	sort.Slice(fl.Cameras, func(i, j int) bool { return fl.Cameras[i].ID < fl.Cameras[j].ID })
	return &fl, nil
}

func (f *fakeStore) ListCameras(_ context.Context, floorID string) ([]store.Camera, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []store.Camera{}
	for _, c := range f.cameras {
		if c.FloorID == floorID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) GetCoverage(_ context.Context, id string) (*store.Coverage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &store.Coverage{FloorID: id, Zones: append([]store.ZoneCoverage{}, f.coverZones...)}, nil
}

func (f *fakeStore) GetCamera(_ context.Context, id string) (*store.Camera, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cameras[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &c, nil
}

func (f *fakeStore) GetHeatmap(_ context.Context, floorID, _, _ string, _, _ time.Time, _ float64) (*store.Heatmap, error) {
	return &store.Heatmap{}, nil
}

func (f *fakeStore) GetTimeSeries(_ context.Context, floorID, _ string, _, _ time.Time, _ int) (*store.TimeSeries, error) {
	return &store.TimeSeries{}, nil
}

func (f *fakeStore) ListJobs(context.Context) ([]store.Job, error) {
	return []store.Job{{ID: "job-lib", SiteID: "north", FloorID: "lib-g"}, {ID: "job-gym", SiteID: "north", FloorID: "gym-1"},
		{ID: "job-hall", SiteID: "south", FloorID: "hall-1"}}, nil
}

func (f *fakeStore) FloorPlace(_ context.Context, id string) (store.Place, error) {
	fl, err := f.GetFloor(context.Background(), id)
	if err != nil {
		return store.Place{}, err
	}
	return store.Place{SiteID: fl.SiteID, BuildingID: fl.BuildingID}, nil
}

func (f *fakeStore) FloorPlaces(context.Context) (map[string]store.Place, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]store.Place{}
	for id, fl := range f.floors {
		out[id] = store.Place{SiteID: fl.SiteID, BuildingID: fl.BuildingID}
	}
	return out, nil
}

func (f *fakeStore) ListAudit(context.Context, store.AuditFilter) ([]store.AuditRecord, error) {
	return []store.AuditRecord{}, nil
}

// mapsvc.Store

func (f *fakeStore) UpsertCamera(_ context.Context, c store.CameraRow, _ store.RawFOV) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.cameras[c.ID]
	pose := c.Pose
	cam := store.Camera{ID: c.ID, SiteID: c.SiteID, FloorID: c.FloorID, Name: c.Name, Pose: pose, Homography: c.Homography,
		Position: c.Position, ImageW: c.ImageW, ImageH: c.ImageH, MaxRangeM: c.MaxRangeM, Simulated: c.Simulated, ROI: old.ROI}
	cam.FOV = fakeFOV(cam)
	f.cameras[c.ID] = cam
	f.version++
	return nil
}
func (f *fakeStore) SetCameraSecret(context.Context, string, store.SealedSecret) error { return nil }
func (f *fakeStore) DeleteCameraSecret(context.Context, string) error                  { return nil }
func (f *fakeStore) UpdateCalibration(_ context.Context, id string, h geo.Homography, rms float64, _ []geo.Correspondence, _ store.RawFOV) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cameras[id]
	c.Homography, c.CalibrationErrorM = h, &rms
	c.FOV = fakeFOV(c)
	f.cameras[id] = c
	f.version++
	return nil
}
func (f *fakeStore) SetROI(_ context.Context, id string, roi geo.Polygon, _ store.RawFOV) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cameras[id]
	c.ROI = roi
	c.FOV = fakeFOV(c)
	f.cameras[id] = c
	f.version++
	return nil
}
func (f *fakeStore) ClipFOV(context.Context, string, store.RawFOV, geo.Point, float64) (json.RawMessage, error) {
	return json.RawMessage(`null`), nil
}
func (f *fakeStore) FloorWalls(context.Context, string) ([]geo.Segment, error) { return nil, nil }
func (f *fakeStore) SetFOV(context.Context, string, store.RawFOV) error        { return nil }
func (f *fakeStore) StaleFOVCameras(context.Context) ([]string, error)         { return nil, nil }
func (f *fakeStore) SetRecordingPolicy(_ context.Context, id string, p recording.Policy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cameras[id]
	if !ok {
		return store.ErrNotFound
	}
	now := time.Now()
	c.Recording = &recording.CameraInfo{Policy: p, PolicySetAt: &now, Timezone: "UTC", CanRecord: !c.Simulated && c.StreamURL != ""}
	f.cameras[id] = c
	return nil
}
func (f *fakeStore) CameraSegments(_ context.Context, id string, from, to time.Time) ([]recording.Segment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []recording.Segment{}
	for _, s := range f.segs {
		if s.CameraID == id && s.TStart.Before(to) && s.TEnd.After(from) {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeStore) RecordingStorage(context.Context) (*recording.Storage, []recording.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.storage, f.stats, nil
}

// fakeAudit records audit writes, or fails them.
type fakeAudit struct {
	mu   sync.Mutex
	recs []store.AuditRecord
	err  error
}

func (a *fakeAudit) WriteAudit(_ context.Context, r store.AuditRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return a.err
	}
	a.recs = append(a.recs, r)
	return nil
}

func (a *fakeAudit) last() store.AuditRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.recs) == 0 {
		return store.AuditRecord{}
	}
	return a.recs[len(a.recs)-1]
}

// gw is a gateway over the fake store, authenticating bearer tokens from a fake provider.
type gw struct {
	api   *API
	mux   *http.ServeMux
	idp   *authtest.IdP
	st    *fakeStore
	audit *fakeAudit
}

func newGateway(t *testing.T) *gw {
	t.Helper()
	idp := authtest.New("campus-vision", "secret")
	t.Cleanup(idp.Server.Close)
	box, _ := secrets.New(bytes.Repeat([]byte{1}, 32))
	cfg, err := auth.LoadConfig(func(k string) string {
		return map[string]string{"OIDC_ISSUER": idp.Issuer, "OIDC_CLIENT_ID": "campus-vision", "OIDC_CLIENT_SECRET": "secret",
			"PUBLIC_URL": "http://cv.test"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	g := &gw{idp: idp, st: newFakeStore(), audit: &fakeAudit{}, mux: http.NewServeMux()}
	au, err := auth.New(t.Context(), cfg, nil, box, g.audit)
	if err != nil {
		t.Fatal(err)
	}
	g.api = &API{st: g.st, svc: mapsvc.New(g.st), hub: newHub(), auth: au, retentionDays: 14}
	g.api.floors = mapsvc.NewFloors(g.st, g.api.svc)
	g.api.routes(g.mux)
	return g
}

// token issues a bearer token for one role and scope.
func (g *gw) token(role string, scope ...string) string {
	return g.idp.AccessToken(&authtest.User{Subject: "sub-" + role, Username: role, Roles: []string{role}, Scope: scope})
}

func (g *gw) do(tok, method, path, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "198.51.100.7:4000"
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, r)
	return w
}
