// Terrain packing keeps XYZ WebP bytes intact through MBTiles and PMTiles.
package build

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/jclement/mapsrv/internal/geo"
	"github.com/jclement/mapsrv/internal/geofabrik"
	"github.com/jclement/mapsrv/internal/tiles"
	_ "golang.org/x/image/webp"
)

func (r *run) packTerrain(ctx context.Context, vrt, destination string) error {
	db, err := sql.Open("sqlite", destination)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE TABLE metadata (name TEXT PRIMARY KEY,value TEXT);
		CREATE TABLE tiles (zoom_level INTEGER,tile_column INTEGER,tile_row INTEGER,tile_data BLOB,
		PRIMARY KEY(zoom_level,tile_column,tile_row))`)
	if err != nil {
		return err
	}
	b := geo.Box(r.coverage.Envelope())
	center, _ := r.coverage.PointOnSurface().Coordinates()
	for name, value := range map[string]string{"name": "Copernicus GLO-90 terrain", "format": "webp", "type": "overlay", "version": "1",
		"attribution": tiles.TerrainAttribution, "bounds": fmt.Sprintf("%f,%f,%f,%f", b[0], b[1], b[2], b[3]),
		"center": fmt.Sprintf("%f,%f,8", center.X, center.Y), "minzoom": "0", "maxzoom": "11"} {
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata VALUES (?,?)", name, value); err != nil {
			return err
		}
	}
	if err := r.renderTerrainPatches(ctx, tx, vrt); err != nil {
		return err
	}
	return tx.Commit()
}

func insertPatch(ctx context.Context, tx *sql.Tx, dir string, patch terrainPatch) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".webp" {
			return nil
		}
		return insertXYZ(ctx, tx, dir, path, patch)
	})
}

func insertXYZ(ctx context.Context, tx *sql.Tx, dir, path string, patch terrainPatch) error {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return err
	}
	parts := strings.Split(filepath.ToSlash(strings.TrimSuffix(rel, ".webp")), "/")
	if len(parts) != 3 {
		return fmt.Errorf("invalid terrain tile path: %s", rel)
	}
	z, e1 := strconv.Atoi(parts[0])
	x, e2 := strconv.Atoi(parts[1])
	y, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil || z < 0 || z > terrainMaxZoom || x < 0 || x >= 1<<z || y < 0 || y >= 1<<z {
		return fmt.Errorf("invalid terrain tile: %s", rel)
	}
	if z >= terrainPatchZoom && (uint32(x>>(z-terrainPatchZoom)) != patch.x || uint32(y>>(z-terrainPatchZoom)) != patch.y) {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	row := (1 << z) - 1 - y
	if z < terrainPatchZoom {
		body, err = mergeOverview(ctx, tx, z, x, row, body)
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO tiles VALUES (?,?,?,?)
		ON CONFLICT DO UPDATE SET tile_data=excluded.tile_data`, z, x, row, body)
	return err
}

func mergeOverview(ctx context.Context, tx *sql.Tx, z, x, row int, body []byte) ([]byte, error) {
	var previous []byte
	err := tx.QueryRowContext(ctx, "SELECT tile_data FROM tiles WHERE zoom_level=? AND tile_column=? AND tile_row=?", z, x, row).Scan(&previous)
	if err == sql.ErrNoRows {
		return body, nil
	}
	if err != nil {
		return nil, err
	}
	background, _, err := image.Decode(bytes.NewReader(previous))
	if err != nil {
		return nil, err
	}
	foreground, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	merged := image.NewNRGBA(background.Bounds())
	draw.Draw(merged, merged.Bounds(), background, background.Bounds().Min, draw.Src)
	draw.Draw(merged, merged.Bounds(), foreground, foreground.Bounds().Min, draw.Over)
	var encoded bytes.Buffer
	if err := nativewebp.Encode(&encoded, merged, nil); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func (r *run) validateElevation(ctx context.Context, vrt, output string) error {
	terrain, err := tiles.Open(filepath.Join(output, "terrain.pmtiles"))
	if err != nil {
		return err
	}
	defer terrain.Close()
	for _, region := range r.regions {
		for _, point := range probePoints(region) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			expected, err := r.capture(ctx, "gdallocationinfo", "-valonly", "-wgs84", vrt, decimal(point.Lon), decimal(point.Lat))
			if err != nil {
				continue
			}
			height, err := strconv.ParseFloat(strings.TrimSpace(string(expected)), 64)
			if err != nil || height < -450 || height > 9000 {
				continue
			}
			skadi, err := sampleHGT(output, point)
			if err != nil || math.Abs(skadi-height) > 200 {
				continue
			}
			rgb, err := sampleRGB(terrain, point)
			if err == nil && math.Abs(rgb-height) < 300 {
				_, _ = fmt.Fprintf(r.log, "Validated %.1f m source, %.1f m HGT, %.1f m terrain at %.6f, %.6f\n", height, skadi, rgb, point.Lat, point.Lon)
				return nil
			}
		}
	}
	return fmt.Errorf("elevation validation found no consistent source, HGT and terrain sample inside coverage")
}

func sampleHGT(output string, point geo.Point) (float64, error) {
	cell := geofabrik.DEMCell{Lat: int(math.Floor(point.Lat)), Lon: int(math.Floor(point.Lon))}
	name := hgtName(cell.Lat, cell.Lon)
	file, err := os.Open(filepath.Join(output, "hgt", name[:3], name+".hgt.gz"))
	if err != nil {
		return 0, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return 0, err
	}
	defer reader.Close()
	if _, err := io.CopyN(io.Discard, reader, hgtPoint(cell, point)); err != nil {
		return 0, err
	}
	var height int16
	err = binary.Read(reader, binary.BigEndian, &height)
	return float64(height), err
}

func sampleRGB(terrain *tiles.Archive, point geo.Point) (float64, error) {
	z := terrain.Header.MaxZoom
	x, y := tileCoordinates(point, int(z))
	body, err := terrain.Tile(z, x, y)
	if err != nil {
		return 0, err
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if img.Bounds().Dx() != terrainTileSize || img.Bounds().Dy() != terrainTileSize {
		return 0, fmt.Errorf("unexpected terrain tile size")
	}
	width := math.Exp2(float64(z))
	px := (point.Lon+180)/360*width - float64(x)
	lat := point.Lat * math.Pi / 180
	py := (1-math.Asinh(math.Tan(lat))/math.Pi)/2*width - float64(y)
	r, g, b, alpha := img.At(int(px*terrainTileSize), int(py*terrainTileSize)).RGBA()
	if alpha != 65535 {
		return 0, fmt.Errorf("terrain sample is transparent")
	}
	value := float64((r>>8)*65536+(g>>8)*256+(b>>8))*.1 - 10000
	return value, nil
}
