// Boundary tiles are decoded from the MBTiles rows that will be converted to PMTiles.
package build

import (
	"bytes"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/HugoSmits86/nativewebp"
)

func TestTerrainBoundaryTilesAreOpaque(t *testing.T) {
	database, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "terrain.mbtiles"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := t.Context()
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := createTerrainTables(ctx, tx); err != nil {
		t.Fatal(err)
	}

	west := color.NRGBA{R: 1, G: 136, B: 148, A: 255}
	east := color.NRGBA{R: 1, G: 138, B: 136, A: 255}
	first, second, overlap := t.TempDir(), t.TempDir(), t.TempDir()
	writeTerrainFragment(t, first, 0, image.Rect(0, 0, 128, terrainTileSize), west)
	writeTerrainFragment(t, first, 1, image.Rect(0, 0, 128, terrainTileSize), west)
	writeTerrainFragment(t, first, terrainPatchZoom, image.Rect(0, 0, 128, terrainTileSize), west)
	writeTerrainFragment(t, second, 0, image.Rect(384, 0, 512, terrainTileSize), east)
	writeTerrainFragment(t, overlap, 0, image.Rect(96, 0, 128, terrainTileSize), east)
	// A later patch may finish first. Its contribution must still be drawn last.
	if err := insertPatch(ctx, tx, overlap, terrainPatch{x: 2, y: 0}); err != nil {
		t.Fatal(err)
	}
	if err := insertPatch(ctx, tx, first, terrainPatch{x: 0, y: 0}); err != nil {
		t.Fatal(err)
	}
	if err := insertPatch(ctx, tx, second, terrainPatch{x: 1, y: 0}); err != nil {
		t.Fatal(err)
	}
	renderer := &run{terrainWorkers: 2, log: io.Discard}
	if err := renderer.mergeOverviews(ctx, tx); err != nil {
		t.Fatal(err)
	}

	seaLevel := color.NRGBA{R: 1, G: 134, B: 160, A: 255}
	for _, example := range []struct {
		zoom  int
		right color.NRGBA
	}{
		{0, east}, {1, seaLevel}, {terrainPatchZoom, seaLevel},
	} {
		var body []byte
		err := tx.QueryRowContext(ctx, "SELECT tile_data FROM tiles WHERE zoom_level=? AND tile_column=0 AND tile_row=?", example.zoom, (1<<example.zoom)-1).Scan(&body)
		if err != nil {
			t.Fatal(err)
		}
		tile, _, err := image.Decode(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		assertOpaqueTerrain(t, tile)
		for x, want := range map[int]color.NRGBA{10: west, 256: seaLevel, 410: example.right} {
			if got := color.NRGBAModel.Convert(tile.At(x, 10)); got != want {
				t.Errorf("z%d x%d: got %v want %v", example.zoom, x, got, want)
			}
		}
		if example.zoom == 0 {
			if got := color.NRGBAModel.Convert(tile.At(110, 10)); got != east {
				t.Errorf("overlap had the wrong patch on top: got %v want %v", got, east)
			}
		}
	}
}

func writeTerrainFragment(t *testing.T, dir string, zoom int, covered image.Rectangle, sample color.NRGBA) {
	t.Helper()
	tile := image.NewNRGBA(image.Rect(0, 0, terrainTileSize, terrainTileSize))
	draw.Draw(tile, covered, image.NewUniform(sample), image.Point{}, draw.Src)
	path := filepath.Join(dir, fmt.Sprint(zoom), "0")
	if err := os.MkdirAll(path, 0750); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if err := nativewebp.Encode(&body, tile, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "0.webp"), body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertOpaqueTerrain(t *testing.T, tile image.Image) {
	t.Helper()
	for y := tile.Bounds().Min.Y; y < tile.Bounds().Max.Y; y++ {
		for x := tile.Bounds().Min.X; x < tile.Bounds().Max.X; x++ {
			r, g, b, a := tile.At(x, y).RGBA()
			if a != 0xffff || r|g|b == 0 {
				t.Fatalf("pixel %d,%d is transparent or encodes -10,000 m: %d,%d,%d,%d", x, y, r, g, b, a)
			}
		}
	}
}
