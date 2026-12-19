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
	"image/color"
	"image/draw"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/HugoSmits86/nativewebp"
	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/geofabrik"
	"github.com/jclement/meridian/internal/tiles"
	_ "golang.org/x/image/webp"
)

func (r *run) packTerrain(ctx context.Context, mosaics demMosaics, destination string) error {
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
	if err := createTerrainTables(ctx, tx); err != nil {
		return err
	}
	b := geo.Box(r.coverage.Envelope())
	center, _ := r.coverage.PointOnSurface().Coordinates()
	for name, value := range map[string]string{"name": "Copernicus GLO-90 terrain", "format": "webp", "type": "overlay", "version": "1",
		"attribution": tiles.TerrainAttribution, "bounds": fmt.Sprintf("%f,%f,%f,%f", b[0], b[1], b[2], b[3]),
		"center": fmt.Sprintf("%f,%f,8", center.X, center.Y), "minzoom": "0", "maxzoom": "11"} {
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata (name,value) VALUES (?,?)", name, value); err != nil {
			return err
		}
	}
	if err := r.renderTerrainPatches(ctx, tx, mosaics); err != nil {
		return err
	}
	if err := r.mergeOverviews(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE terrain_overviews"); err != nil {
		return err
	}
	return tx.Commit()
}

func createTerrainTables(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE metadata (name TEXT PRIMARY KEY,value TEXT);
		CREATE TABLE tiles (zoom_level INTEGER,tile_column INTEGER,tile_row INTEGER,tile_data BLOB,
		PRIMARY KEY(zoom_level,tile_column,tile_row));
	CREATE TABLE terrain_overviews (zoom_level INTEGER,tile_column INTEGER,tile_row INTEGER,patch INTEGER,tile_data BLOB,
	PRIMARY KEY(zoom_level,tile_column,tile_row,patch)) WITHOUT ROWID`)
	return err
}

func insertPatch(ctx context.Context, tx *sql.Tx, dir string, patch terrainPatch) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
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
		// This is the serial patch order: increasing x, then increasing y.
		order := patch.x<<terrainPatchZoom | patch.y
		_, err := tx.ExecContext(ctx, "INSERT INTO terrain_overviews (zoom_level,tile_column,tile_row,patch,tile_data) VALUES (?,?,?,?,?)", z, x, row, order, body)
		return err
	}
	body, err = opaqueTerrainTile(body)
	if err != nil {
		return fmt.Errorf("finalizing terrain tile %d/%d/%d: %w", z, x, y, err)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO tiles (zoom_level,tile_column,tile_row,tile_data) VALUES (?,?,?,?)", z, x, row, body)
	return err
}

type terrainTileKey struct{ z, x, row int }

func overviewKeys(ctx context.Context, tx *sql.Tx) ([]terrainTileKey, error) {
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT zoom_level,tile_column,tile_row FROM terrain_overviews")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []terrainTileKey
	for rows.Next() {
		var key terrainTileKey
		if err := rows.Scan(&key.z, &key.x, &key.row); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (r *run) mergeOverviews(ctx context.Context, tx *sql.Tx) error {
	keys, err := overviewKeys(ctx, tx)
	if err != nil {
		return err
	}
	workers := min(r.terrainWorkers, len(keys))
	_, _ = fmt.Fprintf(r.log, "Merging %d terrain overview tiles with %d workers\n", len(keys), workers)
	report := r.rasterProgress("Merging terrain overviews", "tiles", len(keys))
	return parallelRaster(ctx, len(keys), workers, func(ctx context.Context, index int) error {
		key := keys[index]
		body, err := mergeOverview(ctx, tx, key)
		if err != nil {
			return fmt.Errorf("merging terrain overview %d/%d/%d: %w", key.z, key.x, (1<<key.z)-1-key.row, err)
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO tiles (zoom_level,tile_column,tile_row,tile_data) VALUES (?,?,?,?)", key.z, key.x, key.row, body)
		return err
	}, report)
}

func mergeOverview(ctx context.Context, tx *sql.Tx, key terrainTileKey) ([]byte, error) {
	rows, err := tx.QueryContext(ctx, `SELECT tile_data FROM terrain_overviews
		WHERE zoom_level=? AND tile_column=? AND tile_row=? ORDER BY patch`, key.z, key.x, key.row)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var first []byte
	var mosaic *image.NRGBA
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		if first == nil {
			first = body
			continue
		}
		if mosaic == nil {
			tile, _, err := image.Decode(bytes.NewReader(first))
			if err != nil {
				return nil, err
			}
			mosaic = image.NewNRGBA(tile.Bounds())
			draw.Draw(mosaic, mosaic.Bounds(), tile, tile.Bounds().Min, draw.Src)
		}
		tile, _, err := image.Decode(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		draw.Draw(mosaic, mosaic.Bounds(), tile, tile.Bounds().Min, draw.Over)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if mosaic == nil {
		return opaqueTerrainTile(first)
	}
	// Keep the alpha mask during compositing. Fill it once, after the final patch.
	return encodeOpaqueTerrain(mosaic)
}

func opaqueTerrainTile(body []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if opaque, ok := img.(interface{ Opaque() bool }); ok && opaque.Opaque() {
		return body, nil
	}
	return encodeOpaqueTerrain(img)
}

func encodeOpaqueTerrain(img image.Image) ([]byte, error) {
	// Transparent pixels can lose their RGB channels in WebP or on canvas. Black encodes
	// -10,000 m in Terrain-RGB, so replace masked samples with the opaque encoding for 0 m.
	seaLevel := color.NRGBA{R: 1, G: 134, B: 160, A: 255}
	bounds := img.Bounds()
	filled := image.NewNRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			pixel := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if pixel.A == 0 {
				pixel = seaLevel
			}
			pixel.A = 255
			filled.SetNRGBA(x, y, pixel)
		}
	}
	var encoded bytes.Buffer
	if err := nativewebp.Encode(&encoded, filled, nil); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func (r *run) validateElevation(ctx context.Context, mosaics demMosaics, output string) error {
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
			height, ok := r.demHeight(ctx, mosaics, point)
			if !ok {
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

func (r *run) demHeight(ctx context.Context, mosaics demMosaics, point geo.Point) (float64, bool) {
	sources := mosaics.sources(point.Lat, point.Lat)
	for i := len(sources) - 1; i >= 0; i-- {
		expected, err := r.capture(ctx, "gdallocationinfo", "-valonly", "-wgs84", sources[i], decimal(point.Lon), decimal(point.Lat))
		if err != nil {
			continue
		}
		height, err := strconv.ParseFloat(strings.TrimSpace(string(expected)), 64)
		if err == nil && height >= -450 && height <= 9000 {
			return height, true
		}
	}
	return 0, false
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
