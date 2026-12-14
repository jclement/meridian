// The routing adapters are tested against an HTTP upstream so credentials and wire formats are visible.
package routing

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestOSRMRequestGolden(t *testing.T) {
	for _, example := range []struct{ profile, query, fixture, overview string }{
		{"bike", "steps=true&alternatives=2&geometries=polyline6&overview=full", "osrm-cycling.json", "full"},
		{"driving", "", "osrm-default.json", ""},
	} {
		query, _ := url.ParseQuery(example.query)
		request, overview, err := translate(example.profile, "-114.07,51.04;-114.02,51.05", query)
		if err != nil || overview != example.overview {
			t.Fatalf("translation: %q %v", overview, err)
		}
		raw, _ := json.Marshal(request)
		expected, err := os.ReadFile("testdata/" + example.fixture)
		if err != nil || string(raw) != strings.TrimSpace(string(expected)) {
			t.Fatalf("got %s want %s (%v)", raw, expected, err)
		}
	}
}

func TestProxyStripsCredentialsAndPreservesError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/route" || r.URL.RawQuery != "json=%7b%7d" || r.Header.Get("X-API-Key") != "" {
			t.Errorf("bad upstream request %s %v", r.URL, r.Header)
		}
		data, _ := io.ReadAll(r.Body)
		if string(data) != " { } " {
			t.Errorf("body got %q", data)
		}
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"valhalla-native"}`))
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL)
	mux := http.NewServeMux()
	New(base).Register(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	req := httptest.NewRequest("POST", "/valhalla/route?key=sample&json=%7b%7d", strings.NewReader(" { } "))
	req.Header.Set("X-API-Key", "sample")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 400 || w.Body.String() != `{"error":"valhalla-native"}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestNativeRoutingLimits(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/status" || strings.Contains(r.URL.RawQuery, "verbose") || strings.Contains(string(body), "verbose") {
			t.Errorf("unsanitized upstream request %s %s", r.URL, body)
		}
		if r.URL.Query().Get("id") != "keep" {
			t.Error("lost nonverbose status argument")
		}
		w.WriteHeader(200)
	}))
	defer upstream.Close()
	base, _ := url.Parse(upstream.URL)
	mux := http.NewServeMux()
	New(base).Register(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	for _, test := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/valhalla/status?verbose=true&json=%7B%22verbose%22%3Atrue%7D&id=keep", "", 200},
		{"POST", "/valhalla/status?id=keep", `{"verbose":true,"format":"json"}`, 200},
		{"GET", "/valhalla/expansion", "", 404},
		{"POST", "/valhalla/sources_to_targets", `{"sources":[` + strings.Repeat("{},", MaxMatrixPairs) + `{}],"targets":[{}]}`, 400},
	} {
		req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != test.want {
			t.Errorf("%s %s: got %d want %d", test.method, test.path, w.Code, test.want)
		}
	}
	if calls != 2 {
		t.Fatalf("upstream calls = %d", calls)
	}
}
