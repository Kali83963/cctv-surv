package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"campusvision/internal/geo"
	"campusvision/internal/recording"
)

// Site with nested buildings and floors (REQ-003-2).
type Site struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Timezone  string     `json:"timezone"`
	Buildings []Building `json:"buildings"`
}

// Building with its floors.
type Building struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Floors []FloorSummary `json:"floors"`
}

// FloorSummary is a floor in listings.
type FloorSummary struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Level int    `json:"level"`
}

// Floor is the full floor description (REQ-003-3).
type Floor struct {
	ID         string          `json:"id"`
	BuildingID string          `json:"building_id"`
	SiteID     string          `json:"site_id"`
	Name       string          `json:"name"`
	Level      int             `json:"level"`
	OriginX    float64         `json:"origin_x"`
	OriginY    float64         `json:"origin_y"`
	WidthM     float64         `json:"width_m"`
	HeightM    float64         `json:"height_m"`
	CellM      float64         `json:"cell_m"`
	Walls      json.RawMessage `json:"walls"`
	Walkable   json.RawMessage `json:"walkable"`
	Zones      []Zone          `json:"zones"`
	Cameras    []Camera        `json:"cameras"`
}

// Grid returns the floor's analytics grid.
func (f Floor) Grid() geo.Grid {
	return geo.NewGrid(f.OriginX, f.OriginY, f.WidthM, f.HeightM, f.CellM)
}

// Zone is a named polygon with capacity.
type Zone struct {
	ID       string          `json:"id"`
	FloorID  string          `json:"floor_id"`
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	Capacity int             `json:"capacity"`
	Geometry json.RawMessage `json:"geometry"`
}

// Polygon parses the zone geometry.
func (z Zone) Polygon() geo.Polygon {
	m, err := geo.ParseGeoJSON(z.Geometry)
	if err != nil || len(m) == 0 {
		return nil
	}
	return m[0]
}

// Camera is a camera row.
type Camera struct {
	ID                string          `json:"id"`
	SiteID            string          `json:"site_id"`
	FloorID           string          `json:"floor_id"`
	Name              string          `json:"name"`
	Vendor            string          `json:"vendor"`
	Model             string          `json:"model"`
	StreamURL         string          `json:"stream_url"`
	Status            string          `json:"status"`
	AnalyticsFPS      float64         `json:"analytics_fps"`
	Position          geo.Point       `json:"position"`
	Pose              *geo.CameraPose `json:"pose,omitempty"`
	Homography        geo.Homography  `json:"homography"`
	ImageW            int             `json:"image_w"`
	ImageH            int             `json:"image_h"`
	MaxRangeM         float64         `json:"max_range_m"`
	FOV               json.RawMessage `json:"fov"`
	CalibrationErrorM *float64        `json:"calibration_error_m"`
	// CalibrationPoints are the image↔floor pairs of the stored calibration (REQ-012-2).
	CalibrationPoints []geo.Correspondence `json:"calibration_points"`
	// ROI is the region of interest in image pixels; null means the whole image (REQ-012-3).
	ROI            geo.Polygon   `json:"roi"`
	Simulated      bool          `json:"simulated"`
	Health         *CameraHealth `json:"health,omitempty"` // REQ-009-5; nil until a worker reports
	HasCredentials bool          `json:"has_credentials"`  // REQ-008-5: credentials themselves are never returned
	// Recording policy and status (SPEC-014 REQ-014-6). The API resolves the status per request.
	Recording *recording.CameraInfo `json:"recording"`
}

// FOVPolygons parses the stored (clipped) FOV.
func (c Camera) FOVPolygons() geo.MultiPolygon {
	m, _ := geo.ParseGeoJSON(c.FOV)
	return m
}

// ---- writes used by tools/seed and the camera API ----

