package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"campusvision/internal/floorplan"
	"campusvision/internal/geo"
)

// ErrVersionConflict: the floor changed since the version the caller read (REQ-016-6).
var ErrVersionConflict = errors.New("the floor was changed by someone else")

// ErrZoneElsewhere: a zone id is used on another floor.
var ErrZoneElsewhere = errors.New("zone id belongs to another floor")

// PlanMeta describes a floor's raster plan (REQ-016-9).
type PlanMeta struct {
	ContentType string               `json:"content_type"`
	WidthPx     int                  `json:"width_px"`
	HeightPx    int                  `json:"height_px"`
	Transform   *floorplan.Transform `json:"transform"`
	Kind        string               `json:"kind,omitempty"`
	Points      json.RawMessage      `json:"points,omitempty"`
	RMSErrorM   *float64             `json:"rms_error_m"`
	UpdatedAt   time.Time            `json:"updated_at"`
	ETag        string               `json:"-"`
}

// GridSpec is a floor's grid: its origin, size and cell (REQ-016-1, REQ-016-7).
type GridSpec struct {
	OriginX float64 `json:"origin_x"`
	OriginY float64 `json:"origin_y"`
	WidthM  float64 `json:"width_m"`
	HeightM float64 `json:"height_m"`
	CellM   float64 `json:"cell_m"`
}

// Geometry is the editable geometry document of a floor (REQ-016-6).
type Geometry struct {
	FloorID string           `json:"floor_id"`
	Version int              `json:"version"`
	Grid    GridSpec         `json:"grid"`
	Walls   []floorplan.Wall `json:"walls"`
	Zones   []floorplan.Zone `json:"zones"`
}

// FloorMeta is what PUT /v1/floors/{id} writes (REQ-016-1).
type FloorMeta struct {
	ID, BuildingID, Name string
	Level                int
	Grid                 GridSpec
}

// BuildingSite returns a building's site, or ErrNotFound.
func (s *Store) BuildingSite(ctx context.Context, id string) (string, error) {
	var site string
	err := s.Pool.QueryRow(ctx, `SELECT site_id FROM buildings WHERE id=$1`, id).Scan(&site)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return site, err
}

// SiteExists reports whether a site exists.
func (s *Store) SiteExists(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sites WHERE id=$1)`, id).Scan(&ok)
	return ok, err
}

// FloorMetaOf returns a floor's building and grid, or ErrNotFound.
func (s *Store) FloorMetaOf(ctx context.Context, id string) (*FloorMeta, error) {
	m := FloorMeta{ID: id}
	err := s.Pool.QueryRow(ctx, `SELECT building_id, name, level, origin_x, origin_y, width_m, height_m, cell_m
		FROM floors WHERE id=$1`, id).Scan(&m.BuildingID, &m.Name, &m.Level, &m.Grid.OriginX, &m.Grid.OriginY,
		&m.Grid.WidthM, &m.Grid.HeightM, &m.Grid.CellM)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// SaveFloorMeta creates a floor or updates its name, level and grid, never its walls or zones.
// It bumps the version and updated_at (REQ-016-1, REQ-016-8).
func (s *Store) SaveFloorMeta(ctx context.Context, f FloorMeta) error {
	g := f.Grid
	_, err := s.Pool.Exec(ctx, `INSERT INTO floors(id,building_id,name,level,origin_x,origin_y,width_m,height_m,cell_m,bounds)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,
			ST_MakeEnvelope($5::float8, $6::float8, $5::float8+$7::float8, $6::float8+$8::float8, 0))
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, level=EXCLUDED.level,
		  origin_x=EXCLUDED.origin_x, origin_y=EXCLUDED.origin_y, width_m=EXCLUDED.width_m, height_m=EXCLUDED.height_m,
		  cell_m=EXCLUDED.cell_m, bounds=EXCLUDED.bounds, version=floors.version+1, updated_at=now()`,
		f.ID, f.BuildingID, f.Name, f.Level, g.OriginX, g.OriginY, g.WidthM, g.HeightM, g.CellM)
	return err
}

// FloorDataRange returns the oldest and newest analytics data of a floor (any job), or nils.
// Both tiers are read: the rollups outlive the raw rows, and raw rows (a replay writes old
// timestamps) reach the rollups only when the refresh policy covers them. REQ-016-7
func (s *Store) FloorDataRange(ctx context.Context, floorID string) (oldest, newest *time.Time, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT min(b0), max(b1) FROM (
		SELECT min(bucket) b0, max(bucket) b1 FROM occupancy_1m WHERE floor_id=$1
		UNION ALL SELECT min(bucket), max(bucket) FROM zone_occupancy_1m WHERE floor_id=$1
		UNION ALL SELECT min(bucket), max(bucket) FROM floor_frames_1m WHERE floor_id=$1
		UNION ALL SELECT min(ts), max(ts) FROM occupancy_1s WHERE floor_id=$1
		UNION ALL SELECT min(ts), max(ts) FROM zone_occupancy_1s WHERE floor_id=$1
		UNION ALL SELECT min(ts), max(ts) FROM floor_frames_1s WHERE floor_id=$1) t
		WHERE EXISTS (SELECT 1 FROM floors WHERE id=$1)`, floorID).Scan(&oldest, &newest)
	return oldest, newest, err
}

