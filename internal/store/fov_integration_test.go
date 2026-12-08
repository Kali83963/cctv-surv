//go:build integration

package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"campusvision/internal/config"
	"campusvision/internal/geo"
	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), config.Load().DatabaseURL)
	if err != nil {
		t.Skipf("no database: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

// zoneOverlap is the area of a camera's stored FOV inside a zone, in m².
func zoneOverlap(t *testing.T, st *store.Store, camID, zoneID string) float64 {
	t.Helper()
	var a float64
	if err := st.Pool.QueryRow(context.Background(), `SELECT COALESCE(ST_Area(ST_Intersection(c.fov, z.geom)), 0)
		FROM cameras c, zones z WHERE c.id=$1 AND z.id=$2`, camID, zoneID).Scan(&a); err != nil {
		t.Fatal(err)
	}
	return a
}

// REQ-015-2, REQ-015-3: stale FOVs are recomputed once with the walls, bumping updated_at; the
// demo cam-hall-nw no longer covers the study rooms, which its unoccluded footprint reaches.
func TestFOVRecomputedWithWalls(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	if _, err := st.GetCamera(ctx, "cam-hall-nw"); err != nil {
		t.Skipf("demo campus not seeded: %v", err)
	}
	svc := mapsvc.New(st)
	// A test camera in the reading hall looking east through the wall into the study rooms.
	id := fmt.Sprintf("it-fov-%d", time.Now().UnixNano()%1e9)
	t.Cleanup(func() { _, _ = st.Pool.Exec(context.Background(), `DELETE FROM cameras WHERE id=$1`, id) })
	pose := geo.CameraPose{X: 20, Y: 34, HeightM: 4, YawDeg: 0, TiltDeg: 15, HFOVDeg: 70, ImageW: 1280, ImageH: 720}
	if _, err := svc.UpsertCamera(ctx, mapsvc.CameraInput{ID: id, FloorID: "library-g", Pose: &pose, MaxRangeM: 30, Simulated: true}); err != nil {
		t.Fatal(err)
	}
	if a := zoneOverlap(t, st, id, "lib-study"); a > 0.5 {
		t.Fatalf("new camera sees %.1f m² of the study rooms through the wall", a)
	}
	// Make it legacy: version 1 with the unoccluded footprint, as stored before SPEC-015.
	raw := mapsvc.RawFOV(pose.ImageToGround(), pose.ImageW, pose.ImageH, nil, pose.Position(), 30, nil)
	if _, err := st.Pool.Exec(ctx, `UPDATE cameras SET fov_version=1, fov=ST_Multi(ST_GeomFromText($2, 0)),
		updated_at=now() - interval '1 hour' WHERE id=$1`, id, raw.FOV); err != nil {
		t.Fatal(err)
	}
	if a := zoneOverlap(t, st, id, "lib-study"); a < 20 {
		t.Fatalf("test geometry: unoccluded footprint covers only %.1f m² of the study rooms", a)
	}
	updatedAt := func(id string) time.Time {
		var ts time.Time
		if err := st.Pool.QueryRow(ctx, `SELECT updated_at FROM cameras WHERE id=$1`, id).Scan(&ts); err != nil {
			t.Fatal(err)
		}
		return ts
	}
	before := updatedAt(id)
	n, err := svc.RecomputeStale(ctx)
	if err != nil || n < 1 {
		t.Fatalf("recompute: %d %v", n, err)
	}
	t.Logf("recomputed %d cameras", n)
	after := updatedAt(id)
	if !after.After(before) || zoneOverlap(t, st, id, "lib-study") > 0.5 {
		t.Fatalf("not recomputed: updated_at %v → %v, study %.1f m²", before, after, zoneOverlap(t, st, id, "lib-study"))
	}
	if stale, err := st.StaleFOVCameras(ctx); err != nil || len(stale) != 0 {
		t.Fatalf("still stale: %v %v", stale, err)
	}
	// Once: a second run touches nothing.
	if n, err := svc.RecomputeStale(ctx); err != nil || n != 0 || !updatedAt(id).Equal(after) {
		t.Fatalf("second run: %d %v", n, err)
	}

	// The demo cam-cafe looks across the cafeteria towards the study rooms: unoccluded, it covers
	// much of them; with the walls, only what it sees through the door between them remains.
	cafe, err := st.GetCamera(ctx, "cam-cafe")
	if err != nil {
		t.Fatal(err)
	}
	raw = mapsvc.RawFOV(cafe.Homography, cafe.ImageW, cafe.ImageH, cafe.ROI, cafe.Position, cafe.MaxRangeM, nil)
	open, err := st.ClipFOV(ctx, "library-g", raw, cafe.Position, cafe.MaxRangeM)
	if err != nil {
		t.Fatal(err)
	}
	var unoccluded float64
	if err := st.Pool.QueryRow(ctx, `SELECT ST_Area(ST_Intersection(ST_SetSRID(ST_GeomFromGeoJSON($1), 0), geom)) FROM zones WHERE id='lib-study'`,
		string(open)).Scan(&unoccluded); err != nil {
		t.Fatal(err)
	}
	stored := zoneOverlap(t, st, "cam-cafe", "lib-study")
	t.Logf("cam-cafe in the study rooms: unoccluded %.1f m², stored %.1f m²", unoccluded, stored)
	if unoccluded < 50 || stored > 0.15*unoccluded {
		t.Fatalf("cam-cafe study rooms: unoccluded %.1f m², stored %.1f m²", unoccluded, stored)
	}
	// What remains is seen through the door (x 40–44 on the wall y = 28).
	vis := geo.Visibility(cafe.Position, []geo.Segment{
		{A: geo.Point{X: 30, Y: 28}, B: geo.Point{X: 40, Y: 28}}, {A: geo.Point{X: 44, Y: 28}, B: geo.Point{X: 60, Y: 28}}}, cafe.MaxRangeM)
	m := cafe.FOVPolygons()
	for x := 30.25; x < 60; x += 0.5 {
		for y := 28.75; y < 40; y += 0.5 {
			if p := (geo.Point{X: x, Y: y}); m.Contains(p) && !vis.Contains(p) {
				t.Fatalf("cam-cafe covers %v, hidden by the study-room wall", p)
			}
		}
	}
}
