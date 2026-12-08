package recording

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// REQ-014-5: segments older than the camera's retention (its own or the default) are deleted,
// file then row, with one audit record per run.
func TestRetentionByAge(t *testing.T) {
	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a", "cam-b")
	st.policies["cam-b"] = Policy{Mode: Continuous, RetentionDays: 30}
	data := readFixture(t, fixtures[0])
	day := 24 * time.Hour
	oldA := place(t, root, "cam-a", clk.t.Add(-20*day), data, clk.t.Add(-20*day))
	keepA := place(t, root, "cam-a", clk.t.Add(-13*day), data, clk.t.Add(-13*day))
	keepB := place(t, root, "cam-b", clk.t.Add(-20*day), data, clk.t.Add(-20*day))
	oldB := place(t, root, "cam-b", clk.t.Add(-31*day), data, clk.t.Add(-31*day))
	ix := NewIndexer(Config{Root: root, RetentionDays: 14, Now: clk.Now}, st)
	if err := ix.Retention(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{oldA, oldB} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); !os.IsNotExist(err) {
			t.Errorf("%s not deleted", p)
		}
		if _, ok := st.rows[p]; ok {
			t.Errorf("%s row kept", p)
		}
	}
	for _, p := range []string{keepA, keepB} {
		if _, ok := st.rows[p]; !ok {
			t.Errorf("%s deleted", p)
		}
	}
	if len(st.audits) != 1 || st.audits[0]["reason"] != "age" || st.audits[0]["deleted"] != 2 ||
		st.audits[0]["bytes"] != int64(2*len(data)) {
		t.Fatalf("audits %v", st.audits)
	}
	// Nothing more to delete: no audit record.
	if err := ix.Retention(context.Background()); err != nil || len(st.audits) != 1 {
		t.Fatalf("second run: %v %v", err, st.audits)
	}
}

// REQ-014-5: below the free-space threshold the oldest segments of any camera are deleted until
// it is back above, never a camera's newest segment; one audit record with reason disk.
func TestFreeSpaceGuard(t *testing.T) {
	root := t.TempDir()
	clk := &clock{time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	st := newMemStore("cam-a", "cam-b")
	data := readFixture(t, fixtures[0])
	size := int64(len(data))
	var a, b []string
	for i := 0; i < 5; i++ {
		ts := clk.t.Add(-time.Hour + time.Duration(i)*time.Minute)
		a = append(a, place(t, root, "cam-a", ts, data, ts.Add(time.Minute)))
	}
	ts := clk.t.Add(-2 * time.Hour) // cam-b has one segment, older than all of cam-a's
	b = append(b, place(t, root, "cam-b", ts, data, ts.Add(time.Minute)))
	// Volume of 100 segments; 9.5 free: 9.5% < 10%, so 0.5 segment must be freed (one file).
	disk := &fakeDisk{root: root, total: uint64(100 * size), base: uint64(95 * size / 10), initial: 6 * size}
	ix := NewIndexer(Config{Root: root, RetentionDays: 14, MinFreePct: 10, Now: clk.Now, Disk: disk}, st)
	if err := ix.Retention(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.rows[b[0]]; !ok {
		t.Fatal("cam-b's only (newest) segment was deleted")
	}
	if _, ok := st.rows[a[0]]; ok {
		t.Fatal("cam-a's oldest segment kept")
	}
	if len(st.rows) != 5 {
		t.Fatalf("%d rows left, want 5 (exactly one deleted)", len(st.rows))
	}
	if len(st.audits) != 1 || st.audits[0]["reason"] != "disk" || st.audits[0]["deleted"] != 1 {
		t.Fatalf("audits %v", st.audits)
	}
	// Far below the threshold: everything except each camera's newest goes.
	disk.base = 0
	disk.initial = 5 * size
	if err := ix.Retention(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.rows) != 2 {
		t.Fatalf("%d rows left, want each camera's newest", len(st.rows))
	}
	if _, ok := st.rows[a[4]]; !ok {
		t.Fatal("cam-a's newest segment deleted")
	}
	if st.storage == nil || st.storage.TotalBytes != uint64(100*size) {
		t.Fatalf("storage %+v", st.storage)
	}
}
