// Tileset handlers hold their archive read lock only while reading a local generation.
package tiles

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/peterstace/simplefeatures/geom"
	"github.com/protomaps/go-pmtiles/pmtiles"
)

const tileCache = "public, max-age=86400, stale-while-revalidate=604800"

const (
	BasemapAttribution = "© OpenStreetMap contributors © OpenMapTiles"
	TerrainAttribution = "Copernicus DEM © DLR / Airbus, provided under COPERNICUS by the European Union and ESA"
)

type generation struct {
	archive *Archive
	name    string
}

func (g generation) id() string { return strings.TrimSuffix(g.name, ".pmtiles") }

type Tiles struct {
	path    string
	mu      sync.RWMutex
	next    time.Time
	current map[string]generation
}

// New returns a lazily loaded set of basemap and terrain generations.
func New(dataDir string) *Tiles {
	return &Tiles{path: filepath.Join(dataDir, "tiles"), current: map[string]generation{}}
}

// Close releases currently active PMTiles archives.
func (t *Tiles) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, g := range t.current {
		g.archive.Close()
	}
	clear(t.current)
}

// Ready reports whether both configured tile archives have loaded successfully.
func (t *Tiles) Ready() bool {
	t.refresh()
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.current) == 2
}

// Loaded describes the archives the gateway can serve and their immutable footprints.
func (t *Tiles) Loaded() map[string]LoadedArchive {
	t.refresh()
	t.mu.RLock()
	defer t.mu.RUnlock()
	loaded := make(map[string]LoadedArchive, len(t.current))
	for name, generation := range t.current {
		loaded[name] = LoadedArchive{ID: generation.id(), Coverage: generation.archive.coverage}
	}
	return loaded
}

// LoadedArchive contains the active generation identifier and its coverage polygon.
type LoadedArchive struct {
	ID       string
	Coverage geom.Geometry
}

