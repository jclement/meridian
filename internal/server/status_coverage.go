package server

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/geofabrik"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/tiles"
	"github.com/peterstace/simplefeatures/carto"
	"github.com/peterstace/simplefeatures/geom"
)

type statusCoverage struct {
	Service   string   `json:"service"`
	Regions   []string `json:"regions"`
	Area      float64  `json:"area_km2"`
	Outline   string   `json:"outline"`
	Grid      string   `json:"graticule"`
	Coastline string   `json:"coastline"`
}

func (s *publicStatus) publishedCoverage(ctx context.Context, loaded map[string]tiles.LoadedArchive, live map[string]*jobs.Generation) statusCoverage {
	service, archive := "tiles", loaded["basemap"]
	if archive.Coverage.IsEmpty() {
		service, archive = "elevation", loaded["terrain"]
	}
	if archive.Coverage.IsEmpty() && live["routing"] != nil {
		g := live["routing"]
		service, archive.ID = "routing", g.ID
		if s.mapGeneration == service+"/"+archive.ID {
			return s.coverage
		}
		file := filepath.Join(s.dataDir, "valhalla", g.ID, "valhalla_tiles.tar"+geo.CoverageSuffix)
		if body, err := os.ReadFile(file); err == nil {
			archive.Coverage, _ = geom.UnmarshalGeoJSON(body)
		}
	}
	if archive.Coverage.IsEmpty() && live["geocode"] != nil {
		g := live["geocode"]
		service, archive.ID = "geocode", g.ID
		if s.mapGeneration == service+"/"+archive.ID {
			return s.coverage
		}
		if body, err := os.ReadFile(filepath.Join(s.dataDir, "geocode", g.ID, "geocode.db"+geo.CoverageSuffix)); err == nil {
			archive.Coverage, _ = geom.UnmarshalGeoJSON(body)
		}
	}
	if archive.Coverage.IsEmpty() {
		service, archive.ID = "", ""
	}
	generation := service + "/" + archive.ID
	if generation != s.mapGeneration {
		var regions []string
		if g := live[service]; g != nil {
			regions = g.Regions
		}
		if len(regions) == 0 && service != "" {
			regions = s.legacyRegionNames(ctx, archive.Coverage)
		}
		s.coverage = projectCoverage(service, regions, archive.Coverage)
		s.mapGeneration = generation
	}
	return s.coverage
}

func (s *publicStatus) legacyRegionNames(ctx context.Context, loaded geom.Geometry) []string {
	index, err := geofabrik.New(s.dataDir).CachedIndex()
	if err != nil {
		return nil
	}
	ids, err := s.catalog.Coverage(ctx)
	if err != nil {
		return nil
	}
	regions, err := index.Select(ids)
	if err != nil {
		return nil
	}
	shape, err := geofabrik.Coverage(regions)
	if err != nil || !geom.ExactEquals(loaded, shape, geom.IgnoreOrder) {
		return nil
	}
	names := make([]string, 0, len(regions))
	for _, region := range regions {
		names = append(names, region.Properties.Name)
	}
	return names
}

