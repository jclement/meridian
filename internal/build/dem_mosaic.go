package build

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

//go:embed dem_grid_join.py
var joinDEMGrids string

type demGrid struct {
	Path                       string
	South, North, LatitudeStep float64
}

type demMosaics []demGrid

func (m demMosaics) sources(south, north float64) []string {
	var paths []string
	for _, grid := range m {
		// A join can need up to two native rows outside the output window.
		halo := 2 * grid.LatitudeStep
		if grid.South-halo <= north && grid.North+halo >= south {
			paths = append(paths, grid.Path)
		}
	}
	return paths
}

func (r *run) demMosaic(ctx context.Context) (demMosaics, error) {
	file := filepath.Join(r.stage, "dem-files.txt")
	lines := make([]string, 0, len(r.dem))
	for _, cell := range r.dem {
		lines = append(lines, cell.path)
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		return nil, err
	}
	manifest := filepath.Join(r.stage, "dem-grids.json")
	if err := r.gdal(ctx, "python3", "-c", buildNativeDEMMosaics, file, manifest); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return nil, err
	}
	var grids demMosaics
	err = json.Unmarshal(raw, &grids)
	return grids, err
}

// Copernicus changes its longitude spacing with latitude. Mixing grids in a
// single VRT silently resamples source columns before the warp can see them.
const buildNativeDEMMosaics = `
import json
import math
from pathlib import Path
import sys
from osgeo import gdal

gdal.UseExceptions()
manifest = Path(sys.argv[2])
grids = {}
for path in Path(sys.argv[1]).read_text().splitlines():
    raster = gdal.Open(path)
    x, dx, rx, y, ry, dy = raster.GetGeoTransform()
    srs = raster.GetSpatialRef()
    if srs is None or not srs.IsGeographic() or dx <= 0 or dy >= 0 or rx != 0 or ry != 0:
        raise ValueError(f"Unexpected DEM grid: {path}")
    south = y + raster.RasterYSize * dy
    raster = None
    grid = grids.setdefault((dx, -dy), [x, y, []])
    for offset in ((x-grid[0])/dx, (y-grid[1])/dy):
        if not math.isclose(offset, round(offset), rel_tol=0, abs_tol=1e-6):
            raise ValueError(f"Misaligned DEM grid: {path}")
    grid[2].append((south, y, path))

# The finer longitude grid wins if native source footprints overlap.
mosaics = []
for (dx, dy), (_, _, cells) in sorted(grids.items(), reverse=True):
    bands = []
    for south, north, path in sorted(cells):
        if bands and south <= bands[-1][1] + 1e-9:
            bands[-1][1] = max(bands[-1][1], north)
            bands[-1][2].append(path)
        else:
            bands.append([south, north, [path]])
    for south, north, paths in bands:
        path = str(manifest.with_name(f"copernicus-{len(mosaics)}.vrt"))
        vrt = gdal.BuildVRT(path, paths, resolution="user", xRes=dx, yRes=dy,
                            VRTNodata=-32768, strict=True)
        vrt = None
        mosaics.append({"Path": path, "South": south, "North": north, "LatitudeStep": dy})
manifest.write_text(json.dumps(mosaics))
`

func (r *run) joinNativeDEM(ctx context.Context, target, cutline, kernel string, sources []string) error {
	if len(sources) < 2 {
		return nil
	}
	args := []string{"-c", joinDEMGrids, target, cutline, kernel}
	return r.gdal(ctx, "python3", append(args, sources...)...)
}
