package seed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"campusvision/internal/floorplan"
	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

// Apply upserts everything in f (idempotent). Floors, walls and zones go through the same
// validation and transaction as the floor editor. st is a system connection; the file's tenant
// is created when missing and every row is written in it. A site that belongs to another
// tenant is refused. REQ-001-6, REQ-016-12, REQ-017-10
func Apply(ctx context.Context, st *store.Store, f *File) error {
	tenant := DefaultTenant
	if f.Tenant != nil {
		tenant = *f.Tenant
	}
	if err := st.EnsureTenant(ctx, store.Tenant{ID: tenant.ID, Name: tenant.Name, Timezone: tenant.Timezone}); err != nil {
		return fmt.Errorf("tenant: %w", err)
	}
	switch owner, err := st.SiteTenant(ctx, f.Site.ID); {
	case err == nil && owner != tenant.ID:
		return fmt.Errorf("site %s belongs to tenant %s, not %s", f.Site.ID, owner, tenant.ID)
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("site: %w", err)
	}
	ctx = store.WithTenant(ctx, tenant.ID)
	svc := mapsvc.New(st)
	floors := mapsvc.NewFloors(st, svc)
	if err := floors.UpsertSite(ctx, f.Site.ID, f.Site.Name, f.Site.Timezone); err != nil {
		return fmt.Errorf("site: %w", err)
	}
	for _, b := range f.Buildings {
		if err := floors.UpsertBuilding(ctx, b.ID, f.Site.ID, b.Name); err != nil {
			return fmt.Errorf("building %s: %w", b.ID, err)
		}
		for _, fl := range b.Floors {
			cell := fl.CellM
			if cell <= 0 {
				cell = 0.5
			}
			if err := floors.UpsertFloor(ctx, store.FloorMeta{ID: fl.ID, BuildingID: b.ID, Name: fl.Name, Level: fl.Level,
				Grid: store.GridSpec{OriginX: fl.OriginX, OriginY: fl.OriginY, WidthM: fl.WidthM, HeightM: fl.HeightM, CellM: cell}}); err != nil {
				return fmt.Errorf("floor %s: %w", fl.ID, err)
			}
			if err := applyGeometry(ctx, floors, fl); err != nil {
				return fmt.Errorf("floor %s geometry: %w", fl.ID, err)
			}
			for _, c := range fl.Cameras {
				pose := c.Pose
				if _, err := svc.UpsertCamera(ctx, mapsvc.CameraInput{
					ID: c.ID, SiteID: f.Site.ID, FloorID: fl.ID, Name: c.Name, Vendor: c.Vendor, Model: c.Model,
					StreamURL: c.StreamURL, AnalyticsFPS: c.AnalyticsFPS, MaxRangeM: c.MaxRangeM,
					Simulated: c.Simulated, Pose: &pose,
				}); err != nil {
					return fmt.Errorf("camera %s: %w", c.ID, err)
				}
			}
			// The walls may have changed: cameras added outside the seed need their FOVs too. REQ-015-3
			n, err := svc.RecomputeFloor(ctx, fl.ID)
			if err != nil {
				return fmt.Errorf("recompute FOVs %s: %w", fl.ID, err)
			}
			slog.Info("seeded floor", "floor", fl.ID, "zones", len(fl.Zones), "cameras", len(fl.Cameras), "fovs_recomputed", n)
		}
	}
	return nil
}

// Geometry returns a seed floor's walls and zones as a geometry document. REQ-016-12
func (fl Floor) Geometry() mapsvc.GeometryInput {
	in := mapsvc.GeometryInput{Walls: []floorplan.Wall{}, Zones: []floorplan.Zone{}}
	for _, w := range fl.Walls {
		in.Walls = append(in.Walls, floorplan.Wall{w[0][0], w[0][1], w[1][0], w[1][1]})
	}
	for _, z := range fl.Zones {
		fz := floorplan.Zone{ID: z.ID, Name: z.Name, Kind: z.Kind, Capacity: z.Capacity}
		for _, p := range z.Polygon {
			fz.Polygon = append(fz.Polygon, p)
		}
		in.Zones = append(in.Zones, fz)
	}
	return in
}

func applyGeometry(ctx context.Context, floors *mapsvc.Floors, fl Floor) error {
	cur, err := floors.GetGeometry(ctx, fl.ID)
	if err != nil {
		return err
	}
	in := fl.Geometry()
	in.Version = cur.Version
	_, err = floors.SaveGeometry(ctx, fl.ID, in)
	return err
}
