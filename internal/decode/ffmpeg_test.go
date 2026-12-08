//go:build ffmpeg

package decode

import (
	"bytes"
	"os"
	"testing"
	"time"

	"campusvision/internal/source"
)

// splitAccessUnits groups an Annex-B H.264 stream into access units: a new AU starts at an
// AUD/SPS/PPS/SEI or at a slice with first_mb_in_slice == 0, once the current AU has a slice.
func splitAccessUnits(b []byte) [][][]byte {
	var nalus [][]byte
	for _, part := range bytes.Split(b, []byte{0, 0, 1}) {
		part = bytes.TrimRight(part, "\x00")
		if len(part) > 0 {
			nalus = append(nalus, part)
		}
	}
	var aus [][][]byte
	var cur [][]byte
	hasVCL := false
	for _, n := range nalus {
		typ := n[0] & 0x1f
		vcl := typ == 1 || typ == 5
		firstSlice := vcl && len(n) > 1 && n[1]&0x80 != 0
		if hasVCL && ((typ >= 6 && typ <= 9) || firstSlice) {
			aus = append(aus, cur)
			cur, hasVCL = nil, false
		}
		cur = append(cur, n)
		hasVCL = hasVCL || vcl
	}
	if len(cur) > 0 {
		aus = append(aus, cur)
	}
	return aus
}

func meanRGB(img *Image) (r, g, b float64) {
	n := float64(img.W * img.H)
	for i := 0; i < len(img.Pix); i += 3 {
		r += float64(img.Pix[i])
		g += float64(img.Pix[i+1])
		b += float64(img.Pix[i+2])
	}
	return r / n, g / n, b / n
}

// REQ-010-1: H.264 decodes to RGB at the requested size with the right colours; frames that are
// not converted are still decoded (later P-frames stay correct).
func TestDecodeH264ToRGB(t *testing.T) {
	data, err := os.ReadFile("testdata/red_blue_320x240.h264")
	if err != nil {
		t.Fatal(err)
	}
	aus := splitAccessUnits(data)
	if len(aus) != 10 {
		t.Fatalf("fixture has %d access units, want 10", len(aus))
	}
	d, err := New(source.CodecH264, 160, 120)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	t0 := time.Unix(1796644800, 0)
	var imgs []*Image
	for i, au := range aus {
		img, err := d.Decode(source.Frame{AU: au, PTS: t0.Add(time.Duration(i) * 100 * time.Millisecond)}, i%2 == 0)
		if err != nil {
			t.Fatalf("AU %d: %v", i, err)
		}
		if img != nil {
			imgs = append(imgs, img)
		}
	}
	if len(imgs) != 5 {
		t.Fatalf("converted %d images, want 5 (every other AU)", len(imgs))
	}
	first, last := imgs[0], imgs[len(imgs)-1]
	if first.W != 160 || first.H != 120 || len(first.Pix) != 160*120*3 || first.SrcW != 320 || first.SrcH != 240 {
		t.Fatalf("image geometry %dx%d (src %dx%d) len %d", first.W, first.H, first.SrcW, first.SrcH, len(first.Pix))
	}
	if r, g, b := meanRGB(first); r < 200 || g > 60 || b > 60 {
		t.Fatalf("first frame mean RGB %.0f,%.0f,%.0f, want red", r, g, b)
	}
	if r, g, b := meanRGB(last); b < 200 || r > 60 || g > 60 {
		t.Fatalf("last frame mean RGB %.0f,%.0f,%.0f, want blue", r, g, b)
	}
	if !last.PTS.Equal(t0.Add(800 * time.Millisecond)) {
		t.Fatalf("PTS %v not carried through", last.PTS)
	}
}

// REQ-012-1: Snapshot scales the newest decoded picture to any size, even when frames were
// decoded without conversion, and fails before the first picture.
func TestSnapshot(t *testing.T) {
	data, err := os.ReadFile("testdata/red_blue_320x240.h264")
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(source.CodecH264, 160, 120)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Snapshot(64, 48); err != ErrNoPicture {
		t.Fatalf("before decoding: %v", err)
	}
	t0 := time.Unix(1796644800, 0)
	aus := splitAccessUnits(data)
	for i, au := range aus {
		if _, err := d.Decode(source.Frame{AU: au, PTS: t0.Add(time.Duration(i) * 100 * time.Millisecond)}, false); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			img, err := d.Snapshot(64, 48)
			if err != nil {
				t.Fatal(err)
			}
			if r, _, b := meanRGB(img); r < 200 || b > 60 {
				t.Fatalf("first snapshot is not red: %.0f/%.0f", r, b)
			}
		}
	}
	img, err := d.Snapshot(320, 180) // another size: a second scaler, aspect not preserved
	if err != nil {
		t.Fatal(err)
	}
	if img.W != 320 || img.H != 180 || len(img.Pix) != 320*180*3 || img.SrcW != 320 || img.SrcH != 240 {
		t.Fatalf("geometry %dx%d src %dx%d", img.W, img.H, img.SrcW, img.SrcH)
	}
	if r, _, b := meanRGB(img); b < 200 || r > 60 {
		t.Fatalf("last snapshot is not blue: %.0f/%.0f", r, b)
	}
	if !img.PTS.Equal(t0.Add(time.Duration(len(aus)-1) * 100 * time.Millisecond)) {
		t.Fatalf("PTS %v", img.PTS)
	}
	// Conversion at the model size still works alongside snapshots.
	if _, err := d.Snapshot(64, 48); err != nil {
		t.Fatal(err)
	}
}

func TestUnsupportedCodec(t *testing.T) {
	if _, err := New("vp9", 64, 64); err == nil {
		t.Fatal("vp9 accepted")
	}
}
