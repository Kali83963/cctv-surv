package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"campusvision/internal/auth"
	"campusvision/internal/geo"
	"campusvision/internal/mapsvc"
	"campusvision/internal/recording"
	"campusvision/internal/store"
)

// apiStore is what the handlers read (a *store.Store in production, a fake in tests).
type apiStore interface {
	ListSites(ctx context.Context) ([]store.Site, error)
	GetFloor(ctx context.Context, id string) (*store.Floor, error)
	GetCoverage(ctx context.Context, floorID string) (*store.Coverage, error)
	GetCamera(ctx context.Context, id string) (*store.Camera, error)
	GetHeatmap(ctx context.Context, floorID, jobID, metric string, from, to time.Time, cellM float64) (*store.Heatmap, error)
	GetTimeSeries(ctx context.Context, floorID, jobID string, from, to time.Time, stepS int) (*store.TimeSeries, error)
	ListJobs(ctx context.Context) ([]store.Job, error)
	FloorPlace(ctx context.Context, floorID string) (store.Place, error)
	FloorPlaces(ctx context.Context) (map[string]store.Place, error)
	ListAudit(ctx context.Context, f store.AuditFilter) ([]store.AuditRecord, error)
	CameraSegments(ctx context.Context, camID string, from, to time.Time) ([]recording.Segment, error)
	RecordingStorage(ctx context.Context) (*recording.Storage, []recording.Stats, error)
	ConfigVersion(ctx context.Context) (string, error)
	BuildingSite(ctx context.Context, id string) (string, error)
	GetPlanImage(ctx context.Context, floorID string) ([]byte, string, string, error)
}

// API holds the HTTP handlers. st and the services over it run as cv_app: row-level security
// limits them to the request's tenant (SPEC-017). tenants is the system connection.
type API struct {
	st      apiStore
	tenants tenantAdmin
	svc     *mapsvc.Service
	// floors edits sites, buildings, floors, plans and geometry (SPEC-016).
	floors *mapsvc.Floors
	hub    *hub
	relay  *relaySyncer // nil when the relay is disabled
	snap   requester    // NATS, for relay snapshots (REQ-012-1)
	auth   *auth.Auth
	// Default recording retention in days (RECORDING_RETENTION_DAYS, SPEC-014).
	retentionDays int
	// detectorPx is DETECTOR_INPUT_PX (REQ-015-10); 0 means the default.
	detectorPx int
	quality    qualityCache
}

const maxRange = 31 * 24 * time.Hour

// route is one API route and the single permission it requires (REQ-013-4).
type route struct {
	pattern string
	perm    auth.Permission
	handler http.HandlerFunc
}

