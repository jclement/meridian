// OSRM simplified overview keeps endpoints and corners along the returned route.
package routing

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/jclement/meridian/internal/geo"
)

type lineString struct {
	Type        string       `json:"type"`
	Coordinates [][2]float64 `json:"coordinates"`
}

func simplifyGeometry(route map[string]json.RawMessage, format string) {
	if format == "geojson" {
		var line lineString
		if json.Unmarshal(route["geometry"], &line) != nil {
			return
		}
		points := make([]geo.Point, len(line.Coordinates))
		for i, coord := range line.Coordinates {
			points[i] = geo.Point{Lon: coord[0], Lat: coord[1]}
		}
		line.Coordinates = line.Coordinates[:0]
		for _, point := range simplify(points) {
			line.Coordinates = append(line.Coordinates, [2]float64{point.Lon, point.Lat})
		}
		route["geometry"], _ = json.Marshal(line)
		return
	}
	var raw string
	if json.Unmarshal(route["geometry"], &raw) != nil {
		return
	}
	precision := 5
	if format == "polyline6" {
		precision = 6
	}
	points, err := geo.DecodePolyline(raw, precision, 1_000_000)
	if err != nil || len(points) < 3 {
		return
	}
	route["geometry"], _ = json.Marshal(encodePolyline(simplify(points), precision))
}

func simplify(points []geo.Point) []geo.Point {
	if len(points) < 3 {
		return points
	}
	const overviewToleranceMeters = 15
	out := []geo.Point{points[0]}
	for i := 1; i < len(points)-1; i++ {
		a, b, c := out[len(out)-1], points[i], points[i+1]
		if geo.Distance(a, b)+geo.Distance(b, c)-geo.Distance(a, c) >= overviewToleranceMeters {
			out = append(out, b)
		}
	}
	return append(out, points[len(points)-1])
}

func encodePolyline(points []geo.Point, precision int) string {
	var encoded strings.Builder
	scale := math.Pow10(precision)
	var lat, lon int64
	for _, point := range points {
		nextLat, nextLon := int64(math.Round(point.Lat*scale)), int64(math.Round(point.Lon*scale))
		for _, delta := range []int64{nextLat - lat, nextLon - lon} {
			value := uint64(delta<<1) ^ uint64(delta>>63)
			for ; value >= 32; value >>= 5 {
				encoded.WriteByte(byte((value&31)|32) + 63)
			}
			encoded.WriteByte(byte(value) + 63)
		}
		lat, lon = nextLat, nextLon
	}
	return encoded.String()
}
