// The continental selection is verified with metadata alone, without downloading any DEM imagery.
package geofabrik

import (
	"compress/gzip"
	"os"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/geo"
)

func TestDEMCatalogOmitsUnlistedOceanCells(t *testing.T) {
	catalog := strings.NewReader("Copernicus_DSM_COG_30_N00_00_E000_00_DEM\n")
	coverage := geo.Rectangle([4]float64{0, 0, 3, 1}).AsGeometry()
	cells, err := SelectDEMCells(catalog, coverage)
	if err != nil || len(cells) != 1 || cells[0].Lon != 0 {
		t.Fatalf("selected %v, want only the catalog cell at longitude 0: %v", cells, err)
	}
}

func TestNorthAmericaDEMSelection(t *testing.T) {
	body, err := os.ReadFile("testdata/north-america.geojson")
	if err != nil {
		t.Fatal(err)
	}
	shape, err := geo.SplitCoverage(body)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open("testdata/copernicus-tile-list.txt.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	catalog, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	cells, err := SelectDEMCells(catalog, shape)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("selected %d Copernicus tiles", len(cells))
	if len(cells) < 4000 || len(cells) > 5200 {
		t.Fatalf("unexpected North America tile count: %d", len(cells))
	}
	var eastOfMeridian, westOfMeridian bool
	for _, cell := range cells {
		eastOfMeridian = eastOfMeridian || cell.Lon >= 170
		westOfMeridian = westOfMeridian || cell.Lon <= -170
		if cell.Lon >= 0 && cell.Lon < 170 {
			t.Errorf("selected tile outside North America: %s", cell.Name)
		}
	}
	if !eastOfMeridian || !westOfMeridian {
		t.Fatal("expected DEM cells on both sides of the antimeridian")
	}
}