func (t *Tiles) refresh() {
	t.mu.RLock()
	pending := time.Now().After(t.next)
	t.mu.RUnlock()
	if !pending {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Now().Before(t.next) {
		return
	}
	t.next = time.Now().Add(10 * time.Second)
	for _, name := range []string{"basemap", "terrain"} {
		t.reload(name)
	}
}

func (t *Tiles) reload(name string) {
	dir := filepath.Join(t.path, name)
	target, err := os.Readlink(filepath.Join(dir, "current"))
	archiveFile := filepath.Join(dir, target)
	if name == "terrain" && os.IsNotExist(err) {
		dir = filepath.Join(t.path, "..", "elevation")
		target, err = os.Readlink(filepath.Join(dir, "current"))
		if err == nil && filepath.Base(target) == target {
			archiveFile = filepath.Join(dir, target, "terrain.pmtiles")
			target += ".pmtiles"
		}
	}
	if os.IsNotExist(err) {
		if existing, ok := t.current[name]; ok {
			existing.archive.Close()
			delete(t.current, name)
		}
		return
	}
	if err != nil || target != filepath.Base(target) || filepath.Ext(target) != ".pmtiles" || target == t.current[name].name {
		return
	}
	archive, err := Open(archiveFile)
	if err != nil {
		slog.Warn("opening tile generation", "tileset", name, "error", err)
		return
	}
	_, _, supported := tileFormat(name, archive.Header.TileType)
	if !supported {
		archive.Close()
		slog.Warn("unsupported tile format", "tileset", name)
		return
	}
	if existing, ok := t.current[name]; ok {
		existing.archive.Close()
	}
	t.current[name] = generation{archive: archive, name: target}
}

func tileFormat(name string, tileType pmtiles.TileType) (ext, contentType string, supported bool) {
	switch {
	case name == "basemap" && tileType == pmtiles.Mvt:
		return "mvt", "application/vnd.mapbox-vector-tile", true
	case name == "terrain" && tileType == pmtiles.Png:
		return "png", "image/png", true
	case name == "terrain" && tileType == pmtiles.Webp:
		return "webp", "image/webp", true
	default:
		return "", "", false
	}
}

type handler struct {
	tiles   *Tiles
	base    string
	private bool
}

// Register mounts TileJSON and XYZ resources under the supplied route prefix.
func (t *Tiles) Register(mux *http.ServeMux, prefix, base string, wrap func(http.HandlerFunc) http.HandlerFunc, private bool) {
	h := handler{tiles: t, base: base + prefix, private: private}
	mux.HandleFunc("GET "+prefix+"/tiles/{file}", wrap(h.tileJSON))
	mux.HandleFunc("GET "+prefix+"/tiles/{set}/{z}/{x}/{file}", wrap(h.tile))
}

func (h handler) get(w http.ResponseWriter, name string) (generation, bool) {
	if name != "basemap" && name != "terrain" {
		httpx.Error(w, 404, "not_found", "Unknown tileset.")
		return generation{}, false
	}
	g, ok := h.tiles.current[name]
	if !ok {
		httpx.Unavailable(w, "Tileset is loading.")
	}
	return g, ok
}

func (h handler) tileJSON(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok {
		httpx.Error(w, 404, "not_found", "Unknown TileJSON resource.")
		return
	}
	h.tiles.refresh()
	h.tiles.mu.RLock()
	defer h.tiles.mu.RUnlock()
	g, ok := h.get(w, name)
	if !ok {
		return
	}
	raw, err := pmtiles.CreateTileJSON(g.archive.Header, g.archive.Metadata, "")
	var data map[string]any
	if err != nil || json.Unmarshal(raw, &data) != nil {
		httpx.Error(w, 500, "internal_error", "Could not read tile metadata.")
		return
	}
	if len(g.archive.coverageJSON) > 0 {
		center, _ := g.archive.coverage.PointOnSurface().Coordinates()
		data["center"] = []float64{center.X, center.Y, float64(g.archive.Header.CenterZoom)}
		data["bounds"] = geo.Box(g.archive.coverage.Envelope())
		data["coverage"] = json.RawMessage(g.archive.coverageJSON)
	}
	ext, _, _ := tileFormat(name, g.archive.Header.TileType)
	template := h.base + "/tiles/" + name + "/{z}/{x}/{y}." + ext + "?v=" + url.QueryEscape(g.id())
	data["tiles"] = []string{WithKey(template, r)}
	data["attribution"] = BasemapAttribution
	if name == "terrain" {
		data["encoding"] = "mapbox"
		data["attribution"] = TerrainAttribution
	}
	w.Header().Set("Cache-Control", "no-cache")
	httpx.JSON(w, 200, data)
}

// WithKey carries the caller's URL key into an asset URL without escaping template braces.
func WithKey(address string, r *http.Request) string {
	if key := r.URL.Query().Get("key"); key != "" {
		separator := "?"
		if strings.Contains(address, "?") {
			separator = "&"
		}
		return address + separator + "key=" + url.QueryEscape(key)
	}
	return address
}

func (h handler) tile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("set")
	yPart, ext, ok := strings.Cut(r.PathValue("file"), ".")
	z, e1 := strconv.ParseUint(r.PathValue("z"), 10, 8)
	x, e2 := strconv.ParseUint(r.PathValue("x"), 10, 32)
	y, e3 := strconv.ParseUint(yPart, 10, 32)
	if !ok || e1 != nil || e2 != nil || e3 != nil || z > 26 || x >= 1<<z || y >= 1<<z {
		httpx.Error(w, 404, "not_found", "Invalid tile coordinates.")
		return
	}
	h.tiles.refresh()
	h.tiles.mu.RLock()
	defer h.tiles.mu.RUnlock()
	g, ok := h.get(w, name)
	if !ok {
		return
	}
	expected, mime, _ := tileFormat(name, g.archive.Header.TileType)
	if ext != expected && !(name == "basemap" && ext == "pbf") || !g.archive.ContainsTile(uint8(z), uint32(x), uint32(y)) {
		httpx.Error(w, 404, "not_found", "Tile is outside coverage or uses an unsupported format.")
		return
	}
	h.writeTile(w, r, g, mime, uint8(z), uint32(x), uint32(y))
}

func (h handler) writeTile(w http.ResponseWriter, r *http.Request, g generation, mime string, z uint8, x, y uint32) {
	data, err := g.archive.Tile(z, x, y)
	if err != nil {
		slog.Error("reading tile", "error", err)
		httpx.Error(w, 500, "internal_error", "Could not read tile.")
		return
	}
	etag := fmt.Sprintf("%q", fmt.Sprintf("%s/%d/%d/%d", g.name, z, x, y))
	w.Header().Set("ETag", etag)
	cache := tileCache
	if h.private || r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		cache = "private, max-age=86400"
	}
	if h.private {
		cache = "private, no-store"
	}
	w.Header().Set("Cache-Control", cache)
	for match := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		if match = strings.TrimSpace(match); match == "*" || strings.TrimPrefix(match, "W/") == etag {
			w.WriteHeader(304)
			return
		}
	}
	if len(data) == 0 {
		w.WriteHeader(204)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if g.archive.Header.TileCompression == pmtiles.Gzip {
		w.Header().Set("Content-Encoding", "gzip")
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(200)
		return
	}
	_, _ = w.Write(data)
}
