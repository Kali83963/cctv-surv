package mapsvc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"campusvision/internal/floorplan"
	"campusvision/internal/geo"
	"campusvision/internal/store"
)

// FloorStore is the persistence of sites, buildings, floors and plans; *store.Store implements it.
type FloorStore interface {
	SiteExists(ctx context.Context, id string) (bool, error)
	UpsertSite(ctx context.Context, id, name, tz string) error
	BuildingSite(ctx context.Context, id string) (string, error)
	UpsertBuilding(ctx context.Context, id, siteID, name string) error
	FloorMetaOf(ctx context.Context, id string) (*store.FloorMeta, error)
	SaveFloorMeta(ctx context.Context, f store.FloorMeta) error
	FloorDataRange(ctx context.Context, floorID string) (*time.Time, *time.Time, error)
	GetGeometry(ctx context.Context, floorID string) (*store.Geometry, error)
	SaveGeometry(ctx context.Context, floorID string, version int, walls []floorplan.Wall, zones []floorplan.Zone) (int, store.GeometryChange, error)
	SavePlan(ctx context.Context, floorID string, img floorplan.Image, by string) (*store.PlanMeta, error)
	GetPlanMeta(ctx context.Context, floorID string) (*store.PlanMeta, error)
	SetPlanGeoref(ctx context.Context, floorID string, f floorplan.Fit, points []floorplan.ControlPoint) error
	ListCameras(ctx context.Context, floorID string) ([]store.Camera, error)
}

// Floors manages sites, buildings, floors, plans and floor geometry (SPEC-016).
type Floors struct {
	st   FloorStore
	cams *Service // recomputes FOVs after a geometry change (REQ-015-3)
}

// NewFloors creates the floor service.
func NewFloors(st FloorStore, cams *Service) *Floors { return &Floors{st: st, cams: cams} }

// Limits of a floor's geometry. REQ-016-6
const (
	MaxZones          = 500
	MaxZoneVertices   = 1000
	MaxTotalVertices  = 20000
	MaxCapacity       = 100000
	BoundsToleranceM  = 0.5
	MinZoneAreaM2     = 1.0
	MaxFloorSideM     = 2000
	MaxGridCells      = 4_000_000
	MinCellM, MaxCell = 0.1, 5.0
)

// ZoneKinds are the kinds a zone may have. REQ-016-6
var ZoneKinds = []string{"entrance", "corridor", "hall", "cafeteria", "study", "office", "other"}

// placeID is the id pattern of sites, buildings, floors and zones. REQ-016-1
var placeID = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// Problem is one validation failure, pointing at the item it concerns. REQ-016-6
type Problem struct {
	Item    string `json:"item"` // "wall", "zone", "grid", "floor"
	Index   int    `json:"index"`
	Message string `json:"message"`
}

// ValidationError lists every problem with a request (HTTP 400).
type ValidationError struct{ Problems []Problem }

func (e *ValidationError) Error() string {
	if len(e.Problems) == 0 {
		return ErrInvalid.Error()
	}
	p := e.Problems[0]
	more := ""
	if n := len(e.Problems) - 1; n > 0 {
		more = fmt.Sprintf(" (and %d more)", n)
	}
	return fmt.Sprintf("%s: %s %d: %s%s", ErrInvalid, p.Item, p.Index, p.Message, more)
}

func (e *ValidationError) Unwrap() error { return ErrInvalid }

func validName(s string) bool { return strings.TrimSpace(s) != "" && len(s) <= 200 }

// UpsertSite creates or renames a site. REQ-016-1
func (f *Floors) UpsertSite(ctx context.Context, id, name, tz string) error {
	if !placeID.MatchString(id) {
		return invalid("site id must match %s", placeID)
	}
	if !validName(name) {
		return invalid("name is required (at most 200 characters)")
	}
	if tz == "" {
		tz = "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return invalid("unknown time zone %q", tz)
	}
	return f.st.UpsertSite(ctx, id, name, tz)
}

