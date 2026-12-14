// Basemap jobs run the OpenMapTiles profile and decode a real tile before publishing.
package build

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/tiles"
	"github.com/peterstace/simplefeatures/geom"
	"github.com/protomaps/go-pmtiles/pmtiles"
	"google.golang.org/protobuf/encoding/protowire"
)

func (r *run) basemap(ctx context.Context) (string, error) {
	output := filepath.Join(r.stage, "basemap.pmtiles")
	cache := filepath.Join(r.config.DataDir, "sources", "planetiler")
	if err := os.MkdirAll(cache, 0750); err != nil {
		return "", err
	}
	args := []string{"-Xmx" + r.config.WorkerJavaHeap, "-jar", "/opt/meridian/planetiler.jar",
		"--osm_path=" + r.pbf, "--output=" + output, "--download",
		"--data_dir=" + cache, "--download_dir=" + filepath.Join(cache, "sources"), "--tmpdir=" + filepath.Join(r.stage, "planetiler-tmp"), "--maxzoom=14", "--minzoom=0",
		"--threads=" + strconv.Itoa(r.config.WorkerThreads)}
	r.progress.Start("Starting Planetiler", "", 0, 0)
	if err := r.observeCommand(ctx, planetilerProgress(r.progress), "java", args...); err != nil {
		return "", err
	}
	if err := r.writeCoverage(output); err != nil {
		return "", err
	}
	if err := r.progress.Step("validate", "Validating the basemap output"); err != nil {
		return "", err
	}
	archive, err := tiles.Open(output)
	if err != nil {
		return "", err
	}
	defer archive.Close()
	if archive.Header.TileType != pmtiles.Mvt || archive.Header.MaxZoom > 14 {
		return "", fmt.Errorf("basemap archive has an unexpected tile type or zoom")
	}
	if !geom.Intersects(r.coverage, geo.Rectangle(archive.Bounds()).AsGeometry()) {
		return "", fmt.Errorf("basemap archive does not intersect requested coverage")
	}
	if err := validateVectorTile(archive); err != nil {
		return "", err
	}
	return output, nil
}

func validateVectorTile(archive *tiles.Archive) error {
	bounds := archive.Bounds()
	point := geo.Point{Lon: (bounds[0] + bounds[2]) / 2, Lat: (bounds[1] + bounds[3]) / 2}
	for z := archive.Header.MinZoom; z <= archive.Header.MaxZoom; z++ {
		x, y := tileCoordinates(point, int(z))
		body, err := archive.Tile(z, x, y)
		if err != nil {
			return err
		}
		if len(body) == 0 {
			continue
		}
		if archive.Header.TileCompression == pmtiles.Gzip {
			reader, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				return err
			}
			body, err = io.ReadAll(io.LimitReader(reader, 32<<20))
			reader.Close()
			if err != nil {
				return err
			}
		}
		if validVectorTile(body) {
			return nil
		}
		return fmt.Errorf("basemap sample %d/%d/%d is not a decodable MVT", z, x, y)
	}
	return fmt.Errorf("no basemap tile found at an archive sample coordinate")
}

func validVectorTile(data []byte) bool {
	found := false
	for len(data) > 0 {
		number, kind, length := protowire.ConsumeField(data)
		if length < 0 {
			return false
		}
		if number == 3 && kind == protowire.BytesType {
			_, _, tag := protowire.ConsumeTag(data)
			layer, _ := protowire.ConsumeBytes(data[tag:length])
			if !validLayer(layer) {
				return false
			}
			found = true
		}
		data = data[length:]
	}
	return found
}

func validLayer(layer []byte) bool {
	var name, version bool
	for len(layer) > 0 {
		number, kind, size := protowire.ConsumeField(layer)
		if size < 0 {
			return false
		}
		if number == 1 && kind == protowire.BytesType {
			name = true
		}
		if number == 15 && kind == protowire.VarintType {
			version = true
		}
		layer = layer[size:]
	}
	return name && version
}

func tileCoordinates(point geo.Point, zoom int) (uint32, uint32) {
	width := math.Exp2(float64(zoom))
	latitude := max(-85.05112878, min(85.05112878, point.Lat)) * math.Pi / 180
	x := (point.Lon + 180) / 360 * width
	y := (1 - math.Asinh(math.Tan(latitude))/math.Pi) / 2 * width
	return uint32(max(0, min(width-1, x))), uint32(max(0, min(width-1, y)))
}
