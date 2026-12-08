package main

import (
	"context"
	"math"
	"net/http"
	"sync"

	"campusvision/internal/fusion"
	"campusvision/internal/geo"
	"campusvision/internal/store"
)

// maxQualityCells bounds the quality grid: a finer floor grid falls back to 1 m. REQ-015-7
const maxQualityCells = 50000

// floorQuality is one floor's assessment with what it was computed from.
type floorQuality struct {
	version string
	floor   *store.Floor
	q       *fusion.Quality
}

// qualityCache keeps the assessment per floor until the camera configuration changes (a
// change of walls recomputes the FOVs, which changes it too). REQ-015-7
type qualityCache struct {
	mu sync.Mutex
	m  map[string]*floorQuality
}

// qualityGrid is the floor's analytics grid, or 1 m when that has too many cells. REQ-015-7
func qualityGrid(fl *store.Floor) geo.Grid {
	g := fl.Grid()
	if g.NX*g.NY > maxQualityCells && fl.CellM < 1 {
		g = geo.NewGrid(fl.OriginX, fl.OriginY, fl.WidthM, fl.HeightM, 1)
	}
	return g
}

// floorQuality assesses a floor's cameras (REQ-015-6), from the cache when nothing changed.
func (a *API) floorQuality(ctx context.Context, floorID string) (*floorQuality, error) {
	ver, err := a.st.CameraConfigVersion(ctx)
	if err != nil {
		return nil, err
	}
	a.quality.mu.Lock()
	fq := a.quality.m[floorID]
	a.quality.mu.Unlock()
	if fq != nil && fq.version == ver {
		return fq, nil
	}
	fl, err := a.st.GetFloor(ctx, floorID)
	if err != nil {
		return nil, err
	}
	walls, err := geo.WallsFromGeoJSON(fl.Walls)
	if err != nil {
		return nil, err
	}
	views := make([]fusion.CameraView, 0, len(fl.Cameras))
	for _, c := range fl.Cameras {
		views = append(views, fusion.CameraView{ID: c.ID, Pos: c.Position, FOV: c.FOVPolygons(), MaxRange: c.MaxRangeM,
			Walls: walls, H: c.Homography, ImageW: c.ImageW, ImageH: c.ImageH})
	}
	fq = &floorQuality{version: ver, floor: fl, q: fusion.Assess(qualityGrid(fl), views, a.detectorPx)}
	a.quality.mu.Lock()
	if a.quality.m == nil {
		a.quality.m = map[string]*floorQuality{}
	}
	a.quality.m[floorID] = fq
	a.quality.mu.Unlock()
	return fq, nil
}

type qualityResponse struct {
	FloorID         string   `json:"floor_id"`
	Grid            geo.Grid `json:"grid"`
	DetectorInputPx int      `json:"detector_input_px"`
	Thresholds      struct {
		GoodPx float64 `json:"good_px"`
		FairPx float64 `json:"fair_px"`
	} `json:"thresholds"`
	// Cells are the covered cells as [ix, iy, camera_id, person_px_detector, band].
	Cells  [][5]any        `json:"cells"`
	AreaM2 store.BandAreas `json:"area_m2"`
}

// getQuality is the detection-quality layer of a floor. REQ-015-7
func (a *API) getQuality(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.floorInScope(r, id); err != nil {
		respond(w, nil, err)
		return
	}
	fq, err := a.floorQuality(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	g := fq.q.Grid
	out := qualityResponse{FloorID: id, Grid: g, DetectorInputPx: fq.q.DetectorInputPx, Cells: [][5]any{}}
	out.Thresholds.GoodPx, out.Thresholds.FairPx = fusion.GoodPx, fusion.FairPx
	cellArea := g.Cell * g.Cell
	for iy := 0; iy < g.NY; iy++ {
		for ix := 0; ix < g.NX; ix++ {
			c := fq.q.Cells[g.Index(ix, iy)]
			if c.Owner < 0 {
				continue
			}
			// Rounded down, so the value shown never crosses into a better band than the one given.
			out.Cells = append(out.Cells, [5]any{ix, iy, fq.q.Cameras[c.Owner], math.Floor(float64(c.DetectorPx)*10) / 10, c.Band.String()})
			addBand(&out.AreaM2, c.Band, cellArea)
		}
	}
	roundAreas(&out.AreaM2)
	respond(w, out, nil)
}

func addBand(b *store.BandAreas, band fusion.Band, area float64) {
	switch band {
	case fusion.BandGood:
		b.Good += area
	case fusion.BandFair:
		b.Fair += area
	case fusion.BandPoor:
		b.Poor += area
	}
}

func roundAreas(b *store.BandAreas) {
	b.Good, b.Fair, b.Poor = math.Round(b.Good*10)/10, math.Round(b.Fair*10)/10, math.Round(b.Poor*10)/10
}

// addQuality adds the band areas (walkable floor and each zone) and each camera's suggested
// range to a coverage response. REQ-015-8
func (a *API) addQuality(ctx context.Context, cv *store.Coverage) error {
	fq, err := a.floorQuality(ctx, cv.FloorID)
	if err != nil {
		return err
	}
	g, q := fq.q.Grid, fq.q
	walk, _ := geo.ParseGeoJSON(fq.floor.Walkable)
	zones := map[string]geo.Polygon{}
	for _, z := range fq.floor.Zones {
		zones[z.ID] = z.Polygon()
	}
	floor := store.BandAreas{}
	perZone := make([]store.BandAreas, len(cv.Zones))
	far := make([]float64, len(q.Cameras))
	for i := range far {
		far[i] = -1
	}
	cellArea := g.Cell * g.Cell
	for iy := 0; iy < g.NY; iy++ {
		for ix := 0; ix < g.NX; ix++ {
			c := q.Cells[g.Index(ix, iy)]
			if c.Owner < 0 {
				continue
			}
			p := g.Center(ix, iy)
			if len(walk) == 0 || walk.Contains(p) {
				addBand(&floor, c.Band, cellArea)
			}
			for i, z := range cv.Zones {
				if zp := zones[z.ZoneID]; len(zp) >= 3 && zp.Contains(p) {
					addBand(&perZone[i], c.Band, cellArea)
				}
			}
			if c.Band != fusion.BandPoor {
				far[c.Owner] = math.Max(far[c.Owner], geo.Dist(p, fq.floor.Cameras[c.Owner].Position))
			}
		}
	}
	roundAreas(&floor)
	cv.QualityAreaM2 = &floor
	for i := range cv.Zones {
		roundAreas(&perZone[i])
		cv.Zones[i].QualityAreaM2 = &perZone[i]
	}
	cv.Cameras = make([]store.CameraRange, len(q.Cameras))
	for i, cam := range fq.floor.Cameras {
		cv.Cameras[i] = store.CameraRange{CameraID: cam.ID, MaxRangeM: cam.MaxRangeM}
		if far[i] >= 0 {
			s := math.Floor(far[i]*2) / 2
			cv.Cameras[i].SuggestedMaxRangeM = &s
		}
	}
	return nil
}
