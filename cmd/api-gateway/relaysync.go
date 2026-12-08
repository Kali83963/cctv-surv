package main

import (
	"context"
	"log/slog"
	"net/url"
	"time"

	"campusvision/internal/relay"
	"campusvision/internal/secrets"
	"campusvision/internal/store"
)

// relaySyncer keeps MediaMTX paths equal to the camera registry: at start-up, every 30 s,
// shortly after each camera change (REQ-009-2) and at each recording-schedule boundary
// (SPEC-014 REQ-014-3). A relay outage is logged, never fatal.
type relaySyncer struct {
	st      *store.Store
	client  *relay.Client
	box     *secrets.Box // nil: no credentials can be injected
	trigger chan struct{}
	locs    map[string]*time.Location
}

func newRelaySyncer(st *store.Store, apiURL string, box *secrets.Box) *relaySyncer {
	return &relaySyncer{st: st, client: relay.New(apiURL), box: box, trigger: make(chan struct{}, 1),
		locs: map[string]*time.Location{}}
}

// location caches time zones; an unknown zone is UTC, logged once.
func (r *relaySyncer) location(tz string) *time.Location {
	if l, ok := r.locs[tz]; ok {
		return l
	}
	l, err := time.LoadLocation(tz)
	if err != nil {
		slog.Warn("unknown site time zone; schedules use UTC", "timezone", tz, "err", err)
		l = time.UTC
	}
	r.locs[tz] = l
	return l
}

// kick requests a sync without blocking. Safe on a nil syncer (relay disabled).
func (r *relaySyncer) kick() {
	if r == nil {
		return
	}
	select {
	case r.trigger <- struct{}{}:
	default:
	}
}

func (r *relaySyncer) run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	boundary := time.NewTimer(time.Hour)
	defer boundary.Stop()
	failing := false
	for {
		next, err := r.sync(ctx)
		// Wake at the next schedule boundary as well as every 30 s. REQ-014-3
		boundary.Stop()
		if !next.IsZero() {
			boundary.Reset(time.Until(next))
		}
		switch {
		case err != nil && !failing:
			slog.Warn("relay sync failed (will retry)", "err", err)
			failing = true
		case err == nil && failing:
			slog.Info("relay sync recovered")
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-boundary.C:
		case <-r.trigger:
		}
	}
}

// sync applies the registry and returns the next recording-schedule boundary (zero: none).
func (r *relaySyncer) sync(ctx context.Context) (time.Time, error) {
	cams, err := r.st.ListStreamCameras(ctx)
	if err != nil {
		return time.Time{}, err
	}
	sealed, err := r.st.CameraSecrets(ctx)
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now()
	var next time.Time
	want := make(map[string]relay.Want, len(cams))
	for _, c := range cams {
		loc := r.location(c.Timezone)
		w := relay.Want{Source: c.StreamURL, Record: c.Recording.Active(loc, now)}
		if b := c.Recording.NextBoundary(loc, now); !b.IsZero() && (next.IsZero() || b.Before(next)) {
			next = b
		}
		want[c.ID] = w
		sec, ok := sealed[c.ID]
		if !ok {
			continue
		}
		// Credentials are decrypted only here, in memory, to build the relay's source URL. REQ-008-5
		cred, err := r.box.Open(c.ID, sec.Ciphertext, sec.Nonce)
		if err != nil {
			slog.Warn("camera credentials unusable; relaying without them", "camera", c.ID, "err", err)
			continue
		}
		if u, err := url.Parse(c.StreamURL); err == nil {
			u.User = url.UserPassword(cred.Username, cred.Password)
			w.Source = u.String()
			want[c.ID] = w
		}
	}
	res, err := r.client.Sync(ctx, want)
	if res.Changed() {
		slog.Info("relay paths synced", "added", res.Added, "patched", res.Patched, "deleted", res.Deleted)
	}
	return next, err
}
