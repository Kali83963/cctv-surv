package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"campusvision/internal/decode"
	"campusvision/internal/events"
	"campusvision/internal/infer"
	"campusvision/internal/pipeline"
	"campusvision/internal/relay"
	"campusvision/internal/source"
	"campusvision/internal/store"
)

// ingest reads every non-simulated camera with a stream URL through the relay and reports
// its health (REQ-009-5, REQ-009-6). With a detector configured, cameras that belong to a
// loaded floor are decoded, detected, tracked and published (REQ-010-3); others are
// health-only and their frames are dropped.
type ingest struct {
	st       *store.Store
	relayURL string     // e.g. rtsp://mediamtx:8554
	det      *detectEnv // nil: health only

	mu      sync.Mutex
	running map[string]*ingestRunner
	targets map[string]detectTarget
	kick    chan struct{} // setTargets asks run for an immediate reconcile
}

// detectEnv is what real-camera detection needs from the worker.
type detectEnv struct {
	client  *infer.Client
	cfg     infer.Config
	publish func(context.Context, events.DetectionBatch) error
}

// detectTarget is a real camera's pipeline and the context its events need.
type detectTarget struct {
	siteID, floorID string
	cam             *pipeline.Camera
	imageW, imageH  int     // calibrated image size: detector boxes are returned in this space
	fps             float64 // analytics frames per second
}

type ingestRunner struct {
	cancel    context.CancelFunc
	health    *source.Health
	done      chan struct{}
	detecting bool
}

// setTargets installs the detecting cameras of the loaded floors. Health-only runners for
// those cameras are restarted with detection by an immediate reconcile.
func (g *ingest) setTargets(t map[string]detectTarget) {
	g.mu.Lock()
	g.targets = t
	g.mu.Unlock()
	select {
	case g.kick <- struct{}{}:
	default: // a reconcile is already pending
	}
}

const (
	ingestReconcile = 30 * time.Second
	healthInterval  = 5 * time.Second
)

