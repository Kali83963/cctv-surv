//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"campusvision/internal/config"
	"campusvision/internal/geo"
	"campusvision/internal/recording"
)

// tenantTables are the tables of REQ-017-2.
var tenantTables = []string{"sites", "buildings", "floors", "zones", "cameras", "camera_secrets", "floor_plans",
	"analysis_jobs", "recordings", "recording_stats", "audit_log"}

// The test tenants are fixed: audit records reference them and the log is append-only.
const itA, itB = "it-a", "it-b"

// openApp connects as cv_app, the gateway's role. extra is appended to the DSN's query.
func openApp(t *testing.T, extra string) *Store {
	t.Helper()
	dsn := config.Load().DatabaseURL
	if extra != "" {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + extra
	}
	st, err := OpenApp(context.Background(), dsn, AppRole)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// tenantCampus is one tenant's site with a row in every tenant table.
type tenantCampus struct {
	tenant, site, building, floor, zone, camera, job, path string
}

func makeCampus(t *testing.T, sys *Store, tenant, sfx string) tenantCampus {
	t.Helper()
	c := tenantCampus{tenant: tenant, site: tenant + "-s-" + sfx, building: tenant + "-b-" + sfx, floor: tenant + "-f-" + sfx,
		zone: tenant + "-z-" + sfx, camera: tenant + "-c-" + sfx, job: tenant + "-j-" + sfx, path: tenant + "/seg-" + sfx + ".mp4"}
	ctx := WithTenant(context.Background(), tenant)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = sys.Pool.Exec(bg, `DELETE FROM recordings WHERE path=$1`, c.path)
		_, _ = sys.Pool.Exec(bg, `DELETE FROM recording_stats WHERE camera_id=$1`, c.camera)
		_, _ = sys.Pool.Exec(bg, `DELETE FROM analysis_jobs WHERE id=$1`, c.job)
		_, _ = sys.Pool.Exec(bg, `DELETE FROM floor_frames_1s WHERE floor_id=$1`, c.floor)
		_, _ = sys.Pool.Exec(bg, `DELETE FROM sites WHERE id=$1`, c.site)
	})
	must(sys.EnsureTenant(ctx, Tenant{ID: tenant, Name: "Integration " + tenant}))
	must(sys.UpsertSite(ctx, c.site, "IT "+tenant, "UTC"))
	must(sys.UpsertBuilding(ctx, c.building, c.site, "B"))
	must(sys.SaveFloorMeta(ctx, FloorMeta{ID: c.floor, BuildingID: c.building, Name: "F", Grid: GridSpec{WidthM: 20, HeightM: 10, CellM: 0.5}}))
	_, err := sys.Pool.Exec(ctx, `INSERT INTO zones(id, floor_id, name, geom) VALUES ($1, $2, 'z', ST_GeomFromText('POLYGON((0 0,1 0,1 1,0 1,0 0))', 0))`,
		c.zone, c.floor)
	must(err)
	must(sys.UpsertCamera(ctx, CameraRow{ID: c.camera, FloorID: c.floor, Name: c.camera, AnalyticsFPS: 5, MaxRangeM: 10,
		Position: geo.Point{X: 1, Y: 1}, Homography: geo.Homography{1, 0, 0, 0, 1, 0, 0, 0, 1}, ImageW: 640, ImageH: 360}, RawFOV{}))
	must(sys.SetCameraSecret(ctx, c.camera, SealedSecret{Ciphertext: []byte{1}, Nonce: []byte{2}}))
	_, err = sys.Pool.Exec(ctx, `INSERT INTO floor_plans(floor_id, content_type, width_px, height_px, data, etag)
		VALUES ($1, 'image/png', 1, 1, '\x00', 'e')`, c.floor)
	must(err)
	now := time.Now().UTC().Truncate(time.Second)
	must(sys.CreateJob(ctx, Job{ID: c.job, SiteID: c.site, FloorID: c.floor, From: now.Add(-time.Hour), To: now}))
	must(sys.UpsertSegment(ctx, recording.Segment{CameraID: c.camera, Path: c.path, TStart: now.Add(-time.Minute), TEnd: now,
		Bytes: 1, ModTime: now}))
	_, err = sys.Pool.Exec(ctx, `INSERT INTO recording_stats(camera_id, bytes) VALUES ($1, 1)`, c.camera)
	must(err)
	must(sys.WriteAudit(ctx, AuditRecord{ActorSub: "it", Action: "it.tenant." + sfx, Outcome: OutcomeOK, TenantID: tenant}))
	_, err = sys.Pool.Exec(ctx, `INSERT INTO floor_frames_1s(ts, floor_id, job_id, total) VALUES ($1, $2, '', 3)`, now.Add(-time.Minute), c.floor)
	must(err)
	return c
}

