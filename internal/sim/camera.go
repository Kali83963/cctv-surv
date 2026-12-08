package sim

import (
	"math"
	"math/rand"
	"time"

	"campusvision/internal/geo"
	"campusvision/internal/track"
)

// Noise models detector imperfections.
type Noise struct {
	MissRate     float64 // probability a visible person is not detected
	LowConfRate  float64 // probability a detection gets low confidence (occlusion)
	JitterFrac   float64 // box jitter as a fraction of box height
	FalsePosRate float64 // expected false positives per frame
	MinHeightPx  float64 // people smaller than this are not detected
}

// DefaultNoise is a realistic mid-quality detector.
func DefaultNoise() Noise {
	return Noise{MissRate: 0.05, LowConfRate: 0.15, JitterFrac: 0.03, FalsePosRate: 0.3, MinHeightPx: 20}
}

// PersonHeightM is the simulated person height.
const PersonHeightM = 1.7

// Camera renders detections of a World from a camera pose. It implements pipeline.Detector.
type Camera struct {
	Pose  geo.CameraPose
	Noise Noise
	World *World
	Walls []geo.Segment // a person behind a wall is not seen (REQ-015-4)
	rng   *rand.Rand
}

// NewCamera creates a simulated camera bound to a world.
func NewCamera(pose geo.CameraPose, w *World, noise Noise, seed int64) *Camera {
	return &Camera{Pose: pose, Noise: noise, World: w, rng: rand.New(rand.NewSource(seed))}
}

// VisibleBox returns the pixel box of a person standing at p, or ok=false if not visible: behind
// the camera, feet out of frame, too small, or hidden by a wall (REQ-015-4).
func (c *Camera) VisibleBox(p geo.Point) (track.Box, bool) {
	if geo.Blocked(c.Pose.Position(), p, c.Walls) {
		return track.Box{}, false
	}
	foot, ok1 := c.Pose.WorldToImage(p.X, p.Y, 0)
	head, ok2 := c.Pose.WorldToImage(p.X, p.Y, PersonHeightM)
	if !ok1 || !ok2 {
		return track.Box{}, false
	}
	W, H := float64(c.Pose.ImageW), float64(c.Pose.ImageH)
	if foot.X < 0 || foot.X >= W || foot.Y < 0 || foot.Y >= H {
		return track.Box{}, false // feet must be in frame
	}
	h := foot.Y - head.Y
	if h < c.Noise.MinHeightPx {
		return track.Box{}, false
	}
	w := 0.41 * h
	return track.Box{X1: foot.X - w/2, Y1: math.Max(0, head.Y), X2: foot.X + w/2, Y2: foot.Y}, true
}

// Detect renders the detections for the world's current state. REQ-004-1, REQ-004-2
func (c *Camera) Detect(_ time.Time) ([]track.Detection, error) {
	var out []track.Detection
	for _, a := range c.World.agents {
		b, ok := c.VisibleBox(a.Pos)
		if !ok || c.rng.Float64() < c.Noise.MissRate {
			continue
		}
		j := c.Noise.JitterFrac * (b.Y2 - b.Y1)
		dx, dy := c.rng.NormFloat64()*j, c.rng.NormFloat64()*j
		b = track.Box{X1: b.X1 + dx, Y1: b.Y1 + dy, X2: b.X2 + dx, Y2: b.Y2 + dy}
		conf := 0.55 + 0.4*c.rng.Float64()
		if c.rng.Float64() < c.Noise.LowConfRate {
			conf = 0.15 + 0.3*c.rng.Float64()
		}
		out = append(out, track.Detection{Box: b, Conf: conf})
	}
	// Poisson-ish false positives.
	for fp := c.Noise.FalsePosRate; fp > 0; fp-- {
		if c.rng.Float64() >= fp {
			break
		}
		x, y := c.rng.Float64()*float64(c.Pose.ImageW), float64(c.Pose.ImageH)*(0.4+0.6*c.rng.Float64())
		h := 30 + c.rng.Float64()*120
		out = append(out, track.Detection{Box: track.Box{X1: x, Y1: y - h, X2: x + 0.4*h, Y2: y}, Conf: 0.2 + 0.4*c.rng.Float64()})
	}
	return out, nil
}
