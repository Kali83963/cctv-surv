package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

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
// health-only. Every runner answers snapshot requests for its camera (REQ-012-1, ADR-016).
type ingest struct {
	st       *store.Store
	nc       *nats.Conn // nil: no snapshots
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
	tenantID        string
	cam             *pipeline.Camera
	imageW, imageH  int     // calibrated image size: detector boxes are returned in this space
	fps             float64 // analytics frames per second
}

type ingestRunner struct {
	cancel    context.CancelFunc
	health    *source.Health
	done      chan struct{}
	detecting bool
	cam       *pipeline.Camera // the pipeline a detecting runner feeds; replaced on reload
}

// setTargets installs the detecting cameras of the loaded floors and reconciles at once:
// health-only runners start detecting, and detecting runners whose pipeline was rebuilt
// (new calibration, ROI or ownership) restart with the new one. REQ-012-5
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
	// snapshotDeadline is below the gateway's 10 s so the worker's own error reaches the caller.
	snapshotDeadline = 9 * time.Second
	// natsMaxJPEG keeps a snapshot under NATS's default 1 MB payload limit.
	natsMaxJPEG = 900 << 10
)

func newIngest(st *store.Store, nc *nats.Conn, relayURL string) *ingest {
	return &ingest{st: st, nc: nc, relayURL: strings.TrimRight(relayURL, "/"), running: map[string]*ingestRunner{}, kick: make(chan struct{}, 1)}
}

