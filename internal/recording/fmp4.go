package recording

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A minimal reader for the fragmented MP4 that MediaMTX records (ISO/IEC 14496-12): an init
// block (ftyp, moov) then moof+mdat pairs. It reads what the index and the decode check need:
// each track's time scale and codec, and each sample's duration, sync flag and payload.

// Track is a track of a segment.
type Track struct {
	ID        uint32
	TimeScale uint32
	Handler   string   // "vide", "soun", ...
	Codec     string   // sample entry type: avc1, hvc1, hev1, ...
	SPS, PPS  [][]byte // from avcC (H.264)
	Samples   []Sample
}

// Sample is one access unit. Payload is length-prefixed (AVCC), as stored in MP4.
type Sample struct {
	Duration uint32
	Sync     bool
	Payload  []byte
}

// File is a parsed segment.
type File struct {
	Tracks []*Track
}

// Video returns the first video track, or nil.
func (f *File) Video() *Track {
	for _, t := range f.Tracks {
		if t.Handler == "vide" {
			return t
		}
	}
	return nil
}

type box struct {
	typ        string
	start      int // offset of the box header in the buffer
	payload    []byte
	payloadOff int // offset of the payload in the buffer
}

// boxes splits b (located at offset base in the file) into boxes.
func boxes(b []byte, base int) ([]box, error) {
	var out []box
	for off := 0; off < len(b); {
		if len(b)-off < 8 {
			return nil, errors.New("truncated box header")
		}
		size := uint64(binary.BigEndian.Uint32(b[off:]))
		typ := string(b[off+4 : off+8])
		hdr := 8
		switch size {
		case 0:
			size = uint64(len(b) - off)
		case 1:
			if len(b)-off < 16 {
				return nil, errors.New("truncated box header")
			}
			size, hdr = binary.BigEndian.Uint64(b[off+8:]), 16
		}
		if size < uint64(hdr) || size > uint64(len(b)-off) {
			return nil, fmt.Errorf("box %q overruns its parent", typ)
		}
		out = append(out, box{typ: typ, start: base + off, payload: b[off+hdr : off+int(size)], payloadOff: base + off + hdr})
		off += int(size)
	}
	return out, nil
}

func child(bs []box, typ string) *box {
	for i := range bs {
		if bs[i].typ == typ {
			return &bs[i]
		}
	}
	return nil
}

func children(b *box) ([]box, error) { return boxes(b.payload, b.payloadOff) }

// reader reads big-endian fields and records overruns.
type reader struct {
	b   []byte
	off int
	err error
}

func (r *reader) need(n int) bool {
	if r.err == nil && r.off+n > len(r.b) {
		r.err = errors.New("box too short")
	}
	return r.err == nil
}
func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	r.off++
	return r.b[r.off-1]
}
func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	r.off += 2
	return binary.BigEndian.Uint16(r.b[r.off-2:])
}
func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	r.off += 4
	return binary.BigEndian.Uint32(r.b[r.off-4:])
}
func (r *reader) u64() uint64 {
	if !r.need(8) {
		return 0
	}
	r.off += 8
	return binary.BigEndian.Uint64(r.b[r.off-8:])
}
func (r *reader) skip(n int) {
	if r.need(n) {
		r.off += n
	}
}
func (r *reader) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	r.off += n
	return r.b[r.off-n : r.off]
}

// fullBox returns version, flags and a reader past them.
func fullBox(b *box) (uint8, uint32, *reader) {
	r := &reader{b: b.payload}
	vf := r.u32()
	return uint8(vf >> 24), vf & 0xffffff, r
}

type trex struct{ duration, size, flags uint32 }

const sampleIsNonSync = 0x10000