// routeTable lists every /v1 route. It is the only place /v1 routes are registered: a route
// without a permission cannot be added (TestEveryRouteHasPermission).
func (a *API) routeTable() []route {
	return []route{
		{"GET /v1/me", auth.Authenticated, a.me},
		{"GET /v1/tenants", auth.TenantsAdmin, a.listTenants},
		{"PUT /v1/tenants/{id}", auth.TenantsAdmin, a.putTenant},
		{"GET /v1/sites", auth.AggregatesRead, a.listSites},
		{"GET /v1/floors/{id}", auth.AggregatesRead, a.getFloor},
		{"GET /v1/floors/{id}/coverage", auth.AggregatesRead, a.getCoverage},
		{"GET /v1/floors/{id}/quality", auth.AggregatesRead, a.getQuality},
		{"GET /v1/floors/{id}/heatmap", auth.AggregatesRead, a.getHeatmap},
		{"GET /v1/floors/{id}/timeseries", auth.AggregatesRead, a.getTimeSeries},
		{"GET /v1/floors/{id}/live", auth.LiveRead, a.live},
		{"GET /v1/jobs", auth.AggregatesRead, a.listJobs},
		{"GET /v1/cameras/{id}", auth.AggregatesRead, a.getCamera},
		{"GET /v1/cameras/{id}/snapshot", auth.VideoView, a.snapshot},
		{"POST /v1/cameras", auth.ConfigWrite, a.upsertCamera},
		{"POST /v1/cameras/{id}/calibration", auth.ConfigWrite, a.calibrate},
		{"PUT /v1/cameras/{id}/roi", auth.ConfigWrite, a.setROI},
		{"PUT /v1/cameras/{id}/recording", auth.ConfigWrite, a.setRecording},
		{"GET /v1/cameras/{id}/recordings", auth.VideoView, a.listRecorded},
		{"GET /v1/recording/storage", auth.ConfigWrite, a.recordingStorage},
		{"POST /v1/onvif/probe", auth.ConfigWrite, a.onvifProbe},
		{"POST /v1/onvif/discover", auth.ConfigWrite, a.onvifDiscover},
		{"GET /v1/audit", auth.AuditRead, a.listAudit},
		{"PUT /v1/sites/{id}", auth.ConfigWrite, a.putSite},
		{"PUT /v1/buildings/{id}", auth.ConfigWrite, a.putBuilding},
		{"PUT /v1/floors/{id}", auth.ConfigWrite, a.putFloor},
		{"GET /v1/floors/{id}/geometry", auth.AggregatesRead, a.getGeometry},
		{"PUT /v1/floors/{id}/geometry", auth.ConfigWrite, a.putGeometry},
		{"POST /v1/floors/{id}/plan", auth.ConfigWrite, a.uploadPlan},
		{"PUT /v1/floors/{id}/plan/georef", auth.ConfigWrite, a.georefPlan},
		{"GET /v1/floors/{id}/plan/image", auth.AggregatesRead, a.planImage},
		{"POST /v1/floors/{id}/import", auth.ConfigWrite, a.importPlan},
	}
}

func (a *API) routes(mux *http.ServeMux) {
	// Public: health and sign-in. The static UI is public too (main.go); it holds no data.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /auth/login", a.auth.HandleLogin)
	mux.HandleFunc("GET /auth/callback", a.auth.HandleCallback)
	mux.HandleFunc("POST /auth/logout", a.auth.HandleLogout)
	for _, rt := range a.routeTable() {
		mux.Handle(rt.pattern, a.auth.Guard(rt.perm, rt.handler))
	}
}

// ---- scope (REQ-013-5): out of scope looks exactly like not found ----

func principal(r *http.Request) *auth.Principal { return auth.PrincipalFrom(r.Context()) }

// floorInScope returns store.ErrNotFound for a floor that does not exist or is out of scope.
func (a *API) floorInScope(r *http.Request, floorID string) error {
	pl, err := a.st.FloorPlace(r.Context(), floorID)
	if err != nil {
		return err
	}
	if !principal(r).Scope.Allows(pl.SiteID, pl.BuildingID) {
		return store.ErrNotFound
	}
	return nil
}

// cameraInScope returns the camera, or store.ErrNotFound when it is out of scope.
func (a *API) cameraInScope(r *http.Request, id string) (*store.Camera, error) {
	cam, err := a.st.GetCamera(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if err := a.floorInScope(r, cam.FloorID); err != nil {
		return nil, err
	}
	return cam, nil
}

// filterSites keeps the sites and buildings within scope.
func filterSites(sites []store.Site, sc auth.Scope) []store.Site {
	out := []store.Site{}
	for _, s := range sites {
		if sc.Allows(s.ID, "") {
			out = append(out, s)
			continue
		}
		bs := []store.Building{}
		for _, b := range s.Buildings {
			if sc.Allows(s.ID, b.ID) {
				bs = append(bs, b)
			}
		}
		if len(bs) > 0 {
			s.Buildings = bs
			out = append(out, s)
		}
	}
	return out
}

// ---- audit (REQ-013-7) ----

// record writes the audit record of a configuration change or attempt. Configuration changes
// are recorded after the change; a failed write is logged at ERROR by auth.Record.
func (a *API) record(r *http.Request, action, resource string, err error, details map[string]any) {
	outcome := store.OutcomeOK
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, errForbidden):
		outcome = store.OutcomeDenied // not found, out of scope, or not allowed
	case err != nil:
		outcome = store.OutcomeError
	}
	if err != nil {
		if details == nil {
			details = map[string]any{}
		}
		details["error"] = errorKind(err)
	}
	_ = a.auth.Record(r.Context(), r, principal(r), action, resource, outcome, details)
}

