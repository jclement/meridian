// Public metadata tests verify health and the generated integration guide.
package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/jobs"
)

func TestMetadata(t *testing.T) {
	t.Setenv("MERIDIAN_PUBLIC_URL", "https://maps.example.net")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, example := range []struct {
		path, contains string
		status         int
	}{
		{"/healthz", "test-version", 200},
		{"/readyz", "unavailable", 503},
		{"/AGENTS.md", "https://maps.example.net/tiles", 200},
		{"/api/v1/status", "https://maps.example.net", 200},
	} {
		recorder := httptest.NewRecorder()
		New(t.Context(), cfg, "test-version", nil, nil, nil, nil, jobs.Store{}, nil).ServeHTTP(recorder, httptest.NewRequest("GET", example.path, nil))
		if recorder.Code != example.status || !strings.Contains(recorder.Body.String(), example.contains) {
			t.Errorf("%s returned %d %s", example.path, recorder.Code, recorder.Body.String())
		}
	}
}