// UpsertSite inserts or updates a site.
func (s *Store) UpsertSite(ctx context.Context, id, name, tz string) error {
	if tz == "" {
		tz = "UTC"
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO sites(id,name,timezone) VALUES ($1,$2,$3)
		ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name, timezone=EXCLUDED.timezone`, id, name, tz)
	return err
}

// UpsertBuilding inserts or updates a building.
func (s *Store) UpsertBuilding(ctx context.Context, id, siteID, name string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO buildings(id,site_id,name) VALUES ($1,$2,$3)
		ON CONFLICT (id) DO UPDATE SET site_id=EXCLUDED.site_id, name=EXCLUDED.name`, id, siteID, name)
	return err
}

// FloorInput is used to create a floor.
type FloorInput struct {
	ID, BuildingID, Name              string
	Level                             int
	OriginX, OriginY, WidthM, HeightM float64
	CellM                             float64
	Walls                             [][2][2]float64
}

// WallsWKT renders wall segments as a MULTILINESTRING.
func WallsWKT(walls [][2][2]float64) string {
	if len(walls) == 0 {
		return "MULTILINESTRING EMPTY"
	}
	parts := make([]string, len(walls))
	for i, w := range walls {
		parts[i] = fmt.Sprintf("(%g %g,%g %g)", w[0][0], w[0][1], w[1][0], w[1][1])
	}
	return "MULTILINESTRING(" + strings.Join(parts, ",") + ")"
}

// UpsertFloor inserts or updates a floor.
func (s *Store) UpsertFloor(ctx context.Context, f FloorInput) error {
	if f.CellM <= 0 {
		f.CellM = 0.5
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO floors(id,building_id,name,level,origin_x,origin_y,width_m,height_m,cell_m,bounds,walls)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,
			ST_MakeEnvelope($5::float8, $6::float8, $5::float8+$7::float8, $6::float8+$8::float8, 0), ST_GeomFromText($10::text, 0))
		ON CONFLICT (id) DO UPDATE SET building_id=EXCLUDED.building_id, name=EXCLUDED.name, level=EXCLUDED.level,
		  origin_x=EXCLUDED.origin_x, origin_y=EXCLUDED.origin_y, width_m=EXCLUDED.width_m, height_m=EXCLUDED.height_m,
		  cell_m=EXCLUDED.cell_m, bounds=EXCLUDED.bounds, walls=EXCLUDED.walls`,
		f.ID, f.BuildingID, f.Name, f.Level, f.OriginX, f.OriginY, f.WidthM, f.HeightM, f.CellM, WallsWKT(f.Walls))
	return err
}

// UpsertZone inserts or updates a zone.
func (s *Store) UpsertZone(ctx context.Context, id, floorID, name, kind string, capacity int, poly geo.Polygon) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO zones(id,floor_id,name,kind,capacity,geom) VALUES ($1,$2,$3,$4,$5,ST_GeomFromText($6,0))
		ON CONFLICT (id) DO UPDATE SET floor_id=EXCLUDED.floor_id, name=EXCLUDED.name, kind=EXCLUDED.kind,
		  capacity=EXCLUDED.capacity, geom=EXCLUDED.geom`, id, floorID, name, kind, capacity, poly.WKT())
	return err
}

