package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"campusvision/internal/relay"
	"campusvision/internal/source"
	"campusvision/internal/store"
)

// ingest reads every non-simulated camera with a stream URL through the relay and reports
// its health (REQ-009-5, REQ-009-6). Until SPEC-010 lands, frames are counted and dropped.
type ingest struct {
	st       *store.Store
	relayURL string // e.g. rtsp://mediamtx:8554

	mu      sync.Mutex
	running map[string]*ingestRunner
}

type ingestRunner struct {
	cancel context.CancelFunc
	health *source.Health
	done   chan struct{}
}

const (
	ingestReconcile = 30 * time.Second
	healthInterval  = 5 * time.Second
)

func newIngest(st *store.Store, relayURL string) *ingest {
	return &ingest{st: st, relayURL: strings.TrimRight(relayURL, "/"), running: map[string]*ingestRunner{}}
}

// run reconciles the camera set every 30 s and writes health every 5 s until ctx ends.
func (g *ingest) run(ctx context.Context) {
	g.reconcile(ctx)
	rec := time.NewTicker(ingestReconcile)
	defer rec.Stop()
	hb := time.NewTicker(healthInterval)
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			g.stopAll()
			return
		case <-rec.C:
			g.reconcile(ctx)
		case <-hb.C:
			g.reportHealth(ctx)
		}
	}
}

func (g *ingest) reconcile(ctx context.Context) {
	cams, err := g.st.ListStreamCameras(ctx)
	if err != nil {
		slog.Warn("ingest: listing stream cameras", "err", err)
		return
	}
	want := map[string]bool{}
	for _, c := range cams {
		want[c.ID] = true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range cams {
		if _, ok := g.running[c.ID]; ok {
			continue // the relay follows stream_url changes; our relay URL depends only on the ID
		}
		g.running[c.ID] = g.start(ctx, c.ID)
		slog.Info("ingest: camera started", "camera", c.ID, "floor", c.FloorID)
	}
	for id, r := range g.running {
		if !want[id] {
			r.cancel()
			<-r.done
			delete(g.running, id)
			slog.Info("ingest: camera stopped", "camera", id)
		}
	}
}

func (g *ingest) start(parent context.Context, id string) *ingestRunner {
	ctx, cancel := context.WithCancel(parent)
	r := &ingestRunner{cancel: cancel, health: source.NewHealth(id, time.Now()), done: make(chan struct{})}
	src := &source.RTSP{CameraID: id, URL: g.relayURL + "/" + relay.PathName(id), Health: r.health}
	frames := make(chan source.Frame, 64)
	go func() {
		defer close(r.done)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			// SPEC-010 replaces this drain with decode → detect → pipeline.Camera.
			for {
				select {
				case <-ctx.Done():
					return
				case <-frames:
				}
			}
		}()
		_ = src.Run(ctx, frames) // returns only when ctx is cancelled
		wg.Wait()
	}()
	return r
}

func (g *ingest) reportHealth(ctx context.Context) {
	now := time.Now()
	g.mu.Lock()
	reports := make([]store.HealthReport, 0, len(g.running))
	for _, r := range g.running {
		s := r.health.Snapshot(now, healthInterval)
		rep := store.HealthReport{CameraID: s.CameraID, CameraHealth: store.CameraHealth{
			Status: string(s.Status), FPS: s.FPS, BitrateKbps: s.BitrateKbps, Codec: s.Codec,
			Width: s.Width, Height: s.Height, Reconnects: s.Reconnects, LastError: s.LastError,
		}}
		if !s.LastFrame.IsZero() {
			t := s.LastFrame
			rep.LastFrameAt = &t
		}
		reports = append(reports, rep)
	}
	g.mu.Unlock()
	if err := g.st.WriteCameraHealth(ctx, reports); err != nil && ctx.Err() == nil {
		slog.Warn("ingest: writing camera health", "err", err)
	}
}

func (g *ingest) stopAll() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, r := range g.running {
		r.cancel()
		<-r.done
		delete(g.running, id)
	}
}