func count(t *testing.T, st *Store, ctx context.Context, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// REQ-017-2: every tenant table has a tenant_id referencing tenants (NOT NULL except the audit
// log's platform events); existing rows were assigned to demo; a row cannot take a tenant other
// than its parent's, and a building cannot move to another tenant's site.
func TestTenantColumns(t *testing.T) {
	sys := openTest(t)
	ctx := context.Background()
	for _, tbl := range tenantTables {
		var nullable string
		err := sys.Pool.QueryRow(ctx, `SELECT is_nullable FROM information_schema.columns
			WHERE table_schema='public' AND table_name=$1 AND column_name='tenant_id'`, tbl).Scan(&nullable)
		if err != nil {
			t.Fatalf("%s.tenant_id: %v", tbl, err)
		}
		if want := map[bool]string{true: "YES", false: "NO"}[tbl == "audit_log"]; nullable != want {
			t.Errorf("%s.tenant_id nullable=%s, want %s", tbl, nullable, want)
		}
	}
	var demo string
	if err := sys.Pool.QueryRow(ctx, `SELECT name FROM tenants WHERE id='demo'`).Scan(&demo); err != nil {
		t.Fatalf("tenant demo: %v", err)
	}
	if owner, err := sys.SiteTenant(ctx, "main-campus"); err == nil && owner != "demo" {
		t.Errorf("the seeded demo campus belongs to %s", owner)
	}

	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	a, b := makeCampus(t, sys, itA, sfx), makeCampus(t, sys, itB, sfx)
	for _, tbl := range tenantTables[1:] {
		if tbl == "audit_log" {
			continue
		}
		var col string
		switch tbl {
		case "buildings":
			col = "site_id"
		case "floors":
			col = "building_id"
		case "zones", "cameras", "floor_plans", "analysis_jobs":
			col = "floor_id"
		default:
			col = "camera_id"
		}
		parent := map[string]string{"site_id": a.site, "building_id": a.building, "floor_id": a.floor, "camera_id": a.camera}[col]
		if n := count(t, sys, ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s=$1 AND tenant_id<>$2`, tbl, col), parent, itA); n != 0 {
			t.Errorf("%s: %d rows under %s's %s with another tenant", tbl, n, itA, col)
		}
		if n := count(t, sys, ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s=$1 AND tenant_id=$2`, tbl, col), parent, itA); n == 0 {
			t.Errorf("%s: the trigger gave the test row no tenant", tbl)
		}
	}
	refused := func(name, q string, args ...any) {
		t.Helper()
		_, err := sys.Pool.Exec(ctx, q, args...)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23514" || !strings.Contains(pe.Message, "tenant mismatch") {
			t.Errorf("%s: %v, want a tenant mismatch", name, err)
		}
	}
	refused("building with another tenant than its site",
		`INSERT INTO buildings(id, site_id, name, tenant_id) VALUES ($1, $2, 'x', $3)`, "it-x-"+sfx, a.site, itB)
	refused("building moved to another tenant's site", `UPDATE buildings SET site_id=$2 WHERE id=$1`, a.building, b.site)
	refused("camera moved to another tenant's floor", `UPDATE cameras SET floor_id=$2 WHERE id=$1`, a.camera, b.floor)
	// A segment of an unknown camera is not indexed: it has no tenant.
	if err := sys.UpsertSegment(ctx, recording.Segment{CameraID: "no-such-camera-" + sfx, Path: "x/" + sfx, TStart: time.Now(),
		TEnd: time.Now(), ModTime: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, sys, ctx, `SELECT count(*) FROM recordings WHERE path=$1`, "x/"+sfx); n != 0 {
		t.Errorf("a segment of an unknown camera was stored")
	}
}

