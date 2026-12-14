// Package geofabrik resolves operator selections against Geofabrik's public extract index.
package geofabrik

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jclement/mapsrv/internal/geo"
)

const indexURL = "https://download.geofabrik.de/index-v1.json"

type Client struct {
	Dir  string
	HTTP *http.Client
	mu   sync.Mutex
}

type Index struct {
	Type     string   `json:"type"`
	Features []Region `json:"features"`
}

type Region struct {
	Type       string          `json:"type"`
	Geometry   json.RawMessage `json:"geometry"`
	Properties Properties      `json:"properties"`
}

type Properties struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Parent string            `json:"parent"`
	URLs   map[string]string `json:"urls"`
}

type Bounds [4]float64

// New initializes an extract client with bounded header and index fetch times.
func New(dir string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &Client{Dir: dir, HTTP: &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || r.URL.Scheme != "https" || r.URL.Hostname() != "download.geofabrik.de" {
			return fmt.Errorf("Geofabrik redirected outside the extract host")
		}
		return nil
	}}}
}

// Index returns a recent cached index, refreshing from Geofabrik when needed.
func (c *Client) Index(ctx context.Context) (Index, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := filepath.Join(c.Dir, "sources", "geofabrik-index.json")
	cached, err := os.ReadFile(path)
	if status, err := os.Stat(path); err == nil && time.Since(status.ModTime()) < 24*time.Hour {
		if index, err := decodeIndex(cached); err == nil {
			return index, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	fresh, err := c.fetchIndex(ctx)
	if err != nil {
		if fallback, readErr := decodeIndex(cached); readErr == nil {
			return fallback, nil
		}
		return Index{}, err
	}
	index, err := decodeIndex(fresh)
	if err != nil {
		return Index{}, err
	}
	if err := writeAtomic(path, fresh); err != nil {
		return Index{}, err
	}
	return index, nil
}

func (c *Client) fetchIndex(ctx context.Context) ([]byte, error) {
	response, err := c.request(ctx, "GET", indexURL, "", "")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("Geofabrik index returned HTTP %d", response.StatusCode)
	}
	const maxIndex = 40 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxIndex+1))
	if len(body) > maxIndex {
		return nil, fmt.Errorf("Geofabrik index exceeds %d bytes", maxIndex)
	}
	return body, err
}

func decodeIndex(body []byte) (Index, error) {
	var index Index
	if err := json.Unmarshal(body, &index); err != nil {
		return index, err
	}
	index.Features = filterRegions(index.Features)
	if index.Type != "FeatureCollection" || len(index.Features) == 0 {
		return index, fmt.Errorf("invalid Geofabrik feature collection")
	}
	return index, nil
}

func filterRegions(regions []Region) []Region {
	valid := regions[:0]
	for _, region := range regions {
		if region.Properties.ID != "" && sourceURL(region.Properties.URLs["pbf"]) && len(region.Geometry) > 0 {
			valid = append(valid, region)
		}
	}
	return valid
}

func sourceURL(address string) bool {
	parsed, err := url.Parse(address)
	return err == nil && parsed.Scheme == "https" && parsed.Host == "download.geofabrik.de" && parsed.User == nil && strings.HasSuffix(parsed.Path, ".osm.pbf")
}

// Select resolves IDs or download paths and removes selections covered by a selected ancestor.
func (index Index) Select(ids []string) ([]Region, error) {
	if len(ids) == 0 || len(ids) > 50 {
		return nil, fmt.Errorf("select between 1 and 50 extracts")
	}
	regions := map[string]Region{}
	byID := map[string]Region{}
	for _, region := range index.Features {
		properties := region.Properties
		regions[properties.ID] = region
		address := strings.TrimPrefix(properties.URLs["pbf"], "https://download.geofabrik.de/")
		regions[strings.TrimSuffix(address, "-latest.osm.pbf")] = region
		byID[properties.ID] = region
	}
	selected := map[string]bool{}
	for _, id := range ids {
		region, ok := regions[id]
		if !ok {
			return nil, fmt.Errorf("unknown Geofabrik extract %q", id)
		}
		selected[region.Properties.ID] = true
	}
	out := []Region{}
	for _, region := range index.Features {
		if selected[region.Properties.ID] && !covered(region.Properties.Parent, selected, byID) {
			out = append(out, region)
		}
	}
	return out, nil
}

func covered(parent string, selected map[string]bool, regions map[string]Region) bool {
	for range len(regions) {
		if parent == "" {
			break
		}
		if selected[parent] {
			return true
		}
		parent = regions[parent].Properties.Parent
	}
	return false
}

// Bounds returns the bounding box of the selected polygon geometries.
func (region Region) Bounds() (Bounds, error) {
	polygons, err := region.polygons()
	if err != nil {
		return Bounds{}, err
	}
	bounds := Bounds{180, 90, -180, -90}
	for _, polygon := range polygons {
		for _, ring := range polygon {
			for _, point := range ring {
				if len(point) < 2 || !(geo.Point{Lon: point[0], Lat: point[1]}).Valid() {
					continue
				}
				bounds[0], bounds[1] = math.Min(bounds[0], point[0]), math.Min(bounds[1], point[1])
				bounds[2], bounds[3] = math.Max(bounds[2], point[0]), math.Max(bounds[3], point[1])
			}
		}
	}
	if bounds[0] >= bounds[2] || bounds[1] >= bounds[3] {
		return bounds, fmt.Errorf("invalid coverage bounds for %q", region.Properties.ID)
	}
	return bounds, nil
}

func (region Region) polygons() ([][][][]float64, error) {
	var geometry struct {
		Type        string
		Coordinates json.RawMessage
	}
	if err := json.Unmarshal(region.Geometry, &geometry); err != nil {
		return nil, err
	}
	if geometry.Type == "Polygon" {
		var polygon [][][]float64
		err := json.Unmarshal(geometry.Coordinates, &polygon)
		return [][][][]float64{polygon}, err
	}
	var polygons [][][][]float64
	err := json.Unmarshal(geometry.Coordinates, &polygons)
	return polygons, err
}

// Contains reports whether point is inside any coverage polygon and outside its holes.
func (region Region) Contains(point geo.Point) bool {
	polygons, err := region.polygons()
	if err != nil {
		return false
	}
	for _, polygon := range polygons {
		if len(polygon) == 0 || !insideRing(point, polygon[0]) {
			continue
		}
		inHole := false
		for _, hole := range polygon[1:] {
			if insideRing(point, hole) {
				inHole = true
				break
			}
		}
		if !inHole {
			return true
		}
	}
	return false
}

func insideRing(p geo.Point, ring [][]float64) bool {
	inside := false
	for i, a := range ring {
		b := ring[(i+len(ring)-1)%len(ring)]
		if len(a) < 2 || len(b) < 2 || (a[1] > p.Lat) == (b[1] > p.Lat) {
			continue
		}
		if p.Lon < (b[0]-a[0])*(p.Lat-a[1])/(b[1]-a[1])+a[0] {
			inside = !inside
		}
	}
	return inside
}
