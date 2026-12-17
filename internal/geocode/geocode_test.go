package geocode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/geo"
)

const square = `{"type":"Polygon","coordinates":[[[-116,50],[-114,50],[-114,52],[-116,52],[-116,50]]]}`
const citySquare = `{"type":"Polygon","coordinates":[[[-115.1,50.9],[-114.9,50.9],[-114.9,51.1],[-115.1,51.1],[-115.1,50.9]]]}`

func object(id int, kind, tags, geometry string) string {
	return fmt.Sprintf("\x1e"+`{"type":"Feature","geometry":%s,"properties":{"@id":%d,"@type":%q,%s}}`+"\n", geometry, id, kind, tags)
}

func point(lon, lat float64) string {
	return fmt.Sprintf(`{"type":"Point","coordinates":[%f,%f]}`, lon, lat)
}

func fixture(t *testing.T, file string, city string) {
	t.Helper()
	content := object(1, "relation", `"name":"Canada","boundary":"administrative","admin_level":"2","ISO3166-1:alpha2":"CA"`, square) +
		object(2, "relation", `"name":"Alberta","boundary":"administrative","admin_level":"4"`, square) +
		object(3, "relation", `"name":"`+city+`","boundary":"administrative","admin_level":"6"`, citySquare) +
		object(4, "node", `"name":"`+city+`","place":"town","population":"12000"`, point(-115, 51)) +
		object(5, "node", `"name":"`+city+`","shop":"gift"`, point(-115.01, 51.002)) +
		object(6, "node", `"name":"`+city+`side","place":"city","population":"150000"`, point(-115.45, 51.02)) +
		object(7, "node", `"name":"Café du Mont","amenity":"cafe","alt_name":"Mountain Café;Cliff Café","addr:housenumber":"123","addr:street":"Main St","addr:postcode":"ABC 123"`, point(-115.02, 51.01)) +
		object(8, "node", `"name":"Café du Mont","amenity":"cafe"`, point(-115.45, 51.02)) +
		object(9, "way", `"name":"Main St","highway":"residential"`, `{"type":"LineString","coordinates":[[-115.02,51.01],[-115.03,51.01]]}`) +
		object(10, "way", `"name":"Main Street","highway":"residential"`, `{"type":"LineString","coordinates":[[-115.03,51.01],[-115.04,51.01]]}`)
	buildFixture(t, file, content, true)
}

func buildFixture(t *testing.T, file, content string, addresses bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0750); err != nil {
		t.Fatal(err)
	}
	err := Build(t.Context(), file, BuildOptions{Addresses: addresses}, func(consume func(io.Reader) error) error {
		return consume(strings.NewReader(content))
	}, func(string, int64, int64) {})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNormalization(t *testing.T) {
	for _, pair := range [][2]string{
		{"  123 MÁIN St. N ", "123 main street north"},
		{"St. Louis", "saint louis"}, {"SAINT LOUIS", "saint louis"},
		{"Mt. Royal Ave", "mount royal avenue"}, {"Ft. Rd. W", "fort road west"},
		{"E. Park Blvd.", "east park boulevard"}, {"S Hwy Dr", "south highway drive"},
	} {
		if got := normal(pair[0]); got != pair[1] {
			t.Errorf("normal(%q) = %q, want %q", pair[0], got, pair[1])
		}
	}
}

func TestSearchRankingAndContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), Filename)
	fixture(t, path, "Banff")
	database, err := openDB(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	check := func(query string, near *geo.Point, layer string, expected int64) []Feature {
		t.Helper()
		opts := searchOptions{query: normal(query), near: near, limit: 10}
		if layer != "" {
			opts.layers = []string{layer}
		}
		out, err := search(t.Context(), database, opts)
		if err != nil || len(out) == 0 || out[0].Properties.OSMID != expected {
			t.Fatalf("%q: results = %+v, error = %v, want first id %d", query, out, err, expected)
		}
		return out
	}
	check("Banff", nil, "", 4)
	check("Café du Mo", nil, "poi", 7)
	near := &geo.Point{Lon: -115.45, Lat: 51.02}
	check("Cafe du Mont", near, "poi", 8)
	check("Cliff Cafe", nil, "poi", 7)
	addr := check("123 Main Street", nil, "address", 7)[0].Properties
	if addr.Label != "123 Main St, Banff, Alberta, Canada" || addr.Postcode != "ABC 123" || addr.CountryCode != "CA" || addr.Type != "house" {
		t.Fatalf("address properties = %+v", addr)
	}
	street := check("Main Street", nil, "street", 9)
	if len(street) != 1 || street[0].Properties.Extent[0] != -115.04 || street[0].Properties.Extent[2] != -115.02 {
		t.Fatalf("street fragments did not collapse: %+v", street)
	}
	box := bounds{-115.49, 51, -115.4, 51.04}
	out, err := search(t.Context(), database, searchOptions{query: normal("cafe du mont"), box: &box, limit: 10, layers: []string{"poi"}})
	if err != nil || len(out) != 1 || out[0].Properties.OSMID != 8 {
		t.Fatalf("bbox search = %+v, %v", out, err)
	}
}

func TestReverseDistanceAndFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), Filename)
	fixture(t, path, "Banff")
	database, err := openDB(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	out, err := reverse(t.Context(), database, reverseOptions{point: geo.Point{Lon: -115.0199, Lat: 51.01}, radius: 50, limit: 1, layers: []string{"address"}})
	if err != nil || len(out) != 1 || out[0].Properties.OSMID != 7 || *out[0].Properties.Distance != 7 || out[0].Properties.City != "Banff" {
		t.Fatalf("nearby reverse = %+v, %v", out, err)
	}
	out, err = reverse(t.Context(), database, reverseOptions{point: geo.Point{Lon: -115.07, Lat: 51.08}, radius: 20, limit: 1})
	if err != nil || len(out) != 1 || out[0].Properties.OSMID != 3 || out[0].Properties.State != "Alberta" || out[0].Properties.Country != "Canada" {
		t.Fatalf("fallback reverse = %+v, %v", out, err)
	}
	out, err = reverse(t.Context(), database, reverseOptions{point: geo.Point{Lon: -115.94, Lat: 51.98}, radius: 10, limit: 1})
	if err != nil || len(out) != 1 || out[0].Properties.OSMID != 2 {
		t.Fatalf("state fallback = %+v, %v", out, err)
	}
	out, err = reverse(t.Context(), database, reverseOptions{point: geo.Point{Lon: 15, Lat: 30}, radius: 50, limit: 1})
	if err != nil || len(out) != 0 {
		t.Fatalf("out of coverage = %+v, %v", out, err)
	}
}

