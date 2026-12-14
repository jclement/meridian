// The elevation builder emits gzip-compressed Skadi HGT and lossless Terrain-RGB.
package build

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/geofabrik"
)

const (
	hgtSide         = 3601
	terrainTileSize = 512
	terrainMaxZoom  = 11
)

func (r *run) elevation(ctx context.Context) (string, error) {
	output := filepath.Join(r.stage, "elevation")
	if err := os.MkdirAll(output, 0750); err != nil {
		return "", err
	}
	r.progress.Start("Preparing the elevation mosaic", "", 0, 0)
	vrt, err := r.demMosaic(ctx)
	if err != nil {
		return "", err
	}
	if err := r.convertHGT(ctx, vrt, output); err != nil {
		return "", err
	}
	if err := r.terrain(ctx, vrt, output); err != nil {
		return "", err
	}
	if err := r.progress.Step("validate", "Validating the elevation output"); err != nil {
		return "", err
	}
	return output, r.validateElevation(ctx, vrt, output)
}

func (r *run) demMosaic(ctx context.Context) (string, error) {
	file := filepath.Join(r.stage, "dem-files.txt")
	lines := make([]string, 0, len(r.dem))
	for _, cell := range r.dem {
		lines = append(lines, cell.path)
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		return "", err
	}
	vrt := filepath.Join(r.stage, "copernicus.vrt")
	return vrt, r.gdal(ctx, "gdalbuildvrt", "-input_file_list", file, "-vrtnodata", "-32768", vrt)
}

func (r *run) convertHGT(ctx context.Context, vrt, output string) error {
	workers := min(r.hgtWorkers, len(r.dem))
	_, _ = fmt.Fprintf(r.log, "Converting %d catalog DEM cells to HGT with %d workers, %d MiB GDAL cache per process\n", len(r.dem), workers, gdalCacheMiB)
	report := r.rasterProgress("Converting elevation cells to HGT", "cells", len(r.dem))
	return parallelRaster(ctx, len(r.dem), workers, func(ctx context.Context, index int) error {
		cell := r.dem[index]
		if err := r.hgtCell(ctx, cell, vrt, output); err != nil {
			return fmt.Errorf("converting elevation cell %s: %w", hgtName(cell.Lat, cell.Lon), err)
		}
		return nil
	}, report)
}

func (r *run) hgtCell(ctx context.Context, cell demCell, vrt, output string) error {
	base := hgtName(cell.Lat, cell.Lon)
	scratch, err := os.MkdirTemp(r.stage, "hgt-cell-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	tiff := filepath.Join(scratch, "hgt-warp.tif")
	raw := filepath.Join(scratch, base+".hgt")
	pad := .5 / 3600
	bounds := []string{decimal(float64(cell.Lon) - pad), decimal(float64(cell.Lat) - pad), decimal(float64(cell.Lon+1) + pad), decimal(float64(cell.Lat+1) + pad)}
	args := append([]string{"-overwrite", "-t_srs", "EPSG:4326", "-ot", "Int16", "-r", "bilinear", "-dstnodata", "-32768", "-te"}, bounds...)
	args = append(args, "-ts", "3601", "3601", vrt, tiff)
	if err := r.gdal(ctx, "gdalwarp", args...); err != nil {
		return err
	}
	if err := r.gdal(ctx, "gdal_translate", "--config", "GDAL_PAM_ENABLED", "NO", "-of", "SRTMHGT", tiff, raw); err != nil {
		return err
	}
	dir := filepath.Join(output, "hgt", base[:3])
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	return gzipHGT(ctx, raw, filepath.Join(dir, base+".hgt.gz"))
}

func hgtName(lat, lon int) string {
	north, east := "N", "E"
	if lat < 0 {
		north, lat = "S", -lat
	}
	if lon < 0 {
		east, lon = "W", -lon
	}
	return fmt.Sprintf("%s%02d%s%03d", north, lat, east, lon)
}

func gzipHGT(ctx context.Context, source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.Create(target)
	if err != nil {
		return err
	}
	defer output.Close()
	gzipWriter, err := gzip.NewWriterLevel(output, gzip.BestSpeed)
	if err != nil {
		return err
	}
	count, copyErr := io.Copy(gzipWriter, hgtReader{ctx, input})
	closeErr := gzipWriter.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if count != hgtSide*hgtSide*2 {
		return fmt.Errorf("unexpected HGT size: %d", count)
	}
	return output.Close()
}

type hgtReader struct {
	ctx context.Context
	io.Reader
}

func (r hgtReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(data)
}

func decimal(value float64) string { return strconv.FormatFloat(value, 'f', 10, 64) }

func hgtPoint(cell geofabrik.DEMCell, point geo.Point) int64 {
	x := int(math.Round((point.Lon - float64(cell.Lon)) * 3600))
	y := int(math.Round((float64(cell.Lat+1) - point.Lat) * 3600))
	return 2 * int64(y*hgtSide+x)
}
