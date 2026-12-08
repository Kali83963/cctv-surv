package recording

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
)

// Retention deletes segments past their camera's retention, then, while free space on the volume
// is below MinFreePct, the oldest segments of any camera except each camera's newest. A file is
// deleted before its row. Each reason with deletions writes one audit record. REQ-014-5
func (ix *Indexer) Retention(ctx context.Context) error {
	if !ix.loaded {
		if err := ix.Scan(ctx); err != nil {
			return err
		}
	}
	now := ix.cfg.Now()
	var aged []*Segment
	for _, s := range ix.segs {
		pol, known := ix.policies[s.CameraID]
		if !known {
			continue
		}
		days := pol.Retention(ix.cfg.RetentionDays)
		if s.TEnd.Before(now.AddDate(0, 0, -days)) {
			aged = append(aged, s)
		}
	}
	if err := ix.remove(ctx, aged, "age"); err != nil {
		return err
	}
	if ix.cfg.Disk == nil || ix.cfg.MinFreePct <= 0 {
		return ix.finish(ctx)
	}
	total, free, err := ix.cfg.Disk.Usage()
	if err != nil {
		return err
	}
	if total == 0 || float64(free)*100/float64(total) >= ix.cfg.MinFreePct {
		return ix.finish(ctx)
	}
	slog.Warn("recordings volume low on space; deleting the oldest segments",
		"free_pct", float64(free)*100/float64(total), "min_free_pct", ix.cfg.MinFreePct)
	need := uint64(ix.cfg.MinFreePct/100*float64(total)) - free
	newest := map[string]*Segment{}
	for _, s := range ix.segs {
		if n, ok := newest[s.CameraID]; !ok || s.TStart.After(n.TStart) {
			newest[s.CameraID] = s
		}
	}
	all := ix.all()
	var pick []*Segment
	var freed uint64
	for i := range all {
		s := ix.segs[all[i].Path]
		if s == nil || newest[s.CameraID] == s {
			continue
		}
		pick = append(pick, s)
		freed += uint64(s.Bytes)
		if freed >= need {
			break
		}
	}
	if err := ix.remove(ctx, pick, "disk"); err != nil {
		return err
	}
	if _, free, err = ix.cfg.Disk.Usage(); err == nil && float64(free)*100/float64(total) < ix.cfg.MinFreePct {
		slog.Warn("recordings volume still low on space after deleting all but each camera's newest segment",
			"free_pct", float64(free)*100/float64(total))
	}
	return ix.finish(ctx)
}

// remove deletes the files, then their rows, and audits the run.
func (ix *Indexer) remove(ctx context.Context, segs []*Segment, reason string) error {
	if len(segs) == 0 {
		return nil
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].Path < segs[j].Path })
	var paths []string
	var bytes int64
	for _, s := range segs {
		err := os.Remove(filepath.Join(ix.cfg.Root, filepath.FromSlash(s.Path)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("could not delete recording segment", "file", s.Path, "err", err)
			continue
		}
		paths = append(paths, s.Path)
		bytes += s.Bytes
	}
	if len(paths) == 0 {
		return nil
	}
	if err := ix.st.DeleteSegments(ctx, paths); err != nil {
		return err
	}
	for _, p := range paths {
		delete(ix.segs, p)
	}
	slog.Info("recording retention deleted segments", "reason", reason, "deleted", len(paths), "bytes", bytes)
	details := map[string]any{"deleted": len(paths), "bytes": bytes, "reason": reason}
	if err := ix.st.AuditRetention(ctx, details); err != nil {
		slog.Error("audit write failed for recording retention", "err", err, "details", details)
	}
	return nil
}
