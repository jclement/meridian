// Copernicus catalog selection uses the same polygon intersection in previews and builds.
package geofabrik

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/sourcehttp"
	"github.com/peterstace/simplefeatures/geom"
)

const DEMHost = "copernicus-dem-90m.s3.eu-central-1.amazonaws.com"
const DEMBase = "https://" + DEMHost

var demCode = regexp.MustCompile(`^Copernicus_DSM_COG_30_([NS])(\d{2})_00_([EW])(\d{3})_00_DEM$`)

type DEMCell struct {
	Name     string
	Lat, Lon int
}

// FetchDEMCells reads the small public catalog and selects cells intersecting coverage.
func FetchDEMCells(ctx context.Context, coverage geom.Geometry) ([]DEMCell, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", DEMBase+"/tileList.txt", nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	cells, err := sourcehttp.Fetch(client, request, func(response *http.Response) ([]DEMCell, error) {
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", response.StatusCode)
		}
		return SelectDEMCells(response.Body, coverage)
	})
	if err != nil {
		return nil, fmt.Errorf("reading Copernicus tile catalog: %w", err)
	}
	return cells, nil
}

// SelectDEMCells returns unique catalog cells that intersect at least one coverage polygon.
func SelectDEMCells(body io.Reader, coverage geom.Geometry) ([]DEMCell, error) {
	parts := coverage.Dump()
	scanner := bufio.NewScanner(io.LimitReader(body, 16<<20))
	var cells []DEMCell
	seen := map[string]bool{}
	for scanner.Scan() {
		cell, ok := parseDEMCell(strings.TrimSpace(scanner.Text()))
		if !ok || seen[cell.Name] {
			continue
		}
		bounds := geo.Rectangle([4]float64{float64(cell.Lon), float64(cell.Lat), float64(cell.Lon + 1), float64(cell.Lat + 1)})
		if intersects(parts, bounds) {
			seen[cell.Name] = true
			cells = append(cells, cell)
		}
	}
	return cells, scanner.Err()
}

func parseDEMCell(name string) (DEMCell, bool) {
	matches := demCode.FindStringSubmatch(name)
	if len(matches) != 5 {
		return DEMCell{}, false
	}
	lat, _ := strconv.Atoi(matches[2])
	lon, _ := strconv.Atoi(matches[4])
	if matches[1] == "S" {
		lat = -lat
	}
	if matches[3] == "W" {
		lon = -lon
	}
	return DEMCell{name, lat, lon}, lat >= -90 && lat < 90 && lon >= -180 && lon < 180
}

func intersects(parts []geom.Geometry, bounds geom.Envelope) bool {
	for _, part := range parts {
		if part.Envelope().Intersects(bounds) && geom.Intersects(part, bounds.AsGeometry()) {
			return true
		}
	}
	return false
}
