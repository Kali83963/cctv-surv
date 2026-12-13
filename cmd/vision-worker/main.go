// Command vision-worker runs the perception pipeline for every camera it is assigned and
// publishes per-frame detections to JetStream (SPEC-004).
//
// Simulated cameras produce detections (ADR-004). Real cameras are ingested through the
// MediaMTX relay (SPEC-009) and, with an inference server, decoded and detected (SPEC-010).
// In live mode, camera changes (new cameras, calibrations, ROIs) are picked up within 15 s
// without a restart (SPEC-012 REQ-012-5). Live mode follows wall-clock time; replay mode
// processes a past time range as fast as possible, as recorded footage would be.
//
//	go run ./cmd/vision-worker                                  # live
//	go run ./cmd/vision-worker -replay-from 2026-12-01T08:00:00Z -replay-to 2026-12-01T12:00:00Z
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"campusvision/internal/bus"
	"campusvision/internal/config"
	"campusvision/internal/events"
	"campusvision/internal/geo"
	"campusvision/internal/infer"
	"campusvision/internal/pipeline"
	"campusvision/internal/sim"
	"campusvision/internal/store"
)

type options struct {
	floor     string
	fps       float64
	scale     float64
	seed      int64
	tz        *time.Location
	from, to  time.Time
	replay    bool
	replaySpd float64
	format    events.Format
	// realDetect: an inference server is configured, so real cameras with a stream run the
	// detector (SPEC-010) and own grid cells.
	realDetect bool
	// detectorInputPx ranks cameras for ownership by image detail (REQ-015-10).
	detectorInputPx int
}

