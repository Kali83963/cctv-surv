// Command api-gateway serves the REST/SSE API and the prototype UI (SPEC-003, SPEC-005, SPEC-006).
// In M0 it also hosts the map, camera and heatmap services (ADR-003).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // site time zones for recording schedules (SPEC-014); the image has no zoneinfo

	"github.com/nats-io/nats.go"

	"campusvision/internal/auth"
	"campusvision/internal/bus"
	"campusvision/internal/config"
	"campusvision/internal/events"
	"campusvision/internal/mapsvc"
	"campusvision/internal/secrets"
	"campusvision/internal/seed"
	"campusvision/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := config.Load()
	webDir := config.Env("WEB_DIR", "web")
	seedFile := config.Env("SEED_FILE", "")

	// SPEC-017 D2: the system connection (SYSTEM_DATABASE_URL) migrates, seeds, keeps sessions
	// and the audit log, and serves the relay sync across tenants. Requests run on DATABASE_URL
	// as DB_APP_ROLE (cv_app), which row-level security limits to the request's tenant.
	sys, err := openStore(ctx, config.Env("SYSTEM_DATABASE_URL", cfg.DatabaseURL), "")
	if err != nil {
		fatal("postgres", err)
	}
	defer sys.Close()
	if err := sys.Migrate(ctx); err != nil {
		fatal("migrate", err)
	}
	if seedFile != "" {
		seedIfEmpty(ctx, sys, seedFile)
	}
	st, err := openStore(ctx, cfg.DatabaseURL, config.Env("DB_APP_ROLE", store.AppRole))
	if err != nil {
		fatal("postgres (app role)", err)
	}
	defer st.Close()

	hub := newHub()
	nc, _, err := bus.Connect(cfg.NATSURL, "api-gateway")
	if err != nil {
		fatal("nats", err)
	}
	defer nc.Drain()
	if _, err := nc.Subscribe(events.LiveWildcard, func(m *nats.Msg) {
		hub.broadcast(m.Subject[len("live."):], m.Data)
	}); err != nil {
		fatal("subscribe live", err)
	}

	box, err := secrets.FromEnv()
	if err != nil {
		fatal("secret key", err)
	}
	if box == nil {
		slog.Warn("CV_SECRET_KEY not set: cameras with credentials will be refused (ADR-011)")
	}
	// SPEC-013: authentication, roles and scope, audit log.
	acfg, err := auth.LoadConfig(os.Getenv)
	if err != nil {
		fatal("auth config", err)
	}
	if err := sys.SetAuditRetention(ctx, acfg.AuditRetention); err != nil {
		fatal("audit retention", err)
	}
	au := auth.NewOff(acfg, sys)
	if acfg.Mode == auth.ModeOIDC {
		if au, err = connectAuth(ctx, acfg, sys, box); err != nil {
			fatal("oidc", err)
		}
		slog.Info("authentication: OIDC", "issuer", acfg.Issuer, "client", acfg.ClientID, "public_url", acfg.PublicURL)
	}
	au.UseTenants(sys)
	go au.Run(ctx)
	retention, err := strconv.Atoi(config.Env("RECORDING_RETENTION_DAYS", "14"))
	if err != nil || retention < 1 || retention > 365 {
		fatal("RECORDING_RETENTION_DAYS", errors.New("must be a number of days, 1..365"))
	}
	detectorPx, err := config.DetectorInputPx()
	if err != nil {
		fatal("config", err)
	}
	api := &API{st: st, tenants: sys, svc: mapsvc.New(st).WithSecrets(box), hub: hub, snap: nc, auth: au, retentionDays: retention,
		detectorPx: detectorPx}
	api.floors = mapsvc.NewFloors(st, api.svc)
	// FOVs stored under older rules (before wall occlusion) are recomputed once, for every
	// tenant (system connection). REQ-015-3
	if n, err := mapsvc.New(sys).WithSecrets(box).RecomputeStale(ctx); err != nil {
		slog.Error("recompute FOVs", "err", err, "cameras_done", n)
	} else if n > 0 {
		slog.Info("recomputed camera FOVs under the current rules", "cameras", n, "fov_version", store.FOVVersion)
	}
	if relayAPI := config.Env("RELAY_API_URL", "http://localhost:9997"); relayAPI != "off" {
		api.relay = newRelaySyncer(sys, relayAPI, box)
		go api.relay.run(ctx)
	}
	mux := http.NewServeMux()
	api.routes(mux)
	mux.Handle("GET /", spaHandler(webDir)) // SPEC-018 REQ-018-11

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           logRequests(mux),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: SSE streams are long-lived.
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	slog.Info("api-gateway listening", "addr", cfg.HTTPAddr, "web", webDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal("http", err)
	}
}

// connectAuth retries discovery while the identity provider is starting (Keycloak takes ~30 s).
func connectAuth(ctx context.Context, cfg auth.Config, st *store.Store, box *secrets.Box) (*auth.Auth, error) {
	var lastErr error
	for i := 0; i < 60; i++ {
		a, err := auth.New(ctx, cfg, st, box, st)
		if err == nil {
			return a, nil
		}
		if box == nil {
			return nil, err
		}
		lastErr = err
		slog.Info("waiting for the identity provider", "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return nil, lastErr
}

// openStore retries while Postgres is starting. role, if set, is the role the connections run as.
func openStore(ctx context.Context, dsn, role string) (*store.Store, error) {
	var lastErr error
	for i := 0; i < 30; i++ {
		st, err := store.OpenApp(ctx, dsn, role)
		if err == nil {
			return st, nil
		}
		lastErr = err
		slog.Info("waiting for postgres", "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return nil, lastErr
}

func seedIfEmpty(ctx context.Context, st *store.Store, path string) {
	// Seed when no floor exists yet (a site row alone may be left by an interrupted seed;
	// Apply is idempotent so re-running is safe).
	floors, err := st.ListFloorIDs(ctx)
	if err != nil || len(floors) > 0 {
		return
	}
	f, err := seed.Load(path)
	if err != nil {
		slog.Error("seed load", "err", err)
		return
	}
	if err := seed.Apply(ctx, st, f); err != nil {
		slog.Error("seed apply", "err", err)
		return
	}
	slog.Info("database seeded", "file", path)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if r.URL.Path != "/healthz" {
			slog.Debug("http", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start))
		}
	})
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", err)
	os.Exit(1)
}
