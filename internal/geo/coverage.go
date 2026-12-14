// Coverage keeps clipped polygons in conventional longitude coordinates for rasters and XYZ serving.
package geo

import (
	"fmt"
	"math"

	"github.com/peterstace/simplefeatures/geom"
)

const (
	CoverageSuffix = ".coverage.geojson"
	MercatorLimit  = 85.0511287798066
)

// SplitCoverage cuts a GeoJSON polygon or multipolygon at the antimeridian.
func SplitCoverage(raw []byte) (geom.Geometry, error) {
	input, err := geom.UnmarshalGeoJSON(raw, geom.NoValidate{})
	if err != nil {
		return geom.Geometry{}, err
	}
	var pieces []geom.Polygon
	for _, part := range input.Dump() {
		polygon, ok := part.AsPolygon()
		if !ok {
			return geom.Geometry{}, fmt.Errorf("coverage must contain only polygons")
		}
		split, err := splitPolygon(polygon)
		if err != nil {
			return geom.Geometry{}, err
		}
		pieces = append(pieces, split...)
	}
	if len(pieces) == 0 {
		return geom.Geometry{}, fmt.Errorf("coverage is empty")
	}
	return geom.NewMultiPolygon(pieces).AsGeometry(), nil
}

func splitPolygon(polygon geom.Polygon) ([]geom.Polygon, error) {
	rings := polygon.Coordinates()
	if len(rings) == 0 {
		return nil, nil
	}
	shell := unwrapRing(rings[0], 0)
	center := shell.Envelope().Center()
	anchor, _ := center.Coordinates()
	unwrapped := []geom.LineString{shell}
	for _, ring := range rings[1:] {
		unwrapped = append(unwrapped, unwrapRing(ring, anchor.X))
	}
	shape := geom.NewPolygon(unwrapped).AsGeometry()
	bounds := Box(shape.Envelope())
	first := int(math.Floor((bounds[0] + 180) / 360))
	last := int(math.Ceil((bounds[2]+180)/360)) - 1
	if first == 0 && last == 0 {
		return []geom.Polygon{shape.MustAsPolygon()}, shape.Validate()
	}
	return cutLongitudeStrips(shape, first, last)
}

func cutLongitudeStrips(shape geom.Geometry, first, last int) ([]geom.Polygon, error) {
	var pieces []geom.Polygon
	for strip := first; strip <= last; strip++ {
		shift := 360 * float64(strip)
		clipped, err := geom.Intersection(shape, Rectangle([4]float64{-180 + shift, -90, 180 + shift, 90}).AsGeometry())
		if err != nil {
			return nil, err
		}
		clipped = clipped.TransformXY(func(xy geom.XY) geom.XY {
			return geom.XY{X: max(-180, min(180, xy.X-shift)), Y: xy.Y}
		})
		for _, part := range clipped.Dump() {
			if polygon, ok := part.AsPolygon(); ok && !polygon.IsEmpty() {
				pieces = append(pieces, polygon)
			}
		}
	}
	return pieces, nil
}

func unwrapRing(ring geom.Sequence, anchor float64) geom.LineString {
	values := make([]float64, 0, ring.Length()*2)
	for i := 0; i < ring.Length(); i++ {
		point := ring.GetXY(i)
		point.X += 360 * math.Round((anchor-point.X)/360)
		values = append(values, point.X, point.Y)
		anchor = point.X
	}
	// An ordinary ring cannot wind around the pole. Keep the closing coordinate exactly equal.
	if len(values) >= 4 && math.Abs(values[len(values)-2]-values[0]) < 180 {
		copy(values[len(values)-2:], values[:2])
	}
	return geom.NewLineStringXY(values...)
}

// Box returns an envelope in west, south, east, north order.
func Box(envelope geom.Envelope) [4]float64 {
	low, _ := envelope.Min().Coordinates()
	high, _ := envelope.Max().Coordinates()
	return [4]float64{low.X, low.Y, high.X, high.Y}
}

// Rectangle converts bounds to an envelope.
func Rectangle(bounds [4]float64) geom.Envelope {
	return geom.NewEnvelope(geom.XY{X: bounds[0], Y: bounds[1]}, geom.XY{X: bounds[2], Y: bounds[3]})
}

// TileBounds converts a Web Mercator XYZ cell into geographic bounds.
func TileBounds(z uint8, x, y uint32) [4]float64 {
	n := math.Exp2(float64(z))
	lat := func(row uint32) float64 { return math.Atan(math.Sinh(math.Pi*(1-2*float64(row)/n))) * 180 / math.Pi }
	return [4]float64{float64(x)*360/n - 180, lat(y + 1), float64(x+1)*360/n - 180, lat(y)}
}
