// Style tests verify embedded assets and endpoint URL templating.
package styles

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStyleAssets(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, "", "https://maps.example.org", t.TempDir(), func(h http.HandlerFunc) http.HandlerFunc { return h }, false)
	for _, example := range []struct{ path, contains string }{
		{"/styles/outdoor/style.json?key=example", "https://maps.example.org/tiles/terrain.json?key=example"},
		{"/styles/light/style.json?key=example", "https://maps.example.org/fonts/{fontstack}/{range}.pbf?key=example"},
		{"/fonts/Missing,Noto%20Sans%20Regular/0-255.pbf", "Missing,Noto Sans Regular"},
		{"/sprites/light@2x.png", "PNG"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", example.path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), example.contains) {
			t.Errorf("%s did not return the expected asset: %d, %d bytes", example.path, w.Code, w.Body.Len())
		}
	}
}
