package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"campusvision/internal/floorplan"
	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

// SPEC-016: sites, buildings, floors, plans and floor geometry.

// putSite creates or renames a site; it needs scope "*". REQ-016-1
func (a *API) putSite(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !principal(r).Scope.All {
		a.record(r, "site.upsert", "site:"+id, errForbidden, nil)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "reason": "sites need scope *"})
		return
	}
	var in struct {
		Name     string `json:"name"`
		Timezone string `json:"timezone"`
	}
	err := decode(r, &in)
	if err == nil {
		err = a.floors.UpsertSite(r.Context(), id, in.Name, in.Timezone)
	}
	a.record(r, "site.upsert", "site:"+id, err, map[string]any{"name": in.Name, "timezone": in.Timezone})
	respond(w, map[string]string{"id": id}, err)
}

var errForbidden = errors.New("forbidden")

// putBuilding creates or renames a building. A new building needs its site in scope; an existing
// one, its site or itself. REQ-016-1
func (a *API) putBuilding(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		SiteID string `json:"site_id"`
		Name   string `json:"name"`
	}
	err := decode(r, &in)
	if err == nil {
		scope := principal(r).Scope
		cur, gerr := a.st.BuildingSite(r.Context(), id)
		switch {
		case gerr == nil && !scope.Allows(cur, id):
			err = store.ErrNotFound
		case errors.Is(gerr, store.ErrNotFound) && !scope.Allows(in.SiteID, ""):
			err = store.ErrNotFound
		case gerr != nil && !errors.Is(gerr, store.ErrNotFound):
			err = gerr
		}
	}
	if err == nil {
		err = a.floors.UpsertBuilding(r.Context(), id, in.SiteID, in.Name)
	}
	a.record(r, "building.upsert", "building:"+id, err, map[string]any{"site_id": in.SiteID, "name": in.Name})
	respond(w, map[string]string{"id": id}, err)
}

// floorBody is what PUT /v1/floors/{id} takes. REQ-016-1
type floorBody struct {
	BuildingID string  `json:"building_id"`
	Name       string  `json:"name"`
	Level      int     `json:"level"`
	OriginX    float64 `json:"origin_x"`
	OriginY    float64 `json:"origin_y"`
	WidthM     float64 `json:"width_m"`
	HeightM    float64 `json:"height_m"`
	CellM      float64 `json:"cell_m"`
}

// putFloor creates a floor or changes its name, level or grid; it needs its building in scope.
// REQ-016-1, REQ-016-7
func (a *API) putFloor(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	in := floorBody{CellM: 0.5}
	err := decode(r, &in)
	if err == nil {
		var site string
		site, err = a.st.BuildingSite(r.Context(), in.BuildingID)
		if err == nil && !principal(r).Scope.Allows(site, in.BuildingID) {
			err = store.ErrNotFound
		}
		if errors.Is(err, store.ErrNotFound) && in.BuildingID == "" {
			err = fmt.Errorf("%w: building_id is required", mapsvc.ErrInvalid)
		}
	}
	if err == nil {
		if cur := a.floorInScope(r, id); cur != nil && !errors.Is(cur, store.ErrNotFound) {
			err = cur
		} else if errors.Is(cur, store.ErrNotFound) {
			// A floor that exists elsewhere, out of scope, must look like any out-of-scope target.
			if _, gerr := a.st.FloorPlace(r.Context(), id); gerr == nil {
				err = store.ErrNotFound
			}
		}
	}
	if err == nil {
		err = a.floors.UpsertFloor(r.Context(), store.FloorMeta{ID: id, BuildingID: in.BuildingID, Name: in.Name, Level: in.Level,
			Grid: store.GridSpec{OriginX: in.OriginX, OriginY: in.OriginY, WidthM: in.WidthM, HeightM: in.HeightM, CellM: in.CellM}})
	}
	a.record(r, "floor.upsert", "floor:"+id, err, map[string]any{"building_id": in.BuildingID, "name": in.Name,
		"grid": []float64{in.OriginX, in.OriginY, in.WidthM, in.HeightM, in.CellM}})
	respond(w, map[string]string{"id": id}, err)
}

