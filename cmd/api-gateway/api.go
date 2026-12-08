package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"campusvision/internal/geo"
	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

// API holds the HTTP handlers.
type API struct {
	st    *store.Store
	svc   *mapsvc.Service
	hub   *hub
	relay *relaySyncer // nil when the relay is disabled
	snap  requester    // NATS, for relay snapshots (REQ-012-1)
}

const maxRange = 31 * 24 * time.Hour

func (a *API) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /v1/sites", a.listSites)
	mux.HandleFunc("GET /v1/floors/{id}", a.getFloor)
	mux.HandleFunc("GET /v1/floors/{id}/coverage", a.getCoverage)
	mux.HandleFunc("GET /v1/floors/{id}/heatmap", a.getHeatmap)
	mux.HandleFunc("GET /v1/floors/{id}/timeseries", a.getTimeSeries)
	mux.HandleFunc("GET /v1/floors/{id}/live", a.live)
	mux.HandleFunc("GET /v1/cameras/{id}", a.getCamera)
	mux.HandleFunc("POST /v1/cameras", a.upsertCamera)
	mux.HandleFunc("POST /v1/cameras/{id}/calibration", a.calibrate)
	mux.HandleFunc("PUT /v1/cameras/{id}/roi", a.setROI)
	mux.HandleFunc("GET /v1/cameras/{id}/snapshot", a.snapshot)
	mux.HandleFunc("GET /v1/jobs", a.listJobs)
	mux.HandleFunc("POST /v1/onvif/probe", a.onvifProbe)
	mux.HandleFunc("POST /v1/onvif/discover", a.onvifDiscover)
}

// REQ-003-2
func (a *API) listSites(w http.ResponseWriter, r *http.Request) {
	sites, err := a.st.ListSites(r.Context())
	respond(w, sites, err)
}

// REQ-003-3
func (a *API) getFloor(w http.ResponseWriter, r *http.Request) {
	f, err := a.st.GetFloor(r.Context(), r.PathValue("id"))
	respond(w, f, err)
}

// REQ-003-6
func (a *API) getCoverage(w http.ResponseWriter, r *http.Request) {
	cv, err := a.st.GetCoverage(r.Context(), r.PathValue("id"))
	respond(w, cv, err)
}

func (a *API) getCamera(w http.ResponseWriter, r *http.Request) {
	c, err := a.st.GetCamera(r.Context(), r.PathValue("id"))
	respond(w, c, err)
}

// REQ-003-4
func (a *API) upsertCamera(w http.ResponseWriter, r *http.Request) {
	var in mapsvc.CameraInput
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	c, err := a.svc.UpsertCamera(r.Context(), in)
	if err == nil {
		a.relay.kick() // REQ-009-2
	}
	respond(w, c, err)
}

// REQ-003-5; ?dry_run=true fits without storing (REQ-012-2)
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
	res, err := a.svc.Calibrate(r.Context(), r.PathValue("id"), in.Points, dry)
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
	c, err := a.svc.SetROI(r.Context(), r.PathValue("id"), in.Polygon)
	respond(w, c, err)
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
	ts, err := a.st.GetTimeSeries(r.Context(), r.PathValue("id"), r.URL.Query().Get("job"), from, to, step)
	respond(w, ts, err)
}

// REQ-005-8
func (a *API) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.st.ListJobs(r.Context())
	respond(w, jobs, err)
}

// REQ-005-5: Server-Sent Events stream of live frames (ADR-002).
func (a *API) live(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	floor := r.PathValue("id")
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

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", mapsvc.ErrInvalid, err)
	}
	return nil
}

func respond(w http.ResponseWriter, v any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, v)
	case errors.Is(err, mapsvc.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