// errorKind names an error for the audit log without its message (which may echo input).
func errorKind(err error) string {
	var se *snapshotError
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "not found or out of scope"
	case errors.Is(err, errForbidden):
		return "forbidden"
	case errors.Is(err, errTooLarge):
		return "too large"
	case errors.Is(err, mapsvc.ErrInvalid):
		return "invalid request"
	case errors.Is(err, mapsvc.ErrConflict), store.IDTaken(err):
		return "conflict"
	case errors.As(err, &se):
		return se.msg
	}
	return "internal error"
}

// ---- handlers ----

// REQ-013-4: GET /v1/me, the caller's identity and permissions for the UI; REQ-017-6 its tenant.
func (a *API) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	out := map[string]any{"subject": p.Subject, "username": p.Username, "name": p.Name,
		"roles": p.Roles, "permissions": p.Permissions(), "scope": p.Scope.Strings(), "method": p.Method,
		"auth_mode": a.auth.Mode()}
	err := a.meTenant(r, p, out)
	respond(w, out, err)
}

// REQ-003-2; REQ-013-5 filtered to the caller's scope.
func (a *API) listSites(w http.ResponseWriter, r *http.Request) {
	sites, err := a.st.ListSites(r.Context())
	if err == nil {
		sites = filterSites(sites, principal(r).Scope)
	}
	respond(w, sites, err)
}

// REQ-003-3
func (a *API) getFloor(w http.ResponseWriter, r *http.Request) {
	f, err := a.st.GetFloor(r.Context(), r.PathValue("id"))
	if err == nil && !principal(r).Scope.Allows(f.SiteID, f.BuildingID) {
		f, err = nil, store.ErrNotFound
	}
	if f != nil {
		for i := range f.Cameras {
			a.resolveRecording(&f.Cameras[i])
		}
	}
	respond(w, f, err)
}

// REQ-003-6
func (a *API) getCoverage(w http.ResponseWriter, r *http.Request) {
	if err := a.floorInScope(r, r.PathValue("id")); err != nil {
		respond(w, nil, err)
		return
	}
	cv, err := a.st.GetCoverage(r.Context(), r.PathValue("id"))
	if err == nil {
		err = a.addQuality(r.Context(), cv)
	}
	respond(w, cv, err)
}

func (a *API) getCamera(w http.ResponseWriter, r *http.Request) {
	c, err := a.cameraInScope(r, r.PathValue("id"))
	a.resolveRecording(c)
	respond(w, c, err)
}

// resolveRecording fills a camera's effective retention and recording status. REQ-014-6
func (a *API) resolveRecording(c *store.Camera) {
	if c == nil {
		return
	}
	if c.Recording == nil {
		c.Recording = &recording.CameraInfo{Policy: recording.Policy{Mode: recording.Off}}
	}
	c.Recording.Resolve(time.Now(), a.retentionDays)
}

// credentialChange describes what a camera upsert does to the stored credentials (never them).
func credentialChange(in mapsvc.CameraInput) string {
	switch {
	case in.Username != "":
		return "set"
	case in.ClearCredentials:
		return "cleared"
	}
	return "unchanged"
}

