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

	"github.com/jclement/mapsrv/internal/geo"
)

const (
	hgtSide         = 3601
	terrainTileSize = 512
	terrainMaxZoom  = 11
)

func (r *run) elevation(ctx context.Context, step func(string) error) (string, error) {
	output := filepath.Join(r.stage, "elevation")
	if err := os.MkdirAll(output, 0750); err != nil {
		return "", err
	}
	vrt, err := r.demMosaic(ctx)
	if err != nil {
		return "", err
	}
	for _, cell := range r.dem {
		if err := r.hgtCell(ctx, cell, vrt, output); err != nil {
			return "", err
		}
	}
	if err := r.terrain(ctx, vrt, output); err != nil {
		return "", err
	}
	if err := step("validate"); err != nil {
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
	base := hgtName(cell.lat, cell.lon)
	tiff := filepath.Join(r.stage, "hgt-warp.tif")
	raw := filepath.Join(r.stage, base+".hgt")
	defer os.Remove(tiff)
	defer os.Remove(raw)
	pad := .5 / 3600
	bounds := []string{decimal(float64(cell.lon) - pad), decimal(float64(cell.lat) - pad), decimal(float64(cell.lon+1) + pad), decimal(float64(cell.lat+1) + pad)}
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

func (r *run) terrain(ctx context.Context, vrt, output string) error {
	clipped := filepath.Join(r.stage, "terrain-meters.tif")
	rgb := filepath.Join(r.stage, "terrain-rgb.tif")
	xyz := filepath.Join(r.stage, "xyz")
	b := r.bounds
	args := []string{"-overwrite", "-t_srs", "EPSG:4326", "-te", decimal(b[0]), decimal(max(b[1], -85.051128)), decimal(b[2]), decimal(min(b[3], 85.051128)),
		"-tr", "0.000833333333", "0.000833333333", "-ot", "Float32", "-r", "bilinear", "-dstnodata", "-32768",
		"-co", "COMPRESS=DEFLATE", "-co", "BIGTIFF=IF_SAFER", vrt, clipped}
	if err := r.command(ctx, "gdalwarp", args...); err != nil {
		return err
	}
	if err := r.terrainRGB(ctx, clipped, rgb); err != nil {
		return err
	}
	// Lossless encoding and nearest-neighbor tiling preserve carries between RGB channels.
	if err := r.command(ctx, "gdal2tiles.py", "--profile=mercator", "--xyz", "--zoom=0-11", "--tilesize=512",
		"--webviewer=none", "--resampling=near", "--tiledriver=WEBP", "--webp-lossless", "--exclude",
		"--processes="+strconv.Itoa(r.config.WorkerThreads), rgb, xyz); err != nil {
		return err
	}
	mbtiles := filepath.Join(r.stage, "terrain.mbtiles")
	if err := r.packTerrain(ctx, xyz, mbtiles); err != nil {
		return err
	}
	return r.command(ctx, "pmtiles", "convert", mbtiles, filepath.Join(output, "terrain.pmtiles"))
}

func (r *run) terrainRGB(ctx context.Context, input, output string) error {
	encoded := "floor(clip((where(A==-32768,0,A)+10000)*10,0,16777215)+0.5)"
	args := []string{"-A", input, "--type=Byte", "--hideNoData", "--NoDataValue=none", "--co=COMPRESS=DEFLATE", "--co=BIGTIFF=IF_SAFER",
		"--calc=floor(" + encoded + "/65536)", "--calc=floor(" + encoded + "/256)%256", "--calc=" + encoded + "%256",
		"--outfile=" + output, "--overwrite"}
	return r.command(ctx, "gdal_calc.py", args...)
}

func decimal(value float64) string { return strconv.FormatFloat(value, 'f', 10, 64) }

func hgtPoint(cell demCell, point geo.Point) int64 {
	x := int(math.Round((point.Lon - float64(cell.lon)) * 3600))
	y := int(math.Round((float64(cell.lat+1) - point.Lat) * 3600))
	return 2 * int64(y*hgtSide+x)
}