// run reconciles the camera set every 30 s (and on setTargets) and writes health every 5 s
// until ctx ends.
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
		tgt, hasTarget := g.targets[c.ID]
		wantDetect := g.det != nil && hasTarget
		if r, ok := g.running[c.ID]; ok {
			if r.detecting == wantDetect && (!wantDetect || r.cam == tgt.cam) {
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

// snapReq is a pending snapshot request.
type snapReq struct {
	msg      *nats.Msg
	w, h     int
	deadline time.Time
}

func (g *ingest) start(parent context.Context, id string, detecting bool) *ingestRunner {
	ctx, cancel := context.WithCancel(parent)
	tgt := g.targets[id]
	r := &ingestRunner{cancel: cancel, health: source.NewHealth(id, time.Now()), done: make(chan struct{}), detecting: detecting}
	if detecting {
		r.cam = tgt.cam
	}
	src := &source.RTSP{CameraID: id, URL: g.relayURL + "/" + relay.PathName(id), Health: r.health}
	frames := make(chan source.Frame, 64)
	snaps := make(chan snapReq, 4)
	var sub *nats.Subscription
	if g.nc != nil {
		var err error
		sub, err = g.nc.Subscribe(events.SnapshotSubject(id), func(m *nats.Msg) {
			var req events.SnapshotRequest
			if err := json.Unmarshal(m.Data, &req); err != nil || req.W <= 0 || req.H <= 0 || req.W > 7680 || req.H > 4320 {
				replySnapErr(m, events.SnapshotErrFailed, "bad snapshot request")
				return
			}
			select {
			case snaps <- snapReq{msg: m, w: req.W, h: req.H, deadline: time.Now().Add(snapshotDeadline)}:
			default:
				replySnapErr(m, events.SnapshotErrFailed, "too many snapshot requests for this camera")
			}
		})
		if err != nil {
			slog.Warn("ingest: snapshot subscription", "camera", id, "err", err)
		}
	}
	go func() {
		defer close(r.done)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.frameLoop(ctx, id, tgt, detecting, frames, snaps)
		}()
		_ = src.Run(ctx, frames) // returns only when ctx is cancelled
		wg.Wait()
		if sub != nil {
			_ = sub.Unsubscribe()
		}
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

// frameLoop decodes a camera's access units while it detects or a snapshot is pending.
// Detection: frames are converted at the analytics rate and only the newest image waits for
// inference, so a slow detector drops stale frames instead of queueing latency (REQ-010-1,
// REQ-010-3). Snapshots: the newest decoded picture is scaled to the requested size; a
// health-only camera starts a decoder for it and stops it afterwards (REQ-012-1).
func (g *ingest) frameLoop(ctx context.Context, id string, tgt detectTarget, detecting bool, frames <-chan source.Frame, snaps <-chan snapReq) {
	log := slog.With("camera", id)
	var latest chan *decode.Image
	st := &detectStats{}
	var wg sync.WaitGroup
	defer wg.Wait()
	if detecting {
		latest = make(chan *decode.Image, 1)
		wg.Add(2)
		go func() { defer wg.Done(); g.inferLoop(ctx, id, tgt, latest, st) }()
		go func() { defer wg.Done(); logStats(ctx, log, st) }()
	}
	outW, outH := 640, 640
	if g.det != nil {
		outW, outH = g.det.cfg.InputW, g.det.cfg.InputH
	}

	var dec decode.Decoder
	var codec string
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	unavailable := false // binary built without FFmpeg
	var pending []snapReq
	sampler := decode.NewSampler(tgt.fps)
	lastErr := time.Time{}
	expire := time.NewTicker(time.Second)
	defer expire.Stop()
	for {
		var f source.Frame
		select {
		case <-ctx.Done():
			for _, p := range pending {
				replySnapErr(p.msg, events.SnapshotErrFailed, "camera stopped")
			}
			return
		case p := <-snaps:
			if unavailable {
				replySnapErr(p.msg, events.SnapshotErrUnavailable, "vision-worker built without FFmpeg")
			} else {
				pending = append(pending, p)
			}
			continue
		case now := <-expire.C:
			pending = expireSnaps(pending, now)
			continue
		case f = <-frames:
		}
		if (!detecting && len(pending) == 0) || unavailable {
			if dec != nil { // the last snapshot was served: stop decoding a health-only camera
				dec.Close()
				dec, codec = nil, ""
			}
			continue
		}
		if dec == nil || f.Codec != codec {
			if !f.KeyFrame {
				continue // a decoder can only start on a random-access unit
			}
			if dec != nil {
				dec.Close()
			}
			var err error
			if dec, err = decode.New(f.Codec, outW, outH); err != nil {
				dec = nil
				if errors.Is(err, decode.ErrUnavailable) {
					if detecting {
						log.Error("detection disabled for camera: binary built without FFmpeg", "err", err)
					}
					unavailable = true
					for _, p := range pending {
						replySnapErr(p.msg, events.SnapshotErrUnavailable, "vision-worker built without FFmpeg")
					}
					pending = nil
					continue
				}
				log.Warn("decoder", "err", err)
				continue
			}
			codec = f.Codec
		}
		keep := detecting && sampler.Keep(f.PTS)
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
		if len(pending) > 0 {
			pending = serveSnaps(dec, pending)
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

// serveSnaps answers pending requests from the newest decoded picture; requests stay pending
// until the decoder has produced one.
func serveSnaps(dec decode.Decoder, pending []snapReq) []snapReq {
	for i, p := range pending {
		img, err := dec.Snapshot(p.w, p.h)
		if errors.Is(err, decode.ErrNoPicture) {
			return pending[i:]
		}
		if err != nil {
			replySnapErr(p.msg, events.SnapshotErrFailed, err.Error())
			continue
		}
		data, err := encodeJPEG(img, natsMaxJPEG)
		if err != nil {
			replySnapErr(p.msg, events.SnapshotErrFailed, err.Error())
			continue
		}
		_ = p.msg.RespondMsg(&nats.Msg{Data: data, Header: nats.Header{
			events.HeaderSourceSize: {fmt.Sprintf("%dx%d", img.SrcW, img.SrcH)},
			events.HeaderCapturedAt: {img.PTS.UTC().Format("2006-01-02T15:04:05.000Z07:00")},
		}})
	}
	return nil
}

func expireSnaps(pending []snapReq, now time.Time) []snapReq {
	kept := pending[:0]
	for _, p := range pending {
		if now.After(p.deadline) {
			replySnapErr(p.msg, events.SnapshotErrTimeout, "no picture decoded within 9 s (camera offline or no key frame)")
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

func replySnapErr(m *nats.Msg, code, msg string) {
	_ = m.RespondMsg(&nats.Msg{Header: nats.Header{events.HeaderSnapshotError: {code}, events.HeaderSnapshotMessage: {msg}}})
}

// encodeJPEG encodes packed RGB, lowering the quality until it fits in limit bytes.
func encodeJPEG(img *decode.Image, limit int) ([]byte, error) {
	rgba := image.NewRGBA(image.Rect(0, 0, img.W, img.H))
	for i, j := 0, 0; i+2 < len(img.Pix); i, j = i+3, j+4 {
		rgba.Pix[j], rgba.Pix[j+1], rgba.Pix[j+2], rgba.Pix[j+3] = img.Pix[i], img.Pix[i+1], img.Pix[i+2], 0xff
	}
	var buf bytes.Buffer
	for q := 85; q >= 25; q -= 15 {
		buf.Reset()
		if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		if buf.Len() <= limit {
			return buf.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("snapshot larger than %d bytes even at low quality", limit)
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
		b := pipeline.Batch(tgt.siteID, tgt.floorID, id, img.PTS, "", out)
		b.TenantID = tgt.tenantID
		if err := g.det.publish(ctx, b); err != nil && ctx.Err() == nil {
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
