// Terrain renders small, independently clipped raster pieces and merges their low-zoom overviews.
package build

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
)

// Align patch edges with XYZ to avoid having two pieces own the same detailed tile.
const terrainPatchZoom = 5

const (
	mercatorEdge      = math.Pi * 6378137
	terrainTileSpan   = (2 * mercatorEdge) / (1 << terrainMaxZoom)
	terrainResolution = terrainTileSpan / terrainTileSize
)

type terrainPatch struct {
	x, y  uint32
	shape geom.Geometry
}

func (r *run) terrain(ctx context.Context, mosaics demMosaics, output string) error {
	mbtiles := filepath.Join(r.stage, "terrain.mbtiles")
	if err := r.packTerrain(ctx, mosaics, mbtiles); err != nil {
		return err
	}
	r.progress.Start("Packing terrain as PMTiles", "", 0, 0)
	archive := filepath.Join(output, "terrain.pmtiles")
	if err := r.command(ctx, "pmtiles", "convert", mbtiles, archive); err != nil {
		return err
	}
	return r.writeCoverage(archive)
}

func (r *run) writeCoverage(archive string) error {
	body, err := r.coverage.MarshalJSON()
	if err != nil {
		return err
	}
	return os.WriteFile(archive+geo.CoverageSuffix, body, 0640)
}

func (r *run) planTerrainPatches(ctx context.Context) ([]terrainPatch, error) {
	var patches []terrainPatch
	envelope := r.coverage.Envelope()
	for x := uint32(0); x < 1<<terrainPatchZoom; x++ {
		for y := uint32(0); y < 1<<terrainPatchZoom; y++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			bounds := geo.Rectangle(geo.TileBounds(terrainPatchZoom, x, y))
			if !envelope.Intersects(bounds) {
				continue
			}
			clipped, err := geom.Intersection(r.coverage, bounds.AsGeometry())
			if err != nil {
				return nil, fmt.Errorf("clipping terrain patch %d/%d: %w", x, y, err)
			}
			if clipped.Area() > 0 {
				patches = append(patches, terrainPatch{x, y, clipped})
			}
		}
	}
	return patches, nil
}

func (r *run) renderTerrainPatches(ctx context.Context, tx *sql.Tx, mosaics demMosaics) error {
	// Mask only at the actual coverage boundary. A patch boundary must not
	// mask source pixels needed by the cubic kernel on either side.
	cutline := filepath.Join(r.stage, "terrain-coverage.geojson")
	if err := writeCutline(cutline, r.coverage); err != nil {
		return err
	}
	defer os.Remove(cutline)
	workers := min(r.terrainWorkers, len(r.patches))
	_, _ = fmt.Fprintf(r.log, "Rendering %d terrain patches with %d workers, %d MiB GDAL cache per process (one tiler process per patch)\n",
		len(r.patches), workers, gdalCacheMiB)
	report := r.rasterProgress("Rendering terrain patches", "patches", len(r.patches))
	return parallelRaster(ctx, len(r.patches), workers, func(ctx context.Context, index int) error {
		patch := r.patches[index]
		if err := r.renderTerrainPatch(ctx, tx, mosaics, cutline, patch); err != nil {
			return fmt.Errorf("rendering terrain patch %d/%d: %w", patch.x, patch.y, err)
		}
		return nil
	}, report)
}