func newIngest(st *store.Store, relayURL string) *ingest {
	return &ingest{st: st, relayURL: strings.TrimRight(relayURL, "/"), running: map[string]*ingestRunner{}, kick: make(chan struct{}, 1)}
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
		case <-g.kick:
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
		_, hasTarget := g.targets[c.ID]
		wantDetect := g.det != nil && hasTarget
		if r, ok := g.running[c.ID]; ok {
			if r.detecting == wantDetect {
				continue // the relay follows stream_url changes; our relay URL depends only on the ID
			}
			r.cancel()
			<-r.done
		}
		g.running[c.ID] = g.start(ctx, c.ID, wantDetect)
		slog.Info("ingest: camera started", "camera", c.ID, "floor", c.FloorID, "detecting", wantDetect)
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

func (g *ingest) start(parent context.Context, id string, detecting bool) *ingestRunner {
	ctx, cancel := context.WithCancel(parent)
	r := &ingestRunner{cancel: cancel, health: source.NewHealth(id, time.Now()), done: make(chan struct{}), detecting: detecting}
	tgt := g.targets[id]
	src := &source.RTSP{CameraID: id, URL: g.relayURL + "/" + relay.PathName(id), Health: r.health}
	frames := make(chan source.Frame, 64)
	go func() {
		defer close(r.done)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if detecting {
				g.detectLoop(ctx, id, tgt, frames)
				return
			}
			for { // health only: count and drop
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

// detectStats are per-camera counters, logged every 10 s.
type detectStats struct {
	sampled, inferred, dropped, dets, errs atomic.Int64
	inferNS                                atomic.Int64
}

// detectLoop decodes every access unit, converts frames at the analytics rate, and hands only
// the newest image to inference: when the detector is slower than the camera, stale frames
// are dropped instead of queueing latency. REQ-010-1, REQ-010-3
func (g *ingest) detectLoop(ctx context.Context, id string, tgt detectTarget, frames <-chan source.Frame) {
	log := slog.With("camera", id)
	latest := make(chan *decode.Image, 1)
	st := &detectStats{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); g.inferLoop(ctx, id, tgt, latest, st) }()
	go func() { defer wg.Done(); logStats(ctx, log, st) }()
	defer wg.Wait()

	var dec decode.Decoder
	var codec string
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	sampler := decode.NewSampler(tgt.fps)
	lastErr := time.Time{}
	for {
		var f source.Frame
		select {
		case <-ctx.Done():
			return
		case f = <-frames:
		}
		if dec == nil || f.Codec != codec {
			if !f.KeyFrame {
				continue // a decoder can only start on a random-access unit
			}
			if dec != nil {
				dec.Close()
			}
			var err error
			if dec, err = decode.New(f.Codec, g.det.cfg.InputW, g.det.cfg.InputH); err != nil {
				if errors.Is(err, decode.ErrUnavailable) {
					log.Error("detection disabled for camera: binary built without FFmpeg", "err", err)
					drain(ctx, frames)
					return
				}
				log.Warn("decoder", "err", err)
				dec = nil
				continue
			}
			codec = f.Codec
		}
		keep := sampler.Keep(f.PTS)
		img, err := dec.Decode(f, keep)
		if err != nil {
			if time.Since(lastErr) > 10*time.Second {
				log.Warn("decode error; restarting decoder at next key frame", "err", err)
				lastErr = time.Now()
			}
			dec.Close()
			dec = nil
			continue
		}
		if img == nil {
			continue
		}
		st.sampled.Add(1)
		select {
		case latest <- img:
		default: // inference busy: replace the waiting image with this newer one
			select {
			case <-latest:
				st.dropped.Add(1)
			default:
			}
			latest <- img
		}
	}
}

func (g *ingest) inferLoop(ctx context.Context, id string, tgt detectTarget, latest <-chan *decode.Image, st *detectStats) {
	if err := g.det.client.WaitReady(ctx); err != nil {
		if ctx.Err() == nil {
			slog.Error("inference server not ready", "camera", id, "err", err)
		}
		return
	}
	for {
		var img *decode.Image
		select {
		case <-ctx.Done():
			return
		case img = <-latest:
		}
		t0 := time.Now()
		ictx, cancel := context.WithTimeout(ctx, 10*time.Second)
		dets, err := g.det.client.Detect(ictx, img.Pix, img.W, img.H, tgt.imageW, tgt.imageH)
		cancel()
		if err != nil {
			if st.errs.Add(1)%50 == 1 {
				slog.Warn("inference failed", "camera", id, "err", err)
			}
			continue
		}
		st.inferNS.Add(int64(time.Since(t0)))
		st.inferred.Add(1)
		st.dets.Add(int64(len(dets)))
		out := tgt.cam.Observe(img.PTS, dets)
		if err := g.det.publish(ctx, pipeline.Batch(tgt.siteID, tgt.floorID, id, img.PTS, "", out)); err != nil && ctx.Err() == nil {
			slog.Warn("publish", "camera", id, "err", err)
		}
	}
}

func logStats(ctx context.Context, log *slog.Logger, st *detectStats) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n := st.inferred.Swap(0)
			ns := st.inferNS.Swap(0)
			dets := st.dets.Swap(0)
			avg := time.Duration(0)
			if n > 0 {
				avg = time.Duration(ns / n)
			}
			log.Info("detect", "sampled_fps", float64(st.sampled.Swap(0))/10, "inferred_fps", float64(n)/10,
				"infer_ms", avg.Milliseconds(), "persons_per_frame", float64(dets)/float64(max(n, 1)),
				"dropped", st.dropped.Swap(0), "errors", st.errs.Swap(0))
		}
	}
}

func drain(ctx context.Context, frames <-chan source.Frame) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-frames:
		}
	}
}