// RecomputeWalkable sets walkable = union of the floor's zones (REQ-003-1).
func (s *Store) RecomputeWalkable(ctx context.Context, floorID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE floors SET walkable =
		(SELECT ST_Multi(ST_CollectionExtract(ST_UnaryUnion(ST_Collect(geom)),3)) FROM zones WHERE floor_id=$1)
		WHERE id=$1`, floorID)
	return err
}

// CameraRow is what UpsertCamera writes.
type CameraRow struct {
	ID, SiteID, FloorID, Name, Vendor, Model, StreamURL string
	AnalyticsFPS                                        float64
	Position                                            geo.Point
	Pose                                                *geo.CameraPose
	Homography                                          geo.Homography
	ImageW, ImageH                                      int
	MaxRangeM                                           float64
	Simulated                                           bool
}

// FOVVersion is the version of the rules stored FOVs are computed with (REQ-015-3): 2 adds
// wall occlusion.
const FOVVersion = 2

// fovClipSQL clips a raw FOV (WKT param %[1]s) to the visibility polygon (WKT %[5]s, empty when the
// floor has no walls), the range disc around (x,y) and the floor bounds. REQ-003-4, REQ-015-2
const fovClipSQL = `CASE WHEN %[1]s::text = '' THEN NULL ELSE
	ST_Multi(ST_CollectionExtract(ST_Intersection(ST_Intersection(
		ST_MakeValid(ST_GeomFromText(%[1]s::text, 0)),
		COALESCE(ST_MakeValid(ST_GeomFromText(NULLIF(%[5]s::text, ''), 0)), ST_MakeValid(ST_GeomFromText(%[1]s::text, 0)))),
		ST_Intersection(ST_Buffer(ST_MakePoint(%[2]s::float8, %[3]s::float8), %[4]s::float8, 16), f.bounds)), 3)) END`

// RawFOV is a camera's unclipped FOV and its visibility polygon, as WKT (empty for none).
type RawFOV struct {
	FOV        string
	Visibility string
}

// UpsertCamera writes a camera; the FOV is clipped in PostGIS (REQ-003-4).
func (s *Store) UpsertCamera(ctx context.Context, c CameraRow, fov RawFOV) error {
	var pose []byte
	if c.Pose != nil {
		pose, _ = json.Marshal(c.Pose)
	}
	q := `INSERT INTO cameras(id,site_id,floor_id,name,vendor,model,stream_url,analytics_fps,pos_x,pos_y,pose,homography,
			image_w,image_h,max_range_m,simulated,fov,fov_version,updated_at)
		SELECT $1::text, COALESCE(NULLIF($2::text,''), b.site_id), $3::text, $4::text, $5::text, $6::text, $7::text,
		       $8::real, $9::float8, $10::float8, $11::jsonb, $12::float8[], $13::int, $14::int, $15::float8, $16::bool,` +
		fmt.Sprintf(fovClipSQL, "$17", "$9", "$10", "$15", "$18") + `, ` + fmt.Sprint(FOVVersion) + `, now()
		FROM floors f JOIN buildings b ON b.id = f.building_id WHERE f.id = $3
		ON CONFLICT (id) DO UPDATE SET site_id=EXCLUDED.site_id, floor_id=EXCLUDED.floor_id, name=EXCLUDED.name,
		  vendor=EXCLUDED.vendor, model=EXCLUDED.model, stream_url=EXCLUDED.stream_url, analytics_fps=EXCLUDED.analytics_fps,
		  pos_x=EXCLUDED.pos_x, pos_y=EXCLUDED.pos_y, pose=EXCLUDED.pose, homography=EXCLUDED.homography,
		  image_w=EXCLUDED.image_w, image_h=EXCLUDED.image_h, max_range_m=EXCLUDED.max_range_m,
		  simulated=EXCLUDED.simulated, fov=EXCLUDED.fov, fov_version=EXCLUDED.fov_version, updated_at=now(),
		  calibration=NULL, calibration_error_m=NULL, -- a new homography invalidates the previous calibration
		  -- the ROI is in image pixels: it survives a re-pose but not a new image size (REQ-012-3)
		  roi = CASE WHEN cameras.image_w = EXCLUDED.image_w AND cameras.image_h = EXCLUDED.image_h THEN cameras.roi END`
	tag, err := s.Pool.Exec(ctx, q, c.ID, c.SiteID, c.FloorID, c.Name, c.Vendor, c.Model, c.StreamURL, c.AnalyticsFPS,
		c.Position.X, c.Position.Y, pose, c.Homography[:], c.ImageW, c.ImageH, c.MaxRangeM, c.Simulated, fov.FOV, fov.Visibility)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("floor %q: %w", c.FloorID, ErrNotFound)
	}
	return nil
}

// UpdateCalibration stores a fitted homography, its error, the points and the new FOV (REQ-003-5).
func (s *Store) UpdateCalibration(ctx context.Context, camID string, h geo.Homography, rms float64, points []geo.Correspondence, fov RawFOV) error {
	pts, _ := json.Marshal(points)
	q := `UPDATE cameras c SET homography=$2, calibration_error_m=$3, calibration=$4, updated_at=now(), fov_version=` +
		fmt.Sprint(FOVVersion) + `, fov=` + fmt.Sprintf(fovClipSQL, "$5", "c.pos_x", "c.pos_y", "c.max_range_m", "$6") + `
		FROM floors f WHERE f.id = c.floor_id AND c.id = $1`
	tag, err := s.Pool.Exec(ctx, q, camID, h[:], rms, pts, fov.FOV, fov.Visibility)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetROI stores a camera's region of interest (nil clears it) and its new FOV. REQ-012-3
func (s *Store) SetROI(ctx context.Context, camID string, roi geo.Polygon, fov RawFOV) error {
	var js []byte
	if len(roi) > 0 {
		js, _ = json.Marshal(roi)
	}
	q := `UPDATE cameras c SET roi=$2, updated_at=now(), fov_version=` + fmt.Sprint(FOVVersion) + `, fov=` +
		fmt.Sprintf(fovClipSQL, "$3", "c.pos_x", "c.pos_y", "c.max_range_m", "$4") + `
		FROM floors f WHERE f.id = c.floor_id AND c.id = $1`
	tag, err := s.Pool.Exec(ctx, q, camID, js, fov.FOV, fov.Visibility)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ClipFOV clips a raw FOV the way stored FOVs are clipped, without storing it, and returns
// GeoJSON (or null). Used by calibration dry runs. REQ-012-2, REQ-015-2
func (s *Store) ClipFOV(ctx context.Context, floorID string, fov RawFOV, pos geo.Point, maxRange float64) (json.RawMessage, error) {
	q := `SELECT COALESCE(ST_AsGeoJSON(` + fmt.Sprintf(fovClipSQL, "$2", "$3", "$4", "$5", "$6") + `), 'null')
		FROM floors f WHERE f.id = $1`
	var out string
	err := s.Pool.QueryRow(ctx, q, floorID, fov.FOV, pos.X, pos.Y, maxRange, fov.Visibility).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return json.RawMessage(out), err
}

// SetFOV replaces a camera's FOV after its floor's walls or the FOV rules changed, and bumps
// updated_at so the vision-worker reloads. REQ-015-3
func (s *Store) SetFOV(ctx context.Context, camID string, fov RawFOV) error {
	q := `UPDATE cameras c SET updated_at=now(), fov_version=` + fmt.Sprint(FOVVersion) + `, fov=` +
		fmt.Sprintf(fovClipSQL, "$2", "c.pos_x", "c.pos_y", "c.max_range_m", "$3") + `
		FROM floors f WHERE f.id = c.floor_id AND c.id = $1`
	tag, err := s.Pool.Exec(ctx, q, camID, fov.FOV, fov.Visibility)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FloorWalls returns a floor's wall segments. REQ-015-2
func (s *Store) FloorWalls(ctx context.Context, floorID string) ([]geo.Segment, error) {
	var js string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(ST_AsGeoJSON(walls),'null') FROM floors WHERE id=$1`, floorID).Scan(&js)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return geo.WallsFromGeoJSON([]byte(js))
}

