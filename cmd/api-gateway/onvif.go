package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"campusvision/internal/onvif"
)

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
	if _, err := onvif.DeviceURL(in.Address); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	info, err := onvif.NewClient(in.Username, in.Password).Probe(ctx, in.Address)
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
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs,
		"note": "WS-Discovery needs layer-2 access to the camera network; inside Docker Desktop it finds nothing, use /v1/onvif/probe with an address"})
}
