package build

import (
	"bytes"
	"database/sql"
	"fmt"
	"image"
	"image/png"
	"math"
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
	// Four GeoTIFFs with two native grids cross both axes of the z5 patch grid.
	for lat := -1; lat <= 0; lat++ {
		width := "32"
		if lat < 0 {
			width = "48"
		}
		for lon := -1; lon <= 0; lon++ {
			path := filepath.Join(temp, hgtName(lat, lon)+".tif")
			height := fixtureHeight(lat, lon)
			c := builderCommand(ctx, "gdal_create", "-of", "GTiff", "-outsize", width, "32", "-ot", "Int16",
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
		mosaics, err := render.demMosaic(ctx)
		if err != nil || len(mosaics) != 2 {
			t.Fatalf("building two native VRTs: got %d, %v\n%s", len(mosaics), err, &log)
		}
		output := filepath.Join(stage, "elevation")
		if err := render.convertHGT(ctx, mosaics, output); err != nil {
			t.Fatalf("converting HGT: %v\n%s", err, &log)
		}
		mbtiles, pmtiles := filepath.Join(stage, "terrain.mbtiles"), filepath.Join(output, "terrain.pmtiles")
		if err := render.packTerrain(ctx, mosaics, mbtiles); err != nil {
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

func TestGDALTerrainGridAndSeams(t *testing.T) {
	if os.Getenv("MERIDIAN_GDAL_FIXTURE") != "1" {
		t.Skip("GDAL fixture runs in the worker image with mise run test:e2e")
	}
	ctx := t.Context()
	stage := t.TempDir()
	var log bytes.Buffer
	// Two patches share an interior edge at longitude zero. Their z11
	// sample tiles are inside coverage and away from all source edges.
	coverage := geo.Rectangle([4]float64{-.20, .10, .20, .42}).AsGeometry()
	render := &run{stage: stage, log: &log, coverage: coverage, terrainWorkers: 1}
	sources := []string{filepath.Join(stage, "coarse.tif"), filepath.Join(stage, "fine.tif")}
	if err := render.gdal(ctx, "python3", "-c", `
from osgeo import gdal, osr
import numpy as np
import sys

srs = osr.SpatialReference()
srs.ImportFromEPSG(4326)
for n, north, path in zip((800, 1200), (.75, .25), sys.argv[1:]):
    source = gdal.GetDriverByName('GTiff').Create(path, n, 600, 1, gdal.GDT_Float32)
    source.SetProjection(srs.ExportToWkt())
    source.SetGeoTransform([-.5, 1/n, 0, north, 0, -1/1200])
    lon = -.5 + (np.arange(n)[None, :] + .5)/n
    lat = north - (np.arange(600)[:, None] + .5)/1200
    band = source.GetRasterBand(1)
    band.SetNoDataValue(-32768)
    band.WriteArray(1250 + 140*np.sin(lon*12)*np.cos(lat*27) + 25*np.sin((lon+lat)*41))
    source.FlushCache()
`, sources[0], sources[1]); err != nil {
		t.Fatalf("creating hilly DEM: %v\n%s", err, &log)
	}
	var err error
	for _, source := range sources {
		render.dem = append(render.dem, demCell{path: source})
	}
	mosaics, err := render.demMosaic(ctx)
	if err != nil || len(mosaics) != 2 {
		t.Fatalf("building two native VRTs: got %d, %v\n%s", len(mosaics), err, &log)
	}
	render.patches, err = render.planTerrainPatches(ctx)
	if err != nil || len(render.patches) != 2 {
		t.Fatalf("fixture needs two patches, got %d: %v", len(render.patches), err)
	}
	mbtiles := filepath.Join(stage, "terrain.mbtiles")
	if err := render.packTerrain(ctx, mosaics, mbtiles); err != nil {
		t.Fatalf("rendering fixture: %v\n%s", err, &log)
	}
	db, err := sql.Open("sqlite", mbtiles)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Warp the native rasters directly across both windows, bypassing the VRTs.
	const westX, y = 1023, 1022
	x0 := westX*terrainTileSpan - mercatorEdge
	y0 := mercatorEdge - y*terrainTileSpan
	joinRow := int((y0 - 6378137*math.Asinh(math.Tan(.25*math.Pi/180))) / terrainResolution)
	cutline := filepath.Join(stage, "reference-cutline.geojson")
	if err := writeCutline(cutline, coverage); err != nil {
		t.Fatal(err)
	}
	meters, rgb := filepath.Join(stage, "reference-meters.tif"), filepath.Join(stage, "reference-rgb.tif")
	if err := render.clipDEM(ctx, sources, meters, cutline,
		[4]float64{x0, y0 - terrainTileSpan, x0 + 2*terrainTileSpan, y0}); err != nil {
		t.Fatalf("warping seam reference: %v\n%s", err, &log)
	}
	if err := render.terrainRGB(ctx, meters, rgb); err != nil {
		t.Fatalf("encoding seam reference: %v\n%s", err, &log)
	}
	for i := range 2 {
		x := westX + i
		var body []byte
		if err := db.QueryRowContext(ctx, `SELECT tile_data FROM tiles
			WHERE zoom_level=? AND tile_column=? AND tile_row=?`, terrainMaxZoom, x, (1<<terrainMaxZoom)-1-y).Scan(&body); err != nil {
			t.Fatal(err)
		}
		tile, _, err := image.Decode(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		assertOpaqueTerrain(t, tile)
		ref := filepath.Join(stage, fmt.Sprintf("reference-%d.png", x))
		if err := render.gdal(ctx, "gdal_translate", "-of", "PNG", "-srcwin", strconv.Itoa(i*terrainTileSize), "0",
			strconv.Itoa(terrainTileSize), strconv.Itoa(terrainTileSize), rgb, ref); err != nil {
			t.Fatalf("reading reference window: %v\n%s", err, &log)
		}
		refBytes, err := os.ReadFile(ref)
		if err != nil {
			t.Fatal(err)
		}
		want, err := png.Decode(bytes.NewReader(refBytes))
		if err != nil {
			t.Fatal(err)
		}
		for py := range terrainTileSize {
			for px := range terrainTileSize {
				if terrainPixel(tile, px, py) != terrainPixel(want, px, py) {
					t.Fatalf("tile %d pixel %d,%d differs from the continuous warp", x, px, py)
				}
			}
		}
		for _, columns := range []bool{false, true} {
			repeats := 0
			for line := 1; line < terrainTileSize; line++ {
				if identicalTerrainLines(tile, line, columns) {
					repeats++
				}
			}
			if repeats > (terrainTileSize-1)*3/100 {
				t.Errorf("tile %d repeats %d of %d adjacent lines (columns=%t)", x, repeats, terrainTileSize-1, columns)
			}
		}
		for _, px := range []int{0, 117, 256, terrainTileSize - 1} {
			for _, py := range []int{71, 256, 449, joinRow - 1, joinRow, joinRow + 1} {
				lon := (x0 + (float64(i*terrainTileSize+px)+.5)*terrainResolution) / mercatorEdge * 180
				lat := math.Atan(math.Sinh((y0-(float64(py)+.5)*terrainResolution)/6378137)) * 180 / math.Pi
				expected := 1250 + 140*math.Sin(lon*12)*math.Cos(lat*27) + 25*math.Sin((lon+lat)*41)
				height := float64(terrainPixel(tile, px, py))*.1 - 10000
				// One metre covers the spline's smoothing on this smooth DEM,
				// as well as the half-metre Terrain-RGB quantization.
				if math.Abs(height-expected) > 1 {
					t.Errorf("tile %d pixel %d,%d = %.2f m, want %.2f m", x, px, py, height, expected)
				}
			}
		}
	}
	cell := demCell{DEMCell: geofabrik.DEMCell{Lat: 0, Lon: -1}}
	directSources := demMosaics{
		{Path: sources[0], South: .25, North: .75},
		{Path: sources[1], South: -.25, North: .25},
	}
	hgtFiles := make([][]byte, 0, 2)
	for i, inputs := range []demMosaics{mosaics, directSources} {
		output := filepath.Join(stage, fmt.Sprintf("hgt-%d", i))
		if err := render.hgtCell(ctx, cell, inputs, output); err != nil {
			t.Fatalf("rendering native HGT: %v\n%s", err, &log)
		}
		body, err := os.ReadFile(filepath.Join(output, "hgt", "N00", "N00W001.hgt.gz"))
		if err != nil {
			t.Fatal(err)
		}
		hgtFiles = append(hgtFiles, body)
	}
	if !bytes.Equal(hgtFiles[0], hgtFiles[1]) {
		t.Fatal("HGT from the native VRTs differs from HGT warped directly from the source rasters")
	}
}

func terrainPixel(tile image.Image, x, y int) uint32 {
	r, g, b, _ := tile.At(x, y).RGBA()
	return (r>>8)<<16 | (g>>8)<<8 | b>>8
}

func identicalTerrainLines(tile image.Image, line int, columns bool) bool {
	for sample := range terrainTileSize {
		if columns {
			if terrainPixel(tile, line, sample) != terrainPixel(tile, line-1, sample) {
				return false
			}
		} else if terrainPixel(tile, sample, line) != terrainPixel(tile, sample, line-1) {
			return false
		}
	}
	return true
}
