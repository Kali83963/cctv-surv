package recording

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Segment is one indexed segment file. Path is relative to the recordings directory
// ("cam/<id>/<name>.mp4"). A corrupt segment has TEnd == TStart. REQ-014-4
type Segment struct {
	CameraID string
	Path     string
	TStart   time.Time
	TEnd     time.Time
	Bytes    int64
	ModTime  time.Time
	Corrupt  bool
}

// Stats summarises one camera's recordings for its status. REQ-014-6
type Stats struct {
	CameraID           string
	LastSegmentEnd     *time.Time
	LastCorrupt        bool
	OldestSegmentStart *time.Time
	Bytes              int64
	BytesPerDay        int64
}

// Storage is the recordings volume's size. REQ-014-7
type Storage struct {
	TotalBytes, FreeBytes uint64
	UpdatedAt             time.Time
}

// Store is the index's persistence (implemented by *store.Store).
type Store interface {
	// RecordingPolicies returns every camera's policy, by camera ID.
	RecordingPolicies(ctx context.Context) (map[string]Policy, error)
	ListSegments(ctx context.Context) ([]Segment, error)
	UpsertSegment(ctx context.Context, s Segment) error
	DeleteSegments(ctx context.Context, paths []string) error
	WriteStats(ctx context.Context, stats []Stats) error
	WriteStorage(ctx context.Context, s Storage) error
	// AuditRetention writes the audit record of a retention run (actor system). REQ-014-5
	AuditRetention(ctx context.Context, details map[string]any) error
}

// Disk reports the recordings volume's size and free space.
type Disk interface {
	Usage() (total, free uint64, err error)
}

// Config configures an Indexer.
type Config struct {
	Root             string        // recordings directory
	RetentionDays    int           // default per camera (RECORDING_RETENTION_DAYS)
	MinFreePct       float64       // free-space guard (RECORDING_MIN_FREE_PCT)
	ScanInterval     time.Duration // 10 s
	RetentionEvery   time.Duration // 10 min
	SegmentDuration  time.Duration // completeness: unmodified for 2× this
	Now              func() time.Time
	Disk             Disk
	StatsWindow      time.Duration
	StaleAfterFactor int
}

func (c *Config) defaults() {
	if c.ScanInterval <= 0 {
		c.ScanInterval = 10 * time.Second
	}
	if c.RetentionEvery <= 0 {
		c.RetentionEvery = 10 * time.Minute
	}
	if c.SegmentDuration <= 0 {
		c.SegmentDuration = SegmentDuration
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.RetentionDays <= 0 {
		c.RetentionDays = 14
	}
	if c.StatsWindow <= 0 {
		c.StatsWindow = 7 * 24 * time.Hour
	}
	if c.StaleAfterFactor <= 0 {
		c.StaleAfterFactor = 2
	}
}

// Indexer keeps the segment index equal to the files and enforces retention (ADR-018 D3, D4).
// It holds the index in memory, loaded from the store at start; the store is written through.
type Indexer struct {
	cfg      Config
	st       Store
	segs     map[string]*Segment // by path
	policies map[string]Policy
	warned   map[string]bool // paths and directories logged once
	stats    map[string]Stats
	statsAt  time.Time // last stats write; rewritten every minute even when unchanged
	loaded   bool
}

// NewIndexer creates an indexer.
func NewIndexer(cfg Config, st Store) *Indexer {
	cfg.defaults()
	return &Indexer{cfg: cfg, st: st, segs: map[string]*Segment{}, warned: map[string]bool{}, stats: map[string]Stats{}}
}

// Run scans every ScanInterval and runs retention at start and every RetentionEvery.
func (ix *Indexer) Run(ctx context.Context) error {
	scan := time.NewTicker(ix.cfg.ScanInterval)
	defer scan.Stop()
	ret := time.NewTicker(ix.cfg.RetentionEvery)
	defer ret.Stop()
	failing := false
	step := func(retention bool) {
		err := ix.Scan(ctx)
		if err == nil && retention {
			err = ix.Retention(ctx)
		}
		switch {
		case err != nil && !failing:
			slog.Warn("recording index failed (will retry)", "err", err)
			failing = true
		case err == nil && failing:
			slog.Info("recording index recovered")
			failing = false
		}
	}
	step(true)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-scan.C:
			step(false)
		case <-ret.C:
			step(true)
		}
	}
}

func (ix *Indexer) warnOnce(key, msg string, args ...any) {
	if ix.warned[key] {
		return
	}
	ix.warned[key] = true
	slog.Warn(msg, args...)
}

