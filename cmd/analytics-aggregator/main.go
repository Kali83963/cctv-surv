// Command analytics-aggregator consumes detections, builds 1-second occupancy windows per
// floor, writes them to TimescaleDB and publishes live frames (SPEC-005).
package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"campusvision/internal/aggregate"
	"campusvision/internal/bus"
	"campusvision/internal/config"
	"campusvision/internal/events"
	"campusvision/internal/store"
)

const flushRows = 2000

type writer struct {
	st     *store.Store
	mu     sync.Mutex
	occ    []store.OccupancyRow
	zones  []store.ZoneRow
	frames []store.FrameRow
}

func (w *writer) add(c aggregate.Closed) {
	ts := time.Unix(c.Sec, 0).UTC()
	w.mu.Lock()
	for k, a := range c.Cells {
		w.occ = append(w.occ, store.OccupancyRow{TS: ts, FloorID: c.FloorID, JobID: c.JobID, IX: k.IX, IY: k.IY, Count: a.Count, VX: a.VX, VY: a.VY})
	}
	for _, z := range c.Zones {
		w.zones = append(w.zones, store.ZoneRow{TS: ts, ZoneID: z.ZoneID, FloorID: c.FloorID, JobID: c.JobID, Count: float64(z.Count)})
	}
	w.frames = append(w.frames, store.FrameRow{TS: ts, FloorID: c.FloorID, JobID: c.JobID, Total: float64(c.Total)})
	n := len(w.occ) + len(w.zones) + len(w.frames)
	w.mu.Unlock()
	if n >= flushRows {
		w.flush(context.Background())
	}
}

func (w *writer) flush(ctx context.Context) {
	w.mu.Lock()
	occ, zones, frames := w.occ, w.zones, w.frames
	w.occ, w.zones, w.frames = nil, nil, nil
	w.mu.Unlock()
	if len(occ)+len(zones)+len(frames) == 0 {
		return
	}
	if err := w.st.WriteBatch(ctx, occ, zones, frames); err != nil {
		slog.Error("write batch", "err", err, "rows", len(occ)+len(zones)+len(frames))
	}
}

type aggregator struct {
	st     *store.Store
	nc     *nats.Conn
	w      *writer
	defs   map[string]aggregate.FloorDef
	aggs   map[string]*aggregate.FloorAgg
	late   atomic.Int64
	closed atomic.Int64
	// reload is set when the configuration version changes (REQ-016-8); the consumer goroutine,
	// which owns defs and aggs, applies it before its next message.
	reload atomic.Bool
}

// refresh drops cached floor definitions and gives open aggregations their floor's new grid and
// zones. It runs on the consumer goroutine. REQ-016-8
func (a *aggregator) refresh(ctx context.Context) {
	a.defs = map[string]aggregate.FloorDef{}
	for key, agg := range a.aggs {
		floorID, _, _ := strings.Cut(key, "|")
		if d, ok := a.floorDef(ctx, floorID); ok {
			agg.SetDef(d)
		}
	}
	slog.Info("configuration changed: floors reloaded", "open_aggregations", len(a.aggs))
}

func (a *aggregator) floorDef(ctx context.Context, floorID string) (aggregate.FloorDef, bool) {
	if d, ok := a.defs[floorID]; ok {
		return d, true
	}
	fl, err := a.st.GetFloor(ctx, floorID)
	if err != nil {
		slog.Warn("unknown floor", "floor", floorID, "err", err)
		return aggregate.FloorDef{}, false
	}
	d := aggregate.FloorDef{FloorID: fl.ID, Grid: fl.Grid()}
	for _, z := range fl.Zones {
		d.Zones = append(d.Zones, aggregate.ZoneDef{ID: z.ID, Name: z.Name, Capacity: z.Capacity, Poly: z.Polygon()})
	}
	a.defs[floorID] = d
	slog.Info("floor loaded", "floor", floorID, "zones", len(d.Zones), "cells", d.Grid.NX*d.Grid.NY)
	return d, true
}

func (a *aggregator) emit(closed []aggregate.Closed, cellM float64) {
	for _, c := range closed {
		a.w.add(c)
		a.closed.Add(1)
	}
	if len(closed) == 0 {
		return
	}
	last := closed[len(closed)-1]
	if last.JobID != "" {
		return
	}
	lf := events.LiveFrame{V: events.SchemaVersion, FloorID: last.FloorID, TS: last.Sec * 1000, CellM: cellM, Zones: last.Zones, Total: last.Total}
	lf.Cells = make([][3]float64, 0, len(last.Cells))
	for k, acc := range last.Cells {
		lf.Cells = append(lf.Cells, [3]float64{float64(k.IX), float64(k.IY), acc.Count})
	}
	if data, err := json.Marshal(lf); err == nil {
		_ = a.nc.Publish(events.LiveSubject(last.FloorID), data)
	}
}