func TestGeocodeHTTPAndGenerationSwitch(t *testing.T) {
	root := t.TempDir()
	client := New(root)
	defer client.Close()
	mux := http.NewServeMux()
	client.Register(mux, "", func(handler http.HandlerFunc) http.HandlerFunc { return handler })
	get := func(path string, status int) string {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequestWithContext(context.Background(), "GET", "/geocode/v1/"+path, nil))
		if res.Code != status {
			t.Fatalf("%s returned %d: %s", path, res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	if body := get("search?q=Banff", 503); !strings.Contains(body, `"no_data"`) {
		t.Fatal(body)
	}
	for _, path := range []string{"search?q=b", "search?q=ba", "search?q=Banff&lat=51", "search?q=Banff&limit=51", "search?q=Banff&layer=any", "search?q=Banff&bbox=1,2,0,4", "reverse?lat=NaN&lon=1", "reverse?lat=51&lon=1&radius_m=5001", "reverse?lat=51&lon=1&limit=21"} {
		get(path, 400)
	}
	publish := func(generation, city string) {
		t.Helper()
		fixture(t, filepath.Join(root, "geocode", generation, Filename), city)
		publishGeneration(t, client, generation)
	}
	publish("first", "Banff")
	body := get("search?q=Banff&layer=place&layer=poi,address&lang=fr", 200)
	var output Collection
	if err := json.Unmarshal([]byte(body), &output); err != nil || output.Type != "FeatureCollection" || len(output.Features) == 0 {
		t.Fatalf("Photon response: %s (%v)", body, err)
	}
	feature := output.Features[0]
	if feature.Type != "Feature" || feature.Geometry.Type != "Point" || feature.Geometry.Coordinates != [2]float64{-115, 51} ||
		feature.Properties.OSMType != "N" || feature.Properties.OSMID != 4 || feature.Properties.OSMKey != "place" ||
		feature.Properties.OSMValue != "town" || feature.Properties.Extent != [4]float64{-115, 51, -115, 51} || strings.Contains(body, `"distance_m"`) {
		t.Fatalf("unexpected Photon feature: %+v", feature)
	}
	if body := get("search?q=B&lat=51&lon=-115", 200); !strings.Contains(body, `"name":"Banff"`) {
		t.Fatalf("spatial type-ahead results = %s", body)
	}
	if body := get("search?q=Ba&lat=51&lon=-115", 200); !strings.Contains(body, `"name":"Banff"`) {
		t.Fatalf("spatial two-character type-ahead results = %s", body)
	}
	if body := get("search?q=Main+St&layer=street", 200); !strings.Contains(body, `"name":"Main St"`) {
		t.Fatalf("complete short last term results = %s", body)
	}
	publish("second", "Canmore")
	body = get("search?q="+url.QueryEscape("Banff"), 200)
	if body != "{\"type\":\"FeatureCollection\",\"features\":[]}\n" || client.Loaded() != "second" {
		t.Fatalf("query still serves previous generation: %s", body)
	}
	if body := get("search?q=Canmore", 200); !strings.Contains(body, `"name":"Canmore"`) {
		t.Fatal(body)
	}
}

func publishGeneration(t *testing.T, client *Client, name string) {
	t.Helper()
	swap := filepath.Join(client.root, "next")
	if err := os.Symlink(name, swap); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(swap, filepath.Join(client.root, "current")); err != nil {
		t.Fatal(err)
	}
	client.poll.Lock()
	client.next = time.Time{}
	client.poll.Unlock()
}

func TestGeocodeConcurrentGenerationSwitch(t *testing.T) {
	client := New(t.TempDir())
	defer client.Close()
	fixture(t, filepath.Join(client.root, "first", Filename), "Baseford")
	fixture(t, filepath.Join(client.root, "second", Filename), "Baseton")
	publishGeneration(t, client, "first")
	if client.Loaded() != "first" {
		t.Fatal("first generation did not load")
	}
	old := client.acquire()
	// Keep a request's lease alive across the switch, including between SQL statements.
	t.Cleanup(func() {
		if old != nil {
			old.release()
		}
	})
	if err := old.db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	client.Register(mux, "", func(handler http.HandlerFunc) http.HandlerFunc { return handler })
	var requests sync.WaitGroup
	started := make(chan struct{}, 6)
	for range cap(started) {
		requests.Go(func() {
			started <- struct{}{}
			for range 20 {
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, httptest.NewRequest("GET", "/geocode/v1/search?q=base&layer=place", nil))
				var got Collection
				err := json.Unmarshal(res.Body.Bytes(), &got)
				if res.Code != 200 || err != nil || len(got.Features) != 2 ||
					got.Features[0].Properties.Name != got.Features[1].Properties.Name+"side" {
					t.Errorf("mixed or unavailable generation: HTTP %d %s", res.Code, res.Body.String())
					return
				}
			}
		})
	}
	for range cap(started) {
		<-started
	}
	publishGeneration(t, client, "second")
	client.refresh()
	requests.Wait()
	if client.Loaded() != "second" {
		t.Fatal("second generation did not load")
	}
	var name string
	if err := old.db.QueryRowContext(t.Context(), "SELECT name FROM features WHERE osm_id=4").Scan(&name); err != nil || name != "Baseford" {
		t.Fatalf("old generation lease returned %q, %v", name, err)
	}
	oldDB := old.db
	old.release()
	old = nil
	if err := oldDB.PingContext(t.Context()); err == nil || err.Error() != "sql: database is closed" {
		t.Fatalf("retired database close: %v", err)
	}
}

func TestSlimGeocodeSources(t *testing.T) {
	trails := &HikingTrails{}
	err := trails.ReadRelations(strings.NewReader(`<osm>
	  <relation id="50"><member type="way" ref="11"/><member type="relation" ref="52"/><tag k="route" v="hiking"/><tag k="name" v="Foothill Trail"/></relation>
	  <relation id="51"><member type="way" ref="11"/><tag k="route" v="bus"/><tag k="name" v="Bus route"/></relation>
	  <relation id="52"><member type="way" ref="12"/><member type="relation" ref="50"/></relation>
	  <relation id="53"><member type="way" ref="11"/><tag k="route" v="hiking"/></relation>
	</osm>`))
	if err != nil {
		t.Fatal(err)
	}
	line := func(west, east float64) string {
		return fmt.Sprintf(`{"type":"LineString","coordinates":[[%f,51],[%f,51]]}`, west, east)
	}
	if err := trails.ReadWays(t.Context(), strings.NewReader(
		object(11, "way", `"highway":"path"`, line(-115.02, -115.01))+
			object(12, "way", `"highway":"track"`, line(-115.01, -114.95)))); err != nil {
		t.Fatal(err)
	}

	source := object(1, "node", `"name":"Banff","place":"town"`, point(-115, 51)) +
		object(2, "node", `"amenity":"cafe","name":"Summit Café","addr:housenumber":"7","addr:street":"Main Street"`, point(-115, 51)) +
		object(3, "node", `"addr:housenumber":"123","addr:street":"Main Street"`, point(-115, 51)) +
		object(4, "way", `"name":"Named Footway","highway":"footway"`, line(-115.1, -115.02)) +
		object(5, "way", `"name":"Named Service","highway":"service"`, line(-115.1, -115.02)) +
		object(6, "way", `"name":"Named Track","highway":"track"`, line(-115.1, -115.02)) +
		object(7, "way", `"name":"Named Building","building":"yes"`, line(-115.1, -115.02)) +
		object(8, "way", `"name":"Named Landuse","landuse":"residential"`, line(-115.1, -115.02)) +
		object(9, "way", `"name":"Main St","highway":"residential"`, line(-115.02, -115.01)) +
		object(10, "way", `"name":"Main Street","highway":"tertiary"`, line(-115.01, -114.97)) +
		object(54, "node", `"name":"Canmore","place":"town"`, point(-115.5, 51)) +
		object(55, "way", `"name":"Main Street","highway":"residential"`, line(-115.52, -115.51))
	for _, enabled := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), Filename)
		err := Build(t.Context(), path, BuildOptions{Addresses: enabled, Trails: trails},
			func(consume func(io.Reader) error) error { return consume(strings.NewReader(source)) }, func(string, int64, int64) {})
		if err != nil {
			t.Fatal(err)
		}
		db, err := openDB(path, true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var addresses, streets, pois, nonStreet int
		err = db.QueryRowContext(t.Context(), `SELECT sum(layer='address'),sum(layer='street'),sum(layer='poi'),
			sum(name LIKE 'Named %' OR name='Bus route') FROM features`).Scan(&addresses, &streets, &pois, &nonStreet)
		expectedAddresses := 0
		if enabled {
			expectedAddresses = 2
		}
		if err != nil || addresses != expectedAddresses || streets != 2 || pois != 2 || nonStreet != 0 {
			t.Fatalf("addresses enabled=%t -> addresses=%d streets=%d pois=%d excluded=%d: %v", enabled, addresses, streets, pois, nonStreet, err)
		}
		results, err := search(t.Context(), db, searchOptions{query: "123 main street", layers: []string{"address"}, limit: 5})
		if err != nil || (len(results) > 0) != enabled {
			t.Fatalf("address layer for enabled=%v returned %+v, %v", enabled, results, err)
		}
		results, err = search(t.Context(), db, searchOptions{query: "foothill tra", layers: []string{"poi"}, limit: 5})
		if err != nil || len(results) != 1 || results[0].Properties.OSMType != "R" || results[0].Properties.OSMID != 50 ||
			results[0].Properties.Extent != [4]float64{-115.02, 51, -114.95, 51} {
			t.Fatalf("hiking relation result = %+v, %v", results, err)
		}
	}
	for _, enabled := range []bool{false, true} {
		filters := OSMFilters(enabled)
		if slices.Contains(filters, "nw/addr:housenumber") != enabled ||
			slices.Contains(filters, "nwr/name") || !slices.Contains(filters, "r/route=hiking") ||
			slices.Contains(filters, "w/highway") {
			t.Fatalf("unexpected filter with addresses=%t: %v", enabled, filters)
		}
	}
}

