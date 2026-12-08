package aggregate

import (
	"testing"

	"campusvision/internal/events"
	"campusvision/internal/geo"
)

func def() FloorDef {
	return FloorDef{
		FloorID: "f1",
		Grid:    geo.NewGrid(0, 0, 10, 10, 1),
		Zones: []ZoneDef{
			{ID: "left", Name: "Left", Capacity: 5, Poly: geo.Poly(0, 0, 5, 0, 5, 10, 0, 10)},
			{ID: "right", Name: "Right", Capacity: 5, Poly: geo.Poly(5, 0, 10, 0, 10, 10, 5, 10)},
		},
	}
}

func batch(cam string, tsMS int64, dets ...events.Detection) events.DetectionBatch {
	return events.DetectionBatch{V: 1, FloorID: "f1", CameraID: cam, TS: tsMS, Detections: dets}
}

func det(track uint64, x, y float64, owned bool) events.Detection {
	return events.Detection{TrackID: track, World: [2]float64{x, y}, Owned: owned}
}

// REQ-005-1: the same track seen in 5 frames of one second counts once, at its last position.
func TestDedupPerTrackPerSecond(t *testing.T) {
	a := NewFloorAgg(def(), "")
	for i := int64(0); i < 5; i++ {
		a.Add(batch("c1", 10_000+i*200, det(1, 1.5+float64(i)*0.1, 1.5, true)))
	}
	a.Add(batch("c1", 13_100)) // move watermark
	closed := a.Advance()
	if len(closed) != 1 || closed[0].Sec != 10 || closed[0].Total != 1 {
		t.Fatalf("closed: %+v", closed)
	}
	if acc := closed[0].Cells[CellKey{1, 1}]; acc == nil || acc.Count != 1 {
		t.Fatalf("cells: %+v", closed[0].Cells)
	}
}

// REQ-005-2: a window closes only once the watermark is LatenessS past its end.
func TestWatermarkClosesWindows(t *testing.T) {
	a := NewFloorAgg(def(), "")
	a.Add(batch("c1", 10_100, det(1, 1, 1, true)))
	a.Add(batch("c1", 12_900))
	if got := a.Advance(); len(got) != 0 {
		t.Fatalf("closed too early: %+v", got)
	}
	a.Add(batch("c1", 13_000))
	got := a.Advance()
	if len(got) != 1 || got[0].Sec != 10 {
		t.Fatalf("want second 10 closed, got %+v", got)
	}
	if a.Open() != 2 {
		t.Fatalf("seconds 12 and 13 should stay open, open=%d", a.Open())
	}
	if rest := a.FlushAll(); len(rest) != 2 || rest[0].Sec != 12 || rest[1].Sec != 13 {
		t.Fatalf("flush order: %+v", rest)
	}
}

// REQ-005-2: detections for an already-closed second are dropped and counted.
func TestLateDataDropped(t *testing.T) {
	a := NewFloorAgg(def(), "")
	a.Add(batch("c1", 10_000))
	a.Add(batch("c1", 15_000))
	a.Advance()
	a.Add(batch("c2", 10_500, det(9, 1, 1, true), det(10, 2, 2, false)))
	if a.Late != 1 {
		t.Fatalf("late=%d, want 1 (only owned detections count)", a.Late)
	}
}

// REQ-005-1: detections the camera does not own are ignored (ADR-006).
func TestUnownedIgnored(t *testing.T) {
	a := NewFloorAgg(def(), "")
	a.Add(batch("c1", 10_000, det(1, 1, 1, false), det(2, 2, 2, true)))
	got := a.FlushAll()
	if got[0].Total != 1 {
		t.Fatalf("total=%d", got[0].Total)
	}
}

// REQ-005-3: every zone appears in every closed window, zeros included.
func TestZoneCountsIncludeZeros(t *testing.T) {
	a := NewFloorAgg(def(), "job1")
	a.Add(batch("c1", 10_000, det(1, 1, 1, true), det(2, 2, 8, true)))
	a.Add(batch("c1", 11_000))
	got := a.FlushAll()
	if len(got) != 2 {
		t.Fatalf("want 2 windows, got %d", len(got))
	}
	if z := got[0].Zones; len(z) != 2 || z[0].Count != 2 || z[1].Count != 0 || z[0].Capacity != 5 {
		t.Fatalf("zones: %+v", z)
	}
	if got[1].Total != 0 || len(got[1].Zones) != 2 || got[1].JobID != "job1" {
		t.Fatalf("empty window: %+v", got[1])
	}
}

// REQ-005-1 (r2): a track whose latest observation in the second is not owned is not counted,
// even if an earlier frame was owned; so a border-crossing person counts once, for camera B only.
func TestLastObservationDecidesOwnership(t *testing.T) {
	a := NewFloorAgg(def(), "")
	a.Add(batch("A", 10_000, det(1, 4.9, 5, true)))
	a.Add(batch("B", 10_000, det(7, 5.1, 5, false)))
	a.Add(batch("A", 10_400, det(1, 5.1, 5, false))) // jittered into B's cells
	a.Add(batch("B", 10_400, det(7, 5.1, 5, true)))
	got := a.FlushAll()
	if got[0].Total != 1 {
		t.Fatalf("total=%d, want 1 (counted once, by B)", got[0].Total)
	}
	if z := got[0].Zones; z[0].Count != 0 || z[1].Count != 1 {
		t.Fatalf("zones: %+v", z)
	}
}

// REQ-016-8: after SetDef, windows that close count people in the new zones, including the
// window that was already open.
func TestSetDefNewZones(t *testing.T) {
	a := NewFloorAgg(def(), "")
	a.Add(batch("c1", 10_000, det(1, 1, 1, true), det(2, 7, 1, true)))
	d := def()
	d.Zones = []ZoneDef{{ID: "all", Name: "All", Capacity: 9, Poly: geo.Poly(0, 0, 10, 0, 10, 10, 0, 10)}}
	a.SetDef(d)
	got := a.FlushAll()
	if len(got) != 1 || len(got[0].Zones) != 1 || got[0].Zones[0].ZoneID != "all" || got[0].Zones[0].Count != 2 {
		t.Fatalf("zones after SetDef: %+v", got)
	}
}
