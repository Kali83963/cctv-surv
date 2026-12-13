//go:build integration

package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"testing"
	"time"

	"campusvision/internal/floorplan"
	"campusvision/internal/mapsvc"
	"campusvision/internal/seed"
	"campusvision/internal/store"
)

// REQ-016-1, REQ-016-6, REQ-016-7, REQ-016-8: a floor is created through the floor service; its
// geometry is saved in one versioned transaction that recomputes walkable; ConfigVersion follows
// a zone edit; a zone id cannot move floors; the grid is fixed once the floor has data.
func TestFloorGeometryStore(t *testing.T) {
	st := openStore(t)
	ctx := store.WithTenant(context.Background(), "demo") // SPEC-017: new sites need a tenant
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	site, bld, f1, f2 := "it-site-"+sfx, "it-bld-"+sfx, "it-f1-"+sfx, "it-f2-"+sfx
	t.Cleanup(func() {
		_, _ = st.Pool.Exec(context.Background(), `DELETE FROM floor_frames_1s WHERE floor_id=$1`, f1)
		_, _ = st.Pool.Exec(context.Background(), `DELETE FROM sites WHERE id=$1`, site)
	})
	fs := mapsvc.NewFloors(st, mapsvc.New(st))
	grid := store.GridSpec{WidthM: 30, HeightM: 20, CellM: 0.5}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(fs.UpsertSite(ctx, site, "IT site", "UTC"))
	must(fs.UpsertBuilding(ctx, bld, site, "IT building"))
	must(fs.UpsertFloor(ctx, store.FloorMeta{ID: f1, BuildingID: bld, Name: "F1", Grid: grid}))
	must(fs.UpsertFloor(ctx, store.FloorMeta{ID: f2, BuildingID: bld, Name: "F2", Grid: grid}))

	g, err := fs.GetGeometry(ctx, f1)
	must(err)
	if g.Version != 1 || g.Grid != grid || len(g.Walls) != 0 || len(g.Zones) != 0 {
		t.Fatalf("new floor: %+v", g)
	}
	v0, err := st.ConfigVersion(ctx)
	must(err)
	zoneID := "it-z-" + sfx
	in := mapsvc.GeometryInput{Version: 1,
		Walls: []floorplan.Wall{{10, 0, 10, 8}, {10, 12, 10, 20}},
		Zones: []floorplan.Zone{{ID: zoneID, Name: "Study", Kind: "study", Capacity: 12, Polygon: [][2]float64{{1, 1}, {9, 1}, {9, 9}, {1, 9}}}}}
	res, err := fs.SaveGeometry(ctx, f1, in)
	must(err)
	if res.Version != 2 || res.Change.WallsAfter != 2 || res.Change.ZonesAdded != 1 {
		t.Fatalf("save: %+v", res)
	}
	v1, err := st.ConfigVersion(ctx)
	must(err)
	if v1 == v0 {
		t.Fatal("ConfigVersion unchanged by a geometry save")
	}
	// Walkable is the union of the zones (REQ-003-1): the 8 × 8 m study.
	var walkable float64
	must(st.Pool.QueryRow(ctx, `SELECT ST_Area(walkable) FROM floors WHERE id=$1`, f1).Scan(&walkable))
	if math.Abs(walkable-64) > 1e-6 {
		t.Fatalf("walkable %.1f m²", walkable)
	}
	g, err = fs.GetGeometry(ctx, f1)
	must(err)
	if g.Version != 2 || len(g.Walls) != 2 || len(g.Zones) != 1 || g.Zones[0].Capacity != 12 || len(g.Zones[0].Polygon) != 4 {
		t.Fatalf("read back: %+v", g)
	}
	// A save at the old version is a conflict and changes nothing.
	if _, err := fs.SaveGeometry(ctx, f1, in); !errors.Is(err, mapsvc.ErrConflict) {
		t.Fatalf("stale: %v", err)
	}
	// The zone id belongs to f1: f2 cannot take it.
	in2 := in
	in2.Version = 1
	in2.Walls = nil
	if _, err := fs.SaveGeometry(ctx, f2, in2); !errors.Is(err, mapsvc.ErrInvalid) {
		t.Fatalf("zone elsewhere: %v", err)
	}
	// Moving the zone's corner is a change; ConfigVersion moves again (REQ-016-8).
	in.Version = 2
	in.Zones[0].Polygon[2] = [2]float64{9, 10}
	res, err = fs.SaveGeometry(ctx, f1, in)
	must(err)
	if res.Change.ZonesChanged != 1 || res.Change.ZonesAdded != 0 {
		t.Fatalf("edit: %+v", res.Change)
	}
	if v2, _ := st.ConfigVersion(ctx); v2 == v1 {
		t.Fatal("ConfigVersion unchanged by a zone edit")
	}
	// Removing it deletes the zone.
	in.Version, in.Zones = 3, nil
	res, err = fs.SaveGeometry(ctx, f1, in)
	must(err)
	var zones int
	must(st.Pool.QueryRow(ctx, `SELECT count(*) FROM zones WHERE floor_id=$1`, f1).Scan(&zones))
	if res.Change.ZonesRemoved != 1 || zones != 0 {
		t.Fatalf("remove: %+v, %d zones", res.Change, zones)
	}

	// REQ-016-7: without data the grid may change; with data it may not, but the name may.
	grid.WidthM = 32
	must(fs.UpsertFloor(ctx, store.FloorMeta{ID: f1, BuildingID: bld, Name: "F1", Grid: grid}))
	ts := time.Date(2026, 11, 30, 9, 15, 0, 0, time.UTC)
	_, err = st.Pool.Exec(ctx, `INSERT INTO floor_frames_1s (ts, floor_id, total) VALUES ($1, $2, 1), ($3, $2, 1)`, ts, f1, ts.Add(2*time.Hour))
	must(err)
	grid.WidthM = 34
	err = fs.UpsertFloor(ctx, store.FloorMeta{ID: f1, BuildingID: bld, Name: "F1", Grid: grid})
	if !errors.Is(err, mapsvc.ErrConflict) || !bytes.Contains([]byte(err.Error()), []byte("2026-11-30T09:15:00Z")) ||
		!bytes.Contains([]byte(err.Error()), []byte("2026-11-30T11:15:00Z")) {
		t.Fatalf("grid change with data: %v", err)
	}
	grid.WidthM = 32
	must(fs.UpsertFloor(ctx, store.FloorMeta{ID: f1, BuildingID: bld, Name: "First floor", Grid: grid}))
	if err := fs.UpsertFloor(ctx, store.FloorMeta{ID: f1, BuildingID: "lib", Name: "F1", Grid: grid}); err == nil {
		t.Fatal("floor moved to another building")
	}
}

