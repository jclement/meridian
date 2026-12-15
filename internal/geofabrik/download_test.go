package geofabrik

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExtractSourceAndCacheByURL(t *testing.T) {
	const defaultPath = "/north-america-latest.osm.pbf"
	modified := time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var requests []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, req.Method+" "+req.URL.Path)
		body := "extract from " + req.URL.Path
		tag := strconv.Quote(req.URL.Path)
		w.Header().Set("ETag", tag)
		w.Header().Set("Last-Modified", modified.Format(http.TimeFormat))
		if otherTag := req.Header.Get("If-None-Match"); otherTag != "" {
			requests[len(requests)-1] += " conditional"
			if otherTag != tag || req.Header.Get("If-Modified-Since") != modified.Format(http.TimeFormat) {
				t.Errorf("%s received validators from a different source", req.URL.Path)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if req.Method == http.MethodGet {
			fmt.Fprint(w, body)
		}
	}))
	defer server.Close()

	client := New(t.TempDir())
	transport := server.Client().Transport
	client.HTTP.Transport = extractTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() == "download.geofabrik.de" {
			req = req.Clone(req.Context())
			req.URL.Host = server.Listener.Addr().String()
		}
		return transport.RoundTrip(req)
	})
	region := Region{Properties: Properties{
		ID: "north-america", URLs: map[string]string{"pbf": "https://download.geofabrik.de" + defaultPath},
	}}
	var cachePaths []string
	for _, path := range []string{defaultPath, "/mirror/extract.osm.pbf", "/different/extract.osm.pbf"} {
		host := "download.geofabrik.de"
		if path != defaultPath {
			client.Mirrors = map[string]string{region.Properties.ID: server.URL + path}
			host = "127.0.0.1"
		}
		wantBody := "extract from " + path
		size, err := client.Size(t.Context(), region)
		if err != nil || size != int64(len(wantBody)) {
			t.Fatalf("Size for %s = %d, %v", path, size, err)
		}
		var progress []int64
		source, err := client.Download(t.Context(), region, size, func(done, total int64) {
			if total != size {
				t.Errorf("progress total = %d, want %d", total, size)
			}
			progress = append(progress, done)
		})
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(wantBody))
		if source.Digest != hex.EncodeToString(digest[:]) || source.Timestamp != modified.Unix() || source.Host != host ||
			len(progress) < 2 || progress[0] != 0 || progress[len(progress)-1] != size {
			t.Fatalf("source = %+v, progress = %v", source, progress)
		}
		body, err := os.ReadFile(source.Path)
		if err != nil || string(body) != wantBody {
			t.Fatalf("cache contents = %q, %v, want %q", body, err, wantBody)
		}
		if slices.Contains(cachePaths, source.Path) {
			t.Fatalf("source %s reused cache path %s", path, source.Path)
		}
		cachePaths = append(cachePaths, source.Path)
		cached, err := client.Download(t.Context(), region, size, nil)
		if cached != source || err != nil {
			t.Fatalf("conditional download = %+v, %v, want %+v", cached, err, source)
		}
	}
	client.Mirrors = map[string]string{"europe": server.URL + "/unused"}
	source, err := client.Download(t.Context(), region, 256, nil)
	if err != nil || source.Path != cachePaths[0] {
		t.Fatalf("download without a matching mirror = %+v, %v", source, err)
	}
	temps, err := filepath.Glob(filepath.Join(client.Dir, "sources", "osm", ".extract-*"))
	if err != nil || len(temps) != 0 {
		t.Fatalf("temporary extracts remain: %v, %v", temps, err)
	}
	mu.Lock()
	defer mu.Unlock()
	wantRequests := []string{
		"HEAD " + defaultPath, "GET " + defaultPath, "GET " + defaultPath + " conditional",
		"HEAD /mirror/extract.osm.pbf", "GET /mirror/extract.osm.pbf", "GET /mirror/extract.osm.pbf conditional",
		"HEAD /different/extract.osm.pbf", "GET /different/extract.osm.pbf", "GET /different/extract.osm.pbf conditional",
		"GET " + defaultPath + " conditional",
	}
	if !slices.Equal(requests, wantRequests) {
		t.Fatalf("requests = %v, want %v", requests, wantRequests)
	}
}

func TestMirrorRejectsHTTPRedirect(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "http://127.0.0.1:1/extract", http.StatusFound)
	}))
	defer server.Close()
	client := New(t.TempDir())
	client.HTTP = server.Client()
	client.Mirrors = map[string]string{"region": server.URL}
	region := Region{Properties: Properties{ID: "region"}}
	if _, err := client.Size(t.Context(), region); err == nil || !strings.Contains(err.Error(), "redirected outside HTTPS") {
		t.Fatalf("downgrade redirect returned %v", err)
	}
}

type extractTransport func(*http.Request) (*http.Response, error)

func (f extractTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
