// Rollup tests assert both counters and the projection into z8 cells.
package stats

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/jobs"
)

func TestUsageRollups(t *testing.T) {
	database, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	usage := New(database, database)
	now := time.Now()
	if tileCell(2, 0, 0) != (cell{32, 32}) || tileCell(10, 516, 520) != (cell{129, 130}) || pointCell(geo.Point{}) != (cell{128, 128}) {
		t.Fatal("incorrect z8 conversion")
	}
	example := event{Group: "tiles", Country: "CA", Status: 200, Bytes: 42, Layer: "tiles", Cell: tileCell(9, 256, 254)}
	usage.add(now, example)
	usage.add(now, example)
	if err := usage.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	usage.add(now, example)
	if err := usage.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	view, err := usage.query(t.Context(), "24h", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Usage) != 1 || view.Usage[0].Requests != 3 || view.Usage[0].Bytes != 126 ||
		len(view.Tiles) != 1 || view.Tiles[0].Requests != 3 || len(view.Countries) != 1 || view.Countries[0].Country != "CA" {
		t.Fatalf("unexpected rollup: %+v", view)
	}
}

func TestDeletedKeyUsage(t *testing.T) {
	ctx := t.Context()
	database, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := auth.Store{DB: database}
	input := auth.KeyInput{Name: "Old test key", Groups: []string{"tiles"}}
	key, _, err := store.CreateKey(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	usage := New(database, database)
	now := time.Now()
	request := event{KeyID: key.ID, Group: "tiles", Country: "CA", Status: 200, Bytes: 42, Units: 1, Layer: "tiles", Cell: cell{1, 2}}
	usage.add(now, request)
	if err := usage.flush(ctx); err != nil {
		t.Fatal(err)
	}
	// A pending request must still flush with the original key ID after deletion.
	usage.add(now, request)
	if err := store.DeleteKey(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	replacement, _, err := store.CreateKey(ctx, input)
	if err != nil || replacement.ID == key.ID {
		t.Fatalf("replacement key = %+v, %v", replacement, err)
	}
	if err := usage.flush(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := usage.query(ctx, "24h", now)
	if err != nil || len(view.Usage) != 1 || view.Usage[0].KeyID != key.ID || view.Usage[0].Requests != 2 ||
		view.Usage[0].Bytes != 84 || len(view.Tiles) != 1 || view.Tiles[0].Requests != 2 {
		t.Fatalf("historical usage = %+v, %v", view, err)
	}
	public, err := usage.PublicUsage(ctx, now)
	if err != nil || public.Today != 2 || public.TilesServed != 2 {
		t.Fatalf("public totals = %+v, %v", public, err)
	}
}

func TestPublicUsageWindows(t *testing.T) {
	database, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	usage := New(database, database)
	now := time.Date(2026, 12, 14, 10, 15, 0, 0, time.UTC)
	usage.add(now, event{Group: "tiles", Country: "CA", Status: 200, Units: 1})
	usage.add(now, event{Group: "tiles", Country: "US", Status: 200, Units: 1})
	usage.add(now.Add(-12*time.Hour), event{Group: "elevation", Status: 200, Units: 15})
	usage.add(now.Add(-8*24*time.Hour), event{Group: "routing", Status: 200, Units: 1})
	usage.add(now.Add(-31*24*time.Hour), event{Group: "routing", Status: 200, Units: 10})
	if err := usage.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	public, err := usage.PublicUsage(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if public.Today != 2 || public.Last7Days != 3 || public.Last30Days != 4 || public.TilesServed != 2 ||
		public.RoutesComputed != 1 || public.ElevationSamples != 15 || len(public.Hourly) != 168 ||
		public.Hourly[167].Requests != 2 || public.Hourly[155].Requests != 1 || public.Hourly[166].Requests != 0 {
		t.Fatalf("incorrect totals: %+v", public)
	}
}

func TestGeocodeResultUnits(t *testing.T) {
	db, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	usage := New(db, db)
	handler := usage.Observe("geocode", false, func(w http.ResponseWriter, r *http.Request) {
		RecordGeocodeResults(r, 3)
		if r.URL.Query().Has("error") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	for _, request := range []struct{ method, path string }{
		{"GET", "/geocode/v1/search"}, {"GET", "/geocode/v1/search?error"}, {"HEAD", "/geocode/v1/search"},
	} {
		handler(httptest.NewRecorder(), httptest.NewRequest(request.method, request.path, nil))
	}
	if err := usage.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	public, err := usage.PublicUsage(t.Context(), time.Now())
	if err != nil || public.GeocodeResults != 3 || public.Today != 3 {
		t.Fatalf("geocode usage = %+v, %v", public, err)
	}
}

func TestNamedColumnsWithFutureSchema(t *testing.T) {
	ctx := t.Context()
	database, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	rows, err := database.Query("SELECT name FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, name := range tables {
		if _, err := database.Exec(`ALTER TABLE "` + strings.ReplaceAll(name, `"`, `""`) + `" ADD COLUMN future_migration TEXT NOT NULL DEFAULT 'future'`); err != nil {
			t.Fatal(err)
		}
	}
	catalog := jobs.Store{DB: database}
	generation := jobs.Generation{ID: "future-schema", Built: time.Now().Unix()}
	if err := catalog.RegisterGeneration(ctx, "basemap", generation); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Activate(ctx, "basemap", generation.ID); err != nil {
		t.Fatal(err)
	}
	if item, err := catalog.Dataset(ctx, "basemap"); err != nil || item.Current == nil || item.Current.ID != generation.ID {
		t.Fatalf("activated generation: %+v %v", item, err)
	}
	if _, err := catalog.Queue(ctx, "basemap", "build"); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	access := auth.Store{DB: database}
	if _, _, err := access.CreateKey(ctx, auth.KeyInput{Name: "Future schema", Groups: []string{"tiles"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := access.SessionSecret(ctx, ""); err != nil {
		t.Fatal(err)
	}
	usage := New(database, database)
	now := time.Now()
	usage.add(now, event{Group: "tiles", Country: "CA", Status: 200, Bytes: 42, Layer: "tiles", Cell: cell{1, 2}})
	usage.add(now, event{Group: "routing", Country: "US", Status: 200, Bytes: 42, Layer: "routes", Cell: cell{2, 3}})
	if err := usage.flush(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := usage.query(ctx, "24h", now)
	if err != nil || len(view.Usage) != 2 || len(view.Tiles) != 1 || len(view.Routes) != 1 {
		t.Fatalf("rollups on future schema: %+v %v", view, err)
	}
}
