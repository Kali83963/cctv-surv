// Command recorder-index indexes the relay's recorded fMP4 segments in Postgres and enforces
// retention (SPEC-014, ADR-018). It shares the recordings volume with MediaMTX; the files are the
// source of truth, so a restart rebuilds the index from them. It never serves video.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"campusvision/internal/config"
	"campusvision/internal/recording"
	"campusvision/internal/store"
)

// migration is the schema version this service needs; the api-gateway applies migrations.
const migration = "0007_recording"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := loadConfig(config.Env)
	if err != nil {
		fatal("config", err)
	}
	st, err := waitForSchema(ctx, config.Load().DatabaseURL)
	if err != nil {
		fatal("postgres", err)
	}
	defer st.Close()
	slog.Info("recorder-index started", "dir", cfg.Root, "retention_days", cfg.RetentionDays,
		"min_free_pct", cfg.MinFreePct, "scan_every", cfg.ScanInterval)
	if err := recording.NewIndexer(cfg, st).Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fatal("index", err)
	}
}

// loadConfig reads RECORDINGS_DIR, RECORDING_RETENTION_DAYS, RECORDING_MIN_FREE_PCT and
// RECORDING_SCAN_INTERVAL.
func loadConfig(env func(key, def string) string) (recording.Config, error) {
	cfg := recording.Config{Root: env("RECORDINGS_DIR", recording.Dir)}
	days, err := strconv.Atoi(env("RECORDING_RETENTION_DAYS", "14"))
	if err != nil || days < 1 || days > recording.MaxRetentionDays {
		return cfg, fmt.Errorf("RECORDING_RETENTION_DAYS must be 1..%d", recording.MaxRetentionDays)
	}
	pct, err := strconv.ParseFloat(env("RECORDING_MIN_FREE_PCT", "10"), 64)
	if err != nil || pct < 0 || pct >= 100 {
		return cfg, errors.New("RECORDING_MIN_FREE_PCT must be 0..99 (0 turns the free-space guard off)")
	}
	every, err := time.ParseDuration(env("RECORDING_SCAN_INTERVAL", "10s"))
	if err != nil || every < time.Second {
		return cfg, errors.New("RECORDING_SCAN_INTERVAL must be a duration of at least 1s")
	}
	cfg.RetentionDays, cfg.MinFreePct, cfg.ScanInterval = days, pct, every
	cfg.Disk = recording.DirDisk{Path: cfg.Root}
	return cfg, nil
}

// waitForSchema connects and waits until the gateway has applied the recording migration.
func waitForSchema(ctx context.Context, dsn string) (*store.Store, error) {
	var st *store.Store
	for i := 0; ; i++ {
		var err error
		if st == nil {
			st, err = store.Open(ctx, dsn)
		}
		if err == nil {
			var ok bool
			if ok, err = st.HasMigration(ctx, migration); err == nil && ok {
				return st, nil
			}
			if err == nil {
				err = fmt.Errorf("migration %s not applied yet (the api-gateway applies it)", migration)
			}
		}
		if i%10 == 0 {
			slog.Info("waiting for the database schema", "err", err)
		}
		select {
		case <-ctx.Done():
			if st != nil {
				st.Close()
			}
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", err)
	os.Exit(1)
}
