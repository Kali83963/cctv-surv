// Package render draws synthetic camera snapshots for simulated cameras (SPEC-012 REQ-012-1,
// ADR-016 D2): what a camera with a given pose would see of an empty floor. Floor grid, zone
// tints and outlines, and walls drawn 2.5 m high give an installer recognisable points to
// calibrate against. Pure Go.
package render

import (
	"image"
	"image/color"
	"math"

	"campusvision/internal/geo"
)

// Scene is the floor content to draw. Coordinates are floor metres.
type Scene struct {
	Origin      geo.Point // floor bounds: Origin .. Origin + (WidthM, HeightM)
	WidthM      float64
	HeightM     float64
	Walls       [][2]geo.Point
	Zones       []geo.Polygon
	WallHeightM float64 // default 2.5
	GridM       float64 // default 1
}

var (
	sky      = color.RGBA{0x2b, 0x31, 0x3a, 0xff}
	outside  = color.RGBA{0x55, 0x58, 0x5c, 0xff}
	floorCol = color.RGBA{0xd8, 0xd4, 0xcc, 0xff}
	gridCol  = color.RGBA{0xa8, 0xa3, 0x99, 0xff}
	wallCol  = color.RGBA{0x1f, 0x1f, 0x1f, 0xff}
	markCol  = color.RGBA{0xc0, 0x26, 0x26, 0xff}
	zoneCols = []color.RGBA{ // tints blended into the floor, then outlines
		{0x25, 0x7d, 0xe0, 0xff}, {0x0a, 0xac, 0x23, 0xff}, {0xe0, 0x8a, 0x00, 0xff},
		{0x8e, 0x44, 0xad, 0xff}, {0x00, 0x96, 0x88, 0xff}, {0xd8, 0x1b, 0x60, 0xff},
	}
)

// Snapshot renders the scene as seen by pose, at pose.ImageW × pose.ImageH.
func Snapshot(pose geo.CameraPose, sc Scene) *image.RGBA {
	if sc.WallHeightM <= 0 {
		sc.WallHeightM = 2.5
	}
	if sc.GridM <= 0 {
		sc.GridM = 1
	}
	W, H := pose.ImageW, pose.ImageH
	img := image.NewRGBA(image.Rect(0, 0, W, H))
	toGround := pose.ImageToGround()
	_, _, w0 := toGround.Apply(float64(W)/2, float64(H)) // sign of w for ground pixels
	sign := math.Copysign(1, w0)
	minX, minY := sc.Origin.X, sc.Origin.Y
	maxX, maxY := minX+sc.WidthM, minY+sc.HeightM

	for v := 0; v < H; v++ {
		for u := 0; u < W; u++ {
			x, y, w := toGround.Apply(float64(u)+0.5, float64(v)+0.5)
			if w*sign <= 0 {
				img.SetRGBA(u, v, sky)
				continue
			}
			p := geo.Point{X: x / w, Y: y / w}
			if p.X < minX || p.Y < minY || p.X > maxX || p.Y > maxY {
				img.SetRGBA(u, v, outside)
				continue
			}
			c := floorCol
			for i, z := range sc.Zones {
				if z.Contains(p) {
					c = blend(c, zoneCols[i%len(zoneCols)], 0.18)
					break
				}
			}
			// Grid lines: as wide as one pixel's ground footprint, so far lines stay visible.
			fp := footprint(toGround, float64(u)+0.5, float64(v)+0.5, p)
			if nearLine(p.X, sc.GridM, fp) || nearLine(p.Y, sc.GridM, fp) {
				c = blend(c, gridCol, 0.8)
			}
			img.SetRGBA(u, v, c)
		}
	}
	for i, z := range sc.Zones {
		col := zoneCols[i%len(zoneCols)]
		for k := range z {
			a, b := z[k], z[(k+1)%len(z)]
			line3D(img, pose, a.X, a.Y, 0.02, b.X, b.Y, 0.02, col, 2)
		}
	}
	for _, wl := range sc.Walls {
		a, b := wl[0], wl[1]
		top := sc.WallHeightM
		line3D(img, pose, a.X, a.Y, 0, b.X, b.Y, 0, wallCol, 2)
		line3D(img, pose, a.X, a.Y, top, b.X, b.Y, top, wallCol, 1)
		line3D(img, pose, a.X, a.Y, 0, a.X, a.Y, top, wallCol, 1)
		line3D(img, pose, b.X, b.Y, 0, b.X, b.Y, top, wallCol, 1)
		marker(img, pose, a)
		marker(img, pose, b)
	}
	return img
}

// footprint estimates the floor distance covered by one pixel at (u, v).
func footprint(h geo.Homography, u, v float64, p geo.Point) float64 {
	q, ok := h.Project(u+1, v+1)
	if !ok {
		return 0.05
	}
	return math.Max(0.02, math.Min(0.5, geo.Dist(p, q)*0.7))
}

func nearLine(x, step, width float64) bool {
	r := math.Mod(math.Abs(x), step)
	return r < width/2 || step-r < width/2
}

func blend(a, b color.RGBA, t float64) color.RGBA {
	mix := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t + 0.5) }
	return color.RGBA{mix(a.R, b.R), mix(a.G, b.G), mix(a.B, b.B), 0xff}
}

// line3D draws a world segment, sampled in 3D so parts behind the camera are skipped.
func line3D(img *image.RGBA, pose geo.CameraPose, ax, ay, az, bx, by, bz float64, c color.RGBA, width int) {
	const n = 400
	var prev geo.Point
	havePrev := false
	for i := 0; i <= n; i++ {
		t := float64(i) / n
		p, ok := pose.WorldToImage(ax+(bx-ax)*t, ay+(by-ay)*t, az+(bz-az)*t)
		if !ok || math.Abs(p.X) > 1e5 || math.Abs(p.Y) > 1e5 {
			havePrev = false
			continue
		}
		if havePrev {
			line2D(img, prev, p, c, width)
		}
		prev, havePrev = p, true
	}
}

func line2D(img *image.RGBA, a, b geo.Point, c color.RGBA, width int) {
	steps := int(math.Ceil(math.Max(math.Abs(b.X-a.X), math.Abs(b.Y-a.Y))))
	if steps > 4*(img.Rect.Dx()+img.Rect.Dy()) {
		return // a degenerate, far-off segment
	}
	for i := 0; i <= steps; i++ {
		t := 0.0
		if steps > 0 {
			t = float64(i) / float64(steps)
		}
		x, y := int(a.X+(b.X-a.X)*t), int(a.Y+(b.Y-a.Y)*t)
		for dy := 0; dy < width; dy++ {
			for dx := 0; dx < width; dx++ {
				if (image.Point{X: x + dx, Y: y + dy}).In(img.Rect) {
					img.SetRGBA(x+dx, y+dy, c)
				}
			}
		}
	}
}

// marker draws a small cross at a wall end on the floor: an easy point to click.
func marker(img *image.RGBA, pose geo.CameraPose, p geo.Point) {
	q, ok := pose.WorldToImage(p.X, p.Y, 0)
	if !ok || !(image.Point{X: int(q.X), Y: int(q.Y)}).In(img.Rect) {
		return
	}
	line2D(img, geo.Point{X: q.X - 6, Y: q.Y}, geo.Point{X: q.X + 6, Y: q.Y}, markCol, 2)
	line2D(img, geo.Point{X: q.X, Y: q.Y - 6}, geo.Point{X: q.X, Y: q.Y + 6}, markCol, 2)
}
