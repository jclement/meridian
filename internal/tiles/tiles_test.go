// Tile contract tests exercise a small committed PMTiles archive over HTTP.
package tiles

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	metadata := get("/tiles/basemap.json?key=example", "")
	if metadata.Code != 200 || !strings.Contains(metadata.Body.String(), "/{z}/{x}/{y}.mvt?key=example") {
		t.Fatal(metadata.Body.String())
	}
	tile := get("/tiles/basemap/0/0/0.pbf", "")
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
	if get("/tiles/basemap/0/0/0.mvt", tag).Code != 304 || get("/tiles/basemap/1/0/0.mvt", "").Code != 204 ||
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
	if get("/tiles/basemap/0/0/0.mvt", tag).Code != 200 {
		t.Fatal("generation was not reloaded")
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