// REQ-003-4; REQ-013-5: the target floor and, when moving, the current one must be in scope.
func (a *API) upsertCamera(w http.ResponseWriter, r *http.Request) {
	var in mapsvc.CameraInput
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	details := map[string]any{"floor_id": in.FloorID, "credentials": credentialChange(in)}
	err := error(nil)
	if in.FloorID != "" {
		err = a.floorInScope(r, in.FloorID)
	}
	if err == nil && in.ID != "" {
		if old, gerr := a.st.GetCamera(r.Context(), in.ID); gerr == nil {
			details["previous_floor_id"] = old.FloorID
			err = a.floorInScope(r, old.FloorID)
		} else if !errors.Is(gerr, store.ErrNotFound) {
			err = gerr
		}
	}
	var c *store.Camera
	if err == nil {
		c, err = a.svc.UpsertCamera(r.Context(), in)
	}
	if err == nil {
		a.relay.kick() // REQ-009-2
	}
	a.record(r, "camera.upsert", "camera:"+in.ID, err, details)
	a.resolveRecording(c)
	respond(w, c, err)
}

// REQ-003-5; ?dry_run=true fits without storing (REQ-012-2) and is not a change, so not audited.
func (a *API) calibrate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Points []geo.Correspondence `json:"points"`
	}
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	dry, err := strconv.ParseBool(r.URL.Query().Get("dry_run"))
	if err != nil && r.URL.Query().Get("dry_run") != "" {
		respond(w, nil, fmt.Errorf("%w: dry_run must be true or false", mapsvc.ErrInvalid))
		return
	}
	id := r.PathValue("id")
	var res *mapsvc.CalibrationResult
	_, err = a.cameraInScope(r, id)
	if err == nil {
		res, err = a.svc.Calibrate(r.Context(), id, in.Points, dry)
	}
	if !dry {
		details := map[string]any{"points": len(in.Points)}
		if res != nil {
			details["rms_error_m"] = res.RMSErrorM
		}
		a.record(r, "camera.calibration", "camera:"+id, err, details)
	}
	respond(w, res, err)
}

// REQ-012-3: PUT /v1/cameras/{id}/roi {"polygon": [{"x":..,"y":..}, ...]}; empty clears it.
func (a *API) setROI(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Polygon geo.Polygon `json:"polygon"`
	}
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	id := r.PathValue("id")
	var c *store.Camera
	_, err := a.cameraInScope(r, id)
	if err == nil {
		c, err = a.svc.SetROI(r.Context(), id, in.Polygon)
	}
	a.record(r, "camera.roi", "camera:"+id, err, map[string]any{"vertices": len(in.Polygon)})
	a.resolveRecording(c)
	respond(w, c, err)
}

// REQ-014-2: PUT /v1/cameras/{id}/recording {mode, schedule, retention_days}. Relay sync applies
// it at once (REQ-014-3).
func (a *API) setRecording(w http.ResponseWriter, r *http.Request) {
	var in recording.Policy
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	id := r.PathValue("id")
	var c *store.Camera
	_, err := a.cameraInScope(r, id)
	if err == nil {
		c, err = a.svc.SetRecordingPolicy(r.Context(), id, in)
	}
	if err == nil {
		a.relay.kick()
	}
	a.record(r, "camera.recording", "camera:"+id, err, map[string]any{"mode": in.Mode, "windows": len(in.Schedule),
		"retention_days": in.RetentionDays})
	a.resolveRecording(c)
	respond(w, c, err)
}

// REQ-014-7: GET /v1/cameras/{id}/recordings?from&to, the recorded intervals (segments merged
// across gaps under 2 s). Default range: the last 24 hours.
func (a *API) listRecorded(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("from") == "" {
		to := time.Now().UTC()
		if s := q.Get("to"); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				to = t
			}
		}
		q.Set("from", to.Add(-24*time.Hour).Format(time.RFC3339))
		r.URL.RawQuery = q.Encode()
	}
	from, to, err := timeRange(r)
	if err != nil {
		respond(w, nil, err)
		return
	}
	id := r.PathValue("id")
	if _, err := a.cameraInScope(r, id); err != nil {
		respond(w, nil, err)
		return
	}
	segs, err := a.st.CameraSegments(r.Context(), id, from, to)
	if err != nil {
		respond(w, nil, err)
		return
	}
	iv := recording.Merge(segs, recording.MergeGap)
	for i := range iv { // clip to the requested range
		if iv[i].Start.Before(from) {
			iv[i].Start = from
		}
		if iv[i].End.After(to) {
			iv[i].End = to
		}
	}
	respond(w, map[string]any{"camera_id": id, "from": from, "to": to, "intervals": iv}, nil)
}