// Scan reconciles the index with the files: complete new segments are parsed and added, rows
// whose file is gone are removed. The first scan after start is a full reconcile. REQ-014-4
func (ix *Indexer) Scan(ctx context.Context) error {
	if !ix.loaded {
		rows, err := ix.st.ListSegments(ctx)
		if err != nil {
			return err
		}
		for i := range rows {
			s := rows[i]
			ix.segs[s.Path] = &s
		}
		ix.loaded = true
	}
	pol, err := ix.st.RecordingPolicies(ctx)
	if err != nil {
		return err
	}
	ix.policies = pol
	camRoot := filepath.Join(ix.cfg.Root, "cam")
	dirs, err := os.ReadDir(camRoot)
	if errors.Is(err, fs.ErrNotExist) {
		// Nothing recorded yet. An empty index stays empty; a non-empty one is kept rather than
		// wiped, in case the volume is not mounted.
		if len(ix.segs) > 0 {
			ix.warnOnce("root", "recordings directory missing; index kept", "dir", camRoot)
		}
		return ix.finish(ctx)
	}
	if err != nil {
		return err
	}
	now := ix.cfg.Now()
	seen := map[string]bool{}
	for _, d := range dirs {
		if !d.IsDir() {
			ix.warnOnce("cam/"+d.Name(), "unexpected file in recordings directory; ignored", "file", "cam/"+d.Name())
			continue
		}
		camID := d.Name()
		if _, ok := pol[camID]; !ok {
			ix.warnOnce("cam/"+camID, "recordings of an unknown camera; ignored", "camera", camID)
			continue
		}
		if err := ix.scanCamera(ctx, camID, now, seen); err != nil {
			return err
		}
	}
	if len(dirs) > 0 || len(ix.segs) == 0 {
		var gone []string
		for p, s := range ix.segs {
			if _, known := pol[s.CameraID]; known && !seen[p] {
				gone = append(gone, p)
			}
		}
		if len(gone) > 0 {
			sort.Strings(gone)
			if err := ix.st.DeleteSegments(ctx, gone); err != nil {
				return err
			}
			for _, p := range gone {
				delete(ix.segs, p)
			}
			slog.Info("recording index: segments whose files are gone removed", "count", len(gone))
		}
	}
	return ix.finish(ctx)
}

type named struct {
	name  string
	start time.Time
}

func (ix *Indexer) scanCamera(ctx context.Context, camID string, now time.Time, seen map[string]bool) error {
	dir := filepath.Join(ix.cfg.Root, "cam", camID)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var files []named
	for _, e := range ents {
		rel := path.Join("cam", camID, e.Name())
		if e.IsDir() {
			ix.warnOnce(rel, "unexpected directory in recordings; ignored", "dir", rel)
			continue
		}
		t, err := ParseName(e.Name())
		if err != nil {
			if !strings.HasPrefix(e.Name(), ".") {
				ix.warnOnce(rel, "unexpected file in recordings; ignored", "file", rel)
			}
			continue
		}
		files = append(files, named{e.Name(), t})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].start.Before(files[j].start) })
	stale := time.Duration(ix.cfg.StaleAfterFactor) * ix.cfg.SegmentDuration
	for i, f := range files {
		rel := path.Join("cam", camID, f.name)
		seen[rel] = true
		old, known := ix.segs[rel]
		if known && !old.Corrupt {
			continue // finished segments never change
		}
		fi, err := os.Stat(filepath.Join(dir, f.name))
		if errors.Is(err, fs.ErrNotExist) {
			delete(seen, rel)
			continue
		}
		if err != nil {
			return err
		}
		if known && old.Bytes == fi.Size() && old.ModTime.Equal(fi.ModTime()) {
			continue // corrupt and unchanged: not retried
		}
		// Complete when a newer segment exists, or when the stream stopped long enough ago.
		if i == len(files)-1 && now.Sub(fi.ModTime()) < stale {
			continue
		}
		seg := Segment{CameraID: camID, Path: rel, TStart: f.start, TEnd: f.start, Bytes: fi.Size(), ModTime: fi.ModTime()}
		info, perr := ix.parse(filepath.Join(dir, f.name), fi.Size())
		if perr != nil {
			seg.Corrupt = true
			slog.Warn("corrupt recording segment", "camera", camID, "file", rel, "err", perr)
		} else {
			seg.TEnd = f.start.Add(info.Duration)
		}
		if err := ix.st.UpsertSegment(ctx, seg); err != nil {
			return err
		}
		ix.segs[rel] = &seg
	}
	return nil
}

