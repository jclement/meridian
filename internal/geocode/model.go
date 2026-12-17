// Package geocode builds and serves an immutable SQLite index of OpenStreetMap features.
package geocode

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
	"golang.org/x/text/unicode/norm"
)

const Filename = "geocode.db"

type Properties struct {
	OSMType     string     `json:"osm_type"`
	OSMID       int64      `json:"osm_id"`
	OSMKey      string     `json:"osm_key"`
	OSMValue    string     `json:"osm_value"`
	Type        string     `json:"type"`
	Name        string     `json:"name,omitempty"`
	HouseNumber string     `json:"housenumber,omitempty"`
	Street      string     `json:"street,omitempty"`
	Postcode    string     `json:"postcode,omitempty"`
	City        string     `json:"city,omitempty"`
	County      string     `json:"county,omitempty"`
	State       string     `json:"state,omitempty"`
	Country     string     `json:"country,omitempty"`
	CountryCode string     `json:"countrycode,omitempty"`
	Extent      [4]float64 `json:"extent"`
	Label       string     `json:"label"`
	Layer       string     `json:"layer"`
	Distance    *int       `json:"distance_m,omitempty"`
}

type Point struct {
	Type        string     `json:"type"`
	Coordinates [2]float64 `json:"coordinates"`
}

type Feature struct {
	Type       string     `json:"type"`
	Geometry   Point      `json:"geometry"`
	Properties Properties `json:"properties"`
}

type Collection struct {
	Type     string    `json:"type"`
	Features []Feature `json:"features"`
}

type record struct {
	Properties
	id         int64
	point      geo.Point
	aliases    string
	importance int
	level      int
}

func (r record) feature(distance *int) Feature {
	p := r.Properties
	p.Distance = distance
	return Feature{"Feature", Point{"Point", [2]float64{r.point.Lon, r.point.Lat}}, p}
}