func (r *run) renderTerrainPatch(ctx context.Context, tx *sql.Tx, mosaics demMosaics, cutline string, patch terrainPatch) error {
	bounds := terrainBounds(patch)
	latitude := func(y float64) float64 { return math.Atan(math.Sinh(y/6378137)) * 180 / math.Pi }
	sources := mosaics.sources(latitude(bounds[1]), latitude(bounds[3]))
	if len(sources) == 0 {
		return nil
	}
	dir, err := os.MkdirTemp(r.stage, "terrain-patch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	clipped := filepath.Join(dir, "meters.tif")
	rgb := filepath.Join(dir, "terrain-rgb.tif")
	xyz := filepath.Join(dir, "xyz")
	if err := r.clipDEM(ctx, sources, clipped, cutline, bounds); err != nil {
		return err
	}
	if err := r.terrainRGB(ctx, clipped, rgb); err != nil {
		return err
	}
	if err := os.Remove(clipped); err != nil {
		return err
	}
	// The z11 grid is already aligned with the tiler. Keep nearest-neighbor
	// overviews to preserve carries between RGB channels.
	if err := r.gdal(ctx, "gdal2tiles.py", "--profile=mercator", "--xyz", "--zoom=0-"+strconv.Itoa(terrainMaxZoom), "--tilesize="+strconv.Itoa(terrainTileSize),
		"--webviewer=none", "--resampling=near", "--tiledriver=WEBP", "--webp-lossless", "--exclude",
		"--processes=1", rgb, xyz); err != nil {
		return err
	}
	return insertPatch(ctx, tx, xyz, patch)
}

func terrainBounds(patch terrainPatch) [4]float64 {
	const tilesPerPatch = 1 << (terrainMaxZoom - terrainPatchZoom)
	const tilesAtMaxZoom = 1 << terrainMaxZoom
	box := geo.Box(patch.shape.Envelope())
	x := func(lon float64) float64 { return (lon + 180) / 360 * tilesAtMaxZoom }
	y := func(lat float64) float64 {
		return (1 - math.Asinh(math.Tan(lat*math.Pi/180))/math.Pi) / 2 * tilesAtMaxZoom
	}
	left := max(float64(patch.x*tilesPerPatch), math.Floor(x(box[0])))
	right := min(float64((patch.x+1)*tilesPerPatch), math.Ceil(x(box[2])))
	top := max(float64(patch.y*tilesPerPatch), math.Floor(y(box[3])))
	bottom := min(float64((patch.y+1)*tilesPerPatch), math.Ceil(y(box[1])))
	return [4]float64{
		left*terrainTileSpan - mercatorEdge,
		mercatorEdge - bottom*terrainTileSpan,
		right*terrainTileSpan - mercatorEdge,
		mercatorEdge - top*terrainTileSpan,
	}
}

func writeCutline(path string, shape geom.Geometry) error {
	var polygons []geom.Polygon
	for _, part := range shape.Dump() {
		if polygon, ok := part.AsPolygon(); ok {
			polygons = append(polygons, polygon)
		}
	}
	feature := geom.GeoJSONFeature{Geometry: geom.NewMultiPolygon(polygons).AsGeometry()}
	body, err := json.Marshal(geom.GeoJSONFeatureCollection{Features: []geom.GeoJSONFeature{feature}})
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0640)
}

func (r *run) clipDEM(ctx context.Context, sources []string, target, cutline string, b [4]float64) error {
	resolution := strconv.FormatFloat(terrainResolution, 'f', -1, 64)
	args := []string{"-overwrite", "-t_srs", "EPSG:3857", "-te", decimal(b[0]), decimal(b[1]), decimal(b[2]), decimal(b[3]),
		"-tr", resolution, resolution, "-et", "0", "-ot", "Float32", "-r", "cubicspline", "-dstnodata", "-32768",
		"-cutline", cutline, "-dstalpha", "-co", "TILED=YES", "-co", "BLOCKXSIZE=512", "-co", "BLOCKYSIZE=512",
		"-co", "COMPRESS=DEFLATE", "-co", "PREDICTOR=3",
		"-co", "BIGTIFF=IF_SAFER"}
	args = append(args, sources...)
	if err := r.gdal(ctx, "gdalwarp", append(args, target)...); err != nil {
		return err
	}
	return r.joinNativeDEM(ctx, target, cutline, "cubicspline", sources)
}

func (r *run) terrainRGB(ctx context.Context, input, output string) error {
	// Half-metre samples still use standard Terrain-RGB 0.1 m units.
	encoded := "5*floor(clip((where(A==-32768,0,A)+10000)*2,0,3355443)+0.5)"
	return r.gdal(ctx, "gdal_calc.py", "-A", input, "-B", input, "--B_band=2", "--type=Byte", "--hideNoData", "--NoDataValue=none",
		"--co=TILED=YES", "--co=BLOCKXSIZE=512", "--co=BLOCKYSIZE=512", "--co=PHOTOMETRIC=RGB", "--co=ALPHA=YES",
		"--co=COMPRESS=DEFLATE", "--co=BIGTIFF=IF_SAFER", "--calc=floor("+encoded+"/65536)",
		"--calc=floor("+encoded+"/256)%256", "--calc="+encoded+"%256", "--calc=where(B>0,255,0)", "--outfile="+output, "--overwrite")
}
