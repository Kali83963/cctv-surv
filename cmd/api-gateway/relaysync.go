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

// relaySyncer keeps MediaMTX paths equal to the camera registry: at start-up, every 30 s and
// shortly after each camera change (REQ-009-2). A relay outage is logged, never fatal.
type relaySyncer struct {
	st      *store.Store
	client  *relay.Client
	box     *secrets.Box // nil: no credentials can be injected
	trigger chan struct{}
}

func newRelaySyncer(st *store.Store, apiURL string, box *secrets.Box) *relaySyncer {
	return &relaySyncer{st: st, client: relay.New(apiURL), box: box, trigger: make(chan struct{}, 1)}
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
	failing := false
	for {
		err := r.sync(ctx)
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
		case <-r.trigger:
		}
	}
}

func (r *relaySyncer) sync(ctx context.Context) error {
	cams, err := r.st.ListStreamCameras(ctx)
	if err != nil {
		return err
	}
	sealed, err := r.st.CameraSecrets(ctx)
	if err != nil {
		return err
	}
	want := make(map[string]string, len(cams))
	for _, c := range cams {
		want[c.ID] = c.StreamURL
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
			want[c.ID] = u.String()
		}
	}
	res, err := r.client.Sync(ctx, want)
	if res.Changed() {
		slog.Info("relay paths synced", "added", res.Added, "patched", res.Patched, "deleted", res.Deleted)
	}
	return err
}