// storageReport is the body of GET /v1/recording/storage. REQ-014-7
type storageReport struct {
	TotalBytes  *uint64            `json:"total_bytes"`
	FreeBytes   *uint64            `json:"free_bytes"`
	UpdatedAt   *time.Time         `json:"updated_at"`
	UsedBytes   int64              `json:"recordings_bytes"`
	BytesPerDay int64              `json:"bytes_per_day"`
	DaysToFull  *float64           `json:"days_until_full"`
	Cameras     []cameraStorageRow `json:"cameras"`
}

type cameraStorageRow struct {
	CameraID    string `json:"camera_id"`
	Bytes       int64  `json:"bytes"`
	BytesPerDay int64  `json:"bytes_per_day"`
}

// REQ-014-7: GET /v1/recording/storage. The volume serves every site, so it needs scope *.
func (a *API) recordingStorage(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Scope.All {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "recording storage needs scope *"})
		return
	}
	vol, stats, err := a.st.RecordingStorage(r.Context())
	if err != nil {
		respond(w, nil, err)
		return
	}
	rep := storageReport{Cameras: []cameraStorageRow{}}
	for _, s := range stats {
		rep.Cameras = append(rep.Cameras, cameraStorageRow{CameraID: s.CameraID, Bytes: s.Bytes, BytesPerDay: s.BytesPerDay})
		rep.UsedBytes += s.Bytes
		rep.BytesPerDay += s.BytesPerDay
	}
	if vol != nil {
		total, free, at := vol.TotalBytes, vol.FreeBytes, vol.UpdatedAt
		rep.TotalBytes, rep.FreeBytes, rep.UpdatedAt = &total, &free, &at
		if rep.BytesPerDay > 0 {
			d := math.Round(float64(free)/float64(rep.BytesPerDay)*10) / 10
			rep.DaysToFull = &d
		}
	}
	respond(w, rep, nil)
}

// REQ-013-7: GET /v1/audit?from&to&actor&action&limit, newest first. The log spans every site,
// so it needs global scope as well as audit:read.
func (a *API) listAudit(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Scope.All {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "the audit log needs scope *"})
		return
	}
	q := r.URL.Query()
	f := store.AuditFilter{To: time.Now().UTC(), Actor: q.Get("actor"), Action: q.Get("action"), Limit: 100}
	f.From = f.To.Add(-7 * 24 * time.Hour)
	for key, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if s := q.Get(key); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				respond(w, nil, fmt.Errorf("%w: %s must be RFC3339", mapsvc.ErrInvalid, key))
				return
			}
			*dst = t
		}
	}
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			respond(w, nil, fmt.Errorf("%w: limit must be 1..1000", mapsvc.ErrInvalid))
			return
		}
		f.Limit = n
	}
	recs, err := a.st.ListAudit(r.Context(), f)
	respond(w, recs, err)
}

