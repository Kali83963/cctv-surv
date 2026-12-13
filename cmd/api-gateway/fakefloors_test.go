package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"campusvision/internal/floorplan"
	"campusvision/internal/store"
)

// The fake store's sites, buildings, floor geometry and plans (SPEC-016). Sites and buildings
// match ListSites; a floor's grid lives in fakeStore.floors.

type fakePlan struct {
	meta store.PlanMeta
	data []byte
}

type fakeFloors struct {
	sites      map[string]bool
	siteTenant map[string]string // sites not listed are demo's
	buildings  map[string]string // building → site
	geometry   map[string]*store.Geometry
	plans      map[string]*fakePlan
	dataRange  map[string][2]time.Time // floors with analytics data
}

func (f *fakeStore) ff() *fakeFloors {
	if f.fl == nil {
		f.fl = &fakeFloors{sites: map[string]bool{"north": true, "south": true, "ned-main": true},
			siteTenant: map[string]string{"ned-main": "ned"},
			buildings:  map[string]string{"lib": "north", "gym": "north", "hall": "south", "ned-b": "ned-main"},
			geometry:   map[string]*store.Geometry{}, plans: map[string]*fakePlan{}, dataRange: map[string][2]time.Time{}}
	}
	return f.fl
}

func (f *fakeStore) SiteExists(ctx context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ff().sites[id] && !f.siteHidden(ctx, id), nil
}

func (f *fakeStore) UpsertSite(ctx context.Context, id, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ff().sites[id] && f.siteHidden(ctx, id) {
		return errRLS("sites")
	}
	if !f.ff().sites[id] {
		if t := store.TenantFrom(ctx); t != "" {
			f.ff().siteTenant[id] = t
		}
	}
	f.ff().sites[id] = true
	return nil
}

func (f *fakeStore) BuildingSite(ctx context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.ff().buildings[id]
	if !ok || f.siteHidden(ctx, s) {
		return "", store.ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) UpsertBuilding(ctx context.Context, id, siteID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.ff().buildings[id]; ok && f.siteHidden(ctx, s) {
		return errRLS("buildings")
	}
	f.ff().buildings[id] = siteID
	return nil
}

func (f *fakeStore) FloorMetaOf(ctx context.Context, id string) (*store.FloorMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.floors[id]
	if !ok || f.floorHidden(ctx, id) {
		return nil, store.ErrNotFound
	}
	return &store.FloorMeta{ID: id, BuildingID: fl.BuildingID, Name: fl.Name, Level: fl.Level,
		Grid: store.GridSpec{OriginX: fl.OriginX, OriginY: fl.OriginY, WidthM: fl.WidthM, HeightM: fl.HeightM, CellM: fl.CellM}}, nil
}

func (f *fakeStore) SaveFloorMeta(ctx context.Context, m store.FloorMeta) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.floorHidden(ctx, m.ID) {
		return errRLS("floors")
	}
	fl, ok := f.floors[m.ID]
	if !ok {
		fl = store.Floor{ID: m.ID, Version: 1}
	} else {
		fl.Version++
	}
	fl.BuildingID, fl.SiteID, fl.Name, fl.Level = m.BuildingID, f.ff().buildings[m.BuildingID], m.Name, m.Level
	fl.OriginX, fl.OriginY, fl.WidthM, fl.HeightM, fl.CellM = m.Grid.OriginX, m.Grid.OriginY, m.Grid.WidthM, m.Grid.HeightM, m.Grid.CellM
	f.floors[m.ID] = fl
	f.version++
	return nil
}

func (f *fakeStore) FloorDataRange(_ context.Context, id string) (*time.Time, *time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.ff().dataRange[id]
	if !ok {
		return nil, nil, nil
	}
	return &r[0], &r[1], nil
}

func (f *fakeStore) GetGeometry(ctx context.Context, id string) (*store.Geometry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.floors[id]
	if !ok || f.floorHidden(ctx, id) {
		return nil, store.ErrNotFound
	}
	g := store.Geometry{FloorID: id, Version: max(fl.Version, 1), Walls: []floorplan.Wall{}, Zones: []floorplan.Zone{},
		Grid: store.GridSpec{OriginX: fl.OriginX, OriginY: fl.OriginY, WidthM: fl.WidthM, HeightM: fl.HeightM, CellM: fl.CellM}}
	if cur := f.ff().geometry[id]; cur != nil {
		g.Walls, g.Zones = cur.Walls, cur.Zones
	}
	return &g, nil
}

func (f *fakeStore) SaveGeometry(ctx context.Context, id string, version int, walls []floorplan.Wall, zones []floorplan.Zone) (int, store.GeometryChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.floors[id]
	if !ok || f.floorHidden(ctx, id) {
		return 0, store.GeometryChange{}, store.ErrNotFound
	}
	cur := max(fl.Version, 1)
	if cur != version {
		return cur, store.GeometryChange{}, store.ErrVersionConflict
	}
	ch := store.GeometryChange{WallsAfter: len(walls), ZonesAdded: len(zones)}
	if old := f.ff().geometry[id]; old != nil {
		ch.WallsBefore = len(old.Walls)
	}
	f.ff().geometry[id] = &store.Geometry{Walls: walls, Zones: zones}
	fl.Version = cur + 1
	f.floors[id] = fl
	f.version++
	return fl.Version, ch, nil
}

func (f *fakeStore) SavePlan(ctx context.Context, id string, img floorplan.Image, _ string) (*store.PlanMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.floors[id]; !ok || f.floorHidden(ctx, id) {
		return nil, store.ErrNotFound
	}
	sum := sha256.Sum256(img.Data)
	p := &fakePlan{data: img.Data, meta: store.PlanMeta{ContentType: img.ContentType, WidthPx: img.Width, HeightPx: img.Height,
		UpdatedAt: time.Now(), ETag: `"` + hex.EncodeToString(sum[:16]) + `"`}}
	f.ff().plans[id] = p
	m := p.meta
	return &m, nil
}

func (f *fakeStore) GetPlanMeta(ctx context.Context, id string) (*store.PlanMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.ff().plans[id]
	if p == nil || f.floorHidden(ctx, id) {
		return nil, nil
	}
	m := p.meta
	return &m, nil
}

func (f *fakeStore) GetPlanImage(ctx context.Context, id string) ([]byte, string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.ff().plans[id]
	if p == nil || f.floorHidden(ctx, id) {
		return nil, "", "", store.ErrNotFound
	}
	return p.data, p.meta.ContentType, p.meta.ETag, nil
}

func (f *fakeStore) SetPlanGeoref(ctx context.Context, id string, fit floorplan.Fit, points []floorplan.ControlPoint) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.ff().plans[id]
	if p == nil || f.floorHidden(ctx, id) {
		return store.ErrNotFound
	}
	t, rms := fit.Transform, fit.RMSErrorM
	p.meta.Transform, p.meta.Kind, p.meta.RMSErrorM = &t, string(fit.Kind), &rms
	p.meta.Points, _ = json.Marshal(points)
	return nil
}
