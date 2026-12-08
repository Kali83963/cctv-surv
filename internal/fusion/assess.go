package fusion

import (
	"math"

	"campusvision/internal/geo"
)

// DefaultDetectorInputPx is the detector's input size (the model input of SPEC-010). REQ-015-10
const DefaultDetectorInputPx = 640

// Band thresholds: a person's height in pixels at the detector's input (SPEC-015 D4).
const (
	GoodPx = 64.0
	FairPx = 32.0
)

// Band is the detection quality of a cell (SPEC-015 D4).
type Band uint8

const (
	BandNone Band = iota // no camera sees the cell
	BandPoor
	BandFair
	BandGood
)

func (b Band) String() string {
	switch b {
	case BandGood:
		return "good"
	case BandFair:
		return "fair"
	case BandPoor:
		return "poor"
	}
	return "none"
}

// BandOf classifies a person height at the detector's input. REQ-015-6
func BandOf(detectorPx float64) Band {
	switch {
	case detectorPx >= GoodPx:
		return BandGood
	case detectorPx >= FairPx:
		return BandFair
	}
	return BandPoor
}

// tieRatio: cameras within 10% of the best are a tie, which the nearer one wins (SPEC-015 D5).
const tieRatio = 0.9

// CellQuality is one cell's owner and image detail. Owner is an index into Quality.Cameras,
// -1 when no camera sees the cell.
type CellQuality struct {
	Owner      int16
	StreamPx   float32 // a person's height in the owner's stream, pixels
	DetectorPx float32 // the same at the detector's input
	Band       Band
}

// Quality is the per-cell assessment of a floor's cameras. REQ-015-6
type Quality struct {
	Grid            geo.Grid
	DetectorInputPx int
	Cameras         []string
	Cells           []CellQuality // grid.Index order
}

// Assess finds, for each cell centre, the camera that shows a person there tallest at the
// detector's input (within 10%: the nearer camera), and that height and band. Cameras without
// an image size or a usable H show nobody (0 px) and win only ties. detectorInputPx ≤ 0 means
// the default. REQ-015-6, SPEC-015 D5
func Assess(grid geo.Grid, cams []CameraView, detectorInputPx int) *Quality {
	if detectorInputPx <= 0 {
		detectorInputPx = DefaultDetectorInputPx
	}
	q := &Quality{Grid: grid, DetectorInputPx: detectorInputPx, Cells: make([]CellQuality, grid.NX*grid.NY)}
	type prepared struct {
		view   CameraView
		walls  []geo.Segment
		scaler geo.Scaler
		ok     bool
		toDet  float64 // stream px → detector px
	}
	ps := make([]prepared, len(cams))
	for i, c := range cams {
		q.Cameras = append(q.Cameras, c.ID)
		ps[i].view = c
		if c.ImageW > 0 && c.ImageH > 0 {
			ps[i].scaler, ps[i].ok = geo.NewScaler(c.H, c.ImageW, c.ImageH)
			ps[i].toDet = float64(detectorInputPx) / float64(max(c.ImageW, c.ImageH))
		}
	}
	type cand struct {
		i          int
		stream, px float64
		d          float64
	}
	cs := make([]cand, 0, len(cams))
	for iy := 0; iy < grid.NY; iy++ {
		for ix := 0; ix < grid.NX; ix++ {
			p := grid.Center(ix, iy)
			cs = cs[:0]
			best := 0.0
			for i := range ps {
				if !ps[i].view.covers(p) {
					continue
				}
				c := cand{i: i, d: geo.Dist(p, ps[i].view.Pos)}
				if ps[i].ok {
					if h, ok := ps[i].scaler.PersonHeightPx(p); ok {
						c.stream, c.px = h, h*ps[i].toDet
					}
				}
				best = math.Max(best, c.px)
				cs = append(cs, c)
			}
			cell := CellQuality{Owner: -1}
			win := -1
			for k, c := range cs {
				if c.px < tieRatio*best {
					continue
				}
				if win < 0 || c.d < cs[win].d {
					win = k
				}
			}
			if win >= 0 {
				c := cs[win]
				cell = CellQuality{Owner: int16(c.i), StreamPx: float32(c.stream), DetectorPx: float32(c.px), Band: BandOf(c.px)}
			}
			q.Cells[grid.Index(ix, iy)] = cell
		}
	}
	return q
}

// Ownership returns the ownership mask the assessment implies. REQ-015-6
func (q *Quality) Ownership() *Ownership {
	o := &Ownership{grid: q.Grid, owner: make([]int16, len(q.Cells)), cams: q.Cameras}
	for i, c := range q.Cells {
		o.owner[i] = c.Owner
	}
	return o
}
