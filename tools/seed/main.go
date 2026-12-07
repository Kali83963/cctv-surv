// Command seed applies migrations and loads a site description (REQ-001-4, REQ-001-6).
//
//	go run ./tools/seed [-file deploy/seed/demo-campus.json]
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"campusvision/internal/config"
	"campusvision/internal/seed"
	"campusvision/internal/store"
)

func main() {
	file := flag.String("file", "deploy/seed/demo-campus.json", "seed file")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cfg := config.Load()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fail("connect", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		fail("migrate", err)
	}
	f, err := seed.Load(*file)
	if err != nil {
		fail("load", err)
	}
	if err := seed.Apply(ctx, st, f); err != nil {
		fail("apply", err)
	}
	for _, b := range f.Buildings {
		for _, fl := range b.Floors {
			if cv, err := st.GetCoverage(ctx, fl.ID); err == nil {
				slog.Info("coverage", "floor", fl.ID, "coverage_pct", round1(cv.CoveragePct), "overlap_m2", round1(cv.OverlapAreaM2))
			}
		}
	}
	slog.Info("seed complete", "site", f.Site.ID)
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }

func fail(step string, err error) {
	slog.Error("seed failed", "step", step, "err", err)
	os.Exit(1)
}
