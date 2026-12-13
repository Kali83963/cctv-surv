// Package seed defines the declarative site description format (deploy/seed/*.json)
// used by tools/seed and by tests as the single source of the demo campus (REQ-001-6).
package seed

import (
	"encoding/json"
	"fmt"
	"os"

	"campusvision/internal/geo"
	"campusvision/internal/store"
)

// File is a full site description.
type File struct {
	// Tenant owns the site (SPEC-017 REQ-017-10). A file without one belongs to DefaultTenant.
	Tenant    *Tenant    `json:"tenant,omitempty"`
	Site      Site       `json:"site"`
	Buildings []Building `json:"buildings"`
}

// Tenant names the organisation a seed file belongs to.
type Tenant struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
}

// DefaultTenant owns seed files that name none: the demo campus (migration 0010).
var DefaultTenant = Tenant{ID: "demo", Name: "Demo campus", Timezone: "UTC"}

// Site is a campus.
type Site struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Timezone string `json:"timezone"`
}

// Building groups floors.
type Building struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Floors []Floor `json:"floors"`
}

// Floor is one level with its own metric frame.
type Floor struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Level   int             `json:"level"`
	OriginX float64         `json:"origin_x"`
	OriginY float64         `json:"origin_y"`
	WidthM  float64         `json:"width_m"`
	HeightM float64         `json:"height_m"`
	CellM   float64         `json:"cell_m"`
	Walls   [][2][2]float64 `json:"walls"`
	Zones   []Zone          `json:"zones"`
	Cameras []Camera        `json:"cameras"`
}

// Segments returns the floor's walls as segments (SPEC-015).
func (f Floor) Segments() []geo.Segment {
	out := make([]geo.Segment, len(f.Walls))
	for i, w := range f.Walls {
		out[i] = geo.Segment{A: geo.Point{X: w[0][0], Y: w[0][1]}, B: geo.Point{X: w[1][0], Y: w[1][1]}}
	}
	return out
}

// Zone is a named area with a capacity.
type Zone struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	Capacity int          `json:"capacity"`
	Polygon  [][2]float64 `json:"polygon"`
}

// Camera is a camera placement. Pose drives both the homography and the simulator.
type Camera struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Vendor       string         `json:"vendor"`
	Model        string         `json:"model"`
	StreamURL    string         `json:"stream_url"`
	MaxRangeM    float64        `json:"max_range_m"`
	AnalyticsFPS float64        `json:"analytics_fps"`
	Simulated    bool           `json:"simulated"`
	Pose         geo.CameraPose `json:"pose"`
}

// Load reads and validates a seed file.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("seed %s: %w", path, err)
	}
	if f.Site.ID == "" {
		return nil, fmt.Errorf("seed %s: site.id required", path)
	}
	if f.Tenant == nil {
		t := DefaultTenant
		f.Tenant = &t
	}
	if !store.TenantIDPattern.MatchString(f.Tenant.ID) || f.Tenant.Name == "" {
		return nil, fmt.Errorf("seed %s: tenant needs an id matching %s and a name", path, store.TenantIDPattern)
	}
	return &f, nil
}

// Poly converts the zone polygon.
func (z Zone) Poly() geo.Polygon {
	p := make(geo.Polygon, len(z.Polygon))
	for i, c := range z.Polygon {
		p[i] = geo.Point{X: c[0], Y: c[1]}
	}
	return p
}

// Grid returns the floor's analytics grid.
func (f Floor) Grid() geo.Grid {
	cell := f.CellM
	if cell <= 0 {
		cell = 0.5
	}
	return geo.NewGrid(f.OriginX, f.OriginY, f.WidthM, f.HeightM, cell)
}
