package render

import (
	"bytes"
	"image/color"
	"image/jpeg"
	"testing"

	"campusvision/internal/geo"
)

// REQ-012-1: the synthetic snapshot has the camera's image size, shows sky above the horizon,
// floor below it, a marker at a wall end, and encodes as JPEG.
func TestSyntheticSnapshotDrawsFloor(t *testing.T) {
	pose := geo.CameraPose{X: 1, Y: 10, HeightM: 3, YawDeg: 0, TiltDeg: 12, HFOVDeg: 90, ImageW: 640, ImageH: 360}
	sc := Scene{WidthM: 40, HeightM: 20, Walls: [][2]geo.Point{{{X: 12, Y: 8}, {X: 12, Y: 12}}}}
	img := Snapshot(pose, sc)
	if b := img.Bounds(); b.Dx() != 640 || b.Dy() != 360 {
		t.Fatalf("size %v", b)
	}
	if got := img.RGBAAt(320, 2); got != sky {
		t.Fatalf("top centre is %v, want sky (12° tilt, 90° hfov sees above the horizon)", got)
	}
	// A floor point between grid lines, in front of the camera.
	q, _ := pose.WorldToImage(6.5, 10.5, 0)
	if got := img.RGBAAt(int(q.X), int(q.Y)); got != floorCol {
		t.Fatalf("floor pixel %v is %v", q, got)
	}
	m, _ := pose.WorldToImage(12, 8, 0)
	if !nearColour(img.RGBAAt(int(m.X), int(m.Y)), markCol) {
		t.Fatalf("wall-end marker missing at %v: %v", m, img.RGBAAt(int(m.X), int(m.Y)))
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil || buf.Len() == 0 {
		t.Fatalf("jpeg: %v", err)
	}
}

func nearColour(a, b color.RGBA) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a.R, b.R)+d(a.G, b.G)+d(a.B, b.B) < 30
}
