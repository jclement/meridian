package geocode

import (
	"container/list"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
)

func TestContextCacheEvictsByWeightAndRecency(t *testing.T) {
	cache := contextLRU[int, string]{entries: make(map[int]*list.Element), budget: 6}
	cache.put(1, "first", 2)
	cache.put(2, "second", 2)
	cache.put(3, "third", 2)
	if got, ok := cache.get(1); !ok || got != "first" {
		t.Fatalf("first entry = %q, %t", got, ok)
	}
	cache.put(4, "fourth", 4)
	cache.put(5, "oversize", 7)
	if cache.used != 6 || len(cache.entries) != 2 {
		t.Fatalf("cache used %d with %d entries", cache.used, len(cache.entries))
	}
	for _, id := range []int{1, 4} {
		if _, ok := cache.get(id); !ok {
			t.Errorf("missing entry %d", id)
		}
	}
}

func TestContextCellReusesGeometryWithRefreshedAdminTags(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), Filename), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	input := object(1, "relation", `"name":"Town","boundary":"administrative","admin_level":"6"`, square)
	if err := importOSM(t.Context(), db, strings.NewReader(input), BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	cache := buildContextCache{
		db:          db,
		shapes:      contextLRU[int64, areaGeometry]{entries: make(map[int64]*list.Element), budget: contextShapeBudget},
		cells:       contextLRU[contextCell, spatialCell]{entries: make(map[contextCell]*list.Element), budget: contextCellBudget},
		activeCells: make(map[contextCell]nearbyContext),
		activeAreas: make(map[int64]area),
		updated:     make(map[int64]areaTags),
	}
	lookup := func() area {
		t.Helper()
		got, err := cache.lookup(t.Context(), geo.Point{Lon: -115, Lat: 51})
		if err != nil || len(got.areas) != 1 {
			t.Fatalf("containing areas = %+v, %v", got.areas, err)
		}
		return got.areas[0]
	}
	initial := lookup()
	if initial.kind != "" || !initial.coversCell {
		t.Fatalf("initial area = %+v", initial)
	}
	cache.updated[initial.id] = areaTags{kind: "city", countryCode: "CA"}
	if got := lookup(); got != initial {
		t.Fatalf("active snapshot changed: %+v", got)
	}
	clear(cache.activeCells)
	clear(cache.activeAreas)
	if got := lookup(); got.kind != "city" || got.countryCode != "CA" || !got.coversCell {
		t.Fatalf("refreshed area = %+v", got)
	}
}

func TestContextLargeBoundaryPreservesContainment(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), Filename), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	input := object(1, "relation", `"name":"Town","boundary":"administrative","admin_level":"6","border_type":"city"`, square) +
		object(2, "node", `"name":"Inside","amenity":"library"`, point(-115.5, 51)) +
		object(3, "node", `"name":"In the hole","amenity":"library"`, point(-115, 51))
	if err := importOSM(t.Context(), db, strings.NewReader(input), BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	// Densify one edge after import so simplification does not discard the
	// extra vertices needed to exercise the large-shape point checks.
	const vertices = maxCellPredicateWKB / 16
	coordinates := make([]float64, 0, 2*(vertices+4))
	for i := range vertices {
		coordinates = append(coordinates, -116+2*float64(i)/vertices, 50)
	}
	coordinates = append(coordinates, -114, 50, -114, 52, -116, 52, -116, 50)
	ring := geom.NewLineString(geom.NewSequence(coordinates, geom.DimXY))
	hole := geo.Rectangle([4]float64{-115.2, 50.8, -114.8, 51.2}).AsGeometry().MustAsPolygon().ExteriorRing()
	polygon := geom.NewPolygon([]geom.LineString{ring, hole})
	if _, err := db.ExecContext(t.Context(), "UPDATE admin_shapes SET shape=? WHERE id=1", polygon.AsBinary()); err != nil {
		t.Fatal(err)
	}
	if err := buildContext(t.Context(), db, func(string, int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Town", ""} {
		var city string
		err := db.QueryRowContext(t.Context(), "SELECT city FROM features WHERE id=?", i+2).Scan(&city)
		if err != nil || city != want {
			t.Errorf("feature %d city = %q, %v, want %q", i+2, city, err, want)
		}
	}
}