func (a *aggregator) handle(ctx context.Context, msg jetstream.Msg) {
	if a.reload.Swap(false) {
		a.refresh(ctx)
	}
	if events.IsControl(msg.Subject()) {
		// REQ-007-3: decode by Content-Type header; no header means legacy JSON.
		c, err := events.DecodeControl(msg.Headers().Get(events.HeaderContentType), msg.Data())
		if err != nil || c.Kind != events.ControlJobEnd {
			return
		}
		key := c.FloorID + "|" + c.JobID
		if agg, ok := a.aggs[key]; ok {
			d := a.defs[c.FloorID]
			a.emit(agg.FlushAll(), d.Grid.Cell)
			delete(a.aggs, key)
		}
		a.w.flush(ctx)
		from, to := time.UnixMilli(c.FromMS), time.UnixMilli(c.ToMS)
		if err := a.st.RefreshRollups(ctx, from, to); err != nil {
			slog.Warn("refresh rollups", "job", c.JobID, "err", err)
		}
		if err := a.st.SetJobProgress(ctx, c.JobID, 1, "done"); err != nil {
			slog.Warn("job status", "job", c.JobID, "err", err)
		}
		slog.Info("job aggregated", "job", c.JobID, "floor", c.FloorID)
		return
	}
	b, err := events.DecodeBatch(msg.Headers().Get(events.HeaderContentType), msg.Data())
	if err != nil {
		slog.Warn("bad detection batch", "subject", msg.Subject(), "err", err)
		return
	}
	d, ok := a.floorDef(ctx, b.FloorID)
	if !ok {
		return
	}
	key := b.FloorID + "|" + b.JobID
	agg := a.aggs[key]
	if agg == nil {
		agg = aggregate.NewFloorAgg(d, b.JobID)
		a.aggs[key] = agg
	}
	before := agg.Late
	agg.Add(b)
	a.late.Add(int64(agg.Late - before))
	a.emit(agg.Advance(), d.Grid.Cell)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := config.Load()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fatal("postgres", err)
	}
	defer st.Close()
	nc, js, err := bus.Connect(cfg.NATSURL, "analytics-aggregator")
	if err != nil {
		fatal("nats", err)
	}
	defer nc.Drain()
	if err := bus.EnsureStreams(ctx, js); err != nil {
		fatal("ensure streams", err)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, events.DetectionStream, jetstream.ConsumerConfig{
		Durable:       "aggregator",
		FilterSubject: events.DetectionWildcard,
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxAckPending: 20000,
	})
	if err != nil {
		fatal("consumer", err)
	}

	a := &aggregator{st: st, nc: nc, w: &writer{st: st}, defs: map[string]aggregate.FloorDef{}, aggs: map[string]*aggregate.FloorAgg{}}
	// Messages are handled one at a time (single consumer goroutine), so aggregator
	// state needs no locking; only the writer buffer is shared with the flush ticker.
	cc, err := cons.Consume(func(msg jetstream.Msg) {
		a.handle(ctx, msg)
		_ = msg.Ack() // at-most-once on crash; acceptable in M0 (SPEC-005 §3)
	})
	if err != nil {
		fatal("consume", err)
	}
	defer cc.Stop()
	slog.Info("aggregator running", "stream", events.DetectionStream)

	flush := time.NewTicker(time.Second)
	defer flush.Stop()
	report := time.NewTicker(30 * time.Second)
	defer report.Stop()
	// REQ-016-8: floor and zone edits reach the aggregation within 15 s.
	version, err := st.ConfigVersion(ctx)
	if err != nil {
		slog.Warn("config version", "err", err)
	}
	poll := time.NewTicker(15 * time.Second)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			a.w.flush(context.Background())
			slog.Info("aggregator stopped")
			return
		case <-flush.C:
			a.w.flush(ctx)
		case <-poll.C:
			if v, err := st.ConfigVersion(ctx); err == nil && v != version {
				version = v
				a.reload.Store(true)
			}
		case <-report.C:
			slog.Info("aggregator", "windows_closed", a.closed.Load(), "late_dropped", a.late.Load())
		}
	}
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", err)
	os.Exit(1)
}