// getGeometry returns a floor's geometry document. REQ-016-6
func (a *API) getGeometry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.floorInScope(r, id); err != nil {
		respond(w, nil, err)
		return
	}
	g, err := a.floors.GetGeometry(r.Context(), id)
	respond(w, g, err)
}

// putGeometry saves a floor's walls and zones at the version the caller read. REQ-016-6
func (a *API) putGeometry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in mapsvc.GeometryInput
	err := decodeLimit(r, &in, 8<<20)
	if err == nil {
		err = a.floorInScope(r, id)
	}
	var res *mapsvc.SaveResult
	if err == nil {
		res, err = a.floors.SaveGeometry(r.Context(), id, in)
	}
	details := map[string]any{"version": in.Version, "walls": len(in.Walls), "zones": len(in.Zones)}
	if res != nil {
		details["new_version"], details["change"], details["fovs_recomputed"] = res.Version, res.Change, res.FOVsRecomputed
	}
	a.record(r, "floor.geometry", "floor:"+id, err, details)
	respond(w, res, err)
}

// uploadPlan stores a PNG or JPEG plan (the raw body). REQ-016-2
func (a *API) uploadPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.floorInScope(r, id)
	var body []byte
	if err == nil {
		body, err = readBody(r, floorplan.MaxPlanBytes)
	}
	var meta *store.PlanMeta
	if err == nil {
		meta, err = a.floors.UploadPlan(r.Context(), id, body, principal(r).Display())
	}
	details := map[string]any{"bytes": len(body)}
	if meta != nil {
		details["content_type"], details["width_px"], details["height_px"] = meta.ContentType, meta.WidthPx, meta.HeightPx
	}
	a.record(r, "floor.plan", "floor:"+id, err, details)
	respond(w, meta, err)
}

// georefPlan fits the plan to floor metres; dry runs are not changes, so not audited. REQ-016-3
func (a *API) georefPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		mapsvc.GeorefInput
		DryRun bool `json:"dry_run"`
	}
	err := decode(r, &in)
	if err == nil {
		err = a.floorInScope(r, id)
	}
	var fit *floorplan.Fit
	if err == nil {
		fit, err = a.floors.Georeference(r.Context(), id, in.GeorefInput, in.DryRun)
	}
	if !in.DryRun {
		details := map[string]any{"transform": in.Transform, "points": len(in.Points)}
		if fit != nil {
			details["rms_error_m"] = fit.RMSErrorM
		}
		a.record(r, "floor.georef", "floor:"+id, err, details)
	}
	respond(w, fit, err)
}

// planImage serves a floor's plan image with an ETag. REQ-016-9
func (a *API) planImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.floorInScope(r, id); err != nil {
		respond(w, nil, err)
		return
	}
	data, ct, etag, err := a.st.GetPlanImage(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// importPlan converts a DXF or GeoJSON file (the raw body) into floor metres; it stores nothing,
// so it is not audited. Options: format, layers (comma-separated), units, transform, and points
// (a JSON array of control points). REQ-016-4
func (a *API) importPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.floorInScope(r, id); err != nil {
		respond(w, nil, err)
		return
	}
	q := r.URL.Query()
	opt := floorplan.Options{Units: q.Get("units"), Kind: floorplan.Kind(q.Get("transform"))}
	if l := q.Get("layers"); l != "" {
		for _, s := range strings.Split(l, ",") {
			if s = strings.TrimSpace(s); s != "" {
				opt.Layers = append(opt.Layers, s)
			}
		}
	}
	if p := q.Get("points"); p != "" {
		if err := json.Unmarshal([]byte(p), &opt.Points); err != nil {
			respond(w, nil, fmt.Errorf("%w: points must be a JSON array of {source, floor}: %v", mapsvc.ErrInvalid, err))
			return
		}
	}
	body, err := readBody(r, floorplan.MaxPlanBytes)
	if err != nil {
		respond(w, nil, err)
		return
	}
	res, err := a.floors.Import(r.Context(), id, q.Get("format"), body, opt)
	respond(w, res, err)
}

// readBody reads a request body of at most limit bytes (413 above it).
func readBody(r *http.Request, limit int64) ([]byte, error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		return nil, errTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", mapsvc.ErrInvalid, err)
	}
	return b, nil
}

var errTooLarge = errors.New("request body too large")
