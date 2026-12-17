package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/stats"
	"github.com/jclement/meridian/internal/tiles"
)

func TestPublicStatusSnapshotAndSharedRateLimit(t *testing.T) {
	ctx := t.Context()
	var probes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		_, _ = w.Write([]byte(`{"version":"private-upstream-version","tileset_last_modified":1}`))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	t.Setenv("MERIDIAN_DATA_DIR", dir)
	t.Setenv("MERIDIAN_VALHALLA_URL", upstream.URL)
	t.Setenv("MERIDIAN_PUBLIC_URL", "https://maps.example.com")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	writer, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := db.OpenReader(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := writer.Exec(`UPDATE settings SET value='2' WHERE name='public_rate_limit';
		UPDATE settings SET value='["https://private-origin.example.com"]' WHERE name='cors_origins';
		UPDATE policies SET mode='public' WHERE grp='tiles';
		INSERT INTO usage_hourly (hour,grp,status_class,country,requests,bytes,units)
			VALUES ((unixepoch()/3600)*3600,'tiles',2,'XY',40,2048,37);
		INSERT INTO tile_heat (day,z8_x,z8_y,requests) VALUES (0,1,2,345678);
		INSERT INTO origin_country_daily (day,country,requests) VALUES (0,'PRIVATE-COUNTRY',100)`); err != nil {
		t.Fatal(err)
	}
	catalog := jobs.Store{DB: writer}
	now := time.Now()
	live := jobs.Generation{ID: "published-tiles", Built: now.Unix() - 120, Source: now.Unix() - 3600,
		Bytes: 5000, Fingerprint: "private-fingerprint", Regions: []string{"Published region", "/private/local/location"}}
	if err := catalog.RegisterGeneration(ctx, "basemap", live); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Activate(ctx, "basemap", live.ID); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SetCoverage(ctx, []string{"future-region"}); err != nil {
		t.Fatal(err)
	}
	tileDir := filepath.Join(dir, "tiles", "basemap")
	if err := os.MkdirAll(tileDir, 0750); err != nil {
		t.Fatal(err)
	}
	tile, err := os.ReadFile("../tiles/testdata/basemap.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(tileDir, live.ID+".pmtiles")
	if err := os.WriteFile(archive, tile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(archive), filepath.Join(tileDir, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive+".coverage.geojson", []byte(`{"type":"Polygon","coordinates":[[[-115,50],[-113,50],[-113,52],[-115,52],[-115,50]]]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (auth.Store{DB: writer}).CreateKey(ctx, auth.KeyInput{
		Name: "private-key-name", Note: "private-key-note", Groups: []string{"tiles"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(`INSERT INTO jobs
		(dataset,action,state,scheduled,step,message,queued,started,progress_done,progress_total,progress_label,progress_started,progress_updated,progress_rate)
		VALUES ('elevation','build','running',0,'build','private job log at /private/local/file',?,?,42,100,'/private/build phase with secret',?,?,.5)`,
		now.Unix()-120, now.Unix()-120, now.Unix()-60, now.Unix()); err != nil {
		t.Fatal(err)
	}
	datasets := tiles.New(dir)
	defer datasets.Close()
	access := &auth.Access{Store: auth.Store{DB: writer, Reader: reader}}
	handler := New(ctx, cfg, "fixture-version", nil, access, datasets, stats.New(writer, reader), catalog, reader)

	req := httptest.NewRequest("GET", "/tiles/basemap.json", nil)
	tilesResponse := httptest.NewRecorder()
	handler.ServeHTTP(tilesResponse, req)
	if tilesResponse.Code != http.StatusOK {
		t.Fatalf("warming shared public rate bucket: %d %s", tilesResponse.Code, tilesResponse.Body)
	}
	// A status request must survive loss of SQLite and ignore supplied credentials.
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/v1/status?key=invalid", nil)
	req.Header.Set("Origin", "https://anywhere.example.org")
	handler.ServeHTTP(response, req)
	if response.Code != 200 || response.Header().Get("Cache-Control") != "public, max-age=30" ||
		response.Header().Get("Access-Control-Allow-Origin") != "*" || probes.Load() != 1 {
		t.Fatalf("status response: %d %v, Valhalla probes %d", response.Code, response.Header(), probes.Load())
	}
	var result statusSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Services) != 4 || result.Services[3].Name != "geocode" || result.Services[3].State != "no_data" || result.State != "loading" || result.DataBytes != 5000 || result.Services[0].State != "up" || !result.Services[0].Public ||
		result.Services[0].NextRefresh == nil || result.Services[1].State != "no_data" ||
		result.Coverage.Area < 10000 || result.Coverage.Outline == "" || len(result.Coverage.Regions) != 1 ||
		result.Coverage.Regions[0] != "Published region" || result.Usage.Today != 40 || result.Usage.TilesServed != 37 {
		t.Fatalf("unexpected snapshot: state=%s services=%+v coverage=%v/%v usage=%d",
			result.State, result.Services, result.Coverage.Regions, result.Coverage.Area, result.Usage.Today)
	}
	build := result.Services[2].Build
	if build == nil || build.Phase != "Building elevation data" || build.Percent == nil || *build.Percent != 42 || build.ETA == nil {
		t.Fatalf("missing sanitized progress: %+v", build)
	}
	assertStatusPrivacy(t, response.Body.Bytes())

	blocked := httptest.NewRecorder()
	handler.ServeHTTP(blocked, httptest.NewRequest("GET", "/api/v1/status", nil))
	if blocked.Code != http.StatusTooManyRequests || blocked.Header().Get("Retry-After") == "" {
		t.Fatalf("public status did not share the tile IP bucket: %d %s", blocked.Code, blocked.Body)
	}
}

func assertStatusPrivacy(t *testing.T, body []byte) {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	var check func(any)
	check = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, child := range value {
				for _, forbidden := range []string{"country", "countries", "origin", "referrer", "key", "path", "job_id", "logs", "message", "fingerprint", "heat", "ip"} {
					if name == forbidden || strings.HasPrefix(name, forbidden+"_") || strings.HasSuffix(name, "_"+forbidden) {
						t.Errorf("private field %q appeared in the status JSON", name)
					}
				}
				check(child)
			}
		case []any:
			for _, child := range value {
				check(child)
			}
		case string:
			for _, forbidden := range []string{"private-", "/private/", "private job", "future-region", "PRIVATE-COUNTRY"} {
				if strings.Contains(value, forbidden) {
					t.Errorf("private value %q appeared in the status JSON", forbidden)
				}
			}
		}
	}
	check(decoded)
}

func TestAlbersCoverageAcrossAntimeridian(t *testing.T) {
	shape, err := geo.SplitCoverage([]byte(`{"type":"Polygon","coordinates":[[[176,51],[-178,51],[-178,54],[176,54],[176,51]]]}`))
	if err != nil {
		t.Fatal(err)
	}
	coverage := projectCoverage("tiles", []string{"Aleutians"}, shape)
	if coverage.Area < 120000 || coverage.Area > 155000 || coverage.Outline == "" ||
		strings.Contains(coverage.Grid+coverage.Outline+coverage.Coastline, "NaN") {
		t.Fatalf("unexpected dateline projection area: %g km²", coverage.Area)
	}
	pacific := geo.Rectangle([4]float64{-130, 40, -110, 55}).AsGeometry()
	if projectCoverage("tiles", nil, pacific).Coastline == "" {
		t.Fatal("missing projected Pacific coastline")
	}
}