func tokens(value string) []string {
	folded := strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}
		return r
	}, norm.NFD.String(strings.ToLower(value)))
	return strings.FieldsFunc(folded, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

var abbreviations = map[string]string{
	"st": "street", "ave": "avenue", "rd": "road", "dr": "drive", "blvd": "boulevard",
	"hwy": "highway", "mt": "mount", "ft": "fort", "n": "north", "s": "south", "e": "east", "w": "west",
}

func normal(value string) string {
	words := tokens(value)
	for i, word := range words {
		if word == "st" && i < len(words)-1 && (i == 0 || i == 1 && startsWithNumber(words[0])) {
			word = "saint"
		}
		if full, ok := abbreviations[word]; ok {
			word = full
		}
		words[i] = word
	}
	return strings.Join(words, " ")
}

func startsWithNumber(word string) bool {
	for _, first := range word {
		return unicode.IsNumber(first)
	}
	return false
}

var placeRanks = map[string]int{
	"city": 90, "town": 80, "village": 70, "hamlet": 60, "suburb": 58, "neighbourhood": 52,
	"quarter": 50, "locality": 46, "island": 50, "islet": 42, "isolated_dwelling": 43,
}

func osmRecord(props map[string]json.RawMessage, address bool) record {
	get := func(key string) string {
		var value string
		_ = json.Unmarshal(props[key], &value)
		return strings.TrimSpace(value)
	}
	var r record
	_ = json.Unmarshal(props["@id"], &r.OSMID)
	switch get("@type") {
	case "node":
		r.OSMType = "N"
	case "way":
		r.OSMType = "W"
	case "relation":
		r.OSMType = "R"
	}
	if r.OSMID <= 0 || r.OSMType == "" {
		return record{}
	}
	r.Name = get("name")
	if r.Name == "" {
		r.Name = get("name:en")
	}
	r.HouseNumber, r.Street, r.Postcode = get("addr:housenumber"), get("addr:street"), get("addr:postcode")

	switch {
	case address && r.HouseNumber != "" && r.Street != "" && (r.OSMType == "N" || r.OSMType == "W" && get("building") != "" && get("building") != "no"):
		r.Layer, r.Type, r.OSMKey, r.OSMValue, r.importance = "address", "house", "place", "house", 15
		if r.Name == "" {
			r.Name = r.HouseNumber + " " + r.Street
		}
	case address:
		return record{}
	case r.Name != "" && get("boundary") == "administrative" && r.OSMType != "N":
		level, _ := strconv.Atoi(get("admin_level"))
		kind := map[int]string{2: "country", 4: "state", 6: "county", 8: "city"}[level]
		if kind != "" {
			r.level, r.Layer, r.Type, r.OSMKey, r.OSMValue, r.importance = level, "admin", kind, "boundary", "administrative", 74-level
			if level == 2 {
				r.CountryCode = strings.ToUpper(get("ISO3166-1:alpha2"))
				if len(r.CountryCode) != 2 {
					r.CountryCode = ""
				}
			}
		}
	case r.Name != "" && placeRanks[get("place")] > 0:
		value := get("place")
		r.Layer, r.Type, r.OSMKey, r.OSMValue, r.importance = "place", value, "place", value, placeRanks[value]
	case r.Name != "":
		for _, key := range []string{"amenity", "shop", "tourism", "leisure", "historic", "office", "craft", "aeroway", "railway", "public_transport", "natural", "waterway", "water", "boundary", "highway", "mountain_pass"} {
			value := get(key)
			if isPOI(key, value) {
				r.Layer, r.Type, r.OSMKey, r.OSMValue, r.importance = "poi", value, key, value, 30
				break
			}
		}
		if r.Layer == "" && r.OSMType == "W" && get("highway") != "" {
			r.Layer, r.Type, r.OSMKey, r.OSMValue, r.importance = "street", "street", "highway", get("highway"), 23
		}
	}
	names := []string{normal(r.Name)}
	for _, key := range []string{"name:en", "alt_name", "short_name", "official_name", "old_name"} {
		for name := range strings.SplitSeq(get(key), ";") {
			if value := normal(name); value != "" && !slices.Contains(names, value) {
				names = append(names, value)
			}
		}
	}
	r.aliases = strings.Join(names[1:], " ")
	if population, _ := strconv.ParseInt(strings.ReplaceAll(get("population"), ",", ""), 10, 64); population > 0 {
		r.importance += int(4 * math.Log10(float64(population)))
	}
	if get("wikidata") != "" || get("wikipedia") != "" {
		r.importance += 8
	}
	return r
}

func isPOI(key, value string) bool {
	if value == "" || value == "no" {
		return false
	}
	switch key {
	case "amenity", "shop", "tourism", "leisure", "historic", "office", "craft":
		return true
	case "aeroway":
		return value == "aerodrome" || value == "terminal"
	case "railway", "public_transport":
		return value == "station"
	case "natural":
		return slices.Contains([]string{"peak", "volcano", "saddle", "glacier", "water", "bay", "beach", "cape", "spring", "cave_entrance", "ridge"}, value)
	case "waterway":
		return value == "river" || value == "waterfall"
	case "water":
		return value == "lake" || value == "reservoir"
	case "boundary":
		return value == "national_park" || value == "protected_area"
	case "highway":
		return value == "trailhead"
	case "mountain_pass":
		return value == "yes"
	}
	return false
}

func geometry(raw []byte, area bool) (geo.Point, [4]float64, geom.Geometry, error) {
	if area {
		shape, err := geo.SplitCoverage(raw)
		if err != nil {
			return geo.Point{}, [4]float64{}, geom.Geometry{}, err
		}
		point, extent, err := representative(shape)
		return point, extent, shape, err
	}
	shape, err := geom.UnmarshalGeoJSON(raw, geom.NoValidate{})
	if err != nil {
		return geo.Point{}, [4]float64{}, geom.Geometry{}, err
	}
	point, extent, err := representative(shape)
	return point, extent, shape, err
}

func representative(shape geom.Geometry) (geo.Point, [4]float64, error) {
	point := shape.Centroid()
	if shape.Dimension() == 1 || (shape.Dimension() == 2 && !geom.Intersects(shape, point.AsGeometry())) {
		point = shape.PointOnSurface()
	}
	xy, ok := point.XY()
	p := geo.Point{Lat: xy.Y, Lon: xy.X}
	if !ok || !p.Valid() {
		return geo.Point{}, [4]float64{}, errGeometry
	}
	box := geo.Box(shape.Envelope())
	return p, [4]float64{box[0], box[3], box[2], box[1]}, nil
}
