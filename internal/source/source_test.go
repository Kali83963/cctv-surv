package source

import (
	"context"
	"errors"
	"testing"
	"time"
)

// REQ-009-4: 1 s doubling to 30 s, and Reset starts again.
func TestBackoff(t *testing.T) {
	b := DefaultBackoff()
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		if got := b.Next(); got != w*time.Second {
			t.Fatalf("attempt %d: got %v, want %v", i, got, w*time.Second)
		}
	}
	b.Reset()
	if got := b.Next(); got != time.Second {
		t.Fatalf("after reset: got %v, want 1s", got)
	}
}

// REQ-009-5: resolution is read from the SPS (1280×720 High profile sample).
func TestH264Resolution(t *testing.T) {
	sps := []byte{
		0x67, 0x64, 0x00, 0x1f, 0xac, 0xd9, 0x40, 0x50,
		0x05, 0xbb, 0x01, 0x6c, 0x80, 0x00, 0x00, 0x03,
		0x00, 0x80, 0x00, 0x00, 0x1e, 0x07, 0x8c, 0x18,
		0xcb,
	}
	if w, h := H264Size(sps); w != 1280 || h != 720 {
		t.Fatalf("got %dx%d, want 1280x720", w, h)
	}
	if w, h := H264Size([]byte{0x67, 0x01}); w != 0 || h != 0 {
		t.Fatalf("truncated SPS: got %dx%d, want 0x0", w, h)
	}
}

// REQ-009-3: SDP parameter sets are prepended to the first key frame unless it carries its own.
func TestWithParams(t *testing.T) {
	tr := &track{params: [][]byte{{0x67, 1}, {0x68, 2}}, isSPS: func(n []byte) bool { return n[0]&0x1f == 7 }}
	idr := [][]byte{{0x65, 9}}
	if got := tr.withParams(idr); len(got) != 3 || got[0][0] != 0x67 || got[2][0] != 0x65 {
		t.Fatalf("params not prepended: %x", got)
	}
	own := [][]byte{{0x67, 3}, {0x68, 4}, {0x65, 9}}
	if got := tr.withParams(own); len(got) != 3 || got[0][1] != 3 {
		t.Fatalf("in-band params replaced: %x", got)
	}
}

// REQ-009-5: fps and bitrate over the interval; a silent online stream reports connecting.
func TestHealthSnapshot(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	h := NewHealth("cam-a", t0)
	h.stream(CodecH264, 1280, 720)
	for i := 0; i < 75; i++ { // 15 fps for 5 s, 1000 bytes each
		h.frame(t0.Add(time.Duration(i)*time.Second/15), 1000)
	}
	s := h.Snapshot(t0.Add(5*time.Second), 5*time.Second)
	if s.Status != StatusOnline || s.FPS != 15 || s.BitrateKbps != 120 || s.Width != 1280 || s.Codec != CodecH264 {
		t.Fatalf("unexpected snapshot %+v", s)
	}
	s = h.Snapshot(t0.Add(15*time.Second), 5*time.Second)
	if s.Status != StatusConnecting || s.FPS != 0 {
		t.Fatalf("stale stream: got %s at %.1f fps, want connecting at 0", s.Status, s.FPS)
	}
	h.failed(errors.New("boom"))
	s = h.Snapshot(t0.Add(20*time.Second), 5*time.Second)
	if s.Status != StatusOffline || s.Reconnects != 1 || s.LastError != "boom" {
		t.Fatalf("after failure: %+v", s)
	}
}

// REQ-009-4: an unreachable camera never returns an error from Run except ctx.Err, and is reported offline.
func TestRunRetriesUntilCancelled(t *testing.T) {
	h := NewHealth("cam-x", time.Now())
	r := &RTSP{CameraID: "cam-x", URL: "rtsp://127.0.0.1:1/none", Health: h,
		Backoff: Backoff{Min: 10 * time.Millisecond, Max: 20 * time.Millisecond}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := r.Run(ctx, make(chan Frame, 1))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run returned %v, want context deadline", err)
	}
	s := h.Snapshot(time.Now(), 5*time.Second)
	if s.Reconnects < 2 || s.LastError == "" {
		t.Fatalf("expected repeated failures, got %+v", s)
	}
}
