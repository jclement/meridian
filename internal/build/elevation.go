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
	r.progress.Start("Converting elevation cells to HGT", "cells", 0, int64(len(r.dem)))
	for i, cell := range r.dem {
		if err := r.hgtCell(ctx, cell, vrt, output); err != nil {
			return "", err
		}
		r.progress.Update(int64(i + 1))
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
	return vrt, r.command(ctx, "gdalbuildvrt", "-input_file_list", file, "-vrtnodata", "-32768", vrt)
}

func (r *run) hgtCell(ctx context.Context, cell demCell, vrt, output string) error {
	base := hgtName(cell.Lat, cell.Lon)
	tiff := filepath.Join(r.stage, "hgt-warp.tif")
	raw := filepath.Join(r.stage, base+".hgt")
	defer os.Remove(tiff)
	defer os.Remove(raw)
	pad := .5 / 3600
	bounds := []string{decimal(float64(cell.Lon) - pad), decimal(float64(cell.Lat) - pad), decimal(float64(cell.Lon+1) + pad), decimal(float64(cell.Lat+1) + pad)}
	args := append([]string{"-overwrite", "-t_srs", "EPSG:4326", "-ot", "Int16", "-r", "bilinear", "-dstnodata", "-32768", "-te"}, bounds...)
	args = append(args, "-ts", "3601", "3601", vrt, tiff)
	if err := r.command(ctx, "gdalwarp", args...); err != nil {
		return err
	}
	if err := r.command(ctx, "gdal_translate", "-of", "SRTMHGT", tiff, raw); err != nil {
		return err
	}
	dir := filepath.Join(output, "hgt", base[:3])
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	return gzipHGT(raw, filepath.Join(dir, base+".hgt.gz"))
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

func gzipHGT(source, target string) error {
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
	count, copyErr := io.Copy(gzipWriter, input)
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

func decimal(value float64) string { return strconv.FormatFloat(value, 'f', 10, 64) }

func hgtPoint(cell geofabrik.DEMCell, point geo.Point) int64 {
	x := int(math.Round((point.Lon - float64(cell.Lon)) * 3600))
	y := int(math.Round((float64(cell.Lat+1) - point.Lat) * 3600))
	return 2 * int64(y*hgtSide+x)
}