// GetGeometry returns a floor's geometry document. REQ-016-6
func (s *Store) GetGeometry(ctx context.Context, floorID string) (*Geometry, error) {
	g := Geometry{FloorID: floorID, Walls: []floorplan.Wall{}, Zones: []floorplan.Zone{}}
	var walls string
	err := s.Pool.QueryRow(ctx, `SELECT version, origin_x, origin_y, width_m, height_m, cell_m, COALESCE(ST_AsGeoJSON(walls),'null')
		FROM floors WHERE id=$1`, floorID).Scan(&g.Version, &g.Grid.OriginX, &g.Grid.OriginY, &g.Grid.WidthM, &g.Grid.HeightM,
		&g.Grid.CellM, &walls)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	segs, err := geo.WallsFromGeoJSON([]byte(walls))
	if err != nil {
		return nil, err
	}
	for _, w := range segs {
		g.Walls = append(g.Walls, floorplan.Wall{w.A.X, w.A.Y, w.B.X, w.B.Y})
	}
	zones, err := s.ListZones(ctx, floorID)
	if err != nil {
		return nil, err
	}
	for _, z := range zones {
		fz := floorplan.Zone{ID: z.ID, Name: z.Name, Kind: z.Kind, Capacity: z.Capacity, Polygon: [][2]float64{}}
		for _, p := range z.Polygon() {
			fz.Polygon = append(fz.Polygon, [2]float64{p.X, p.Y})
		}
		g.Zones = append(g.Zones, fz)
	}
	return &g, nil
}

// GeometryChange counts what a save changed, for the audit log.
type GeometryChange struct {
	WallsBefore  int `json:"walls_before"`
	WallsAfter   int `json:"walls_after"`
	ZonesAdded   int `json:"zones_added"`
	ZonesRemoved int `json:"zones_removed"`
	ZonesChanged int `json:"zones_changed"`
}

func wallsWKT(walls []floorplan.Wall) string {
	if len(walls) == 0 {
		return "MULTILINESTRING EMPTY"
	}
	parts := make([]string, len(walls))
	for i, w := range walls {
		parts[i] = fmt.Sprintf("(%g %g,%g %g)", w[0], w[1], w[2], w[3])
	}
	return "MULTILINESTRING(" + strings.Join(parts, ",") + ")"
}

func zoneWKT(p [][2]float64) string {
	parts := make([]string, 0, len(p)+1)
	for _, v := range append(p, p[0]) {
		parts = append(parts, fmt.Sprintf("%g %g", v[0], v[1]))
	}
	return "POLYGON((" + strings.Join(parts, ",") + "))"
}

