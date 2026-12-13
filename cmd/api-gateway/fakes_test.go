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

	"github.com/jackc/pgx/v5/pgconn"
)

// fakeStore is an in-memory campus: site north (buildings lib, gym) and site south (building hall)
// of tenant demo, and site ned-main (building ned-b, floor ned-1, camera cam-ned) of tenant ned. Like
// row-level security, a context bound to a tenant sees only that tenant's rows; an unbound
// context sees all (SPEC-017).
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
		{ID: "ned-1", BuildingID: "ned-b", SiteID: "ned-main", Name: "NED 1", WidthM: 40, HeightM: 30, CellM: 0.5},
	} {
		f.floors[fl.ID] = fl
	}
	for id, floor := range map[string]string{"cam-lib": "lib-g", "cam-gym": "gym-1", "cam-hall": "hall-1", "cam-ned": "ned-1"} {
		p := testPose()
		row, _ := (&mapsvc.CameraInput{ID: id, FloorID: floor, Pose: &p, Simulated: true}).Resolve()
		_ = f.UpsertCamera(context.Background(), row, store.RawFOV{})
	}
	return f
}

func testPose() geo.CameraPose {
	return geo.CameraPose{X: 2, Y: 3, HeightM: 4, YawDeg: 30, TiltDeg: 25, HFOVDeg: 90, ImageW: 640, ImageH: 360}
}

// siteHidden reports whether the context's tenant may not see the site (lock held).
func (f *fakeStore) siteHidden(ctx context.Context, site string) bool {
	t := store.TenantFrom(ctx)
	if t == "" {
		return false // the system view
	}
	owner, ok := f.ff().siteTenant[site]
	if !ok {
		owner = "demo"
	}
	return owner != t
}

// floorHidden reports whether the floor exists but belongs to another tenant (lock held).
func (f *fakeStore) floorHidden(ctx context.Context, id string) bool {
	fl, ok := f.floors[id]
	return ok && f.siteHidden(ctx, fl.SiteID)
}

