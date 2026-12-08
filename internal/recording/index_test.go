package recording

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// REQ-014-4, REQ-014-8: durations come from the fMP4 samples; the fixtures are 2 s segments of
// one uninterrupted stream, contiguous (gap under 1 s, no overlap). File names give UTC starts.
func TestDurationFromFMP4(t *testing.T) {
	var prevEnd time.Time
	for i, name := range fixtures {
		start, err := ParseName(name)
		if err != nil {
			t.Fatal(err)
		}
		info, err := ParseSegment(readFixture(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if info.Codec != "avc1" || info.Samples < 15 || info.Duration < 1900*time.Millisecond || info.Duration > 2100*time.Millisecond {
			t.Fatalf("%s: %+v", name, info)
		}
		if i > 0 {
			gap := start.Sub(prevEnd)
			if gap < -50*time.Millisecond || gap >= time.Second {
				t.Errorf("%s: gap %v after the previous segment", name, gap)
			}
		}
		prevEnd = start.Add(info.Duration)
	}
	// The index reads only the boxes it needs, not the media data.
	data := readFixture(t, fixtures[0])
	cr := &countingReader{r: bytes.NewReader(data)}
	if info, err := ParseSegmentFrom(cr, int64(len(data))); err != nil || info.Samples < 15 {
		t.Fatalf("ParseSegmentFrom: %+v %v", info, err)
	}
	if cr.n*4 > len(data) {
		t.Fatalf("read %d of %d bytes", cr.n, len(data))
	}
	full, err := ReadFile(data)
	if err != nil || len(full.Video().Samples) == 0 || len(full.Video().Samples[0].Payload) == 0 {
		t.Fatalf("ReadFile: %v", err)
	}

	want := time.Date(2026, 12, 8, 9, 57, 6, 706601000, time.UTC)
	if got, _ := ParseName(fixtures[0]); !got.Equal(want) {
		t.Fatalf("ParseName = %v", got)
	}
	for name, ok := range map[string]bool{
		"2026-12-08_09-57-06-706601.mp4":       true, // no zone: UTC
		"2026-12-08_10-57-06-706601_+0100.mp4": true,
		"2026-12-08_09-57-06.mp4":              false,
		"2026-13-08_09-57-06-706601_Z.mp4":     false,
		"2026-02-30_09-57-06-706601_Z.mp4":     false,
		"notes.txt":                            false,
	} {
		got, err := ParseName(name)
		if (err == nil) != ok {
			t.Errorf("ParseName(%q) err=%v", name, err)
		}
		if ok && !got.Equal(want) {
			t.Errorf("ParseName(%q) = %v", name, got)
		}
	}
}

// REQ-014-4: a segment cut short (crash) keeps its complete parts; one with no complete part,
// or garbage, is corrupt.
func TestCorruptSegment(t *testing.T) {
	full := readFixture(t, fixtures[0])
	whole, _ := ParseSegment(full)
	cut, err := ParseSegment(full[:len(full)*3/4])
	if err != nil || cut.Duration <= 0 || cut.Duration >= whole.Duration {
		t.Fatalf("truncated segment: %+v %v (whole %v)", cut, err, whole.Duration)
	}
	for name, b := range map[string][]byte{"empty": nil, "garbage": []byte("not an mp4 file at all"), "init only": full[:600]} {
		if _, err := ParseSegment(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}

	// The indexer records a corrupt file once, does not retry it unchanged, and re-parses it
	// when it changes.
	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a")
	ix := NewIndexer(Config{Root: root, Now: clk.Now}, st)
	old := clk.t.Add(-10 * time.Minute)
	p := place(t, root, "cam-a", old, []byte("garbage"), old)
	if err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r, ok := st.rows[p]; !ok || !r.Corrupt || !r.TEnd.Equal(r.TStart) {
		t.Fatalf("row %+v", st.rows[p])
	}
	if s := st.stats[0]; !s.LastCorrupt || s.LastSegmentEnd != nil {
		t.Fatalf("stats %+v", s)
	}
	n := st.upserts
	_ = ix.Scan(context.Background())
	if st.upserts != n {
		t.Fatal("unchanged corrupt segment retried")
	}
	f := filepath.Join(root, filepath.FromSlash(p))
	_ = os.WriteFile(f, full, 0o644)
	_ = os.Chtimes(f, old.Add(time.Second), old.Add(time.Second))
	_ = ix.Scan(context.Background())
	if r := st.rows[p]; r.Corrupt || r.TEnd.Sub(r.TStart) < time.Second {
		t.Fatalf("changed file not re-indexed: %+v", r)
	}
}

// REQ-014-4: a segment is complete when a newer one exists or it has not changed for 2× the
// segment duration; the newest, still-written segment is not indexed.
func TestCompleteness(t *testing.T) {
	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a")
	ix := NewIndexer(Config{Root: root, Now: clk.Now}, st)
	data := readFixture(t, fixtures[0])
	t1 := clk.t.Add(-2 * time.Minute)
	t2 := clk.t.Add(-time.Minute)
	p1 := place(t, root, "cam-a", t1, data, t2)
	p2 := place(t, root, "cam-a", t2, data, clk.t.Add(-time.Second)) // being written
	if err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.rows[p1]; !ok {
		t.Fatal("older segment not indexed")
	}
	if _, ok := st.rows[p2]; ok {
		t.Fatal("segment still being written was indexed")
	}
	clk.t = clk.t.Add(90 * time.Second) // unmodified for 91 s < 120 s
	_ = ix.Scan(context.Background())
	if _, ok := st.rows[p2]; ok {
		t.Fatal("indexed before 2× the segment duration")
	}
	clk.t = clk.t.Add(30 * time.Second) // 121 s: the stream stopped
	_ = ix.Scan(context.Background())
	if r, ok := st.rows[p2]; !ok || r.Corrupt {
		t.Fatalf("stopped stream's last segment: %+v %v", r, ok)
	}
	if r := st.rows[p1]; !r.TStart.Equal(t1) || r.TEnd.Sub(r.TStart) < 1900*time.Millisecond || r.Bytes != int64(len(data)) {
		t.Fatalf("row %+v", r)
	}
	// Files outside cam/<id>/, of unknown cameras, and with other names are ignored.
	place(t, root, "cam-unknown", t1, data, t1)
	_ = os.WriteFile(filepath.Join(root, "cam", "cam-a", "notes.txt"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "cam", "stray.mp4"), data, 0o644)
	before := len(st.rows)
	if err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.rows) != before {
		t.Fatalf("ignored files indexed: %d rows", len(st.rows))
	}
}

// REQ-014-4: after a restart a full rescan reconciles: rows without files are removed, files
// without rows are added. A missing recordings directory does not wipe the index.
func TestRescanReconciles(t *testing.T) {
	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a", "cam-b")
	data := readFixture(t, fixtures[1])
	old := clk.t.Add(-time.Hour)
	var paths []string
	for i := 0; i < 3; i++ {
		ts := old.Add(time.Duration(i) * time.Minute)
		paths = append(paths, place(t, root, "cam-a", ts, data, ts.Add(time.Minute)))
	}
	ix := NewIndexer(Config{Root: root, Now: clk.Now}, st)
	if err := ix.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.rows) != 3 {
		t.Fatalf("%d rows", len(st.rows))
	}
	// While "down": one file deleted by hand, two files written, and a stale row left behind.
	_ = os.Remove(filepath.Join(root, filepath.FromSlash(paths[0])))
	nb := place(t, root, "cam-b", old, data, old.Add(time.Minute))
	na := place(t, root, "cam-a", old.Add(10*time.Minute), data, old.Add(11*time.Minute))
	st.rows["cam/cam-b/2026-01-01_00-00-00-000000_Z.mp4"] = Segment{CameraID: "cam-b", Path: "cam/cam-b/2026-01-01_00-00-00-000000_Z.mp4"}

	restarted := NewIndexer(Config{Root: root, Now: clk.Now}, st)
	if err := restarted.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{paths[1]: true, paths[2]: true, nb: true, na: true}
	if len(st.rows) != len(want) {
		t.Fatalf("rows %v", keys(st.rows))
	}
	for p := range want {
		if _, ok := st.rows[p]; !ok {
			t.Fatalf("missing %s; rows %v", p, keys(st.rows))
		}
	}
	// The volume disappears: the index is kept.
	other := NewIndexer(Config{Root: filepath.Join(root, "unmounted"), Now: clk.Now}, st)
	if err := other.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.rows) != len(want) {
		t.Fatalf("index wiped: %d rows", len(st.rows))
	}
}

type countingReader struct {
	r io.ReaderAt
	n int
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

func keys(m map[string]Segment) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
