// Tile contract tests exercise a small committed PMTiles archive over HTTP.
package tiles

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/protomaps/go-pmtiles/pmtiles"
)

func TestTiles(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "tiles", "basemap")
	if err := os.MkdirAll(dir, 0750); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("testdata/basemap.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old.pmtiles", "new.pmtiles"} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0640); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "current")
	if err := os.Symlink("old.pmtiles", path); err != nil {
		t.Fatal(err)
	}
	datasets := New(data)
	defer datasets.Close()
	mux := http.NewServeMux()
	datasets.Register(mux, "", "https://maps.example.org", func(h http.HandlerFunc) http.HandlerFunc { return h }, false)
	get := func(path, match string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("If-None-Match", match)
		mux.ServeHTTP(w, r)
		return w
	}
	tileURL := func(version string) string {
		t.Helper()
		metadata := get("/tiles/basemap.json?key=example%2Bkey", "")
		var data struct{ Tiles []string }
		if err := json.Unmarshal(metadata.Body.Bytes(), &data); metadata.Code != 200 || err != nil || len(data.Tiles) != 1 {
			t.Fatalf("TileJSON = %d %s", metadata.Code, metadata.Body)
		}
		address, err := url.Parse(data.Tiles[0])
		if err != nil || address.Host != "maps.example.org" || address.Path != "/tiles/basemap/{z}/{x}/{y}.mvt" ||
			address.Query().Get("v") != version || address.Query().Get("key") != "example+key" {
			t.Fatalf("TileJSON template = %q, %v", data.Tiles[0], err)
		}
		return strings.NewReplacer("{z}", "0", "{x}", "0", "{y}", "0").Replace(data.Tiles[0])
	}
	oldURL := tileURL("old")
	tile := get(oldURL, "")
	if tile.Code != 200 || tile.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal(tile.Code, tile.Header())
	}
	reader, err := gzip.NewReader(tile.Body)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !strings.Contains(string(raw), "water") {
		t.Fatalf("bad tile: %x, %v", raw, err)
	}
	tag := tile.Header().Get("ETag")
	if get(oldURL, tag).Code != 304 || get("/tiles/basemap/0/0/0.pbf", "").Code != 200 ||
		get("/tiles/basemap/1/0/0.mvt", "").Code != 204 ||
		get("/tiles/basemap/2/0/0.mvt", "").Code != 404 {
		t.Fatal("unexpected tile status")
	}
	if err := os.Symlink("new.pmtiles", path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
	datasets.next = time.Time{}
	if get(tileURL("new"), tag).Code != 200 || get(oldURL, tag).Code != 200 {
		t.Fatal("generation was not reloaded")
	}
}

func TestElevationGenerationVersionsTerrainURLs(t *testing.T) {
	root := t.TempDir()
	elevation := filepath.Join(root, "elevation")
	dir := filepath.Join(elevation, "built-42")
	if err := os.MkdirAll(dir, 0750); err != nil {
		t.Fatal(err)
	}
	var tile bytes.Buffer
	if err := png.Encode(&tile, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	directory := pmtiles.SerializeEntries([]pmtiles.EntryV3{{RunLength: 1, Length: uint32(tile.Len())}}, pmtiles.NoCompression)
	header := pmtiles.SerializeHeader(pmtiles.HeaderV3{
		RootOffset: pmtiles.HeaderV3LenBytes, RootLength: uint64(len(directory)),
		TileDataOffset: pmtiles.HeaderV3LenBytes + uint64(len(directory)), TileDataLength: uint64(tile.Len()),
		InternalCompression: pmtiles.NoCompression, TileCompression: pmtiles.NoCompression, TileType: pmtiles.Png,
		MinLonE7: -1800000000, MinLatE7: -850000000, MaxLonE7: 1800000000, MaxLatE7: 850000000,
	})
	if err := os.WriteFile(filepath.Join(dir, "terrain.pmtiles"), append(append(header, directory...), tile.Bytes()...), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("built-42", filepath.Join(elevation, "current")); err != nil {
		t.Fatal(err)
	}
	datasets := New(root)
	defer datasets.Close()
	mux := http.NewServeMux()
	datasets.Register(mux, "", "https://maps.example.org", func(h http.HandlerFunc) http.HandlerFunc { return h }, false)
	metadata := httptest.NewRecorder()
	mux.ServeHTTP(metadata, httptest.NewRequest("GET", "/tiles/terrain.json", nil))
	if metadata.Code != 200 || !strings.Contains(metadata.Body.String(), "/tiles/terrain/{z}/{x}/{y}.png?v=built-42") {
		t.Fatalf("terrain metadata = %d %s", metadata.Code, metadata.Body)
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest("GET", "/tiles/terrain/0/0/0.png?v=built-42", nil))
	if response.Code != 200 || !bytes.Equal(response.Body.Bytes(), tile.Bytes()) {
		t.Fatalf("versioned terrain tile = %d, %d bytes", response.Code, response.Body.Len())
	}
}

func TestDisjointGenerationCoverage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "basemap.pmtiles")
	body, err := os.ReadFile("testdata/basemap.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	coverage := `{"type":"MultiPolygon","coordinates":[[[[170,10],[180,10],[180,40],[170,40],[170,10]]],[[[-180,10],[-170,10],[-170,40],[-180,40],[-180,10]]]]}`
	if err := os.WriteFile(path+".coverage.geojson", []byte(coverage), 0600); err != nil {
		t.Fatal(err)
	}
	archive, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if !archive.ContainsTile(1, 0, 0) || !archive.ContainsTile(1, 1, 0) {
		t.Fatal("coverage missing one side of the meridian")
	}
	if archive.ContainsTile(1, 0, 1) || archive.ContainsTile(1, 1, 1) {
		t.Fatal("coverage extended south of the equator")
	}
}
