// Package geo centralizes the longitude/latitude contract shared by the public APIs.
package geo

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type Point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Valid reports whether a coordinate is finite and lies on the WGS84 world.
func (p Point) Valid() bool {
	return p.Lat >= -90 && p.Lat <= 90 && p.Lon >= -180 && p.Lon <= 180
}

// ParsePoint parses two decimal coordinate strings in latitude, longitude order.
func ParsePoint(lat, lon string) (Point, error) {
	latitude, e1 := strconv.ParseFloat(strings.TrimSpace(lat), 64)
	longitude, e2 := strconv.ParseFloat(strings.TrimSpace(lon), 64)
	point := Point{Lat: latitude, Lon: longitude}
	if e1 != nil || e2 != nil || !point.Valid() {
		return Point{}, fmt.Errorf("invalid latitude or longitude")
	}
	return point, nil
}

// DecodePolyline decodes a bounded polyline at the requested decimal precision.
func DecodePolyline(encoded string, precision, maxPoints int) ([]Point, error) {
	decoder := polylineDecoder{text: encoded}
	scale := math.Pow10(precision)
	var lat, lon int64
	points := make([]Point, 0)
	for decoder.text != "" {
		latDelta, latOK := decoder.next()
		lonDelta, lonOK := decoder.next()
		lat += latDelta
		lon += lonDelta
		point := Point{Lat: float64(lat) / scale, Lon: float64(lon) / scale}
		if !latOK || !lonOK || !point.Valid() || len(points) >= maxPoints {
			return nil, fmt.Errorf("invalid polyline or too many coordinates")
		}
		points = append(points, point)
	}
	return points, nil
}

type polylineDecoder struct{ text string }

func (d *polylineDecoder) next() (int64, bool) {
	var value int64
	for shift := uint(0); shift <= 30 && len(d.text) > 0; shift += 5 {
		b := d.text[0]
		d.text = d.text[1:]
		if b < 63 || b > 126 {
			return 0, false
		}
		b -= 63
		value |= int64(b&31) << shift
		if b&32 == 0 {
			if value&1 != 0 {
				return ^(value >> 1), true
			}
			return value >> 1, true
		}
	}
	return 0, false
}

// Distance returns the great-circle distance between coordinates in meters.
func Distance(a, b Point) float64 {
	const earthRadius = 6371008.8
	rad := math.Pi / 180
	lat := math.Sin((b.Lat - a.Lat) * rad / 2)
	lon := math.Sin((b.Lon - a.Lon) * rad / 2)
	value := lat*lat + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*lon*lon
	return 2 * earthRadius * math.Asin(math.Sqrt(min(1, value)))
}
