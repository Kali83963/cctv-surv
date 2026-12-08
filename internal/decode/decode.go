// Package decode turns encoded access units (source.Frame) into RGB images at the model's
// input size (SPEC-010 REQ-010-1, ADR-014).
//
// The FFmpeg implementation (go-astiav, cgo) is compiled only with the "ffmpeg" build tag, so
// cgo stays confined to this package and every other package builds and tests without FFmpeg:
//
//	go test -tags ffmpeg ./internal/decode   # needs libav*-dev (see Dockerfile target gobuild-ffmpeg)
package decode

import (
	"errors"
	"time"

	"campusvision/internal/source"
)

// ErrUnavailable is returned by New when the binary was built without the ffmpeg tag.
var ErrUnavailable = errors.New("video decoding not built in (build with -tags ffmpeg)")

// ErrNoPicture is returned by Snapshot before the decoder has produced a picture.
var ErrNoPicture = errors.New("no picture decoded yet")

// Image is a decoded frame scaled to W×H, packed RGB24 (len(Pix) == W*H*3).
type Image struct {
	W, H       int
	Pix        []byte
	SrcW, SrcH int       // stream resolution before scaling
	PTS        time.Time // from source.Frame
}

// Decoder decodes one camera's access units in order.
type Decoder interface {
	// Decode feeds one access unit. Every AU must be decoded (P-frames depend on earlier
	// frames); only when convert is true is the resulting picture scaled to RGB and returned.
	// It returns nil when no picture is ready or convert is false.
	Decode(f source.Frame, convert bool) (*Image, error)
	// Snapshot scales the most recently decoded picture to w×h RGB, whether or not it was
	// converted (SPEC-012 REQ-012-1). PTS is that picture's.
	Snapshot(w, h int) (*Image, error)
	Close()
}

// Sampler keeps frames at no more than a target rate, by presentation time. REQ-010-1
type Sampler struct {
	Interval time.Duration
	last     time.Time
}

// NewSampler keeps at most fps frames per second.
func NewSampler(fps float64) *Sampler {
	if fps <= 0 {
		fps = 5
	}
	return &Sampler{Interval: time.Duration(float64(time.Second) / fps)}
}

// Keep reports whether the frame at pts should be converted. A small tolerance keeps exact
// divisors (15 fps source → 5 fps) from drifting to the next frame because of PTS jitter.
func (s *Sampler) Keep(pts time.Time) bool {
	if !s.last.IsZero() && pts.Sub(s.last) < s.Interval-s.Interval/10 {
		if pts.Before(s.last) { // clock jump backwards: resynchronise
			s.last = pts
			return true
		}
		return false
	}
	s.last = pts
	return true
}

// annexB joins NAL units with 4-byte start codes, the form FFmpeg's H.264/H.265 decoders accept.
func annexB(au [][]byte) []byte {
	n := 0
	for _, u := range au {
		n += 4 + len(u)
	}
	out := make([]byte, 0, n)
	for _, u := range au {
		out = append(out, 0, 0, 0, 1)
		out = append(out, u...)
	}
	return out
}