// ReadFile parses an fMP4 segment. It needs complete boxes (see ParseSegment for cut files).
func ReadFile(data []byte) (*File, error) {
	top, err := boxes(data, 0)
	if err != nil {
		return nil, err
	}
	moov := child(top, "moov")
	if moov == nil {
		return nil, errors.New("no moov box")
	}
	f, byID, defs, err := readMoov(moov)
	if err != nil {
		return nil, err
	}
	for i := range top {
		if top[i].typ != "moof" {
			continue
		}
		if err := readMoof(data, uint64(len(data)), &top[i], byID, defs); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// readMoov parses the init block: tracks and fragment defaults.
func readMoov(moov *box) (*File, map[uint32]*Track, map[uint32]trex, error) {
	f := &File{}
	byID := map[uint32]*Track{}
	defs := map[uint32]trex{}
	mv, err := children(moov)
	if err != nil {
		return nil, nil, nil, err
	}
	for i := range mv {
		switch mv[i].typ {
		case "trak":
			t, err := readTrak(&mv[i])
			if err != nil {
				return nil, nil, nil, err
			}
			f.Tracks = append(f.Tracks, t)
			byID[t.ID] = t
		case "mvex":
			ex, err := children(&mv[i])
			if err != nil {
				return nil, nil, nil, err
			}
			for j := range ex {
				if ex[j].typ == "trex" {
					_, _, r := fullBox(&ex[j])
					id := r.u32()
					r.u32() // sample description index
					d := trex{r.u32(), r.u32(), r.u32()}
					if r.err != nil {
						return nil, nil, nil, fmt.Errorf("trex: %w", r.err)
					}
					defs[id] = d
				}
			}
		}
	}
	if len(f.Tracks) == 0 {
		return nil, nil, nil, errors.New("no tracks")
	}
	return f, byID, defs, nil
}

// maxMetaBox bounds a moov or moof read from a file.
const maxMetaBox = 16 << 20

// ScanFile reads a segment's tracks and sample timing from r without reading the media data:
// only box headers, moov and moof boxes are read. Fragments without a complete mdat after them
// (a file cut short) are ignored. Samples have no payload.
func ScanFile(r io.ReaderAt, size int64) (*File, error) {
	var f *File
	var byID map[uint32]*Track
	var defs map[uint32]trex
	var pending []byte // the last moof, until its mdat is complete
	pendingAt := 0
	hdr := make([]byte, 16)
	for off := int64(0); off+8 <= size; {
		if _, err := r.ReadAt(hdr[:8], off); err != nil {
			return nil, err
		}
		bsize := int64(binary.BigEndian.Uint32(hdr))
		typ := string(hdr[4:8])
		hlen := int64(8)
		if bsize == 1 {
			if off+16 > size {
				break
			}
			if _, err := r.ReadAt(hdr[8:16], off+8); err != nil {
				return nil, err
			}
			bsize, hlen = int64(binary.BigEndian.Uint64(hdr[8:16])), 16
		}
		if bsize < hlen || bsize > size-off { // incomplete (or size 0: to the end, still being written)
			break
		}
		switch typ {
		case "moov", "moof":
			if bsize > maxMetaBox {
				return nil, fmt.Errorf("%s box of %d bytes", typ, bsize)
			}
			buf := make([]byte, bsize)
			if _, err := r.ReadAt(buf, off); err != nil {
				return nil, err
			}
			bs, err := boxes(buf, int(off))
			if err != nil || len(bs) != 1 {
				return nil, fmt.Errorf("%s: %v", typ, err)
			}
			if typ == "moov" {
				if f, byID, defs, err = readMoov(&bs[0]); err != nil {
					return nil, err
				}
			} else {
				pending, pendingAt = buf, int(off)
			}
		case "mdat":
			if pending != nil {
				if f == nil {
					return nil, errors.New("fragment before moov")
				}
				bs, _ := boxes(pending, pendingAt)
				if err := readMoof(nil, uint64(size), &bs[0], byID, defs); err != nil {
					return nil, err
				}
				pending = nil
			}
		}
		off += bsize
	}
	if f == nil {
		return nil, errors.New("no moov box")
	}
	return f, nil
}

func readTrak(trak *box) (*Track, error) {
	t := &Track{}
	tk, err := children(trak)
	if err != nil {
		return nil, err
	}
	if b := child(tk, "tkhd"); b != nil {
		v, _, r := fullBox(b)
		if v == 1 {
			r.skip(16)
		} else {
			r.skip(8)
		}
		t.ID = r.u32()
		if r.err != nil {
			return nil, fmt.Errorf("tkhd: %w", r.err)
		}
	}
	mdia := child(tk, "mdia")
	if mdia == nil {
		return nil, errors.New("trak without mdia")
	}
	md, err := children(mdia)
	if err != nil {
		return nil, err
	}
	if b := child(md, "mdhd"); b != nil {
		v, _, r := fullBox(b)
		if v == 1 {
			r.skip(16)
		} else {
			r.skip(8)
		}
		t.TimeScale = r.u32()
		if r.err != nil {
			return nil, fmt.Errorf("mdhd: %w", r.err)
		}
	}
	if b := child(md, "hdlr"); b != nil {
		_, _, r := fullBox(b)
		r.skip(4)
		t.Handler = string(r.bytes(4))
	}
	minf := child(md, "minf")
	if minf == nil {
		return t, nil
	}
	mi, err := children(minf)
	if err != nil {
		return nil, err
	}
	stbl := child(mi, "stbl")
	if stbl == nil {
		return t, nil
	}
	st, err := children(stbl)
	if err != nil {
		return nil, err
	}
	stsd := child(st, "stsd")
	if stsd == nil || len(stsd.payload) < 8 {
		return t, nil
	}
	entries, err := boxes(stsd.payload[8:], stsd.payloadOff+8)
	if err != nil || len(entries) == 0 {
		return t, err
	}
	e := entries[0]
	t.Codec = e.typ
	if t.Handler == "vide" && len(e.payload) > 78 { // VisualSampleEntry fields, then child boxes
		sub, err := boxes(e.payload[78:], e.payloadOff+78)
		if err != nil {
			return nil, err
		}
		if c := child(sub, "avcC"); c != nil {
			t.SPS, t.PPS = readAvcC(c.payload)
		}
	}
	return t, nil
}

// readAvcC returns the parameter sets of an AVCDecoderConfigurationRecord.
func readAvcC(b []byte) (sps, pps [][]byte) {
	r := &reader{b: b}
	r.skip(5)
	n := int(r.u8() & 0x1f)
	for i := 0; i < n && r.err == nil; i++ {
		sps = append(sps, r.bytes(int(r.u16())))
	}
	n = int(r.u8())
	for i := 0; i < n && r.err == nil; i++ {
		pps = append(pps, r.bytes(int(r.u16())))
	}
	return sps, pps
}

// readMoof appends a fragment's samples to their tracks. data is the whole file, for payloads;
// nil reads timing only. fileLen bounds the sample positions.
func readMoof(data []byte, fileLen uint64, moof *box, byID map[uint32]*Track, defs map[uint32]trex) error {
	mf, err := children(moof)
	if err != nil {
		return err
	}
	for i := range mf {
		if mf[i].typ != "traf" {
			continue
		}
		tf, err := children(&mf[i])
		if err != nil {
			return err
		}
		h := child(tf, "tfhd")
		if h == nil {
			return errors.New("traf without tfhd")
		}
		_, hflags, r := fullBox(h)
		id := r.u32()
		d := defs[id]
		base := uint64(moof.start) // default-base-is-moof (and the default for the first traf)
		if hflags&0x01 != 0 {
			base = r.u64()
		}
		if hflags&0x02 != 0 {
			r.u32()
		}
		if hflags&0x08 != 0 {
			d.duration = r.u32()
		}
		if hflags&0x10 != 0 {
			d.size = r.u32()
		}
		if hflags&0x20 != 0 {
			d.flags = r.u32()
		}
		if r.err != nil {
			return fmt.Errorf("tfhd: %w", r.err)
		}
		t := byID[id]
		if t == nil {
			return fmt.Errorf("fragment of unknown track %d", id)
		}
		pos := base
		for j := range tf {
			if tf[j].typ != "trun" {
				continue
			}
			_, fl, r := fullBox(&tf[j])
			n := r.u32()
			if fl&0x01 != 0 {
				pos = uint64(int64(base) + int64(int32(r.u32())))
			}
			first, hasFirst := uint32(0), fl&0x04 != 0
			if hasFirst {
				first = r.u32()
			}
			if r.err != nil || n > 1<<20 {
				return errors.New("bad trun")
			}
			for k := uint32(0); k < n; k++ {
				s := Sample{Duration: d.duration}
				size, flags := d.size, d.flags
				if fl&0x100 != 0 {
					s.Duration = r.u32()
				}
				if fl&0x200 != 0 {
					size = r.u32()
				}
				if fl&0x400 != 0 {
					flags = r.u32()
				}
				if fl&0x800 != 0 {
					r.u32()
				}
				if k == 0 && hasFirst {
					flags = first
				}
				if r.err != nil {
					return fmt.Errorf("trun: %w", r.err)
				}
				if size == 0 || pos+uint64(size) > fileLen {
					return errors.New("sample outside the file")
				}
				s.Sync = flags&sampleIsNonSync == 0
				if data != nil {
					s.Payload = data[pos : pos+uint64(size)]
				}
				pos += uint64(size)
				t.Samples = append(t.Samples, s)
			}
		}
	}
	return nil
}

// SplitAVCC splits a length-prefixed (4-byte) access unit into NAL units.
func SplitAVCC(b []byte) ([][]byte, error) {
	var out [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, errors.New("truncated NAL length")
		}
		n := binary.BigEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) {
			return nil, errors.New("NAL unit overruns the sample")
		}
		out = append(out, b[4:4+n])
		b = b[4+n:]
	}
	return out, nil
}