// UpsertBuilding creates or renames a building; it cannot move to another site. REQ-016-1
func (f *Floors) UpsertBuilding(ctx context.Context, id, siteID, name string) error {
	if !placeID.MatchString(id) {
		return invalid("building id must match %s", placeID)
	}
	if !validName(name) {
		return invalid("name is required (at most 200 characters)")
	}
	ok, err := f.st.SiteExists(ctx, siteID)
	if err != nil {
		return err
	}
	if !ok {
		return invalid("unknown site %q", siteID)
	}
	cur, err := f.st.BuildingSite(ctx, id)
	switch {
	case err == nil && cur != siteID:
		return fmt.Errorf("%w: building %s belongs to site %s and cannot move", ErrConflict, id, cur)
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return err
	}
	return f.st.UpsertBuilding(ctx, id, siteID, name)
}

// ValidateGrid checks a floor's grid. REQ-016-1
func ValidateGrid(g store.GridSpec) []Problem {
	var ps []Problem
	bad := func(msg string, a ...any) { ps = append(ps, Problem{Item: "grid", Message: fmt.Sprintf(msg, a...)}) }
	for _, v := range []float64{g.OriginX, g.OriginY, g.WidthM, g.HeightM, g.CellM} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			bad("not a finite number")
			return ps
		}
	}
	if g.WidthM <= 0 || g.HeightM <= 0 || g.WidthM > MaxFloorSideM || g.HeightM > MaxFloorSideM {
		bad("width_m and height_m must be in (0, %d]", MaxFloorSideM)
	}
	if g.CellM < MinCellM || g.CellM > MaxCell {
		bad("cell_m must be in [%g, %g]", MinCellM, MaxCell)
	} else if n := math.Ceil(g.WidthM/g.CellM) * math.Ceil(g.HeightM/g.CellM); n > MaxGridCells {
		bad("the grid has %.0f cells, the limit is %d: use larger cells", n, MaxGridCells)
	}
	return ps
}

// UpsertFloor creates a floor or changes its name, level or grid. A floor cannot move to another
// building, and its grid is fixed once it has analytics data. REQ-016-1, REQ-016-7
func (f *Floors) UpsertFloor(ctx context.Context, m store.FloorMeta) error {
	if !placeID.MatchString(m.ID) {
		return invalid("floor id must match %s", placeID)
	}
	if !validName(m.Name) {
		return invalid("name is required (at most 200 characters)")
	}
	if ps := ValidateGrid(m.Grid); len(ps) > 0 {
		return &ValidationError{Problems: ps}
	}
	if _, err := f.st.BuildingSite(ctx, m.BuildingID); errors.Is(err, store.ErrNotFound) {
		return invalid("unknown building %q", m.BuildingID)
	} else if err != nil {
		return err
	}
	cur, err := f.st.FloorMetaOf(ctx, m.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	case cur.BuildingID != m.BuildingID:
		return fmt.Errorf("%w: floor %s belongs to building %s and cannot move", ErrConflict, m.ID, cur.BuildingID)
	case cur.Grid != m.Grid:
		oldest, newest, err := f.st.FloorDataRange(ctx, m.ID)
		if err != nil {
			return err
		}
		if oldest != nil {
			return fmt.Errorf("%w: the floor has analytics data from %s to %s on its grid, which therefore cannot change (fit the plan into it instead)",
				ErrConflict, oldest.UTC().Format(time.RFC3339), newest.UTC().Format(time.RFC3339))
		}
	}
	return f.st.SaveFloorMeta(ctx, m)
}

// GeometryInput is what PUT /v1/floors/{id}/geometry takes. REQ-016-6
type GeometryInput struct {
	Version int              `json:"version"`
	Walls   []floorplan.Wall `json:"walls"`
	Zones   []floorplan.Zone `json:"zones"`
}