// StaleFOVCameras returns the cameras whose FOV was computed under older rules. REQ-015-3
func (s *Store) StaleFOVCameras(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id FROM cameras WHERE fov_version < $1 ORDER BY id`, FOVVersion)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CameraConfigVersion fingerprints the camera configuration: it changes whenever a camera is
// added, removed or updated. The vision-worker polls it to reload. REQ-012-5
func (s *Store) CameraConfigVersion(ctx context.Context) (string, error) {
	var v string
	err := s.Pool.QueryRow(ctx, `SELECT count(*)::text || '/' || COALESCE(max(updated_at)::text, '') FROM cameras`).Scan(&v)
	return v, err
}

// ---- reads ----

// ListSites returns sites with nested buildings and floors.
func (s *Store) ListSites(ctx context.Context) ([]Site, error) {
	rows, err := s.Pool.Query(ctx, `SELECT s.id, s.name, s.timezone, b.id, b.name, f.id, f.name, f.level
		FROM sites s LEFT JOIN buildings b ON b.site_id = s.id LEFT JOIN floors f ON f.building_id = b.id
		ORDER BY s.name, b.name, f.level`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []Site
	for rows.Next() {
		var sid, sname, tz string
		var bid, bname, fid, fname *string
		var level *int
		if err := rows.Scan(&sid, &sname, &tz, &bid, &bname, &fid, &fname, &level); err != nil {
			return nil, err
		}
		if len(sites) == 0 || sites[len(sites)-1].ID != sid {
			sites = append(sites, Site{ID: sid, Name: sname, Timezone: tz, Buildings: []Building{}})
		}
		site := &sites[len(sites)-1]
		if bid == nil {
			continue
		}
		if len(site.Buildings) == 0 || site.Buildings[len(site.Buildings)-1].ID != *bid {
			site.Buildings = append(site.Buildings, Building{ID: *bid, Name: *bname, Floors: []FloorSummary{}})
		}
		if fid != nil {
			b := &site.Buildings[len(site.Buildings)-1]
			b.Floors = append(b.Floors, FloorSummary{ID: *fid, Name: *fname, Level: *level})
		}
	}
	return sites, rows.Err()
}

// ListFloorIDs returns all floor IDs.
func (s *Store) ListFloorIDs(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id FROM floors ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GetFloor returns a floor with zones and cameras.
func (s *Store) GetFloor(ctx context.Context, id string) (*Floor, error) {
	var f Floor
	err := s.Pool.QueryRow(ctx, `SELECT f.id, f.building_id, b.site_id, f.name, f.level, f.origin_x, f.origin_y,
			f.width_m, f.height_m, f.cell_m, COALESCE(ST_AsGeoJSON(f.walls),'null'), COALESCE(ST_AsGeoJSON(f.walkable),'null')
		FROM floors f JOIN buildings b ON b.id = f.building_id WHERE f.id=$1`, id).
		Scan(&f.ID, &f.BuildingID, &f.SiteID, &f.Name, &f.Level, &f.OriginX, &f.OriginY, &f.WidthM, &f.HeightM, &f.CellM, &f.Walls, &f.Walkable)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if f.Zones, err = s.ListZones(ctx, id); err != nil {
		return nil, err
	}
	if f.Cameras, err = s.ListCameras(ctx, id); err != nil {
		return nil, err
	}
	return &f, nil
}

// ListZones returns a floor's zones.
func (s *Store) ListZones(ctx context.Context, floorID string) ([]Zone, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, floor_id, name, kind, capacity, ST_AsGeoJSON(geom)
		FROM zones WHERE floor_id=$1 ORDER BY id`, floorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	zones := []Zone{}
	for rows.Next() {
		var z Zone
		var g string
		if err := rows.Scan(&z.ID, &z.FloorID, &z.Name, &z.Kind, &z.Capacity, &g); err != nil {
			return nil, err
		}
		z.Geometry = json.RawMessage(g)
		zones = append(zones, z)
	}
	return zones, rows.Err()
}

