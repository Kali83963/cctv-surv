package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"campusvision/internal/mapsvc"
	"campusvision/internal/onvif"
	"campusvision/internal/store"
)

// redactAddress drops any user:password@ from a probe address before it is recorded.
func redactAddress(s string) string {
	if u, err := url.Parse(s); err == nil && u.User != nil {
		u.User = nil
		return u.String()
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// POST /v1/onvif/probe {address, username, password}. REQ-008-3, REQ-008-4
// The password is used for this request only: it is not stored, echoed or logged.
func (a *API) onvifProbe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Address  string `json:"address"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	details := map[string]any{"address": redactAddress(in.Address)} // REQ-013-7, never credentials
	if _, err := onvif.DeviceURL(in.Address); err != nil {
		a.record(r, "onvif.probe", "onvif", mapsvc.ErrInvalid, details)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := onvif.NewClient(in.Username, in.Password).Probe(ctx, in.Address)
	if err == nil {
		a.record(r, "onvif.probe", "onvif", nil, details)
	} else {
		details["result"] = "device unreachable, refused or not ONVIF"
		_ = a.auth.Record(r.Context(), r, principal(r), "onvif.probe", "onvif", store.OutcomeError, details)
	}
	var fault *onvif.Fault
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, info)
	case errors.As(err, &fault) && fault.Unauthorized():
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": fault.Error()})
	case errors.As(err, &fault):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fault.Error()})
	default:
		// Unreachable device or not ONVIF. The error names the address only, never credentials.
		slog.Info("onvif probe failed", "address", in.Address, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

// POST /v1/onvif/discover {timeout_ms}. REQ-008-1
func (a *API) onvifDiscover(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TimeoutMS int `json:"timeout_ms"`
	}
	if err := decode(r, &in); err != nil {
		respond(w, nil, err)
		return
	}
	timeout := time.Duration(in.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	timeout = min(timeout, 15*time.Second)
	devs, err := onvif.Discover(r.Context(), timeout)
	a.record(r, "onvif.discover", "onvif", err, map[string]any{"timeout_ms": timeout.Milliseconds(), "found": len(devs)})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs,
		"note": "WS-Discovery needs layer-2 access to the camera network; inside Docker Desktop it finds nothing, use /v1/onvif/probe with an address"})
}