// ValidateGeometry reports every problem with walls and zones against a floor's grid. REQ-016-6
func ValidateGeometry(in GeometryInput, g store.GridSpec) []Problem {
	var ps []Problem
	add := func(item string, i int, msg string, a ...any) {
		ps = append(ps, Problem{Item: item, Index: i, Message: fmt.Sprintf(msg, a...)})
	}
	tol := BoundsToleranceM
	inside := func(x, y float64) bool {
		return x >= g.OriginX-tol && y >= g.OriginY-tol && x <= g.OriginX+g.WidthM+tol && y <= g.OriginY+g.HeightM+tol
	}
	if len(in.Walls) > floorplan.MaxWalls {
		add("floor", 0, "%d walls, the limit is %d", len(in.Walls), floorplan.MaxWalls)
	}
	if len(in.Zones) > MaxZones {
		add("floor", 0, "%d zones, the limit is %d", len(in.Zones), MaxZones)
	}
	if len(ps) > 0 {
		return ps
	}
	for i, w := range in.Walls {
		if !finite(w[:]...) {
			add("wall", i, "not a finite number")
			continue
		}
		if math.Hypot(w[2]-w[0], w[3]-w[1]) < 0.01 {
			add("wall", i, "shorter than 1 cm")
		}
		if !inside(w[0], w[1]) || !inside(w[2], w[3]) {
			add("wall", i, "outside the floor (%g × %g m from %g, %g)", g.WidthM, g.HeightM, g.OriginX, g.OriginY)
		}
	}
	seen := map[string]int{}
	total := 0
	for i, z := range in.Zones {
		if !placeID.MatchString(z.ID) {
			add("zone", i, "id must match %s", placeID)
		} else if j, dup := seen[z.ID]; dup {
			add("zone", i, "id %q is also zone %d", z.ID, j)
		} else {
			seen[z.ID] = i
		}
		if !validName(z.Name) {
			add("zone", i, "name is required (at most 200 characters)")
		}
		if !contains(ZoneKinds, z.Kind) {
			add("zone", i, "kind must be one of %s", strings.Join(ZoneKinds, ", "))
		}
		if z.Capacity < 0 || z.Capacity > MaxCapacity {
			add("zone", i, "capacity must be in [0, %d]", MaxCapacity)
		}
		n := len(z.Polygon)
		total += n
		if n < 3 || n > MaxZoneVertices {
			add("zone", i, "needs 3 to %d vertices, has %d", MaxZoneVertices, n)
			continue
		}
		ok := true
		for _, v := range z.Polygon {
			if !finite(v[0], v[1]) {
				ok = false
			} else if !inside(v[0], v[1]) {
				add("zone", i, "outside the floor (%g × %g m from %g, %g)", g.WidthM, g.HeightM, g.OriginX, g.OriginY)
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		p := make(geo.Polygon, n)
		for k, v := range z.Polygon {
			p[k] = geo.Point{X: v[0], Y: v[1]}
		}
		if p.Area() < MinZoneAreaM2 {
			add("zone", i, "area under %g m²", MinZoneAreaM2)
		} else if k, ok := selfIntersection(p); ok {
			add("zone", i, "edges cross (at vertex %d): the outline must not intersect itself", k)
		}
	}
	if total > MaxTotalVertices {
		add("floor", 0, "%d zone vertices in all, the limit is %d", total, MaxTotalVertices)
	}
	return ps
}

func finite(v ...float64) bool {
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return false
		}
	}
	return true
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// selfIntersection returns the first edge of p that crosses a non-adjacent edge.
func selfIntersection(p geo.Polygon) (int, bool) {
	n := len(p)
	for i := 0; i < n; i++ {
		a, b := p[i], p[(i+1)%n]
		for j := i + 2; j < n; j++ {
			if i == 0 && j == n-1 {
				continue // adjacent through the closing edge
			}
			if segmentsCross(a, b, p[j], p[(j+1)%n]) {
				return i, true
			}
		}
	}
	return 0, false
}

func segmentsCross(a, b, c, d geo.Point) bool {
	o := func(p, q, r geo.Point) float64 { return (q.X-p.X)*(r.Y-p.Y) - (q.Y-p.Y)*(r.X-p.X) }
	d1, d2, d3, d4 := o(c, d, a), o(c, d, b), o(a, b, c), o(a, b, d)
	if ((d1 > 0 && d2 < 0) || (d1 < 0 && d2 > 0)) && ((d3 > 0 && d4 < 0) || (d3 < 0 && d4 > 0)) {
		return true
	}
	on := func(p, q, r geo.Point, v float64) bool { // r collinear with and within p–q
		return math.Abs(v) < 1e-12 && math.Min(p.X, q.X) <= r.X && r.X <= math.Max(p.X, q.X) &&
			math.Min(p.Y, q.Y) <= r.Y && r.Y <= math.Max(p.Y, q.Y)
	}
	return on(c, d, a, d1) || on(c, d, b, d2) || on(a, b, c, d3) || on(a, b, d, d4)
}

// SaveResult is the outcome of saving a floor's geometry. REQ-016-6
type SaveResult struct {
	Version        int                  `json:"version"`
	FOVsRecomputed int                  `json:"fovs_recomputed"`
	Change         store.GeometryChange `json:"change"`
	Warnings       []string             `json:"warnings"`
}

// SaveGeometry validates and stores a floor's walls and zones if the floor is still at the
// version the caller read, then recomputes its cameras' FOVs. REQ-016-6
func (f *Floors) SaveGeometry(ctx context.Context, floorID string, in GeometryInput) (*SaveResult, error) {
	cur, err := f.st.GetGeometry(ctx, floorID)
	if err != nil {
		return nil, err
	}
	if cur.Version != in.Version {
		return nil, fmt.Errorf("%w: the floor is at version %d, not %d: someone else saved it; reload", ErrConflict, cur.Version, in.Version)
	}
	if in.Walls == nil {
		in.Walls = []floorplan.Wall{}
	}
	if in.Zones == nil {
		in.Zones = []floorplan.Zone{}
	}
	if ps := ValidateGeometry(in, cur.Grid); len(ps) > 0 {
		return nil, &ValidationError{Problems: ps}
	}
	v, ch, err := f.st.SaveGeometry(ctx, floorID, in.Version, in.Walls, in.Zones)
	switch {
	case errors.Is(err, store.ErrVersionConflict):
		return nil, fmt.Errorf("%w: the floor is at version %d, not %d: someone else saved it; reload", ErrConflict, v, in.Version)
	case errors.Is(err, store.ErrZoneElsewhere):
		return nil, invalid("%v", err)
	case err != nil:
		return nil, err
	}
	res := &SaveResult{Version: v, Change: ch, Warnings: []string{}}
	if f.cams != nil {
		if res.FOVsRecomputed, err = f.cams.RecomputeFloor(ctx, floorID); err != nil {
			return nil, fmt.Errorf("geometry saved, recomputing FOVs failed: %w", err)
		}
	}
	res.Warnings, err = f.cameraWarnings(ctx, floorID, cur.Grid)
	return res, err
}

// cameraWarnings names cameras outside the floor and cameras whose whole view is hidden.
func (f *Floors) cameraWarnings(ctx context.Context, floorID string, g store.GridSpec) ([]string, error) {
	cams, err := f.st.ListCameras(ctx, floorID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, c := range cams {
		p := c.Position
		if p.X < g.OriginX || p.Y < g.OriginY || p.X > g.OriginX+g.WidthM || p.Y > g.OriginY+g.HeightM {
			out = append(out, fmt.Sprintf("camera %s is outside the floor", c.ID))
		}
		raw := geo.FieldOfViewROI(c.Homography, c.ImageW, c.ImageH, c.ROI, c.Position, c.MaxRangeM)
		if raw != nil && c.FOVPolygons().Area() < 0.01 {
			out = append(out, fmt.Sprintf("camera %s sees nothing: walls hide its whole view", c.ID))
		}
	}
	sort.Strings(out)
	return out, nil
}

// UploadPlan validates, strips and stores a raster plan. REQ-016-2
func (f *Floors) UploadPlan(ctx context.Context, floorID string, body []byte, by string) (*store.PlanMeta, error) {
	img, err := floorplan.ReadImage(body)
	if err != nil {
		return nil, invalid("%v", strings.TrimPrefix(err.Error(), floorplan.ErrInvalid.Error()+": "))
	}
	return f.st.SavePlan(ctx, floorID, img, by)
}

// GeorefInput is what PUT /v1/floors/{id}/plan/georef takes. REQ-016-3
type GeorefInput struct {
	Transform floorplan.Kind           `json:"transform"`
	Points    []floorplan.ControlPoint `json:"points"`
}

// Georeference fits the raster plan's pixels (y down) to floor metres and, unless dryRun,
// stores the transform. REQ-016-3
func (f *Floors) Georeference(ctx context.Context, floorID string, in GeorefInput, dryRun bool) (*floorplan.Fit, error) {
	plan, err := f.st.GetPlanMeta(ctx, floorID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, invalid("the floor has no plan image: upload one first")
	}
	if in.Transform == "" {
		in.Transform = floorplan.Similarity
	}
	fit, err := floorplan.FitPoints(in.Transform, in.Points, true)
	if err != nil {
		return nil, invalid("%v", strings.TrimPrefix(err.Error(), floorplan.ErrInvalid.Error()+": "))
	}
	if !dryRun {
		if err := f.st.SetPlanGeoref(ctx, floorID, fit, in.Points); err != nil {
			return nil, err
		}
	}
	return &fit, nil
}

// ImportResult is an import with what lies outside the floor. REQ-016-4
type ImportResult struct {
	*floorplan.Result
	WallsOutside []int `json:"walls_outside"` // indexes of walls outside the floor's bounds
	ZonesOutside []int `json:"zones_outside"`
}

// TooManyWalls is returned for an import with too many walls after cleaning (HTTP 422).
type TooManyWalls = floorplan.TooManyWallsError

// Import converts a GeoJSON or DXF file into floor metres. It stores nothing. REQ-016-4
func (f *Floors) Import(ctx context.Context, floorID, format string, body []byte, opt floorplan.Options) (*ImportResult, error) {
	g, err := f.st.GetGeometry(ctx, floorID)
	if err != nil {
		return nil, err
	}
	if len(body) > floorplan.MaxPlanBytes {
		return nil, invalid("file is %d bytes, the limit is %d", len(body), floorplan.MaxPlanBytes)
	}
	var res *floorplan.Result
	switch format {
	case "dxf":
		res, err = floorplan.ImportDXF(body, opt)
	case "geojson":
		res, err = floorplan.ImportGeoJSON(body, opt)
	default:
		return nil, invalid("format must be dxf or geojson")
	}
	if tm, ok := floorplan.IsTooMany(err); ok {
		return nil, tm
	}
	if err != nil {
		return nil, invalid("%v", strings.TrimPrefix(err.Error(), floorplan.ErrInvalid.Error()+": "))
	}
	out := &ImportResult{Result: res, WallsOutside: []int{}, ZonesOutside: []int{}}
	ps := ValidateGeometry(GeometryInput{Walls: res.Walls}, g.Grid)
	for _, p := range ps {
		if p.Item == "wall" && strings.HasPrefix(p.Message, "outside") {
			out.WallsOutside = append(out.WallsOutside, p.Index)
		}
	}
	for i, z := range res.Zones {
		for _, p := range ValidateGeometry(GeometryInput{Zones: []floorplan.Zone{z}}, g.Grid) {
			if strings.HasPrefix(p.Message, "outside") {
				out.ZonesOutside = append(out.ZonesOutside, i)
				break
			}
		}
	}
	return out, nil
}

// GetGeometry returns a floor's geometry document. REQ-016-6
func (f *Floors) GetGeometry(ctx context.Context, floorID string) (*store.Geometry, error) {
	return f.st.GetGeometry(ctx, floorID)
}