// cameraSelect reads cameras with their latest health report. A report older than
// healthStaleAfter means no worker is reading the camera, so it is shown as offline.
const cameraSelect = `SELECT c.id, c.site_id, c.floor_id, c.name, c.vendor, c.model, c.stream_url, c.status, c.analytics_fps,
	c.pos_x, c.pos_y, c.pose, c.homography, c.image_w, c.image_h, c.max_range_m, COALESCE(ST_AsGeoJSON(c.fov),'null'),
	c.calibration_error_m, COALESCE(c.calibration, 'null'::jsonb), COALESCE(c.roi, 'null'::jsonb), c.simulated,
	h.camera_id IS NOT NULL, COALESCE(h.status,''), COALESCE(h.fps,0), COALESCE(h.bitrate_kbps,0), COALESCE(h.codec,''),
	COALESCE(h.width,0), COALESCE(h.height,0), h.last_frame_at, COALESCE(h.reconnects,0), COALESCE(h.last_error,''),
	COALESCE(h.updated_at, now()), COALESCE(h.updated_at < now() - interval '15 seconds', false),
	EXISTS (SELECT 1 FROM camera_secrets s WHERE s.camera_id = c.id),
	c.recording_mode, c.recording_schedule, c.recording_retention_days, c.recording_updated_at,
	COALESCE((SELECT timezone FROM sites WHERE id = c.site_id), 'UTC'),
	rs.last_segment_end, COALESCE(rs.last_corrupt, false), rs.oldest_segment_start, COALESCE(rs.bytes, 0), COALESCE(rs.bytes_per_day, 0)
	FROM cameras c LEFT JOIN camera_health h ON h.camera_id = c.id LEFT JOIN recording_stats rs ON rs.camera_id = c.id`

