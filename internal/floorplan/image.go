package floorplan

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	_ "image/jpeg" // DecodeConfig
	_ "image/png"
)

// Limits on raster plans. REQ-016-2
const (
	MaxPlanBytes = 20 << 20
	MaxPlanSide  = 10000
)

// Image is a validated raster plan with its metadata removed.
type Image struct {
	ContentType string
	Width       int
	Height      int
	Data        []byte
}

var (
	pngSig = []byte("\x89PNG\r\n\x1a\n")
	jpgSig = []byte{0xFF, 0xD8, 0xFF}
)

// ReadImage checks that b is a PNG or JPEG within the limits, judged by its content alone (never
// the declared type), and strips its metadata without decoding pixels. REQ-016-2
func ReadImage(b []byte) (Image, error) {
	if len(b) > MaxPlanBytes {
		return Image{}, invalid("plan is %d bytes, the limit is %d", len(b), MaxPlanBytes)
	}
	var img Image
	var err error
	switch {
	case bytes.HasPrefix(b, pngSig):
		img.ContentType = "image/png"
		img.Data, err = StripPNG(b)
	case bytes.HasPrefix(b, jpgSig):
		img.ContentType = "image/jpeg"
		img.Data, err = StripJPEG(b)
	default:
		return Image{}, invalid("a plan image must be PNG or JPEG")
	}
	if err != nil {
		return Image{}, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil {
		return Image{}, invalid("unreadable %s: %v", img.ContentType, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxPlanSide || cfg.Height > MaxPlanSide {
		return Image{}, invalid("plan is %d×%d px, the limit is %d per side", cfg.Width, cfg.Height, MaxPlanSide)
	}
	img.Width, img.Height = cfg.Width, cfg.Height
	return img, nil
}

// StripJPEG removes APP1–APP13, APP15 (EXIF, XMP, ICC, IPTC…) and comment segments. APP0 (JFIF)
// and APP14 (Adobe: colour transform, needed to decode correctly) are kept. Everything from the
// start of scan on is copied unchanged.
func StripJPEG(b []byte) ([]byte, error) {
	out := make([]byte, 0, len(b))
	out = append(out, 0xFF, 0xD8)
	i := 2
	for {
		// Skip fill bytes before a marker.
		for i < len(b) && b[i] == 0xFF && i+1 < len(b) && b[i+1] == 0xFF {
			i++
		}
		if i+2 > len(b) || b[i] != 0xFF {
			return nil, invalid("malformed JPEG at byte %d", i)
		}
		m := b[i+1]
		switch {
		case m == 0xD9: // end of image
			return append(out, 0xFF, 0xD9), nil
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7): // no length
			out = append(out, b[i:i+2]...)
			i += 2
			continue
		}
		if i+4 > len(b) {
			return nil, invalid("truncated JPEG")
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return nil, invalid("malformed JPEG segment at byte %d", i)
		}
		seg := b[i : i+2+n]
		if m == 0xDA { // start of scan: copy the rest as it is
			return append(out, b[i:]...), nil
		}
		drop := m == 0xFE || (m >= 0xE1 && m <= 0xED) || m == 0xEF
		if !drop {
			out = append(out, seg...)
		}
		i += 2 + n
	}
}

// pngKeep lists the chunks a plan keeps: the critical ones and transparency.
var pngKeep = map[string]bool{"IHDR": true, "PLTE": true, "IDAT": true, "IEND": true, "tRNS": true}

// StripPNG removes every chunk except IHDR, PLTE, IDAT, tRNS and IEND (text, EXIF, ICC, time…),
// checking each chunk's CRC.
func StripPNG(b []byte) ([]byte, error) {
	out := make([]byte, 0, len(b))
	out = append(out, pngSig...)
	i := len(pngSig)
	for i < len(b) {
		if i+12 > len(b) {
			return nil, invalid("truncated PNG")
		}
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b) || i+12+n > len(b) {
			return nil, invalid("malformed PNG chunk at byte %d", i)
		}
		typ := string(b[i+4 : i+8])
		chunk := b[i : i+12+n]
		if crc32.ChecksumIEEE(chunk[4:8+n]) != binary.BigEndian.Uint32(chunk[8+n:]) {
			return nil, invalid("PNG chunk %q has a bad checksum", typ)
		}
		if pngKeep[typ] {
			out = append(out, chunk...)
		}
		i += 12 + n
		if typ == "IEND" {
			return out, nil
		}
	}
	return nil, invalid("PNG has no IEND chunk")
}
