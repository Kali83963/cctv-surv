//go:build ffmpeg

package decode

import (
	"errors"
	"fmt"

	"github.com/asticode/go-astiav"

	"campusvision/internal/source"
)

type ffDecoder struct {
	cc        *astiav.CodecContext
	pkt       *astiav.Packet
	frm, dst  *astiav.Frame
	sws       *astiav.SoftwareScaleContext
	swsSrc    [3]int // w, h, pixel format the scaler was built for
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
	return &ffDecoder{cc: cc, pkt: astiav.AllocPacket(), frm: astiav.AllocFrame(), dst: astiav.AllocFrame(), outW: outW, out: outH}, nil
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
		if convert {
			img, err = d.toRGB(f)
		}
		d.frm.Unref()
		if err != nil {
			return nil, err
		}
	}
}

func (d *ffDecoder) toRGB(f source.Frame) (*Image, error) {
	key := [3]int{d.frm.Width(), d.frm.Height(), int(d.frm.PixelFormat())}
	if d.sws == nil || key != d.swsSrc {
		if d.sws != nil {
			d.sws.Free()
		}
		d.dst.Unref()
		d.dst.SetWidth(d.outW)
		d.dst.SetHeight(d.out)
		d.dst.SetPixelFormat(astiav.PixelFormatRgb24)
		if err := d.dst.AllocBuffer(1); err != nil {
			return nil, fmt.Errorf("decode: allocating RGB frame: %w", err)
		}
		sws, err := astiav.CreateSoftwareScaleContext(key[0], key[1], d.frm.PixelFormat(), d.outW, d.out,
			astiav.PixelFormatRgb24, astiav.NewSoftwareScaleContextFlags(astiav.SoftwareScaleContextFlagBilinear))
		if err != nil {
			return nil, fmt.Errorf("decode: creating scaler: %w", err)
		}
		d.sws, d.swsSrc = sws, key
	}
	if err := d.sws.ScaleFrame(d.frm, d.dst); err != nil {
		return nil, fmt.Errorf("decode: scaling: %w", err)
	}
	pix, err := d.dst.Data().Bytes(1)
	if err != nil {
		return nil, err
	}
	return &Image{W: d.outW, H: d.out, Pix: pix, SrcW: key[0], SrcH: key[1], PTS: f.PTS}, nil
}

func (d *ffDecoder) Close() {
	if d.sws != nil {
		d.sws.Free()
	}
	d.dst.Free()
	d.frm.Free()
	d.pkt.Free()
	d.cc.Free()
}
