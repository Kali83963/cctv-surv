package source

import (
	"sync"
	"time"
)

// Status of a camera stream. REQ-009-5
type Status string

const (
	StatusConnecting Status = "connecting"
	StatusOnline     Status = "online"
	StatusOffline    Status = "offline"
)

// Health accumulates stream statistics for one camera. It is safe for concurrent use:
// the RTSP callback goroutine writes, the health reporter reads.
type Health struct {
	mu         sync.Mutex
	cameraID   string
	status     Status
	codec      string
	w, h       int
	frames     int
	bytes      int64
	lastFrame  time.Time
	reconnects int
	lastErr    string
	since      time.Time
}

// NewHealth creates a tracker in the connecting state.
func NewHealth(cameraID string, now time.Time) *Health {
	return &Health{cameraID: cameraID, status: StatusConnecting, since: now}
}

// HealthSnapshot is one health report. REQ-009-5
type HealthSnapshot struct {
	CameraID    string
	Status      Status
	FPS         float64
	BitrateKbps float64
	Codec       string
	Width       int
	Height      int
	LastFrame   time.Time // zero if no frame was ever received
	Reconnects  int
	LastError   string
	At          time.Time
}

func (h *Health) connecting() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = StatusConnecting
}

func (h *Health) stream(codec string, w, ht int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.codec = codec
	if w > 0 && ht > 0 {
		h.w, h.h = w, ht
	}
}

func (h *Health) frame(now time.Time, size int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = StatusOnline
	h.frames++
	h.bytes += int64(size)
	h.lastFrame = now
}

func (h *Health) failed(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = StatusOffline
	h.reconnects++
	if err != nil {
		h.lastErr = err.Error()
	}
}

// Snapshot returns the statistics since the previous snapshot and resets the rate counters.
// A stream that is nominally online but has delivered nothing for staleAfter reports connecting.
func (h *Health) Snapshot(now time.Time, staleAfter time.Duration) HealthSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := HealthSnapshot{
		CameraID: h.cameraID, Status: h.status, Codec: h.codec, Width: h.w, Height: h.h,
		LastFrame: h.lastFrame, Reconnects: h.reconnects, LastError: h.lastErr, At: now,
	}
	if dt := now.Sub(h.since).Seconds(); dt > 0 {
		s.FPS = float64(h.frames) / dt
		s.BitrateKbps = float64(h.bytes) * 8 / 1000 / dt
	}
	if s.Status == StatusOnline && now.Sub(h.lastFrame) > staleAfter {
		s.Status = StatusConnecting
	}
	h.frames, h.bytes, h.since = 0, 0, now
	return s
}