// SaveGeometry replaces a floor's walls and zones in one transaction if the floor is still at
// version, recomputes its walkable area and bumps its version and updated_at. It returns the new
// version. The caller validates the geometry first. REQ-016-6
func (s *Store) SaveGeometry(ctx context.Context, floorID string, version int, walls []floorplan.Wall, zones []floorplan.Zone) (int, GeometryChange, error) {
	var ch GeometryChange
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, ch, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cur int
	var wallsBefore int
	err = tx.QueryRow(ctx, `SELECT version, COALESCE(ST_NumGeometries(walls), 0) FROM floors WHERE id=$1 FOR UPDATE`, floorID).
		Scan(&cur, &wallsBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ch, ErrNotFound
	}
	if err != nil {
		return 0, ch, err
	}
	if cur != version {
		return cur, ch, ErrVersionConflict
	}
	ch.WallsBefore, ch.WallsAfter = wallsBefore, len(walls)
	ids := make([]string, len(zones))
	for i, z := range zones {
		ids[i] = z.ID
	}
	var elsewhere []string
	rows, err := tx.Query(ctx, `SELECT id FROM zones WHERE id = ANY($1) AND floor_id <> $2 ORDER BY id`, ids, floorID)
	if err != nil {
		return 0, ch, err
	}
	if elsewhere, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return 0, ch, err
	}
	if len(elsewhere) > 0 {
		return 0, ch, fmt.Errorf("%w: %s", ErrZoneElsewhere, strings.Join(elsewhere, ", "))
	}
	// Count changes against the stored zones.
	type stored struct {
		name, kind string
		capacity   int
		wkt        string
	}
	old := map[string]stored{}
	rows, err = tx.Query(ctx, `SELECT id, name, kind, capacity, ST_AsText(geom) FROM zones WHERE floor_id=$1`, floorID)
	if err != nil {
		return 0, ch, err
	}
	for rows.Next() {
		var id string
		var z stored
		if err := rows.Scan(&id, &z.name, &z.kind, &z.capacity, &z.wkt); err != nil {
			rows.Close()
			return 0, ch, err
		}
		old[id] = z
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, ch, err
	}
	keep := map[string]bool{}
	for _, z := range zones {
		keep[z.ID] = true
		o, ok := old[z.ID]
		switch {
		case !ok:
			ch.ZonesAdded++
		case o.name != z.Name || o.kind != z.Kind || o.capacity != z.Capacity:
			ch.ZonesChanged++
		default:
			var same bool
			if err := tx.QueryRow(ctx, `SELECT ST_Equals(ST_GeomFromText($1,0), ST_GeomFromText($2,0))`, o.wkt, zoneWKT(z.Polygon)).Scan(&same); err != nil {
				return 0, ch, err
			}
			if !same {
				ch.ZonesChanged++
			}
		}
	}
	for id := range old {
		if !keep[id] {
			ch.ZonesRemoved++
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM zones WHERE floor_id=$1 AND NOT (id = ANY($2))`, floorID, ids); err != nil {
		return 0, ch, err
	}
	for _, z := range zones {
		if _, err := tx.Exec(ctx, `INSERT INTO zones(id,floor_id,name,kind,capacity,geom) VALUES ($1,$2,$3,$4,$5,ST_GeomFromText($6,0))
			ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, kind=EXCLUDED.kind, capacity=EXCLUDED.capacity, geom=EXCLUDED.geom`,
			z.ID, floorID, z.Name, z.Kind, z.Capacity, zoneWKT(z.Polygon)); err != nil {
			return 0, ch, err
		}
	}
	var next int
	if err := tx.QueryRow(ctx, `UPDATE floors SET walls = ST_GeomFromText($2, 0),
		walkable = (SELECT ST_Multi(ST_CollectionExtract(ST_UnaryUnion(ST_Collect(geom)),3)) FROM zones WHERE floor_id=$1),
		version = version + 1, updated_at = now() WHERE id=$1 RETURNING version`, floorID, wallsWKT(walls)).Scan(&next); err != nil {
		return 0, ch, err
	}
	return next, ch, tx.Commit(ctx)
}

// SavePlan stores a floor's raster plan, replacing any previous one; the new plan has no
// transform until it is georeferenced. REQ-016-2
func (s *Store) SavePlan(ctx context.Context, floorID string, img floorplan.Image, by string) (*PlanMeta, error) {
	sum := sha256.Sum256(img.Data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	tag, err := s.Pool.Exec(ctx, `INSERT INTO floor_plans(floor_id, content_type, width_px, height_px, data, etag, uploaded_by)
		SELECT $1, $2, $3, $4, $5, $6, $7 FROM floors WHERE id=$1
		ON CONFLICT (floor_id) DO UPDATE SET content_type=EXCLUDED.content_type, width_px=EXCLUDED.width_px,
		  height_px=EXCLUDED.height_px, data=EXCLUDED.data, etag=EXCLUDED.etag, uploaded_by=EXCLUDED.uploaded_by,
		  transform=NULL, kind=NULL, points=NULL, rms_error_m=NULL, uploaded_at=now(), updated_at=now()`,
		floorID, img.ContentType, img.Width, img.Height, img.Data, etag, by)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return s.GetPlanMeta(ctx, floorID)
}

// GetPlanMeta returns a floor's plan metadata, or nil when it has none.
func (s *Store) GetPlanMeta(ctx context.Context, floorID string) (*PlanMeta, error) {
	var m PlanMeta
	var t []float64
	var kind *string
	var pts []byte
	err := s.Pool.QueryRow(ctx, `SELECT content_type, width_px, height_px, transform, kind, points, rms_error_m, updated_at, etag
		FROM floor_plans WHERE floor_id=$1`, floorID).Scan(&m.ContentType, &m.WidthPx, &m.HeightPx, &t, &kind, &pts,
		&m.RMSErrorM, &m.UpdatedAt, &m.ETag)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(t) == 6 {
		var tr floorplan.Transform
		copy(tr[:], t)
		m.Transform = &tr
	}
	if kind != nil {
		m.Kind = *kind
	}
	if len(pts) > 0 {
		m.Points = pts
	}
	return &m, nil
}

// GetPlanImage returns a floor's plan bytes, content type and ETag, or ErrNotFound.
func (s *Store) GetPlanImage(ctx context.Context, floorID string) ([]byte, string, string, error) {
	var data []byte
	var ct, etag string
	err := s.Pool.QueryRow(ctx, `SELECT data, content_type, etag FROM floor_plans WHERE floor_id=$1`, floorID).Scan(&data, &ct, &etag)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", "", ErrNotFound
	}
	return data, ct, etag, err
}

// SetPlanGeoref stores the transform fitted to a plan's control points. REQ-016-3
func (s *Store) SetPlanGeoref(ctx context.Context, floorID string, f floorplan.Fit, points []floorplan.ControlPoint) error {
	pts, _ := json.Marshal(points)
	tag, err := s.Pool.Exec(ctx, `UPDATE floor_plans SET transform=$2, kind=$3, points=$4, rms_error_m=$5, updated_at=now()
		WHERE floor_id=$1`, floorID, f.Transform[:], string(f.Kind), pts, f.RMSErrorM)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
