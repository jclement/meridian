// Package geofabrik resolves operator selections against Geofabrik's public extract index.
package geofabrik

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/sourcehttp"
	"github.com/peterstace/simplefeatures/geom"
)

const indexURL = "https://download.geofabrik.de/index-v1.json"

type Client struct {
	Dir       string
	HTTP      *http.Client
	Mirrors   map[string]string
	indexOnce sync.Once
	indexGate chan struct{}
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
	c.indexOnce.Do(func() { c.indexGate = make(chan struct{}, 1) })
	select {
	case c.indexGate <- struct{}{}:
		defer func() { <-c.indexGate }()
	case <-ctx.Done():
		return Index{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return Index{}, err
	}
	path := c.indexFile()
	cached, err := os.ReadFile(path)
	if status, err := os.Stat(path); err == nil && time.Since(status.ModTime()) < 24*time.Hour {
		if index, err := decodeIndex(cached); err == nil {
			return index, nil
		}
	}
	fresh, err := c.fetchIndex(ctx)
	if err := ctx.Err(); err != nil {
		return Index{}, err
	}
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

func (c *Client) indexFile() string { return filepath.Join(c.Dir, "sources", "geofabrik-index.json") }

// CachedIndex reads the saved extract catalog without making an upstream request.
func (c *Client) CachedIndex() (Index, error) {
	cached, err := os.ReadFile(c.indexFile())
	if err != nil {
		return Index{}, err
	}
	return decodeIndex(cached)
}

func (c *Client) fetchIndex(ctx context.Context) ([]byte, error) {
	req, err := sourceRequest(ctx, http.MethodGet, indexURL, "", "")
	if err != nil {
		return nil, err
	}
	client := *c.HTTP
	if client.Timeout == 0 || client.Timeout > 60*time.Second {
		client.Timeout = 60 * time.Second
	}
	return sourcehttp.Fetch(&client, req, func(response *http.Response) ([]byte, error) {
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Geofabrik index returned HTTP %d", response.StatusCode)
		}
		const maxIndex = 40 << 20
		body, err := io.ReadAll(io.LimitReader(response.Body, maxIndex+1))
		if len(body) > maxIndex {
			return nil, fmt.Errorf("Geofabrik index exceeds %d bytes", maxIndex)
		}
		return body, err
	})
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

// Coverage normalizes a region's polygons to the two sides of the antimeridian.
func (region Region) Coverage() (geom.Geometry, error) {
	shape, err := geo.SplitCoverage(region.Geometry)
	if err != nil {
		return shape, fmt.Errorf("coverage for %q: %w", region.Properties.ID, err)
	}
	return shape, nil
}

// Coverage combines selected extract polygons, including any overlapping extracts.
func Coverage(regions []Region) (geom.Geometry, error) {
	var pieces []geom.Geometry
	for _, region := range regions {
		shape, err := region.Coverage()
		if err != nil {
			return geom.Geometry{}, err
		}
		pieces = append(pieces, shape.Dump()...)
	}
	return geom.UnaryUnion(geom.NewGeometryCollection(pieces).AsGeometry())
}