// projectCoverage lays out an Albers equal-area map in a 720 by 410 SVG viewport.
func projectCoverage(service string, regions []string, shape geom.Geometry) statusCoverage {
	result := statusCoverage{Service: service, Regions: []string{}}
	for _, name := range regions {
		if name = strings.TrimSpace(name); name != "" && len(name) <= 120 && !strings.ContainsAny(name, "/\\\r\n") {
			result.Regions = append(result.Regions, name)
		}
	}
	projection := carto.NewAlbersEqualAreaConic(6371.0088)
	projection.SetOrigin(geom.XY{X: -96, Y: 43})
	projection.SetStandardParallels(29.5, 45.5)
	wrap := func(p geom.XY) geom.XY {
		// Keep Alaska across the antimeridian adjacent to western North America.
		p.X = -96 + math.Remainder(p.X+96, 360)
		return p
	}
	project := func(p geom.XY) geom.XY { return projection.Forward(p) }
	west, south, east, north := -200.0, 14.0, -18.0, 85.0
	projected := shape.TransformXY(wrap).TransformXY(project)
	var view geom.Envelope
	if !projected.IsEmpty() {
		bounds := geo.Box(shape.TransformXY(wrap).Envelope())
		west, south, east, north = bounds[0], bounds[1], bounds[2], bounds[3]
		span := max(east-west, north-south)
		pad := span / 4
		west, south, east, north = west-pad, max(-89, south-pad), east+pad, min(89, north+pad)
		view = projected.Envelope()
		result.Area = math.Round(projected.Area()*10) / 10
	} else {
		for lon := west; lon <= east; lon += 2 {
			for _, lat := range []float64{south, north} {
				view = view.ExpandToIncludeXY(project(geom.XY{X: lon, Y: lat}))
			}
		}
	}
	box := geo.Box(view)
	scale := min(620/max(.001, box[2]-box[0]), 330/max(.001, box[3]-box[1]))
	center := geom.XY{X: (box[0] + box[2]) / 2, Y: (box[1] + box[3]) / 2}
	pixel := func(p geom.XY) geom.XY { return geom.XY{X: 360 + (p.X-center.X)*scale, Y: 205 - (p.Y-center.Y)*scale} }
	var outline, grid strings.Builder
	for _, part := range projected.Dump() {
		polygon, ok := part.AsPolygon()
		if !ok {
			continue
		}
		if simplified, err := polygon.Simplify(.55 / scale); err == nil && !simplified.IsEmpty() {
			polygon = simplified
		}
		for _, ring := range polygon.Coordinates() {
			for i := range ring.Length() {
				svgVertex(&outline, i, pixel(ring.GetXY(i)))
			}
			outline.WriteByte('Z')
		}
	}
	step := gridSpacing(max(east-west, north-south))
	for lon := math.Ceil(west/step) * step; lon <= east; lon += step {
		for i := range 65 {
			lat := south + (north-south)*float64(i)/64
			svgVertex(&grid, i, pixel(project(geom.XY{X: lon, Y: lat})))
		}
	}
	for lat := math.Ceil(south/step) * step; lat <= north; lat += step {
		for i := range 65 {
			lon := west + (east-west)*float64(i)/64
			svgVertex(&grid, i, pixel(project(geom.XY{X: lon, Y: lat})))
		}
	}
	result.Outline, result.Grid = outline.String(), grid.String()
	result.Coastline = projectCoastlines(wrap, func(p geom.XY) geom.XY { return pixel(project(p)) })
	return result
}

func gridSpacing(span float64) float64 {
	target := max(.0001, span/9)
	magnitude := math.Pow(10, math.Floor(math.Log10(target)))
	for _, multiplier := range []float64{1, 2, 5} {
		if multiplier*magnitude >= target {
			return multiplier * magnitude
		}
	}
	return 10 * magnitude
}

func svgVertex(out *strings.Builder, index int, point geom.XY) {
	if index == 0 {
		out.WriteByte('M')
	} else {
		out.WriteByte('L')
	}
	out.WriteString(strconv.FormatFloat(point.X, 'f', 1, 64))
	out.WriteByte(' ')
	out.WriteString(strconv.FormatFloat(point.Y, 'f', 1, 64))
}

//go:embed coastline.json.gz
var coastlineData []byte

var coastlines = sync.OnceValue(func() [][][2]float64 {
	reader, err := gzip.NewReader(bytes.NewReader(coastlineData))
	if err != nil {
		return nil
	}
	defer reader.Close()
	var lines [][][2]float64
	if json.NewDecoder(reader).Decode(&lines) != nil {
		return nil
	}
	return lines
})

func projectCoastlines(wrap, pixel func(geom.XY) geom.XY) string {
	frame := geom.NewEnvelope(geom.XY{}, geom.XY{X: 720, Y: 410})
	var out strings.Builder
	for _, line := range coastlines() {
		var last geom.XY
		var lastLon float64
		continued := false
		for i, coord := range line {
			point := wrap(geom.XY{X: coord[0], Y: coord[1]})
			mapped := pixel(point)
			visible := i != 0 && math.Abs(point.X-lastLon) < 180 &&
				frame.Intersects(geom.NewEnvelope(last, mapped))
			if visible {
				if !continued {
					svgVertex(&out, 0, last)
				}
				svgVertex(&out, 1, mapped)
			}
			last, lastLon, continued = mapped, point.X, visible
		}
	}
	return out.String()
}
