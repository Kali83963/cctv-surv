package mapsvc

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"campusvision/internal/floorplan"
	"campusvision/internal/store"
)

var testGrid = store.GridSpec{WidthM: 40, HeightM: 30, CellM: 0.5}

func zone(id string, poly ...[2]float64) floorplan.Zone {
	return floorplan.Zone{ID: id, Name: "Zone " + id, Kind: "study", Capacity: 10, Polygon: poly}
}

var square = [][2]float64{{1, 1}, {5, 1}, {5, 5}, {1, 5}}

// REQ-016-6: every problem is reported, pointing at its wall or zone; valid geometry passes,
// including points up to 0.5 m outside the floor.
func TestGeometryValidation(t *testing.T) {
	ok := GeometryInput{Walls: []floorplan.Wall{{0, 0, 40, 0}, {-0.4, 30.4, 10, 30}}, Zones: []floorplan.Zone{zone("a", square...)}}
	if ps := ValidateGeometry(ok, testGrid); len(ps) != 0 {
		t.Fatalf("valid geometry: %+v", ps)
	}
	bowtie := zone("bow", [2]float64{0, 0}, [2]float64{6, 4}, [2]float64{6, 0}, [2]float64{0, 2}) // area 6 m², edges cross
	bad := GeometryInput{
		Walls: []floorplan.Wall{{1, 1, 1.005, 1}, {0, 0, 41, 0}},
		Zones: []floorplan.Zone{
			zone("Upper", square...),
			zone("a", square...), zone("a", square...),
			{ID: "k", Name: "K", Kind: "pool", Polygon: square},
			{ID: "c", Name: "C", Kind: "hall", Capacity: -1, Polygon: square},
			zone("tiny", [2]float64{1, 1}, [2]float64{1.5, 1}, [2]float64{1.5, 1.5}),
			zone("out", [2]float64{1, 1}, [2]float64{50, 1}, [2]float64{50, 5}),
			zone("two", [2]float64{1, 1}, [2]float64{2, 2}),
			bowtie,
			{ID: "noname", Kind: "office", Polygon: square},
		},
	}
	want := []string{
		"wall 0 shorter than 1 cm", "wall 1 outside",
		"zone 0 id must match", "zone 2 id \"a\" is also zone 1", "zone 3 kind must be", "zone 4 capacity",
		"zone 5 area under", "zone 6 outside", "zone 7 needs 3", "zone 8 edges cross", "zone 9 name is required",
	}
	ps := ValidateGeometry(bad, testGrid)
	got := make([]string, len(ps))
	for i, p := range ps {
		got[i] = p.Item + " " + strconv.Itoa(p.Index) + " " + p.Message
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || strings.HasPrefix(g, w)
		}
		if !found {
			t.Errorf("missing %q in %q", w, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d problems, want %d: %q", len(got), len(want), got)
	}
	// Limits are checked first, on their own.
	many := GeometryInput{Walls: make([]floorplan.Wall, floorplan.MaxWalls+1)}
	if ps := ValidateGeometry(many, testGrid); len(ps) != 1 || ps[0].Item != "floor" {
		t.Fatalf("too many walls: %+v", ps)
	}
	err := error(&ValidationError{Problems: ps})
	if !errors.Is(err, ErrInvalid) {
		t.Fatal("ValidationError is not ErrInvalid")
	}
}

// geomStore is a FloorStore holding one floor's geometry; other methods are not used.
type geomStore struct {
	FloorStore
	g     store.Geometry
	saves int
}

func (s *geomStore) GetGeometry(context.Context, string) (*store.Geometry, error) {
	g := s.g
	return &g, nil
}

func (s *geomStore) SaveGeometry(_ context.Context, _ string, version int, walls []floorplan.Wall, zones []floorplan.Zone) (int, store.GeometryChange, error) {
	if version != s.g.Version {
		return s.g.Version, store.GeometryChange{}, store.ErrVersionConflict
	}
	s.saves++
	s.g.Version++
	s.g.Walls, s.g.Zones = walls, zones
	return s.g.Version, store.GeometryChange{WallsAfter: len(walls)}, nil
}

func (s *geomStore) ListCameras(context.Context, string) ([]store.Camera, error) { return nil, nil }

// REQ-016-6: a save at a version other than the floor's is a conflict and stores nothing, even
// when the store sees the race (another save between the read and the write).
func TestGeometryVersionConflict(t *testing.T) {
	st := &geomStore{g: store.Geometry{FloorID: "f", Version: 3, Grid: testGrid}}
	f := NewFloors(st, nil)
	ctx := context.Background()
	in := GeometryInput{Version: 3, Walls: []floorplan.Wall{{0, 0, 10, 0}}}
	res, err := f.SaveGeometry(ctx, "f", in)
	if err != nil || res.Version != 4 || st.saves != 1 {
		t.Fatalf("save: %+v %v", res, err)
	}
	if _, err := f.SaveGeometry(ctx, "f", in); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "version 4") || st.saves != 1 {
		t.Fatalf("stale save: %v (saves %d)", err, st.saves)
	}
	// The store refuses a save that raced past the service's own check.
	racing := &racingStore{geomStore: st}
	if _, err := NewFloors(racing, nil).SaveGeometry(ctx, "f", GeometryInput{Version: 4}); !errors.Is(err, ErrConflict) || st.saves != 1 {
		t.Fatalf("race: %v", err)
	}
	// Invalid geometry at the right version is not stored either.
	if _, err := f.SaveGeometry(ctx, "f", GeometryInput{Version: 4, Walls: []floorplan.Wall{{0, 0, 99, 0}}}); !errors.Is(err, ErrInvalid) || st.saves != 1 {
		t.Fatalf("invalid: %v", err)
	}
}

// racingStore bumps the version between GetGeometry and SaveGeometry, like a concurrent save.
type racingStore struct{ *geomStore }

func (r *racingStore) SaveGeometry(ctx context.Context, id string, version int, walls []floorplan.Wall, zones []floorplan.Zone) (int, store.GeometryChange, error) {
	r.g.Version++
	defer func() { r.g.Version-- }()
	return r.geomStore.SaveGeometry(ctx, id, version, walls, zones)
}
