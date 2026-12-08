package decode

import (
	"testing"
	"time"
)

// REQ-010-1: a 15 fps stream sampled at 5 fps keeps every third frame, despite PTS jitter.
func TestSamplerKeepsTargetRate(t *testing.T) {
	s := NewSampler(5)
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	kept := 0
	for i := 0; i < 150; i++ { // 10 s at 15 fps, ±3 ms jitter
		jitter := time.Duration((i%3)-1) * 3 * time.Millisecond
		if s.Keep(t0.Add(time.Duration(i)*time.Second/15 + jitter)) {
			kept++
		}
	}
	if kept < 48 || kept > 51 {
		t.Fatalf("kept %d frames of 150, want about 50", kept)
	}
	if !s.Keep(t0) { // backwards jump
		t.Fatal("backwards clock jump should resynchronise")
	}
}

func TestAnnexB(t *testing.T) {
	got := annexB([][]byte{{0x67, 1}, {0x65}})
	want := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x65}
	if string(got) != string(want) {
		t.Fatalf("%x", got)
	}
}
