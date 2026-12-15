// Package styles serves local, self-referencing MapLibre styles and their assets.
package styles

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/jclement/meridian/assets"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/jclement/meridian/internal/tiles"
	"google.golang.org/protobuf/encoding/protowire"
)

type Handler struct {
	files   fs.FS
	base    string
	private bool
}

var (
	assetName  = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	fontName   = regexp.MustCompile(`^[a-zA-Z0-9 _.-]+$`)
	glyphRange = regexp.MustCompile(`^(\d{1,5})-(\d{1,5})\.pbf$`)
	spriteFile = regexp.MustCompile(`^[a-zA-Z0-9_-]+(@2x)?\.(json|png)$`)
)

// Register mounts the style bundle and any local replacements.
func Register(mux *http.ServeMux, prefix, base, dataDir string, wrap func(http.HandlerFunc) http.HandlerFunc, private bool) {
	h := Handler{files: os.DirFS(dataDir + "/assets"), base: base + prefix, private: private}
	mux.HandleFunc("GET "+prefix+"/styles", wrap(h.list))
	mux.HandleFunc("GET "+prefix+"/styles/{name}/style.json", wrap(h.style))
	mux.HandleFunc("GET "+prefix+"/fonts/{font}/{range}", wrap(h.font))
	mux.HandleFunc("GET "+prefix+"/sprites/{file}", wrap(h.sprite))
}

func (h Handler) file(name string) ([]byte, error) {
	if data, err := fs.ReadFile(h.files, name); err == nil {
		return data, nil
	}
	return assets.Files.ReadFile(name)
}

func (h Handler) list(w http.ResponseWriter, r *http.Request) {
	names := map[string]bool{"light": true, "dark": true, "outdoor": true}
	files, _ := fs.ReadDir(h.files, "styles")
	for _, entry := range files {
		if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok && assetName.MatchString(name) {
			names[name] = true
		}
	}
	// JSON maps are sorted by the encoder, keeping the list deterministic.
	type item struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	out := map[string]item{}
	for name := range names {
		out[name] = item{name, tiles.WithKey(h.base+"/styles/"+name+"/style.json", r)}
	}
	httpx.JSON(w, 200, out)
}

func (h Handler) style(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !assetName.MatchString(name) {
		httpx.Error(w, 404, "not_found", "Style not found.")
		return
	}
	data, err := h.file("styles/" + name + ".json")
	if err != nil {
		httpx.Error(w, 404, "not_found", "Style not found.")
		return
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		httpx.Error(w, 500, "internal_error", "Invalid style document.")
		return
	}
	for id, value := range mapField(document, "sources") {
		if source, ok := value.(map[string]any); ok && (id == "basemap" || id == "terrain") {
			source["url"] = tiles.WithKey(h.base+"/tiles/"+id+".json", r)
			delete(source, "tiles")
		}
	}
	document["glyphs"] = tiles.WithKey(h.base+"/fonts/{fontstack}/{range}.pbf", r)
	if sprite, ok := document["sprite"].(string); ok && assetName.MatchString(sprite) {
		document["sprite"] = tiles.WithKey(h.base+"/sprites/"+sprite, r)
	}
	w.Header().Set("Cache-Control", "no-cache")
	httpx.JSON(w, 200, document)
}

func mapField(document map[string]any, key string) map[string]any {
	result, _ := document[key].(map[string]any)
	return result
}

func (h Handler) font(w http.ResponseWriter, r *http.Request) {
	rangeFile := r.PathValue("range")
	bounds := glyphRange.FindStringSubmatch(rangeFile)
	if len(bounds) != 3 {
		httpx.Error(w, 404, "not_found", "Glyph range not found.")
		return
	}
	start, _ := strconv.Atoi(bounds[1])
	end, _ := strconv.Atoi(bounds[2])
	if start%256 != 0 || end != start+255 || end > 65535 {
		httpx.Error(w, 404, "not_found", "Glyph range not found.")
		return
	}
	fontStack := r.PathValue("font")
	if len(fontStack) > 512 || strings.Count(fontStack, ",") >= 8 {
		httpx.Error(w, 400, "invalid_font_stack", "Choose at most eight font families in a font stack of up to 512 bytes.")
		return
	}
	stack := strings.Split(fontStack, ",")
	selected := make(map[uint64]bool)
	var glyphs []byte
	loaded := false
	for _, name := range stack {
		name = strings.TrimSpace(name)
		if name == "." || name == ".." || !fontName.MatchString(name) {
			httpx.Error(w, 404, "not_found", "Font not found.")
			return
		}
		data, err := h.file(path.Join("fonts", name, rangeFile))
		if err != nil {
			continue
		}
		loaded = true
		glyphs = appendGlyphs(glyphs, data, selected)
	}
	if !loaded {
		httpx.Error(w, 404, "not_found", "Glyph range not found.")
		return
	}
	body := appendString(nil, 1, strings.Join(stack, ","))
	body = appendString(body, 2, strings.TrimSuffix(rangeFile, ".pbf"))
	body = append(body, glyphs...)
	h.writeAsset(w, r, "application/x-protobuf", protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), body))
}

func appendString(dst []byte, field protowire.Number, value string) []byte {
	return protowire.AppendString(protowire.AppendTag(dst, field, protowire.BytesType), value)
}

func appendGlyphs(dst, data []byte, seen map[uint64]bool) []byte {
	number, kind, stack, _ := consume(data)
	if number != 1 || kind != protowire.BytesType || len(stack) == 0 {
		return dst
	}
	for len(stack) != 0 {
		field, typeID, value, size := consume(stack)
		if size < 0 {
			return dst
		}
		if field == 3 && typeID == protowire.BytesType {
			if id, ok := glyphID(value); ok && !seen[id] {
				seen[id] = true
				dst = append(dst, stack[:size]...)
			}
		}
		stack = stack[size:]
	}
	return dst
}

func (h Handler) sprite(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if !spriteFile.MatchString(file) {
		httpx.Error(w, 404, "not_found", "Sprite not found.")
		return
	}
	body, err := h.file("sprites/" + file)
	if err != nil {
		httpx.Error(w, 404, "not_found", "Sprite not found.")
		return
	}
	mime := "image/png"
	if strings.HasSuffix(file, ".json") {
		mime = "application/json"
	}
	h.writeAsset(w, r, mime, body)
}

func (h Handler) writeAsset(w http.ResponseWriter, r *http.Request, mime string, body []byte) {
	cache := "public, max-age=86400"
	if h.private || r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		cache = "private, no-store"
	}
	w.Header().Set("Cache-Control", cache)
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// glyphID finds a glyph's id field wherever it appears: real glyph PBFs
// (the bundled Noto Sans among them) write width, height and offsets before it.
func glyphID(glyph []byte) (uint64, bool) {
	for len(glyph) != 0 {
		field, kind, value, size := consume(glyph)
		if size < 0 {
			return 0, false
		}
		if field == 1 && kind == protowire.VarintType {
			id, read := protowire.ConsumeVarint(value)
			return id, read > 0
		}
		glyph = glyph[size:]
	}
	return 0, false
}

func consume(data []byte) (protowire.Number, protowire.Type, []byte, int) {
	number, kind, tag := protowire.ConsumeTag(data)
	if tag < 0 {
		return 0, 0, nil, tag
	}
	size := protowire.ConsumeFieldValue(number, kind, data[tag:])
	if size < 0 {
		return 0, 0, nil, size
	}
	value := data[tag : tag+size]
	if kind == protowire.BytesType {
		value, _ = protowire.ConsumeBytes(value)
	}
	return number, kind, value, tag + size
}
