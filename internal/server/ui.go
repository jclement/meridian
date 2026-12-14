// The HTML shell and hashed static assets are embedded in the Go gateway.
package server

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"io/fs"
	"net/http"
	"regexp"
	"strings"

	"github.com/jclement/meridian/internal/httpx"
)

//go:embed static
var static embed.FS

var inlineTheme = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

func registerUI(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin", serveUI)
	mux.HandleFunc("GET /admin/{path...}", serveUI)
	assets, _ := fs.Sub(static, "static/admin")
	files := http.StripPrefix("/ui/", http.FileServerFS(assets))
	mux.HandleFunc("GET /ui/{file...}", func(w http.ResponseWriter, r *http.Request) {
		path := r.PathValue("file")
		info, err := fs.Stat(static, "static/admin/"+path)
		if !strings.HasPrefix(path, "assets/") || err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		files.ServeHTTP(w, r)
	})
}

func serveUI(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/admin/api/") {
		httpx.Error(w, 404, "not_found", "Unknown operator API endpoint.")
		return
	}
	serveShell(w, "static/admin/index.html")
}

func serveStatusUI(w http.ResponseWriter, _ *http.Request) {
	serveShell(w, "static/admin/status.html")
}

func serveShell(w http.ResponseWriter, filename string) {
	body, err := static.ReadFile(filename)
	if err != nil {
		httpx.Unavailable(w, "The web interface bundle has not been built.")
		return
	}
	scriptPolicy := "'self'"
	if match := inlineTheme.FindSubmatch(body); len(match) == 2 {
		hash := sha256.Sum256(match[1])
		scriptPolicy += " 'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "'"
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src "+scriptPolicy+
		"; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
