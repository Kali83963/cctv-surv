package track

import "testing"

func box(x float64) Box { return Box{x, 100, x + 40, 200} }

// REQ-004-3: tracks confirm after MinHits and keep a stable ID while moving.
func TestTrackConfirmAndPersist(t *testing.T) {
	tr := New(DefaultConfig())
	var id uint64
	for f := 0; f < 20; f++ {
		out := tr.Update([]Detection{{Box: box(100 + float64(f)*5), Conf: 0.9}})
		if f < 2 && len(out) != 0 {
			t.Fatalf("frame %d: confirmed too early", f)
		}
		if f >= 2 {
			if len(out) != 1 {
				t.Fatalf("frame %d: want 1 track, got %d", f, len(out))
			}
			if id == 0 {
				id = out[0].ID
			} else if out[0].ID != id {
				t.Fatalf("ID switched %d -> %d", id, out[0].ID)
			}
		}
	}
}

// REQ-004-3: a low-confidence detection keeps a confirmed track alive (ByteTrack's key idea),
// and a short gap of missed frames does not create a new ID.
func TestLowConfidenceKeepsTrack(t *testing.T) {
	tr := New(DefaultConfig())
	for f := 0; f < 5; f++ {
		tr.Update([]Detection{{Box: box(100), Conf: 0.9}})
	}
	out := tr.Update([]Detection{{Box: box(101), Conf: 0.2}})
	if len(out) != 1 {
		t.Fatal("low-confidence detection should extend confirmed track")
	}
	id := out[0].ID
	for f := 0; f < 4; f++ {
		tr.Update(nil) // occluded
	}
	out = tr.Update([]Detection{{Box: box(102), Conf: 0.9}})
	if len(out) != 1 || out[0].ID != id {
		t.Fatalf("track not recovered after gap: %+v", out)
	}
	for f := 0; f < 11; f++ {
		tr.Update(nil)
	}
	if tr.Len() != 0 {
		t.Fatalf("stale track not dropped, len=%d", tr.Len())
	}
}

// REQ-004-3: low-confidence detections never create tracks; one-frame noise never confirms.
func TestFalsePositivesNotConfirmed(t *testing.T) {
	tr := New(DefaultConfig())
	for f := 0; f < 30; f++ {
		x := float64((f * 397) % 1000)
		dets := []Detection{{Box: box(x), Conf: 0.6}, {Box: box(x + 500), Conf: 0.3}}
		if out := tr.Update(dets); len(out) != 0 {
			t.Fatalf("frame %d: noise confirmed", f)
		}
	}
}

func TestIoU(t *testing.T) {
	a := Box{0, 0, 10, 10}
	if IoU(a, a) != 1 {
		t.Fatal("self IoU")
	}
	if IoU(a, Box{20, 20, 30, 30}) != 0 {
		t.Fatal("disjoint IoU")
	}
	if got := IoU(a, Box{5, 0, 15, 10}); got < 0.333 || got > 0.334 {
		t.Fatalf("half overlap IoU %g", got)
	}
}
