package geocode

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jclement/meridian/internal/geo"
)

func TestSearchFiltersBeforeCandidateLimits(t *testing.T) {
	var content strings.Builder
	for i := range 820 {
		// Rows both outside the bbox and outside the local search have equal names.
		content.WriteString(object(i+1, "node", `"name":"Oak Market","shop":"supermarket"`, point(-115.8, 51.4)))
		// Nearby rows without the search term must not consume the candidate budget.
		content.WriteString(object(i+1001, "node", `"name":"Other Shop","shop":"supermarket"`, point(-115.002, 51)))
		// Calgary is present in these context labels but not in their names.
		content.WriteString(object(i+2001, "node", `"name":"Another Shop","shop":"supermarket"`, point(-115.01, 51)))
		// Late primary-name matches must also outrank this FTS prefix crowd.
		content.WriteString(object(i+3001, "node", `"name":"Calgary Shop","shop":"supermarket"`, point(-115.01, 51)))
	}
	content.WriteString(object(5000, "node", `"name":"Calgary","place":"city","population":"1500000"`, point(-115, 51)))
	content.WriteString(object(5001, "node", `"name":"Oak Market","shop":"supermarket"`, point(-115, 51)))

	file := filepath.Join(t.TempDir(), Filename)
	buildFixture(t, file, content.String(), false)
	db, err := openDB(file, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, tc := range []struct {
		query string
		id    int64
	}{
		{"q=calg", 5000},
		{"q=calg&layer=poi", 3001},
		{"q=calgary+another&layer=poi", 2001}, // A complete earlier word can match the label.
		{"q=oak+market&bbox=-115.1,50.9,-114.9,51.1&layer=poi", 5001},
		{"q=oak+mar&bbox=-115.1,50.9,-114.9,51.1&layer=poi", 5001},
		{"q=oak+mar&lat=51&lon=-115&layer=poi", 5001},
	} {
		values, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		options, err := parseSearch(values)
		if err != nil {
			t.Fatal(err)
		}
		results, err := search(t.Context(), db, options)
		if err != nil || len(results) == 0 || results[0].Properties.OSMID != tc.id {
			t.Errorf("%s: got %+v, %v, want first id %d", tc.query, results, err, tc.id)
		}
	}
	opts, err := parseSearch(url.Values{"q": {"calg"}, "layer": {"poi"}})
	if err != nil {
		t.Fatal(err)
	}
	results, err := search(t.Context(), db, opts)
	if err != nil || len(results) != opts.limit {
		t.Fatalf("prefix results = %d, %v", len(results), err)
	}
	for _, item := range results {
		if item.Properties.Name != "Calgary Shop" {
			t.Errorf("prefix matched a label without a matching name: %+v", item.Properties)
		}
	}
}

func TestReverseCapsDenseSearchAndFiltersLayers(t *testing.T) {
	var content strings.Builder
	for i := range reverseRowLimit + 32 {
		content.WriteString(object(i+1, "node", `"name":"Other Cafe","amenity":"cafe"`, point(-115.03, 51)))
		content.WriteString(object(i+1001, "node", `"name":"Other Place","place":"suburb"`, point(-115, 51)))
	}
	content.WriteString(object(2001, "node", `"name":"Near Cafe","amenity":"cafe"`, point(-115.0005, 51)))
	content.WriteString(object(2002, "node", `"name":"Bookshop","addr:housenumber":"4","addr:street":"Main Street","shop":"books"`, point(-115, 51)))
	file := filepath.Join(t.TempDir(), Filename)
	buildFixture(t, file, content.String(), true)
	db, err := openDB(file, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	p := geo.Point{Lon: -115, Lat: 51}
	rows := 0
	err = reverseCandidates(t.Context(), db, p, 5000, []string{"poi"}, func(m match) {
		rows++
		if m.Layer != "poi" {
			t.Errorf("candidate in excluded layer %s", m.Layer)
		}
	})
	if err != nil || rows != reverseRowLimit {
		t.Fatalf("dense reverse examined %d feature rows, want %d; error %v", rows, reverseRowLimit, err)
	}
	for _, tc := range []struct {
		layer string
		id    int64
	}{{"poi", 2002}, {"address", 2002}, {"street", 0}} {
		out, err := reverse(t.Context(), db, reverseOptions{point: p, radius: 5000, limit: 1, layers: []string{tc.layer}})
		var id int64
		if len(out) != 0 {
			id = out[0].Properties.OSMID
		}
		if err != nil || id != tc.id {
			t.Errorf("reverse layer %s returned %+v, %v; want id %d", tc.layer, out, err, tc.id)
		}
	}
	// The third result requires expansion beyond the first 100 m step.
	out, err := reverse(t.Context(), db, reverseOptions{point: p, radius: 5000, limit: 3, layers: []string{"poi"}})
	if err != nil || len(out) != 3 || out[1].Properties.OSMID != 2001 || *out[2].Properties.Distance < 2000 {
		t.Errorf("expanding reverse = %+v, %v", out, err)
	}
}

func TestCoordinateLessShortPrefix(t *testing.T) {
	for _, tc := range []struct {
		query string
		ok    bool
	}{
		{"éà", false},
		{"abc", true},
		{"xyz ab", true},
	} {
		opts, err := parseSearch(url.Values{"q": {tc.query}})
		if (err == nil) != tc.ok {
			t.Errorf("parseSearch(%q): %v", tc.query, err)
		}
		if err == nil && strings.Contains(searchExpression(opts, namePrefixes(opts)), `"ab"*`) {
			t.Errorf("query %q uses an unscoped two-character prefix", tc.query)
		}
	}
}