func main() {
	var o options
	var tzName, from, to, format string
	flag.StringVar(&o.floor, "floor", "", "only run this floor (default: all floors with simulated cameras)")
	flag.Float64Var(&o.fps, "fps", 5, "analytics frames per second")
	flag.Float64Var(&o.scale, "scale", 1, "simulated population multiplier")
	flag.Int64Var(&o.seed, "seed", time.Now().UnixNano(), "simulation random seed")
	flag.StringVar(&tzName, "tz", "Local", "time zone for the simulated daily occupancy curve")
	flag.StringVar(&from, "replay-from", "", "replay mode: start time (RFC3339)")
	flag.StringVar(&to, "replay-to", "", "replay mode: end time (RFC3339)")
	flag.Float64Var(&o.replaySpd, "replay-speed", 0, "replay speed multiple of real time (0 = as fast as possible)")
	flag.StringVar(&format, "event-format", config.Env("EVENT_FORMAT", string(events.FormatProto)),
		"detection event wire format: proto, or json for rollback (SPEC-007)")
	flag.Parse()

	var err error
	if o.format, err = events.ParseFormat(format); err != nil {
		fatal("bad -event-format", err)
	}
	if o.detectorInputPx, err = config.DetectorInputPx(); err != nil {
		fatal("config", err)
	}
	if o.tz, err = time.LoadLocation(tzName); err != nil {
		fatal("bad -tz", err)
	}
	if from != "" || to != "" {
		o.replay = true
		if o.from, err = time.Parse(time.RFC3339, from); err != nil {
			fatal("bad -replay-from", err)
		}
		if o.to, err = time.Parse(time.RFC3339, to); err != nil {
			fatal("bad -replay-to", err)
		}
		if !o.to.After(o.from) {
			fatal("replay range", fmt.Errorf("-replay-to must be after -replay-from"))
		}
	}
	if o.fps <= 0 || o.fps > 30 {
		fatal("bad -fps", fmt.Errorf("must be in (0, 30]"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := config.Load()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fatal("postgres", err)
	}
	defer st.Close()
	nc, js, err := bus.Connect(cfg.NATSURL, "vision-worker")
	if err != nil {
		fatal("nats", err)
	}
	defer nc.Drain()
	if err := bus.EnsureStreams(ctx, js); err != nil {
		fatal("ensure streams", err)
	}

	if o.replay {
		floors, _ := waitForFloors(ctx, st, o)
		for _, f := range floors {
			if len(f.Cameras) == 0 {
				continue
			}
			if err := runReplay(ctx, st, js, f, o); err != nil {
				fatal("replay", err)
			}
		}
		return
	}

	var wg sync.WaitGroup
	// Real cameras: ingest through the relay and report health (REQ-009-6); with an inference
	// server, also decode → detect → track → publish (REQ-010-3).
	var ing *ingest
	if relayURL := config.Env("RELAY_RTSP_URL", "rtsp://localhost:8554"); relayURL != "off" {
		ing = newIngest(st, nc, relayURL)
		if addr := config.Env("INFER_URL", ""); addr != "" && addr != "off" {
			icfg := infer.DefaultConfig()
			icfg.Model = config.Env("INFER_MODEL", icfg.Model)
			if v, err := strconv.ParseFloat(config.Env("DETECT_MIN_SCORE", ""), 64); err == nil {
				icfg.MinScore = v
			}
			client, err := infer.Dial(addr, icfg)
			if err != nil {
				fatal("inference client", err)
			}
			defer client.Close()
			ing.det = &detectEnv{client: client, cfg: icfg, publish: func(ctx context.Context, b events.DetectionBatch) error {
				_, err := publish(ctx, js, o.format, []events.DetectionBatch{b})
				return err
			}}
			o.realDetect = true
			slog.Info("real-camera detection enabled", "infer", addr, "model", icfg.Model, "min_score", icfg.MinScore)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ing.run(ctx)
		}()
	}
	// Each generation runs the floors as loaded; a camera change ends it and starts the next.
	version, err := st.ConfigVersion(ctx)
	if err != nil {
		slog.Warn("camera configuration version", "err", err)
	}
	floors, targets := waitForFloors(ctx, st, o)
	for ctx.Err() == nil {
		if ing != nil {
			ing.setTargets(targets)
		}
		gen, stopGen := context.WithCancel(ctx)
		var gwg sync.WaitGroup
		for _, f := range floors {
			if len(f.Cameras) == 0 {
				continue // real cameras only: driven by ingest
			}
			gwg.Add(1)
			go func(f *pipeline.Floor) {
				defer gwg.Done()
				runLive(gen, js, f, o)
			}(f)
		}
		version, floors, targets = waitForConfigChange(ctx, st, o, version)
		stopGen()
		gwg.Wait()
	}
	wg.Wait()
	slog.Info("vision-worker stopped")
}

// configPoll is how often the worker checks for camera changes. REQ-012-5
const configPoll = 15 * time.Second

// waitForConfigChange blocks until the camera configuration fingerprint changes and the floors
// reload, then returns the new state. It returns when ctx ends. REQ-012-5
func waitForConfigChange(ctx context.Context, st *store.Store, o options, version string) (string, []*pipeline.Floor, map[string]detectTarget) {
	t := time.NewTicker(configPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return version, nil, nil
		case <-t.C:
		}
		v, err := st.ConfigVersion(ctx)
		if err != nil || v == version {
			continue
		}
		floors, targets, err := loadFloors(ctx, st, o)
		if err != nil {
			slog.Warn("reloading floors after a camera change; will retry", "err", err)
			continue // version not advanced: retried at the next tick
		}
		slog.Info("camera configuration changed: floors reloaded", "floors", len(floors), "detecting_real", len(targets))
		return v, floors, targets
	}
}

// waitForFloors loads floors with detecting cameras, retrying until some exist (the stack may still be seeding).
func waitForFloors(ctx context.Context, st *store.Store, o options) ([]*pipeline.Floor, map[string]detectTarget) {
	for {
		floors, targets, err := loadFloors(ctx, st, o)
		if err != nil {
			slog.Warn("loading floors", "err", err)
		} else if len(floors) > 0 {
			return floors, targets
		} else {
			slog.Info("no floors with detecting cameras yet; waiting (run tools/seed)")
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(5 * time.Second):
		}
	}
}

func loadFloors(ctx context.Context, st *store.Store, o options) ([]*pipeline.Floor, map[string]detectTarget, error) {
	targets := map[string]detectTarget{}
	ids := []string{o.floor}
	if o.floor == "" {
		var err error
		if ids, err = st.ActiveFloorIDs(ctx); err != nil { // disabled tenants' floors stop (REQ-017-1)
			return nil, nil, err
		}
	}
	var out []*pipeline.Floor
	for i, id := range ids {
		fl, err := st.GetFloor(ctx, id)
		if err != nil {
			return nil, nil, fmt.Errorf("floor %s: %w", id, err)
		}
		walls, err := geo.WallsFromGeoJSON(fl.Walls)
		if err != nil {
			return nil, nil, fmt.Errorf("floor %s walls: %w", id, err)
		}
		spec := pipeline.FloorSpec{SiteID: fl.SiteID, FloorID: fl.ID, TenantID: fl.TenantID, Grid: fl.Grid(), Walls: walls,
			DetectorInputPx: o.detectorInputPx}
		for _, z := range fl.Zones {
			spec.Zones = append(spec.Zones, pipeline.ZoneSpec{ID: z.ID, Name: z.Name, Kind: z.Kind, Capacity: z.Capacity, Poly: z.Polygon()})
		}
		for _, c := range fl.Cameras {
			spec.Cameras = append(spec.Cameras, pipeline.CameraSpec{
				ID: c.ID, H: c.Homography, Pos: c.Position, FOV: c.FOVPolygons(), MaxRange: c.MaxRangeM,
				ImageW: c.ImageW, ImageH: c.ImageH, Pose: c.Pose, Simulated: c.Simulated, ROI: c.ROI,
				RealDetector: o.realDetect && !c.Simulated && c.StreamURL != "",
			})
		}
		f, err := pipeline.NewSimFloor(spec, o.seed+int64(i)*1000, o.scale, sim.DefaultNoise())
		if err != nil {
			return nil, nil, err
		}
		if len(f.Skipped) > 0 {
			slog.Info("cameras without a detector (health only)", "floor", id, "cameras", f.Skipped)
		}
		if len(f.Cameras) == 0 && len(f.Real) == 0 {
			continue
		}
		for _, c := range fl.Cameras {
			if cam, ok := f.Real[c.ID]; ok {
				targets[c.ID] = detectTarget{siteID: fl.SiteID, floorID: fl.ID, tenantID: fl.TenantID, cam: cam, imageW: c.ImageW,
					imageH: c.ImageH, fps: c.AnalyticsFPS}
			}
		}
		slog.Info("floor ready", "floor", id, "simulated", len(f.Cameras), "real", len(f.Real), "owned_cells", f.Own.CoveredCells())
		out = append(out, f)
	}
	return out, targets, nil
}

// eventMsg wraps an encoded event with its Content-Type header. REQ-007-3
func eventMsg(subject string, data []byte, f events.Format) *nats.Msg {
	return &nats.Msg{Subject: subject, Data: data, Header: nats.Header{events.HeaderContentType: {f.ContentType()}}}
}

func publish(ctx context.Context, js jetstream.JetStream, f events.Format, batches []events.DetectionBatch) (owned int, err error) {
	for _, b := range batches {
		data, err := events.EncodeBatch(b, f)
		if err != nil {
			return owned, err
		}
		if _, err := js.PublishMsgAsync(eventMsg(events.DetectionSubject(b.SiteID, b.FloorID, b.CameraID), data, f)); err != nil {
			return owned, err
		}
		for _, d := range b.Detections {
			if d.Owned {
				owned++
			}
		}
	}
	// Backpressure: never let in-flight async publishes grow without bound.
	if js.PublishAsyncPending() > 512 {
		select {
		case <-js.PublishAsyncComplete():
		case <-time.After(60 * time.Second):
			return owned, fmt.Errorf("publish acks timed out after 60s (JetStream overloaded?)")
		case <-ctx.Done():
			return owned, ctx.Err()
		}
	}
	return owned, nil
}

// runLive ticks at the analytics FPS on wall-clock time. REQ-004-6
func runLive(ctx context.Context, js jetstream.JetStream, f *pipeline.Floor, o options) {
	period := time.Duration(float64(time.Second) / o.fps)
	tick := time.NewTicker(period)
	defer tick.Stop()
	report := time.NewTicker(10 * time.Second)
	defer report.Stop()
	last := time.Now()
	var frames, owned int
	slog.Info("live mode", "floor", f.FloorID, "fps", o.fps)
	for {
		select {
		case <-ctx.Done():
			return
		case <-report.C:
			slog.Info("live", "floor", f.FloorID, "frames", frames, "people_sim", len(f.World.Agents()),
				"people_in_coverage", f.TruthInCoverage(), "owned_dets_per_frame", float64(owned)/float64(max(frames, 1)))
			frames, owned = 0, 0
		case now := <-tick.C:
			dt := now.Sub(last).Seconds()
			last = now
			batches, err := f.Tick(now.In(o.tz), dt, "")
			if err != nil {
				slog.Error("tick", "floor", f.FloorID, "err", err)
				continue
			}
			n, err := publish(ctx, js, o.format, batches)
			if err != nil {
				slog.Error("publish", "floor", f.FloorID, "err", err)
				continue
			}
			frames++
			owned += n
		}
	}
}

// runReplay processes [from, to) in simulated time, tagging output with a job id. REQ-004-6
func runReplay(ctx context.Context, st *store.Store, js jetstream.JetStream, f *pipeline.Floor, o options) error {
	jobID := "rp-" + o.from.UTC().Format("20060102T1504") + "-" + randHex(3)
	if err := st.CreateJob(ctx, store.Job{ID: jobID, Kind: "replay", SiteID: f.SiteID, FloorID: f.FloorID, From: o.from, To: o.to}); err != nil {
		return err
	}
	slog.Info("replay started", "job", jobID, "floor", f.FloorID, "from", o.from, "to", o.to)
	step := time.Duration(float64(time.Second) / o.fps)
	total := o.to.Sub(o.from)
	started := time.Now()
	nextProgress := o.from
	for t := o.from; t.Before(o.to); t = t.Add(step) {
		if ctx.Err() != nil {
			_ = st.SetJobProgress(context.Background(), jobID, float64(t.Sub(o.from))/float64(total), "failed")
			return ctx.Err()
		}
		batches, err := f.Tick(t.In(o.tz), step.Seconds(), jobID)
		if err != nil {
			return err
		}
		if _, err := publish(ctx, js, o.format, batches); err != nil {
			return err
		}
		if !t.Before(nextProgress) {
			p := float64(t.Sub(o.from)) / float64(total)
			_ = st.SetJobProgress(ctx, jobID, p, "")
			slog.Info("replay progress", "job", jobID, "pct", int(p*100), "sim_time", t.Format(time.RFC3339))
			nextProgress = t.Add(15 * time.Minute)
		}
		if o.replaySpd > 0 {
			time.Sleep(time.Duration(float64(step) / o.replaySpd))
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-time.After(30 * time.Second):
		return fmt.Errorf("timed out waiting for publish acks")
	}
	ctl, err := events.EncodeControl(events.Control{V: events.SchemaVersion, Kind: events.ControlJobEnd, SiteID: f.SiteID,
		FloorID: f.FloorID, JobID: jobID, FromMS: o.from.UnixMilli(), ToMS: o.to.UnixMilli(), TenantID: f.TenantID}, o.format)
	if err != nil {
		return err
	}
	if _, err := js.PublishMsg(ctx, eventMsg(events.ControlSubject(f.SiteID, f.FloorID), ctl, o.format)); err != nil {
		return err
	}
	_ = st.SetJobProgress(ctx, jobID, 1, "aggregating")
	slog.Info("replay published", "job", jobID, "sim_duration", total, "wall", time.Since(started).Round(time.Millisecond),
		"speedup", fmt.Sprintf("%.0fx", total.Seconds()/time.Since(started).Seconds()))
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", err)
	os.Exit(1)
}
