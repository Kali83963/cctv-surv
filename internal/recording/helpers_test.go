package recording

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

// The fixtures are three consecutive 2 s segments recorded by MediaMTX v1.22 from a 320x240,
// 10 fps H.264 test pattern (GOP 1 s), with the relay's file naming.
var fixtures = []string{
	"2026-12-08_09-57-06-706601_Z.mp4",
	"2026-12-08_09-57-08-706498_Z.mp4",
	"2026-12-08_09-57-10-706498_Z.mp4",
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// memStore is an in-memory Store.
type memStore struct {
	mu       sync.Mutex
	policies map[string]Policy
	rows     map[string]Segment
	stats    []Stats
	storage  *Storage
	audits   []map[string]any
	upserts  int
}

func newMemStore(cams ...string) *memStore {
	m := &memStore{policies: map[string]Policy{}, rows: map[string]Segment{}}
	for _, c := range cams {
		m.policies[c] = Policy{Mode: Continuous}
	}
	return m
}

func (m *memStore) RecordingPolicies(context.Context) (map[string]Policy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]Policy{}
	for k, v := range m.policies {
		out[k] = v
	}
	return out, nil
}
func (m *memStore) ListSegments(context.Context) ([]Segment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Segment
	for _, s := range m.rows {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TStart.Before(out[j].TStart) })
	return out, nil
}
func (m *memStore) UpsertSegment(_ context.Context, s Segment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[s.Path] = s
	m.upserts++
	return nil
}
func (m *memStore) DeleteSegments(_ context.Context, paths []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range paths {
		delete(m.rows, p)
	}
	return nil
}
func (m *memStore) WriteStats(_ context.Context, s []Stats) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stats = s
	return nil
}
func (m *memStore) WriteStorage(_ context.Context, s Storage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.storage = &s
	return nil
}
func (m *memStore) AuditRetention(_ context.Context, d map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audits = append(m.audits, d)
	return nil
}

// fakeDisk is a volume whose free space grows by the bytes of the files deleted under root.
type fakeDisk struct {
	root        string
	total, base uint64 // base: free space when every file under root is present
	initial     int64
}

func (d *fakeDisk) Usage() (uint64, uint64, error) {
	var n int64
	_ = filepath.Walk(d.root, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return d.total, d.base + uint64(d.initial-n), nil
}

// clock is a settable time source.
type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

// place writes a segment file for camera cam with the given start time and modification time.
func place(t *testing.T, root, cam string, start time.Time, data []byte, mtime time.Time) string {
	t.Helper()
	dir := filepath.Join(root, "cam", cam)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := start.UTC().Format("2006-01-02_15-04-05") + "-" + fmtMicros(start) + "_Z.mp4"
	f := filepath.Join(dir, name)
	if err := os.WriteFile(f, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return "cam/" + cam + "/" + name
}

func fmtMicros(t time.Time) string {
	us := t.Nanosecond() / 1000
	b := []byte("000000")
	for i := 5; i >= 0; i-- {
		b[i] = byte('0' + us%10)
		us /= 10
	}
	return string(b)
}
