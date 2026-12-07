// Package source receives encoded video from cameras (SPEC-009). It does not decode:
// frames leave here as H.264/H.265 access units for the decoder (SPEC-010).
package source

import (
	"context"
	"time"
)

// Codec names used in Frame.Codec and health reports.
const (
	CodecH264 = "h264"
	CodecH265 = "h265"
)

// Frame is one encoded access unit. REQ-009-3
type Frame struct {
	CameraID string
	PTS      time.Time // wall-clock presentation time
	Codec    string
	KeyFrame bool     // random-access unit (IDR / IRAP)
	AU       [][]byte // NAL units without start codes; parameter sets are prepended to the first key frame
}

// Source delivers frames until ctx is cancelled. Run returns only ctx.Err():
// implementations handle errors by reconnecting (REQ-009-4).
type Source interface {
	Run(ctx context.Context, out chan<- Frame) error
}

// Backoff is exponential reconnect delay: Min, doubling up to Max. REQ-009-4
type Backoff struct {
	Min, Max time.Duration
	cur      time.Duration
}

// DefaultBackoff is 1 s doubling to 30 s.
func DefaultBackoff() Backoff { return Backoff{Min: time.Second, Max: 30 * time.Second} }

// Next returns the delay before the next attempt and doubles it for the attempt after.
func (b *Backoff) Next() time.Duration {
	if b.cur < b.Min {
		b.cur = b.Min
	}
	d := b.cur
	b.cur = min(b.cur*2, b.Max)
	return d
}

// Reset starts the sequence again from Min.
func (b *Backoff) Reset() { b.cur = 0 }
