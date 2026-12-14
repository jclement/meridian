// Coverage tests exercise a raw crossing ring and its hole independently of the live catalog.
package geo

import (
	"testing"

	"github.com/peterstace/simplefeatures/geom"
)

func TestSplitCoverageAcrossMeridian(t *testing.T) {
	raw := []byte(`{"type":"Polygon","coordinates":[[[170,45],[-170,45],[-170,60],[170,60],[170,45]],[[174,49],[-174,49],[-174,54],[174,54],[174,49]]]}`)
	shape, err := SplitCoverage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(shape.Dump()) != 2 {
		t.Fatalf("expected two meridian pieces: %s", shape.AsText())
	}
	for _, example := range []struct {
		lon, lat float64
		want     bool
	}{
		{172, 55, true}, {-172, 55, true}, {178, 52, false}, {-178, 52, false}, {0, 55, false},
	} {
		if got := geom.Intersects(shape, geom.NewPointXY(example.lon, example.lat).AsGeometry()); got != example.want {
			t.Errorf("%v,%v coverage = %t, want %t", example.lon, example.lat, got, example.want)
		}
	}
}
