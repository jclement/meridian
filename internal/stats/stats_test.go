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
