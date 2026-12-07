//go:build ffmpeg

package decode

import (
	"errors"
	"fmt"
	"time"

	"github.com/asticode/go-astiav"

	"campusvision/internal/source"
)

// scaler converts decoded frames of one source geometry to RGB24 at one output size.
type scaler struct {
	sws  *astiav.SoftwareScaleContext
	src  [3]int // w, h, pixel format the context was built for
	dst  *astiav.Frame
	w, h int
}

func (s *scaler) free() {
	if s.sws != nil {
		s.sws.Free()
		s.sws = nil
	}
	if s.dst != nil {
		s.dst.Free()
		s.dst = nil
	}
}

// toRGB scales frm to w×h RGB24, rebuilding the context when either geometry changes.
func (s *scaler) toRGB(frm *astiav.Frame, w, h int, pts time.Time) (*Image, error) {
	key := [3]int{frm.Width(), frm.Height(), int(frm.PixelFormat())}
	if s.sws == nil || key != s.src || w != s.w || h != s.h {
		s.free()
		s.dst = astiav.AllocFrame()
		s.dst.SetWidth(w)
		s.dst.SetHeight(h)
		s.dst.SetPixelFormat(astiav.PixelFormatRgb24)
		if err := s.dst.AllocBuffer(1); err != nil {
			return nil, fmt.Errorf("decode: allocating RGB frame: %w", err)
		}
		sws, err := astiav.CreateSoftwareScaleContext(key[0], key[1], frm.PixelFormat(), w, h,
			astiav.PixelFormatRgb24, astiav.NewSoftwareScaleContextFlags(astiav.SoftwareScaleContextFlagBilinear))
		if err != nil {
			return nil, fmt.Errorf("decode: creating scaler: %w", err)
		}
		s.sws, s.src, s.w, s.h = sws, key, w, h
	}
	if err := s.sws.ScaleFrame(frm, s.dst); err != nil {
		return nil, fmt.Errorf("decode: scaling: %w", err)
	}
	pix, err := s.dst.Data().Bytes(1)
	if err != nil {
		return nil, err
	}
	return &Image{W: w, H: h, Pix: pix, SrcW: key[0], SrcH: key[1], PTS: pts}, nil
}

type ffDecoder struct {
	cc        *astiav.CodecContext
	pkt       *astiav.Packet
	frm       *astiav.Frame
	last      *astiav.Frame // reference to the newest decoded picture, for Snapshot
	lastPTS   time.Time
	haveLast  bool
	model     scaler // analytics size
	snap      scaler // snapshot size
	outW, out int
}

// New creates a software decoder for "h264" or "h265" that scales to outW×outH RGB24.
// NVDEC (hwaccel cuda) is the production path on the L4 and is added with SPEC-011.
func New(codec string, outW, outH int) (Decoder, error) {
	var id astiav.CodecID
	switch codec {
	case source.CodecH264:
		id = astiav.CodecIDH264
	case source.CodecH265:
		id = astiav.CodecIDHevc
	default:
		return nil, fmt.Errorf("decode: unsupported codec %q", codec)
	}
	c := astiav.FindDecoder(id)
	if c == nil {
		return nil, fmt.Errorf("decode: no FFmpeg decoder for %s", codec)
	}
	cc := astiav.AllocCodecContext(c)
	if cc == nil {
		return nil, errors.New("decode: allocating codec context failed")
	}
	// Slice threads add no latency (frame threads would delay output by thread-count frames).
	cc.SetThreadCount(2)
	cc.SetThreadType(astiav.ThreadTypeSlice)
	if err := cc.Open(c, nil); err != nil {
		cc.Free()
		return nil, fmt.Errorf("decode: opening %s decoder: %w", codec, err)
	}
	return &ffDecoder{cc: cc, pkt: astiav.AllocPacket(), frm: astiav.AllocFrame(), last: astiav.AllocFrame(), outW: outW, out: outH}, nil
}

func (d *ffDecoder) Decode(f source.Frame, convert bool) (*Image, error) {
	if err := d.pkt.FromData(annexB(f.AU)); err != nil {
		return nil, err
	}
	defer d.pkt.Unref()
	if err := d.cc.SendPacket(d.pkt); err != nil && !errors.Is(err, astiav.ErrEagain) {
		return nil, fmt.Errorf("decode: send packet: %w", err)
	}
	var img *Image
	for {
		err := d.cc.ReceiveFrame(d.frm)
		if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
			return img, nil
		}
		if err != nil {
			return img, fmt.Errorf("decode: receive frame: %w", err)
		}
		// Keep a reference (no copy) to the newest picture for Snapshot.
		d.last.Unref()
		if err := d.last.Ref(d.frm); err == nil {
			d.haveLast, d.lastPTS = true, f.PTS
		}
		if convert {
			img, err = d.model.toRGB(d.frm, d.outW, d.out, f.PTS)
		}
		d.frm.Unref()
		if err != nil {
			return nil, err
		}
	}
}

func (d *ffDecoder) Snapshot(w, h int) (*Image, error) {
	if !d.haveLast {
		return nil, ErrNoPicture
	}
	return d.snap.toRGB(d.last, w, h, d.lastPTS) // Bytes copies into a fresh Go slice
}

func (d *ffDecoder) Close() {
	d.model.free()
	d.snap.free()
	d.last.Free()
	d.frm.Free()
	d.pkt.Free()
	d.cc.Free()
}
