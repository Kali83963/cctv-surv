package geo

import (
	"math"
	"testing"
)

// REQ-015-5: the estimate is within 25% of a 1.7 m person's exact image height wherever the
// camera looks down at 45° or less: H from a pose recovers the camera, so it is near exact.
func TestGroundScaleMatchesPose(t *testing.T) {
	poses := []CameraPose{
		{X: 30, Y: 1, HeightM: 3.5, YawDeg: 90, TiltDeg: 25, HFOVDeg: 90, ImageW: 1280, ImageH: 720},
		{X: 1, Y: 39, HeightM: 4, YawDeg: -45, TiltDeg: 20, HFOVDeg: 70, ImageW: 1920, ImageH: 1080},
		{X: 0, Y: 0, HeightM: 6, YawDeg: 45, TiltDeg: 35, HFOVDeg: 40, ImageW: 1280, ImageH: 720},
		{X: 59, Y: 13, HeightM: 4, YawDeg: 180, TiltDeg: 15, HFOVDeg: 100, ImageW: 1280, ImageH: 720},
	}
	worst, n := checkPersonHeights(t, poses, func(p CameraPose) Homography { return p.ImageToGround() }, 0.25)
	if n < 300 {
		t.Fatalf("only %d points checked", n)
	}
	if worst > 0.01 {
		t.Errorf("worst relative error %.2f%% for exact H, want < 1%%", worst*100)
	}
	t.Logf("%d points, worst relative error %.2f%%", n, worst*100)
}

// REQ-015-5: a calibration fitted from noisy clicks (±2 px) still meets the 25% bound.
func TestGroundScaleNoisyCalibration(t *testing.T) {
	poses := []CameraPose{
		{X: 30, Y: 1, HeightM: 3.5, YawDeg: 90, TiltDeg: 25, HFOVDeg: 90, ImageW: 1280, ImageH: 720},
		{X: 1, Y: 39, HeightM: 4, YawDeg: -45, TiltDeg: 20, HFOVDeg: 70, ImageW: 1920, ImageH: 1080},
	}
	fit := func(p CameraPose) Homography {
		var pairs []Correspondence
		noise := [][2]float64{{2, -2}, {-2, 1}, {1, 2}, {-1, -2}, {2, 1}, {-2, -1}}
		i := 0
		for _, fx := range []float64{0.1, 0.5, 0.9} {
			for _, fy := range []float64{0.55, 0.95} {
				px := Point{fx * float64(p.ImageW), fy * float64(p.ImageH)}
				w, _ := p.ImageToGround().Project(px.X, px.Y)
				pairs = append(pairs, Correspondence{Image: Point{px.X + noise[i][0], px.Y + noise[i][1]}, World: w})
				i++
			}
		}
		h, err := FitHomography(pairs)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	worst, n := checkPersonHeights(t, poses, fit, 0.25)
	t.Logf("%d points, worst relative error %.1f%%", n, worst*100)
}

// checkPersonHeights compares the estimate with the exact projection of a 1.7 m person at every
// grid point in view with a depression angle ≤ 45°, failing above tol.
func checkPersonHeights(t *testing.T, poses []CameraPose, hOf func(CameraPose) Homography, tol float64) (worst float64, n int) {
	t.Helper()
	for _, pose := range poses {
		sc, ok := NewScaler(hOf(pose), pose.ImageW, pose.ImageH)
		if !ok {
			t.Fatal("scaler")
		}
		if !sc.Posed() {
			t.Errorf("pose %v: camera not recovered from H", pose)
		}
		for x := -40.0; x <= 70; x += 1.5 {
			for y := -40.0; y <= 80; y += 1.5 {
				d := math.Hypot(x-pose.X, y-pose.Y)
				if d < 0.5 || math.Atan2(pose.HeightM, d) > math.Pi/4 {
					continue
				}
				foot, ok1 := pose.WorldToImage(x, y, 0)
				head, ok2 := pose.WorldToImage(x, y, PersonHeightM)
				if !ok1 || !ok2 || foot.X < 0 || foot.Y < 0 || foot.X >= float64(pose.ImageW) || foot.Y >= float64(pose.ImageH) {
					continue
				}
				exact := math.Hypot(foot.X-head.X, foot.Y-head.Y)
				est, ok := sc.PersonHeightPx(Point{x, y})
				if !ok {
					t.Fatalf("%v: in view but not in front", Point{x, y})
				}
				rel := math.Abs(est-exact) / exact
				worst = math.Max(worst, rel)
				n++
				if rel > tol {
					t.Errorf("pose %v at (%.1f, %.1f): estimate %.1f px, exact %.1f px", pose, x, y, est, exact)
				}
			}
		}
	}
	return worst, n
}

// REQ-015-5: points behind the camera have no scale.
func TestGroundScaleBehindCamera(t *testing.T) {
	pose := CameraPose{X: 10, Y: 10, HeightM: 4, YawDeg: 0, TiltDeg: 20, HFOVDeg: 90, ImageW: 1280, ImageH: 720}
	sc, _ := NewScaler(pose.ImageToGround(), pose.ImageW, pose.ImageH)
	front, _, ok := sc.At(Point{20, 10})
	if !ok || front <= 0 {
		t.Fatalf("front: %v %v", front, ok)
	}
	if _, _, ok := sc.At(Point{0, 10}); ok {
		t.Fatal("point behind the camera has a scale")
	}
	// Farther is smaller.
	far, _, _ := sc.At(Point{40, 10})
	if far >= front {
		t.Fatalf("scale at 30 m %.1f ≥ at 10 m %.1f", far, front)
	}
}
