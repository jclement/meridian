// Rollup tests assert both counters and the projection into z8 cells.
package stats

import (
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/geo"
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
