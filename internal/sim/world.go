// Package sim simulates people moving through a floor and the detections a camera would
// produce of them (ADR-004, REQ-004-2). It stands in for real cameras and a real detector
// so that everything downstream can run and be tested without a GPU.
package sim

import (
	"math"
	"math/rand"
	"time"

	"campusvision/internal/geo"
)

// ZoneProfile describes how attractive a zone is and how long people stay.
type ZoneProfile struct {
	Name      string
	Kind      string // entrance | corridor | hall | cafeteria | study | other
	Poly      geo.Polygon
	Weight    float64 // base attractiveness
	PeakHour  float64 // 0 = no peak
	MeanDwell float64 // seconds
}

// ProfileForKind returns default behaviour for a zone kind.
func ProfileForKind(name, kind string, poly geo.Polygon, capacity int) ZoneProfile {
	z := ZoneProfile{Name: name, Kind: kind, Poly: poly, Weight: math.Max(1, float64(capacity)/10), MeanDwell: 300}
	switch kind {
	case "entrance", "corridor":
		z.Weight, z.MeanDwell = z.Weight*0.3, 8
	case "hall":
		z.MeanDwell = 900
	case "cafeteria":
		z.PeakHour, z.MeanDwell = 12.75, 600
	case "study":
		z.PeakHour, z.MeanDwell = 15, 1500
	}
	return z
}

func bell(x, mu, sigma float64) float64 { return math.Exp(-0.5 * math.Pow((x-mu)/sigma, 2)) }

func (z ZoneProfile) weightAt(hour float64) float64 {
	if z.PeakHour == 0 {
		return z.Weight
	}
	return z.Weight * (1 + 4*bell(hour, z.PeakHour, 1.25))
}

// TargetPopulation is the daily occupancy curve (people on the floor) before scaling.
func TargetPopulation(hour float64) float64 {
	return 15 + 45*bell(hour, 10, 1.5) + 70*bell(hour, 12.75, 1.2) + 50*bell(hour, 15.5, 1.8)
}

type agentState int

const (
	walking agentState = iota
	dwelling
)

// Agent is one simulated person.
type Agent struct {
	ID      int
	Pos     geo.Point
	target  geo.Point
	speed   float64
	state   agentState
	dwell   float64
	exiting bool
}

// World holds the agents for one floor.
type World struct {
	rng       *rand.Rand
	zones     []ZoneProfile
	entrances []geo.Point
	agents    []*Agent
	nextID    int
	scale     float64
	started   bool
}

// NewWorld creates a world. Entrances are spawn/exit points; scale multiplies the population curve.
func NewWorld(seed int64, zones []ZoneProfile, entrances []geo.Point, scale float64) *World {
	if len(entrances) == 0 && len(zones) > 0 {
		entrances = []geo.Point{zones[0].Poly.Centroid()}
	}
	return &World{rng: rand.New(rand.NewSource(seed)), zones: zones, entrances: entrances, scale: scale}
}

// Agents returns current positions.
func (w *World) Agents() []Agent {
	out := make([]Agent, len(w.agents))
	for i, a := range w.agents {
		out[i] = *a
	}
	return out
}

// Target returns the desired population at t.
func (w *World) Target(t time.Time) int {
	h := float64(t.Hour()) + float64(t.Minute())/60
	return int(math.Round(TargetPopulation(h) * w.scale))
}

func (w *World) randomPointIn(p geo.Polygon) geo.Point {
	min, max := p.Bounds()
	for i := 0; i < 50; i++ {
		q := geo.Point{X: min.X + w.rng.Float64()*(max.X-min.X), Y: min.Y + w.rng.Float64()*(max.Y-min.Y)}
		if p.Contains(q) {
			return q
		}
	}
	return p.Centroid()
}

func (w *World) pickZone(hour float64) ZoneProfile {
	total := 0.0
	for _, z := range w.zones {
		total += z.weightAt(hour)
	}
	r := w.rng.Float64() * total
	for _, z := range w.zones {
		r -= z.weightAt(hour)
		if r <= 0 {
			return z
		}
	}
	return w.zones[len(w.zones)-1]
}

func (w *World) newAgent(at geo.Point) *Agent {
	w.nextID++
	return &Agent{ID: w.nextID, Pos: at, speed: 1.0 + w.rng.Float64()*0.6}
}

func (w *World) sendTo(a *Agent, hour float64) {
	z := w.pickZone(hour)
	a.target = w.randomPointIn(z.Poly)
	a.state = walking
	a.dwell = w.rng.ExpFloat64() * z.MeanDwell
}

// Step advances the simulation by dt seconds at simulated time t.
func (w *World) Step(t time.Time, dt float64) {
	if len(w.zones) == 0 {
		return
	}
	hour := float64(t.Hour()) + float64(t.Minute())/60
	target := w.Target(t)

	// Warm start: place the target population already inside zones.
	if !w.started {
		w.started = true
		for i := 0; i < target; i++ {
			z := w.pickZone(hour)
			a := w.newAgent(w.randomPointIn(z.Poly))
			a.target = a.Pos
			a.state, a.dwell = dwelling, w.rng.ExpFloat64()*z.MeanDwell
			w.agents = append(w.agents, a)
		}
	}

	// Arrivals: roughly 1 person / 2 s per missing 10% of target.
	if deficit := target - len(w.agents); deficit > 0 {
		rate := 0.5 * math.Max(1, float64(deficit)/math.Max(1, float64(target)/10))
		if w.rng.Float64() < rate*dt {
			a := w.newAgent(w.entrances[w.rng.Intn(len(w.entrances))])
			w.sendTo(a, hour)
			w.agents = append(w.agents, a)
		}
	}
	over := len(w.agents) > target

	kept := w.agents[:0]
	for _, a := range w.agents {
		switch a.state {
		case walking:
			d := geo.Dist(a.Pos, a.target)
			step := a.speed * dt
			if d <= step {
				a.Pos = a.target
				if a.exiting {
					continue // left the floor
				}
				a.state = dwelling
			} else {
				a.Pos.X += (a.target.X - a.Pos.X) / d * step
				a.Pos.Y += (a.target.Y - a.Pos.Y) / d * step
			}
		case dwelling:
			// Small fidgeting around the dwell spot (anchored, so it never drifts away).
			a.Pos.X = a.target.X + w.rng.NormFloat64()*0.03
			a.Pos.Y = a.target.Y + w.rng.NormFloat64()*0.03
			a.dwell -= dt
			if a.dwell <= 0 {
				if over || w.rng.Float64() < 0.25 {
					a.exiting = true
					a.target = w.entrances[w.rng.Intn(len(w.entrances))]
					a.state = walking
				} else {
					w.sendTo(a, hour)
				}
			}
		}
		kept = append(kept, a)
	}
	w.agents = kept
}