// REQ-017-3, REQ-017-5, REQ-017-8: as cv_app bound to tenant A, no row of tenant B is visible
// in any tenant table, B's rows cannot be written, and an analytics read of B's floor is
// empty; without a tenant nothing is visible; sessions are not readable at all.
func TestRLSIsolation(t *testing.T) {
	sys := openTest(t)
	app := openApp(t, "")
	sfx := fmt.Sprintf("%d", time.Now().UnixNano()%1e9)
	a, b := makeCampus(t, sys, itA, sfx), makeCampus(t, sys, itB, sfx)
	ctxA, none := WithTenant(context.Background(), itA), context.Background()
	for _, tbl := range tenantTables {
		if n := count(t, app, ctxA, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id IS DISTINCT FROM $1`, tbl), itA); n != 0 {
			t.Errorf("%s: tenant A sees %d rows of other tenants", tbl, n)
		}
		if n := count(t, app, ctxA, fmt.Sprintf(`SELECT count(*) FROM %s`, tbl)); n == 0 {
			t.Errorf("%s: tenant A sees none of its rows", tbl)
		}
		if n := count(t, app, none, fmt.Sprintf(`SELECT count(*) FROM %s`, tbl)); n != 0 {
			t.Errorf("%s: without a tenant cv_app sees %d rows", tbl, n)
		}
	}
	// Reads by id of B's objects find nothing.
	if _, err := app.GetFloor(ctxA, b.floor); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetFloor of B as A: %v", err)
	}
	if _, err := app.GetCamera(ctxA, b.camera); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetCamera of B as A: %v", err)
	}
	if _, err := app.GetFloor(ctxA, a.floor); err != nil {
		t.Errorf("GetFloor of A as A: %v", err)
	}
	// Analytics have no tenant column: the floor guard keeps B's data out (REQ-017-5).
	from, to := time.Now().Add(-2*time.Hour), time.Now().Add(time.Minute)
	if hm, err := app.GetHeatmap(ctxA, b.floor, "", "occupancy", from, to, 0.5); err != nil || hm.Frames != 0 {
		t.Errorf("heatmap of B's floor as A: %+v %v", hm, err)
	}
	if ts, err := app.GetTimeSeries(ctxA, b.floor, "", from, to, 60); err != nil || len(ts.Total) != 0 {
		t.Errorf("time series of B's floor as A: %+v %v", ts, err)
	}
	if hm, err := app.GetHeatmap(ctxA, a.floor, "", "occupancy", from, to, 0.5); err != nil || hm.Frames != 1 {
		t.Errorf("heatmap of A's own floor: %+v %v", hm, err)
	}
	// The rollup tier (continuous aggregates) is readable by cv_app.
	for _, v := range []string{"occupancy_1m", "zone_occupancy_1m", "floor_frames_1m"} {
		count(t, app, ctxA, fmt.Sprintf(`SELECT count(*) FROM %s WHERE floor_id=$1`, v), a.floor)
	}
	if _, err := app.GetHeatmap(ctxA, a.floor, "", "occupancy", from.Add(-72*time.Hour), to, 0.5); err != nil {
		t.Errorf("rollup heatmap as cv_app: %v", err)
	}
	// Writes: B's rows are invisible to UPDATE and DELETE; inserting as B is refused; an upsert
	// of B's id reports the id taken (D5).
	for _, q := range []string{`UPDATE cameras SET name='x' WHERE id=$1`, `DELETE FROM zones WHERE floor_id=(SELECT floor_id FROM cameras WHERE id=$1)`,
		`DELETE FROM cameras WHERE id=$1`} {
		tag, err := app.Pool.Exec(ctxA, q, b.camera)
		if err != nil || tag.RowsAffected() != 0 {
			t.Errorf("%s as A: %v rows=%d", q, err, tag.RowsAffected())
		}
	}
	if _, err := app.Pool.Exec(ctxA, `INSERT INTO sites(id, name, tenant_id) VALUES ($1, 'x', $2)`, "it-y-"+sfx, itB); err == nil {
		t.Error("cv_app inserted a site of another tenant")
	}
	if err := app.UpsertSite(ctxA, b.site, "Mine", "UTC"); !IDTaken(err) {
		t.Errorf("upsert of B's site id as A: %v, want id taken", err)
	}
	if err := app.UpsertBuilding(ctxA, b.building, a.site, "Mine"); !IDTaken(err) {
		t.Errorf("upsert of B's building id as A: %v, want id taken", err)
	}
	if err := app.UpsertSite(none, "it-z-"+sfx, "x", "UTC"); err == nil {
		t.Error("cv_app without a tenant created a site")
	}
	// The audit log: A reads its own records only and cannot write.
	recs, err := app.ListAudit(ctxA, AuditFilter{From: from, To: to, Action: "it.tenant." + sfx})
	if err != nil || len(recs) != 1 || recs[0].TenantID != itA {
		t.Errorf("audit as A: %+v %v", recs, err)
	}
	if err := app.WriteAudit(ctxA, AuditRecord{ActorSub: "x", Action: "x", Outcome: OutcomeOK}); err == nil {
		t.Error("cv_app wrote the audit log")
	}
	// Tenants: A sees itself only; sessions are not readable.
	if ts, err := app.ListTenants(ctxA); err != nil || len(ts) != 1 || ts[0].ID != itA {
		t.Errorf("tenants as A: %+v %v", ts, err)
	}
	if _, err := app.Pool.Exec(ctxA, `SELECT count(*) FROM auth_sessions`); err == nil {
		t.Error("cv_app read auth_sessions")
	}
	// A system connection sees both.
	if n := count(t, sys, none, `SELECT count(*) FROM sites WHERE id IN ($1, $2)`, a.site, b.site); n != 2 {
		t.Errorf("system connection sees %d of the two sites", n)
	}
}

// REQ-017-4: a released connection carries no tenant, and 200 interleaved requests of two
// tenants on a small pool never see each other's tenant.
func TestTenantConnReset(t *testing.T) {
	openTest(t) // migrations
	one := openApp(t, "pool_max_conns=1")
	ctxA := WithTenant(context.Background(), itA)
	setting := func(st *Store, ctx context.Context) string {
		var s string
		if err := st.Pool.QueryRow(ctx, `SELECT COALESCE(current_setting('app.tenant_id', true), '')`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := setting(one, ctxA); s != itA {
		t.Fatalf("bound connection carries %q", s)
	}
	conn, err := one.Pool.Acquire(ctxA)
	if err != nil {
		t.Fatal(err)
	}
	conn.Release()
	// The pool has one connection: this is the same one, after release.
	if s := setting(one, context.Background()); s != "" {
		t.Fatalf("released connection still carries %q", s)
	}
	var role string
	if err := one.Pool.QueryRow(ctxA, `SELECT current_user`).Scan(&role); err != nil || role != AppRole {
		t.Fatalf("connection runs as %q: %v", role, err)
	}

	pool := openApp(t, "pool_max_conns=4")
	var wg sync.WaitGroup
	errs := make(chan string, 200)
	for i := range 200 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tenant := []string{itA, itB}[i%2]
			ctx := WithTenant(context.Background(), tenant)
			var got string
			var foreign int
			err := pool.Pool.QueryRow(ctx, `SELECT current_setting('app.tenant_id', true),
				(SELECT count(*) FROM tenants WHERE id <> current_setting('app.tenant_id', true))`).Scan(&got, &foreign)
			if err != nil || got != tenant || foreign != 0 {
				errs <- fmt.Sprintf("request %d as %s: setting %q, foreign tenants %d, %v", i, tenant, got, foreign, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}
