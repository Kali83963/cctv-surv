package source

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"
)

// healthyReset is how long a session must stream before the backoff starts again from Min. REQ-009-4
const healthyReset = 30 * time.Second

var errStalled = errors.New("stream stalled")

// RTSP reads one camera over RTSP/TCP, normally from the relay. REQ-009-3, REQ-009-4
type RTSP struct {
	CameraID     string
	URL          string
	Health       *Health       // required
	Backoff      Backoff       // zero value: DefaultBackoff
	StallTimeout time.Duration // zero: 5 s
	Log          *slog.Logger  // nil: slog.Default
}

// Run connects, streams and reconnects until ctx is cancelled. Frames are sent without
// blocking: when the consumer falls behind, frames are dropped (health still counts them).
func (r *RTSP) Run(ctx context.Context, out chan<- Frame) error {
	b := r.Backoff
	if b.Min <= 0 {
		b = DefaultBackoff()
	}
	log := r.Log
	if log == nil {
		log = slog.Default()
	}
	log = log.With("camera", r.CameraID)
	for {
		r.Health.connecting()
		healthy, err := r.session(ctx, out)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if healthy >= healthyReset {
			b.Reset()
		}
		r.Health.failed(err)
		wait := b.Next()
		log.Warn("rtsp source disconnected", "err", err, "streamed", healthy.Round(time.Second), "retry_in", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// session runs one connection. It returns how long frames flowed, and why it ended.
func (r *RTSP) session(ctx context.Context, out chan<- Frame) (time.Duration, error) {
	stall := r.StallTimeout
	if stall <= 0 {
		stall = 5 * time.Second
	}
	u, err := base.ParseURL(r.URL)
	if err != nil {
		return 0, err
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	if err := c.Start(); err != nil {
		return 0, err
	}
	defer c.Close()

	desc, _, err := c.Describe(u)
	if err != nil {
		return 0, err
	}
	tr, medi, err := newTrack(desc)
	if err != nil {
		return 0, err
	}
	r.Health.stream(tr.codec, tr.w, tr.h)
	if _, err := c.Setup(desc.BaseURL, medi, 0, 0); err != nil {
		return 0, err
	}

	var first, last atomic.Int64 // unix nanos of the first and latest delivered frame
	// Owned by the gortsplib callback goroutine.
	var basePTS int64
	var baseWall time.Time
	haveBase, started := false, false

	c.OnPacketRTP(medi, tr.forma, func(pkt *rtp.Packet) {
		au := tr.decode(pkt)
		if len(au) == 0 {
			return
		}
		now := time.Now()
		// Wall-clock PTS: RTCP sender-report NTP when available, else first arrival + RTP offset. REQ-009-3
		ts, ok := c.PacketNTP(medi, pkt)
		if !ok {
			pts, ok := c.PacketPTS(medi, pkt)
			if !ok {
				return
			}
			if !haveBase {
				basePTS, baseWall, haveBase = pts, now, true
			}
			ts = baseWall.Add(time.Duration(float64(pts-basePTS) / float64(tr.clockRate) * float64(time.Second)))
		}
		key := tr.isRandomAccess(au)
		if !started {
			if !key {
				return // drop until the first random-access unit
			}
			started = true
			au = tr.withParams(au)
		}
		if w, h, ok := tr.inbandSize(au); ok && (w != tr.w || h != tr.h) {
			tr.w, tr.h = w, h
			r.Health.stream(tr.codec, w, h)
		}
		size := 0
		for _, n := range au {
			size += len(n)
		}
		r.Health.frame(now, size)
		last.Store(now.UnixNano())
		first.CompareAndSwap(0, now.UnixNano())
		select {
		case out <- Frame{CameraID: r.CameraID, PTS: ts, Codec: tr.codec, KeyFrame: key, AU: au}:
		default:
		}
	})

	if _, err := c.Play(nil); err != nil {
		return 0, err
	}

	// Stall watchdog and cancellation: closing the client makes Wait return.
	done := make(chan struct{})
	var stalled atomic.Bool
	go func() {
		t := time.NewTicker(stall / 5)
		defer t.Stop()
		playing := time.Now()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				c.Close()
				return
			case now := <-t.C:
				ref := playing
				if l := last.Load(); l > 0 {
					ref = time.Unix(0, l)
				}
				if now.Sub(ref) > stall {
					stalled.Store(true)
					c.Close()
					return
				}
			}
		}
	}()
	err = c.Wait()
	close(done)

	var healthy time.Duration
	if f := first.Load(); f > 0 {
		healthy = time.Duration(last.Load() - f)
	}
	if stalled.Load() {
		err = fmt.Errorf("%w: no frame for %s", errStalled, stall)
	}
	return healthy, err
}

// track adapts the H.264 and H.265 depacketizers to one shape.
type track struct {
	codec          string
	forma          format.Format
	clockRate      int
	params         [][]byte // VPS/SPS/PPS from the SDP
	decode         func(*rtp.Packet) [][]byte
	isRandomAccess func([][]byte) bool
	isSPS          func([]byte) bool
	spsSize        func([]byte) (int, int)
	w, h           int
}

func newTrack(desc *description.Session) (*track, *description.Media, error) {
	var f264 *format.H264
	if medi := desc.FindFormat(&f264); medi != nil {
		dec, err := f264.CreateDecoder()
		if err != nil {
			return nil, nil, err
		}
		t := &track{
			codec: CodecH264, forma: f264, clockRate: f264.ClockRate(),
			decode: func(p *rtp.Packet) [][]byte {
				au, err := dec.Decode(p)
				if err != nil {
					return nil // fragment pending, or loss: the AU is dropped
				}
				return au
			},
			isRandomAccess: h264.IsRandomAccess,
			isSPS:          func(n []byte) bool { return len(n) > 0 && h264.NALUType(n[0]&0x1f) == h264.NALUTypeSPS },
			spsSize:        H264Size,
		}
		t.params = nonEmpty(f264.SPS, f264.PPS)
		t.w, t.h = H264Size(f264.SPS)
		return t, medi, nil
	}
	var f265 *format.H265
	if medi := desc.FindFormat(&f265); medi != nil {
		dec, err := f265.CreateDecoder()
		if err != nil {
			return nil, nil, err
		}
		t := &track{
			codec: CodecH265, forma: f265, clockRate: f265.ClockRate(),
			decode: func(p *rtp.Packet) [][]byte {
				au, err := dec.Decode(p)
				if err != nil {
					return nil
				}
				return au
			},
			isRandomAccess: h265.IsRandomAccess,
			isSPS:          func(n []byte) bool { return len(n) > 0 && h265.NALUType((n[0]>>1)&0x3f) == h265.NALUType_SPS_NUT },
			spsSize:        H265Size,
		}
		t.params = nonEmpty(f265.VPS, f265.SPS, f265.PPS)
		t.w, t.h = H265Size(f265.SPS)
		return t, medi, nil
	}
	return nil, nil, errors.New("no H.264 or H.265 video track in the stream")
}

// withParams prepends the SDP parameter sets unless the AU already carries an SPS.
func (t *track) withParams(au [][]byte) [][]byte {
	for _, n := range au {
		if t.isSPS(n) {
			return au
		}
	}
	return append(append([][]byte{}, t.params...), au...)
}

// inbandSize reads the resolution from an in-band SPS, if the AU has one.
func (t *track) inbandSize(au [][]byte) (int, int, bool) {
	for _, n := range au {
		if t.isSPS(n) {
			if w, h := t.spsSize(n); w > 0 {
				return w, h, true
			}
		}
	}
	return 0, 0, false
}

// H264Size returns the picture size coded in an H.264 SPS, or 0, 0.
func H264Size(sps []byte) (int, int) {
	var s h264.SPS
	if len(sps) == 0 || s.Unmarshal(sps) != nil {
		return 0, 0
	}
	return s.Width(), s.Height()
}

// H265Size returns the picture size coded in an H.265 SPS, or 0, 0.
func H265Size(sps []byte) (int, int) {
	var s h265.SPS
	if len(sps) == 0 || s.Unmarshal(sps) != nil {
		return 0, 0
	}
	return s.Width(), s.Height()
}

func nonEmpty(bs ...[]byte) [][]byte {
	var out [][]byte
	for _, b := range bs {
		if len(b) > 0 {
			out = append(out, b)
		}
	}
	return out
}