func (f *fakeStore) ListSites(ctx context.Context) ([]store.Site, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []store.Site{}
	for _, s := range []store.Site{
		{ID: "north", Name: "North", Buildings: []store.Building{
			{ID: "gym", Name: "Gym", Floors: []store.FloorSummary{{ID: "gym-1"}}},
			{ID: "lib", Name: "Library", Floors: []store.FloorSummary{{ID: "lib-g"}}}}},
		{ID: "south", Name: "South", Buildings: []store.Building{{ID: "hall", Name: "Hall", Floors: []store.FloorSummary{{ID: "hall-1"}}}}},
		{ID: "ned-main", Name: "NED Main", Buildings: []store.Building{{ID: "ned-b", Name: "NED", Floors: []store.FloorSummary{{ID: "ned-1"}}}}},
	} {
		if !f.siteHidden(ctx, s.ID) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStore) GetFloor(ctx context.Context, id string) (*store.Floor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.floors[id]
	if !ok || f.floorHidden(ctx, id) {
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

func (f *fakeStore) ListCameras(ctx context.Context, floorID string) ([]store.Camera, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []store.Camera{}
	if f.floorHidden(ctx, floorID) {
		return out, nil
	}
	for _, c := range f.cameras {
		if c.FloorID == floorID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) GetCoverage(ctx context.Context, id string) (*store.Coverage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.floors[id]; !ok || f.floorHidden(ctx, id) {
		return nil, store.ErrNotFound
	}
	return &store.Coverage{FloorID: id, Zones: append([]store.ZoneCoverage{}, f.coverZones...)}, nil
}

func (f *fakeStore) GetCamera(ctx context.Context, id string) (*store.Camera, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cameras[id]
	if !ok || f.floorHidden(ctx, c.FloorID) {
		return nil, store.ErrNotFound
	}
	return &c, nil
}

// The analytics reads see the floor's data only when the floor is visible (REQ-017-5).
func (f *fakeStore) GetHeatmap(ctx context.Context, floorID, _, _ string, _, _ time.Time, _ float64) (*store.Heatmap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.floorHidden(ctx, floorID) {
		return &store.Heatmap{Cells: []store.HeatCell{}}, nil
	}
	return &store.Heatmap{Frames: 1}, nil
}

func (f *fakeStore) GetTimeSeries(ctx context.Context, floorID, _ string, _, _ time.Time, _ int) (*store.TimeSeries, error) {
	return &store.TimeSeries{}, nil
}

func (f *fakeStore) ListJobs(ctx context.Context) ([]store.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []store.Job{}
	for _, j := range []store.Job{{ID: "job-lib", SiteID: "north", FloorID: "lib-g"}, {ID: "job-gym", SiteID: "north", FloorID: "gym-1"},
		{ID: "job-hall", SiteID: "south", FloorID: "hall-1"}, {ID: "job-ned", SiteID: "ned-main", FloorID: "ned-1"}} {
		if !f.siteHidden(ctx, j.SiteID) {
			out = append(out, j)
		}
	}
	return out, nil
}

func (f *fakeStore) FloorPlace(ctx context.Context, id string) (store.Place, error) {
	fl, err := f.GetFloor(ctx, id)
	if err != nil {
		return store.Place{}, err
	}
	return store.Place{SiteID: fl.SiteID, BuildingID: fl.BuildingID}, nil
}

func (f *fakeStore) FloorPlaces(ctx context.Context) (map[string]store.Place, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]store.Place{}
	for id, fl := range f.floors {
		if f.floorHidden(ctx, id) {
			continue
		}
		out[id] = store.Place{SiteID: fl.SiteID, BuildingID: fl.BuildingID}
	}
	return out, nil
}

func (f *fakeStore) ListAudit(context.Context, store.AuditFilter) ([]store.AuditRecord, error) {
	return []store.AuditRecord{}, nil
}

// mapsvc.Store

func (f *fakeStore) UpsertCamera(ctx context.Context, c store.CameraRow, _ store.RawFOV) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, exists := f.cameras[c.ID]
	if exists && f.floorHidden(ctx, old.FloorID) {
		return errRLS("cameras") // SPEC-017 D5
	}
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
func (f *fakeStore) CameraSegments(ctx context.Context, id string, from, to time.Time) ([]recording.Segment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []recording.Segment{}
	if c, ok := f.cameras[id]; ok && f.floorHidden(ctx, c.FloorID) {
		return out, nil
	}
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

// errRLS is the error Postgres returns for an upsert whose conflicting row RLS hides.
func errRLS(table string) error {
	return &pgconn.PgError{Code: "42501", Message: `new row violates row-level security policy (USING expression) for table "` + table + `"`}
}

// fakeTenants is the system connection's tenant table.
type fakeTenants struct {
	mu sync.Mutex
	m  map[string]store.Tenant
}

func newFakeTenants() *fakeTenants {
	return &fakeTenants{m: map[string]store.Tenant{"demo": {ID: "demo", Name: "Demo campus", Timezone: "UTC"},
		"ned": {ID: "ned", Name: "NED University", Timezone: "Asia/Karachi"}}}
}

func (t *fakeTenants) ListTenants(context.Context) ([]store.Tenant, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []store.Tenant{}
	for _, v := range t.m {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (t *fakeTenants) GetTenant(_ context.Context, id string) (*store.Tenant, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &v, nil
}

func (t *fakeTenants) UpsertTenant(_ context.Context, in store.Tenant, disabled bool) (*store.Tenant, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	old, exists := t.m[in.ID]
	in.CreatedAt, in.DisabledAt = old.CreatedAt, old.DisabledAt
	if !exists {
		in.CreatedAt = time.Now()
	}
	switch {
	case !disabled:
		in.DisabledAt = nil
	case in.DisabledAt == nil:
		now := time.Now()
		in.DisabledAt = &now
	}
	t.m[in.ID] = in
	return &in, !exists, nil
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
	api     *API
	mux     *http.ServeMux
	idp     *authtest.IdP
	st      *fakeStore
	audit   *fakeAudit
	tenants *fakeTenants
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
	g := &gw{idp: idp, st: newFakeStore(), audit: &fakeAudit{}, tenants: newFakeTenants(), mux: http.NewServeMux()}
	au, err := auth.New(t.Context(), cfg, nil, box, g.audit)
	if err != nil {
		t.Fatal(err)
	}
	au.UseTenants(g.tenants)
	g.api = &API{st: g.st, tenants: g.tenants, svc: mapsvc.New(g.st), hub: newHub(), auth: au, retentionDays: 14}
	g.api.floors = mapsvc.NewFloors(g.st, g.api.svc)
	g.api.routes(g.mux)
	return g
}

// token issues a bearer token for one role and scope in tenant demo.
func (g *gw) token(role string, scope ...string) string {
	return g.idp.AccessToken(&authtest.User{Subject: "sub-" + role, Username: role, Roles: []string{role}, Scope: scope, Tenant: "demo"})
}

// tokenIn issues a bearer token for roles in a tenant ("" for none), with scope *.
func (g *gw) tokenIn(tenant string, roles ...string) string {
	return g.idp.AccessToken(&authtest.User{Subject: "sub-" + tenant + "-" + roles[0], Username: tenant + "-" + roles[0],
		Roles: roles, Scope: []string{"*"}, Tenant: tenant})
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