func TestCanadianMunicipalityAndContainingSettlement(t *testing.T) {
	district := `{"type":"Polygon","coordinates":[[[-115.09,50.94],[-114.96,50.94],[-114.96,51.07],[-115.09,51.07],[-115.09,50.94]]]}`
	settlement := `{"type":"Polygon","coordinates":[[[-115.08,50.97],[-115.04,50.97],[-115.04,51.02],[-115.08,51.02],[-115.08,50.97]]]}`
	content := object(1, "relation", `"name":"Alberta","boundary":"administrative","admin_level":"4","ISO3166-2":"CA-AB"`, square) +
		object(2, "relation", `"name":"Edmonton","boundary":"administrative","admin_level":"6"`, citySquare) +
		object(3, "relation", `"name":"Central Core","boundary":"administrative","admin_level":"8"`, district) +
		object(4, "node", `"name":"Edmonton","place":"city"`, point(-115, 51)) +
		object(5, "node", `"name":"Central Library","amenity":"library"`, point(-115.01, 51)) +
		object(6, "way", `"name":"West Village","place":"village"`, settlement) +
		object(7, "node", `"name":"West Library","amenity":"library"`, point(-115.05, 51)) +
		object(8, "node", `"name":"Near Town","place":"town"`, point(-115.049, 51))
	file := filepath.Join(t.TempDir(), Filename)
	buildFixture(t, file, content, false)
	db, err := openDB(file, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		id                int64
		kind, city, label string
	}{
		{2, "city", "", "Edmonton, Alberta, Canada"},
		{3, "district", "Edmonton", "Central Core, Edmonton, Alberta, Canada"},
		{4, "city", "Edmonton", "Edmonton, Alberta, Canada"},
		{5, "library", "Edmonton", "Central Library, Edmonton, Alberta, Canada"},
		{7, "library", "West Village", "West Library, West Village, Alberta, Canada"},
	} {
		var kind, city, label, code string
		err := db.QueryRowContext(t.Context(), "SELECT kind,city,label,countrycode FROM features WHERE osm_id=?", tc.id).
			Scan(&kind, &city, &label, &code)
		if err != nil || kind != tc.kind || city != tc.city || label != tc.label || code != "CA" {
			t.Errorf("OSM id %d: got %q, %q, %q, %q, %v, want %q, %q, %q, CA",
				tc.id, kind, city, label, code, err, tc.kind, tc.city, tc.label)
		}
	}
	if got, err := reverse(t.Context(), db, reverseOptions{point: geo.Point{Lon: -115.06, Lat: 51}, radius: 10, limit: 1}); err != nil ||
		len(got) != 1 || got[0].Properties.Label != "West Village, Alberta, Canada" {
		t.Errorf("containing settlement reverse = %+v, %v", got, err)
	}
}

func TestAdminKindsByCountry(t *testing.T) {
	for _, tc := range []struct {
		level      int
		code, want string
	}{{6, "US", "county"}, {8, "US", "city"}, {6, "CA", "city"}, {8, "CA", "district"}} {
		if got := adminKind(tc.level, "", tc.code, ""); got != tc.want {
			t.Errorf("adminKind(%s, %d) = %s, want %s", tc.code, tc.level, got, tc.want)
		}
	}
}