// parse reads a segment's timing; the media data is skipped, not read.
func (ix *Indexer) parse(file string, size int64) (Info, error) {
	fh, err := os.Open(file)
	if err != nil {
		return Info{}, err
	}
	defer fh.Close()
	return ParseSegmentFrom(fh, size)
}

// finish writes per-camera stats (when changed) and the volume's usage.
func (ix *Indexer) finish(ctx context.Context) error {
	now := ix.cfg.Now()
	stats := ComputeStats(ix.all(), now, ix.cfg.StatsWindow)
	changed := len(stats) != len(ix.stats) || now.Sub(ix.statsAt) >= time.Minute
	for _, s := range stats {
		if old, ok := ix.stats[s.CameraID]; !ok || !sameStats(old, s) {
			changed = true
		}
	}
	if changed {
		if err := ix.st.WriteStats(ctx, stats); err != nil {
			return err
		}
		ix.stats, ix.statsAt = map[string]Stats{}, now
		for _, s := range stats {
			ix.stats[s.CameraID] = s
		}
	}
	if ix.cfg.Disk != nil {
		total, free, err := ix.cfg.Disk.Usage()
		if err != nil {
			return err
		}
		return ix.st.WriteStorage(ctx, Storage{TotalBytes: total, FreeBytes: free, UpdatedAt: now})
	}
	return nil
}

func sameStats(a, b Stats) bool {
	eq := func(x, y *time.Time) bool { return (x == nil && y == nil) || (x != nil && y != nil && x.Equal(*y)) }
	return a.CameraID == b.CameraID && eq(a.LastSegmentEnd, b.LastSegmentEnd) && a.LastCorrupt == b.LastCorrupt &&
		eq(a.OldestSegmentStart, b.OldestSegmentStart) && a.Bytes == b.Bytes && a.BytesPerDay == b.BytesPerDay
}

func (ix *Indexer) all() []Segment {
	out := make([]Segment, 0, len(ix.segs))
	for _, s := range ix.segs {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TStart.Before(out[j].TStart) })
	return out
}

// Segments returns the in-memory index, oldest first (for tests and diagnostics).
func (ix *Indexer) Segments() []Segment { return ix.all() }

// ComputeStats summarises segments per camera. BytesPerDay is the storage rate over the last
// window (7 days): bytes of segments starting in it, divided by the time since the camera's
// oldest segment in it. A rate from a short history is noisy but not biased low. REQ-014-6
func ComputeStats(segs []Segment, now time.Time, window time.Duration) []Stats {
	by := map[string]*Stats{}
	recentBytes := map[string]int64{}
	recentOldest := map[string]time.Time{}
	lastStart := map[string]time.Time{}
	var ids []string
	for i := range segs {
		s := &segs[i]
		st, ok := by[s.CameraID]
		if !ok {
			st = &Stats{CameraID: s.CameraID}
			by[s.CameraID] = st
			ids = append(ids, s.CameraID)
		}
		st.Bytes += s.Bytes
		if st.OldestSegmentStart == nil || s.TStart.Before(*st.OldestSegmentStart) {
			t := s.TStart
			st.OldestSegmentStart = &t
		}
		if ls, ok := lastStart[s.CameraID]; !ok || !s.TStart.Before(ls) {
			lastStart[s.CameraID] = s.TStart
			st.LastCorrupt = s.Corrupt
		}
		if !s.Corrupt && (st.LastSegmentEnd == nil || s.TEnd.After(*st.LastSegmentEnd)) {
			t := s.TEnd
			st.LastSegmentEnd = &t
		}
		if !s.TStart.Before(now.Add(-window)) {
			recentBytes[s.CameraID] += s.Bytes
			if o, ok := recentOldest[s.CameraID]; !ok || s.TStart.Before(o) {
				recentOldest[s.CameraID] = s.TStart
			}
		}
	}
	sort.Strings(ids)
	out := make([]Stats, 0, len(ids))
	for _, id := range ids {
		st := by[id]
		if b := recentBytes[id]; b > 0 {
			span := now.Sub(recentOldest[id])
			if span < time.Minute {
				span = time.Minute
			}
			st.BytesPerDay = int64(float64(b) * float64(24*time.Hour) / float64(span))
		}
		out = append(out, *st)
	}
	return out
}
