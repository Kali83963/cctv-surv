package seed

import (
	"context"
	"fmt"
	"log/slog"

	"campusvision/internal/mapsvc"
	"campusvision/internal/store"
)

// Apply upserts everything in f (idempotent). REQ-001-6
func Apply(ctx context.Context, st *store.Store, f *File) error {
	svc := mapsvc.New(st)
	if err := st.UpsertSite(ctx, f.Site.ID, f.Site.Name, f.Site.Timezone); err != nil {
		return fmt.Errorf("site: %w", err)
	}
	for _, b := range f.Buildings {
		if err := st.UpsertBuilding(ctx, b.ID, f.Site.ID, b.Name); err != nil {
			return fmt.Errorf("building %s: %w", b.ID, err)
		}
		for _, fl := range b.Floors {
			if err := st.UpsertFloor(ctx, store.FloorInput{
				ID: fl.ID, BuildingID: b.ID, Name: fl.Name, Level: fl.Level,
				OriginX: fl.OriginX, OriginY: fl.OriginY, WidthM: fl.WidthM, HeightM: fl.HeightM,
				CellM: fl.CellM, Walls: fl.Walls,
			}); err != nil {
				return fmt.Errorf("floor %s: %w", fl.ID, err)
			}
			for _, z := range fl.Zones {
				if err := st.UpsertZone(ctx, z.ID, fl.ID, z.Name, z.Kind, z.Capacity, z.Poly()); err != nil {
					return fmt.Errorf("zone %s: %w", z.ID, err)
				}
			}
			if err := st.RecomputeWalkable(ctx, fl.ID); err != nil {
				return fmt.Errorf("walkable %s: %w", fl.ID, err)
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
