// Test the elevation API shape against the Valhalla height response contract.
package elevation

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/routing"
)

func TestElevation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/height" {
			t.Errorf("unexpected upstream action: %s", r.URL.Path)
		}
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		if strings.Contains(string(body), `"range":true`) {
			_, _ = w.Write([]byte(`{"shape":[{"lat":51,"lon":-114},{"lat":52,"lon":-114}],"range_height":[[0,1048],[111000,null]]}`))
			return
		}
		_, _ = w.Write([]byte(`{"height":[1048]}`))
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL)
	mux := http.NewServeMux()
	Register(mux, routing.New(base), func(h http.HandlerFunc) http.HandlerFunc { return h })
	for _, example := range []struct{ method, path, body, contains string }{
		{"GET", "/elevation/v1/point?lat=51&lon=-114", "", `"elevation_m":1048`},
		{"POST", "/elevation/v1/profile", `{"points":[[-114,51],[-114,52]]}`, `"distance_m":111000`},
		{"POST", "/api/v1/lookup", `{"locations":[{"latitude":51,"longitude":-114}]}`, `"elevation":1048`},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(example.method, example.path, strings.NewReader(example.body)))
		if w.Code != 200 || !strings.Contains(w.Body.String(), example.contains) {
			t.Errorf("%s: %d %s", example.path, w.Code, w.Body.String())
		}
	}
}
