package build

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/geofabrik"
)

func TestGDALElevationMatchesSerial(t *testing.T) {
	if os.Getenv("MERIDIAN_GDAL_FIXTURE") != "1" {
		t.Skip("GDAL fixture runs in the worker image with mise run test:e2e")
	}
	temp := t.TempDir()
	ctx := t.Context()
	var cells []demCell
	// Four real GeoTIFF rasters cross both axes of the z5 patch grid.
	for lat := -1; lat <= 0; lat++ {
		for lon := -1; lon <= 0; lon++ {
			path := filepath.Join(temp, hgtName(lat, lon)+".tif")
			height := fixtureHeight(lat, lon)
			c := builderCommand(ctx, "gdal_create", "-of", "GTiff", "-outsize", "32", "32", "-ot", "Int16",
				"-a_srs", "EPSG:4326", "-a_nodata", "-32768", "-burn", strconv.Itoa(height),
				"-a_ullr", strconv.Itoa(lon), strconv.Itoa(lat+1), strconv.Itoa(lon+1), strconv.Itoa(lat), path)
			if log, err := c.CombinedOutput(); err != nil {
				t.Fatalf("creating DEM fixture: %v\n%s", err, log)
			}
			cells = append(cells, demCell{DEMCell: geofabrik.DEMCell{Lat: lat, Lon: lon}, path: path})
		}
	}
	var results []string
	for _, workers := range []int{1, 3} {
		var log bytes.Buffer
		stage := t.TempDir()
		render := &run{
			stage: stage, config: config.Config{WorkerThreads: workers}, log: &synchronizedLog{writer: &log},
			dem: cells, hgtWorkers: workers, terrainWorkers: workers,
			coverage: geo.Rectangle([4]float64{-.055, -.055, .055, .055}).AsGeometry(),
		}
		var err error
		render.patches, err = render.planTerrainPatches(ctx)
		if err != nil || len(render.patches) != 4 {
			t.Fatalf("fixture needs four patches, got %d: %v", len(render.patches), err)
		}
		vrt, err := render.demMosaic(ctx)
		if err != nil {
			t.Fatalf("building VRT: %v\n%s", err, &log)
		}
		output := filepath.Join(stage, "elevation")
		if err := render.convertHGT(ctx, vrt, output); err != nil {
			t.Fatalf("converting HGT: %v\n%s", err, &log)
		}
		mbtiles, pmtiles := filepath.Join(stage, "terrain.mbtiles"), filepath.Join(output, "terrain.pmtiles")
		if err := render.packTerrain(ctx, vrt, mbtiles); err != nil {
			t.Fatalf("packing terrain: %v\n%s", err, &log)
		}
		if err := render.command(ctx, "pmtiles", "convert", mbtiles, pmtiles); err != nil {
			t.Fatalf("converting PMTiles: %v\n%s", err, &log)
		}
		for _, stage := range []string{"Converting 4 catalog DEM cells to HGT", "Rendering 4 terrain patches"} {
			if !strings.Contains(log.String(), fmt.Sprintf("%s with %d workers", stage, workers)) {
				t.Fatalf("missing configured worker count for %s", stage)
			}
		}
		if !strings.Contains(log.String(), fmt.Sprintf("terrain overview tiles with %d workers", workers)) {
			t.Fatal("missing configured worker count for the overview merge")
		}
		if scratch, err := filepath.Glob(filepath.Join(stage, "hgt-cell-*")); err != nil || len(scratch) != 0 {
			t.Fatalf("HGT scratch leaked: %v %v", scratch, err)
		}
		results = append(results, output)
	}
	files := 0
	if err := filepath.WalkDir(results[1], func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if strings.HasSuffix(path, ".aux.xml") {
			return fmt.Errorf("unexpected GDAL sidecar %s", path)
		}
		files++
		fromRoot, err := filepath.Rel(results[1], path)
		if err != nil {
			return err
		}
		one, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		many, err := os.ReadFile(filepath.Join(results[0], fromRoot))
		if err != nil {
			return err
		}
		if !bytes.Equal(one, many) {
			return fmt.Errorf("%s differs between serial and parallel builds", fromRoot)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files != len(cells)+1 {
		t.Fatalf("found %d published files, want %d HGT files and one PMTiles archive", files, len(cells))
	}
	for _, cell := range cells {
		point := geo.Point{Lat: float64(cell.Lat) + .5, Lon: float64(cell.Lon) + .5}
		height, err := sampleHGT(results[1], point)
		if err != nil || height != float64(fixtureHeight(cell.Lat, cell.Lon)) {
			t.Fatalf("wrong HGT sample for %v: %v %v", point, height, err)
		}
	}
}

func fixtureHeight(lat, lon int) int {
	return 100 + 10*(lat+1) + 20*(lon+1)
}