func scanCamera(row pgx.Row) (Camera, error) {
	var c Camera
	var pose []byte
	var h []float64
	var fov string
	var calib, roi []byte
	var fps float32
	var hasHealth, stale bool
	var hl CameraHealth
	var hfps, hkbps float32
	var rec recording.CameraInfo
	var recMode string
	var recSched []byte
	var recDays *int
	err := row.Scan(&c.ID, &c.SiteID, &c.FloorID, &c.Name, &c.Vendor, &c.Model, &c.StreamURL, &c.Status, &fps,
		&c.Position.X, &c.Position.Y, &pose, &h, &c.ImageW, &c.ImageH, &c.MaxRangeM, &fov, &c.CalibrationErrorM, &calib, &roi, &c.Simulated,
		&hasHealth, &hl.Status, &hfps, &hkbps, &hl.Codec, &hl.Width, &hl.Height, &hl.LastFrameAt, &hl.Reconnects,
		&hl.LastError, &hl.UpdatedAt, &stale, &c.HasCredentials,
		&recMode, &recSched, &recDays, &rec.PolicySetAt, &rec.Timezone,
		&rec.LastSegmentEnd, &rec.LastCorrupt, &rec.OldestSegmentStart, &rec.Bytes, &rec.BytesPerDay)
	if err != nil {
		return c, err
	}
	rec.Policy = policyFrom(recMode, recSched, recDays)
	rec.CanRecord = !c.Simulated && c.StreamURL != ""
	c.Recording = &rec
	if hasHealth {
		hl.FPS, hl.BitrateKbps = round1(float64(hfps)), round1(float64(hkbps))
		if stale {
			hl.Status, hl.FPS, hl.BitrateKbps = "offline", 0, 0
			hl.LastError = "no health report for 15 s (vision-worker down?)"
		}
		c.Health = &hl
	}
	c.AnalyticsFPS = float64(fps)
	if len(pose) > 0 {
		var p geo.CameraPose
		if json.Unmarshal(pose, &p) == nil {
			c.Pose = &p
		}
	}
	copy(c.Homography[:], h)
	c.FOV = json.RawMessage(fov)
	_ = json.Unmarshal(calib, &c.CalibrationPoints) // "null" leaves them empty
	_ = json.Unmarshal(roi, &c.ROI)
	return c, nil
}