// REQ-016-2, REQ-016-3, REQ-016-9: a plan is stored with its size and ETag; georeferencing stores
// the transform; a new upload resets it.
func TestFloorPlanStore(t *testing.T) {
	st := openStore(t)
	ctx := store.WithTenant(context.Background(), "demo") // SPEC-017: new sites need a tenant
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	site, bld, fl := "it-site-"+sfx, "it-bld-"+sfx, "it-f-"+sfx
	t.Cleanup(func() { _, _ = st.Pool.Exec(context.Background(), `DELETE FROM sites WHERE id=$1`, site) })
	fs := mapsvc.NewFloors(st, mapsvc.New(st))
	if err := fs.UpsertSite(ctx, site, "IT", ""); err != nil {
		t.Fatal(err)
	}
	if err := fs.UpsertBuilding(ctx, bld, site, "IT"); err != nil {
		t.Fatal(err)
	}
	if err := fs.UpsertFloor(ctx, store.FloorMeta{ID: fl, BuildingID: bld, Name: "F", Grid: store.GridSpec{WidthM: 40, HeightM: 30, CellM: 0.5}}); err != nil {
		t.Fatal(err)
	}
	if m, err := st.GetPlanMeta(ctx, fl); err != nil || m != nil {
		t.Fatalf("no plan yet: %+v %v", m, err)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2000, 1500)))
	meta, err := fs.UploadPlan(ctx, fl, buf.Bytes(), "tester")
	if err != nil || meta.WidthPx != 2000 || meta.HeightPx != 1500 || meta.ETag == "" || meta.Transform != nil {
		t.Fatalf("upload: %+v %v", meta, err)
	}
	pts := []floorplan.ControlPoint{{Source: floorplan.Point{X: 0, Y: 1500}, Floor: floorplan.Point{}},
		{Source: floorplan.Point{X: 2000, Y: 0}, Floor: floorplan.Point{X: 40, Y: 30}}}
	if _, err := fs.Georeference(ctx, fl, mapsvc.GeorefInput{Points: pts}, false); err != nil {
		t.Fatal(err)
	}
	f, err := st.GetFloor(ctx, fl)
	if err != nil || f.Plan == nil || f.Plan.Transform == nil || f.Plan.Kind != "similarity" || f.Plan.RMSErrorM == nil {
		t.Fatalf("floor plan: %+v %v", f, err)
	}
	if q := f.Plan.Transform.Apply(floorplan.Point{X: 1000, Y: 750}); math.Abs(q.X-20) > 1e-9 || math.Abs(q.Y-15) > 1e-9 {
		t.Fatalf("stored transform maps the centre to %v", q)
	}
	data, ct, etag, err := st.GetPlanImage(ctx, fl)
	if err != nil || ct != "image/png" || etag != meta.ETag || len(data) == 0 {
		t.Fatalf("image: %s %s %v", ct, etag, err)
	}
	// A new image replaces the old one and its transform.
	buf.Reset()
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, 100, 80)))
	meta2, err := fs.UploadPlan(ctx, fl, buf.Bytes(), "tester")
	if err != nil || meta2.ETag == meta.ETag {
		t.Fatalf("re-upload: %+v %v", meta2, err)
	}
	if m, _ := st.GetPlanMeta(ctx, fl); m.Transform != nil || m.WidthPx != 100 {
		t.Fatalf("re-upload kept the transform: %+v", m)
	}
}

