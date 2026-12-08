package floorplan

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func testImage() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 5), 128, 255})
		}
	}
	return img
}

func pngChunk(typ string, data []byte) []byte {
	c := make([]byte, 0, 12+len(data))
	c = binary.BigEndian.AppendUint32(c, uint32(len(data)))
	c = append(c, typ...)
	c = append(c, data...)
	return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
}

// REQ-016-2: text and EXIF chunks are removed; the image decodes to the same pixels.
func TestStripPNG(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, testImage()); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	secret := []byte("Author\x00Jane Doe, GPS 52.1 4.3")
	// Insert tEXt and eXIf right after IHDR (8 + 25 bytes).
	withMeta := append(append(append([]byte{}, b[:33]...), pngChunk("tEXt", secret)...), pngChunk("eXIf", []byte("MM\x00*GPS"))...)
	withMeta = append(withMeta, b[33:]...)
	img, err := ReadImage(withMeta)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(img.Data, []byte("Jane Doe")) || bytes.Contains(img.Data, []byte("eXIf")) {
		t.Fatal("metadata kept")
	}
	if img.ContentType != "image/png" || img.Width != 64 || img.Height != 48 {
		t.Fatalf("%+v", img)
	}
	samePixels(t, withMeta, img.Data)
	// A corrupted chunk is refused.
	bad := append([]byte{}, withMeta...)
	bad[40] ^= 0xFF
	if _, err := ReadImage(bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad CRC: %v", err)
	}
}

// REQ-016-2: EXIF (APP1) and comments are removed from a JPEG; JFIF stays; pixels are unchanged.
func TestStripJPEG(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, testImage(), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	seg := func(marker byte, data string) []byte {
		s := []byte{0xFF, marker}
		s = binary.BigEndian.AppendUint16(s, uint16(len(data)+2))
		return append(s, data...)
	}
	withMeta := append([]byte{0xFF, 0xD8}, seg(0xE1, "Exif\x00\x00GPS 52.1 4.3 Jane Doe")...)
	withMeta = append(withMeta, seg(0xFE, "taken by Jane Doe")...)
	withMeta = append(withMeta, b[2:]...)
	img, err := ReadImage(withMeta)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(img.Data, []byte("Jane Doe")) || bytes.Contains(img.Data, []byte("Exif")) {
		t.Fatal("metadata kept")
	}
	if img.ContentType != "image/jpeg" || img.Width != 64 || img.Height != 48 {
		t.Fatalf("%+v", img)
	}
	samePixels(t, withMeta, img.Data)
}

// REQ-016-2: only PNG and JPEG content is accepted, whatever it claims to be; size is limited.
func TestImageRefused(t *testing.T) {
	for name, b := range map[string][]byte{
		"svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"gif":   []byte("GIF89a\x01\x00\x01\x00"),
		"empty": nil,
		"trunc": []byte("\x89PNG\r\n\x1a\n\x00\x00"),
		"big":   append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, MaxPlanBytes)...),
	} {
		if _, err := ReadImage(b); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Too many pixels per side, judged from the header alone.
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, MaxPlanSide+1, 1)))
	if _, err := ReadImage(buf.Bytes()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wide image: %v", err)
	}
}

func samePixels(t *testing.T, a, b []byte) {
	t.Helper()
	ia, _, err := image.Decode(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	ib, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			if ia.At(x, y) != ib.At(x, y) {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
}