// REQ-005-6
func (a *API) getHeatmap(w http.ResponseWriter, r *http.Request) {
	from, to, err := timeRange(r)
	if err != nil {
		respond(w, nil, err)
		return
	}
	metric := r.URL.Query().Get("metric")
	switch metric {
	case "", "occupancy", "dwell", "flow":
	default:
		respond(w, nil, fmt.Errorf("%w: metric must be occupancy, dwell or flow", mapsvc.ErrInvalid))
		return
	}
	f, err := a.st.GetFloor(r.Context(), r.PathValue("id"))
	if err == nil && !principal(r).Scope.Allows(f.SiteID, f.BuildingID) {
		err = store.ErrNotFound
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	hm, err := a.st.GetHeatmap(r.Context(), f.ID, r.URL.Query().Get("job"), metric, from, to, f.CellM)
	respond(w, hm, err)
}

// REQ-005-7
func (a *API) getTimeSeries(w http.ResponseWriter, r *http.Request) {
	from, to, err := timeRange(r)
	if err != nil {
		respond(w, nil, err)
		return
	}
	step := 60
	if s := r.URL.Query().Get("step"); s != "" {
		if step, err = strconv.Atoi(s); err != nil || step < 1 {
			respond(w, nil, fmt.Errorf("%w: step must be a positive number of seconds", mapsvc.ErrInvalid))
			return
		}
	}
	if n := to.Sub(from) / (time.Duration(step) * time.Second); n > 2000 {
		respond(w, nil, fmt.Errorf("%w: too many buckets (%d); increase step", mapsvc.ErrInvalid, n))
		return
	}
	if err := a.floorInScope(r, r.PathValue("id")); err != nil {
		respond(w, nil, err)
		return
	}
	ts, err := a.st.GetTimeSeries(r.Context(), r.PathValue("id"), r.URL.Query().Get("job"), from, to, step)
	respond(w, ts, err)
}

// REQ-005-8
func (a *API) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.st.ListJobs(r.Context())
	var places map[string]store.Place
	if err == nil {
		places, err = a.st.FloorPlaces(r.Context())
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	sc := principal(r).Scope
	out := []store.Job{}
	for _, j := range jobs { // REQ-013-5
		if sc.Allows(j.SiteID, places[j.FloorID].BuildingID) {
			out = append(out, j)
		}
	}
	respond(w, out, nil)
}

// REQ-005-5: Server-Sent Events stream of live frames (ADR-002).
func (a *API) live(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	floor := r.PathValue("id")
	if err := a.floorInScope(r, floor); err != nil {
		respond(w, nil, err)
		return
	}
	// REQ-013-2: the stream ends when the caller's access token does; EventSource reconnects,
	// which re-authenticates (refreshing the session, re-reading roles and scope).
	var expired <-chan time.Time
	if p := principal(r); p.Method != auth.MethodOff && !p.Expires.IsZero() {
		t := time.NewTimer(time.Until(p.Expires))
		defer t.Stop()
		expired = t.C
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch, latest, cancel := a.hub.subscribe(floor)
	defer cancel()
	if latest != nil {
		fmt.Fprintf(w, "data: %s\n\n", latest)
	} else {
		fmt.Fprint(w, ": waiting for live data\n\n")
	}
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-expired:
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case msg := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
		}
	}
}

// ---- helpers ----

func timeRange(r *http.Request) (time.Time, time.Time, error) {
	q := r.URL.Query()
	to := time.Now().UTC()
	if s := q.Get("to"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: to must be RFC3339", mapsvc.ErrInvalid)
		}
		to = t
	}
	from := to.Add(-time.Hour)
	if s := q.Get("from"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: from must be RFC3339", mapsvc.ErrInvalid)
		}
		from = t
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: to must be after from", mapsvc.ErrInvalid)
	}
	if to.Sub(from) > maxRange {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: range longer than 31 days", mapsvc.ErrInvalid)
	}
	return from, to, nil
}

func decode(r *http.Request, v any) error { return decodeLimit(r, v, 1<<20) }

// decodeLimit decodes a JSON body of at most limit bytes, refusing unknown fields.
func decodeLimit(r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", mapsvc.ErrInvalid, err)
	}
	return nil
}

func respond(w http.ResponseWriter, v any, err error) {
	var ve *mapsvc.ValidationError
	var tm *mapsvc.TooManyWalls
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, v)
	case errors.As(err, &ve): // REQ-016-6: every problem, so the editor can mark each one
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "problems": ve.Problems})
	case errors.As(err, &tm): // REQ-016-5
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "count": tm.Count, "layers": tm.Layers})
	case errors.Is(err, errTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
	case errors.Is(err, mapsvc.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, mapsvc.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case store.IDTaken(err): // SPEC-017 D5: says only that the id is in use somewhere
		writeJSON(w, http.StatusConflict, map[string]string{"error": "id taken"})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	default:
		slog.Error("request failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