// REQ-016-12: the demo campus goes through the geometry document and reads back the same, and
// applying it again changes nothing but the version.
func TestSeedRoundTrip(t *testing.T) {
	st := openStore(t)
	ctx := store.WithTenant(context.Background(), "demo") // SPEC-017: new sites need a tenant
	file, err := seed.Load("../../deploy/seed/demo-campus.json")
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if err := seed.Apply(ctx, st, file); err != nil {
			t.Fatalf("apply %d: %v", pass, err)
		}
	}
	fs := mapsvc.NewFloors(st, nil)
	for _, b := range file.Buildings {
		for _, fl := range b.Floors {
			g, err := fs.GetGeometry(ctx, fl.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := fl.Geometry()
			if len(g.Walls) != len(want.Walls) || len(g.Zones) != len(want.Zones) {
				t.Fatalf("%s: %d walls, %d zones; want %d, %d", fl.ID, len(g.Walls), len(g.Zones), len(want.Walls), len(want.Zones))
			}
			for i, w := range want.Walls {
				for k := range w {
					if math.Abs(g.Walls[i][k]-w[k]) > 1e-6 {
						t.Fatalf("%s wall %d: %v, want %v", fl.ID, i, g.Walls[i], w)
					}
				}
			}
			byID := map[string]floorplan.Zone{}
			for _, z := range g.Zones {
				byID[z.ID] = z
			}
			for _, z := range want.Zones {
				got, ok := byID[z.ID]
				if !ok || got.Name != z.Name || got.Kind != z.Kind || got.Capacity != z.Capacity || len(got.Polygon) != len(z.Polygon) {
					t.Fatalf("%s zone %s: %+v, want %+v", fl.ID, z.ID, got, z)
				}
			}
			// Saving what was read is a no-op change.
			res, err := fs.SaveGeometry(ctx, fl.ID, mapsvc.GeometryInput{Version: g.Version, Walls: g.Walls, Zones: g.Zones})
			if err != nil {
				t.Fatal(err)
			}
			if c := res.Change; c.ZonesAdded+c.ZonesRemoved+c.ZonesChanged != 0 || c.WallsBefore != c.WallsAfter {
				t.Fatalf("%s: re-save changed %+v", fl.ID, c)
			}
		}
	}
}