// ListCameras returns a floor's cameras.
func (s *Store) ListCameras(ctx context.Context, floorID string) ([]Camera, error) {
	rows, err := s.Pool.Query(ctx, cameraSelect+` WHERE c.floor_id=$1 ORDER BY c.id`, floorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cams := []Camera{}
	for rows.Next() {
		c, err := scanCamera(rows)
		if err != nil {
			return nil, err
		}
		cams = append(cams, c)
	}
	return cams, rows.Err()
}

// GetCamera returns one camera.
func (s *Store) GetCamera(ctx context.Context, id string) (*Camera, error) {
	c, err := scanCamera(s.Pool.QueryRow(ctx, cameraSelect+` WHERE c.id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// BandAreas is the area seen at each detection quality (SPEC-015 D4), in m².
type BandAreas struct {
	Good float64 `json:"good"`
	Fair float64 `json:"fair"`
	Poor float64 `json:"poor"`
}

// CameraRange is a camera's configured range and the range it detects people at. REQ-015-8
type CameraRange struct {
	CameraID  string  `json:"camera_id"`
	MaxRangeM float64 `json:"max_range_m"`
	// SuggestedMaxRangeM is the distance of the farthest cell the camera owns that is not poor,
	// rounded down to 0.5 m; nil when it owns none.
	SuggestedMaxRangeM *float64 `json:"suggested_max_range_m"`
}

// ZoneCoverage is coverage of one zone.
type ZoneCoverage struct {
	ZoneID        string     `json:"zone_id"`
	Name          string     `json:"name"`
	CoveragePct   float64    `json:"coverage_pct"`
	QualityAreaM2 *BandAreas `json:"quality_area_m2,omitempty"` // filled by the api-gateway (REQ-015-8)
}

// Coverage is the coverage analysis of a floor (REQ-003-6).
type Coverage struct {
	FloorID        string          `json:"floor_id"`
	WalkableAreaM2 float64         `json:"walkable_area_m2"`
	CoveredAreaM2  float64         `json:"covered_area_m2"`
	CoveragePct    float64         `json:"coverage_pct"`
	OverlapAreaM2  float64         `json:"overlap_area_m2"`
	Union          json.RawMessage `json:"union"`
	BlindSpots     json.RawMessage `json:"blind_spots"`
	Zones          []ZoneCoverage  `json:"zones"`
	// Filled by the api-gateway from the quality assessment (REQ-015-8).
	QualityAreaM2 *BandAreas    `json:"quality_area_m2,omitempty"`
	Cameras       []CameraRange `json:"cameras,omitempty"`
}

// GetCoverage computes coverage, overlap and blind spots in PostGIS.
func (s *Store) GetCoverage(ctx context.Context, floorID string) (*Coverage, error) {
	cv := Coverage{FloorID: floorID}
	var union, blind string
	err := s.Pool.QueryRow(ctx, `
		WITH f AS (SELECT COALESCE(walkable, ST_Multi(bounds)) AS walk FROM floors WHERE id=$1),
		     c AS (SELECT COALESCE(ST_UnaryUnion(ST_Collect(fov)), ST_GeomFromText('MULTIPOLYGON EMPTY',0)) AS cov,
		                  COALESCE(sum(ST_Area(fov)),0) AS fov_sum
		           FROM cameras WHERE floor_id=$1 AND fov IS NOT NULL)
		SELECT ST_Area(f.walk), ST_Area(ST_Intersection(f.walk, c.cov)), c.fov_sum - ST_Area(c.cov),
		       ST_AsGeoJSON(c.cov), ST_AsGeoJSON(ST_Difference(f.walk, c.cov))
		FROM f, c`, floorID).Scan(&cv.WalkableAreaM2, &cv.CoveredAreaM2, &cv.OverlapAreaM2, &union, &blind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if cv.WalkableAreaM2 > 0 {
		cv.CoveragePct = 100 * cv.CoveredAreaM2 / cv.WalkableAreaM2
	}
	cv.Union, cv.BlindSpots = json.RawMessage(union), json.RawMessage(blind)

	rows, err := s.Pool.Query(ctx, `
		WITH c AS (SELECT COALESCE(ST_UnaryUnion(ST_Collect(fov)), ST_GeomFromText('MULTIPOLYGON EMPTY',0)) AS cov
		           FROM cameras WHERE floor_id=$1 AND fov IS NOT NULL)
		SELECT z.id, z.name, CASE WHEN ST_Area(z.geom) > 0
		         THEN 100 * ST_Area(ST_Intersection(z.geom, c.cov)) / ST_Area(z.geom) ELSE 0 END
		FROM zones z, c WHERE z.floor_id=$1 ORDER BY z.id`, floorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cv.Zones = []ZoneCoverage{}
	for rows.Next() {
		var z ZoneCoverage
		if err := rows.Scan(&z.ZoneID, &z.Name, &z.CoveragePct); err != nil {
			return nil, err
		}
		cv.Zones = append(cv.Zones, z)
	}
	return &cv, rows.Err()
}
