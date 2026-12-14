// Copernicus GLO-90 inputs are selected from the public catalog on its one-degree grid.
package build

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/mapsrv/internal/geofabrik"
)

const demBase = "https://copernicus-dem-90m.s3.eu-central-1.amazonaws.com"
const maxDEMSize = 32 << 20

var demCode = regexp.MustCompile(`^Copernicus_DSM_COG_30_([NS])(\d{2})_00_([EW])(\d{3})_00_DEM$`)

type demCell struct {
	name     string
	lat, lon int
	path     string
}

func (r *run) demSources(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, "GET", demBase+"/tileList.txt", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Minute}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("reading Copernicus tile catalog: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("Copernicus tile catalog returned HTTP %d", response.StatusCode)
	}
	cells, err := selectDEMCells(response.Body, r.regions)
	if err != nil {
		return err
	}
	if len(cells) == 0 {
		return fmt.Errorf("Copernicus has no land DEM tiles for the chosen coverage")
	}
	area := (r.bounds[2] - r.bounds[0]) * (r.bounds[3] - r.bounds[1])
	required := int64(len(cells))*(maxDEMSize+(16<<20)) + int64(math.Ceil(area))*(16<<20) + (256 << 20)
	if err := requireSpace(r.config.DataDir, required); err != nil {
		return err
	}
	dir := filepath.Join(r.config.DataDir, "sources", "dem", "copernicus-90")
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	parts := []string{"copernicus-glo90-terrain-webp-512-hgt3601-v1", fmt.Sprint(r.bounds)}
	for _, cell := range cells {
		cell.path = filepath.Join(dir, cell.name+".tif")
		changed, err := downloadDEM(ctx, client, cell)
		if err != nil {
			return err
		}
		info, err := os.Stat(cell.path)
		if err != nil {
			return err
		}
		r.sourceStamp = max(r.sourceStamp, info.ModTime().Unix())
		if changed {
			_, _ = fmt.Fprintln(r.log, "Downloaded DEM cell", cell.name)
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", cell.name, info.Size(), info.ModTime().Unix()))
		r.dem = append(r.dem, cell)
	}
	r.signature = fingerprint(parts)
	return nil
}

func selectDEMCells(body io.Reader, regions []geofabrik.Region) ([]demCell, error) {
	bounds := make([]geofabrik.Bounds, 0, len(regions))
	for _, region := range regions {
		item, err := region.Bounds()
		if err != nil {
			return nil, err
		}
		bounds = append(bounds, item)
	}
	scanner := bufio.NewScanner(io.LimitReader(body, 16<<20))
	var output []demCell
	for scanner.Scan() {
		name := strings.TrimSpace(scanner.Text())
		matches := demCode.FindStringSubmatch(name)
		if len(matches) != 5 {
			continue
		}
		lat, _ := strconv.Atoi(matches[2])
		lon, _ := strconv.Atoi(matches[4])
		if matches[1] == "S" {
			lat = -lat
		}
		if matches[3] == "W" {
			lon = -lon
		}
		for _, b := range bounds {
			if float64(lon) < b[2] && float64(lon+1) > b[0] && float64(lat) < b[3] && float64(lat+1) > b[1] {
				output = append(output, demCell{name: name, lat: lat, lon: lon})
				break
			}
		}
	}
	sort.Slice(output, func(i, j int) bool { return output[i].name < output[j].name })
	return output, scanner.Err()
}

func downloadDEM(ctx context.Context, client *http.Client, cell demCell) (bool, error) {
	if stat, err := os.Stat(cell.path); err == nil && stat.Size() > 0 {
		return false, nil
	}
	address := demBase + "/" + cell.name + "/" + cell.name + ".tif"
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return false, err
	}
	res, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Copernicus DEM %s returned HTTP %d", cell.name, res.StatusCode)
	}
	if res.ContentLength > maxDEMSize {
		return false, fmt.Errorf("Copernicus DEM tile exceeds the reserved size")
	}
	file, err := os.CreateTemp(filepath.Dir(cell.path), ".dem-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	count, copyErr := io.Copy(file, io.LimitReader(res.Body, maxDEMSize+1))
	closeErr := file.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if count == 0 || count > maxDEMSize {
		return false, fmt.Errorf("Copernicus DEM transfer was empty or too large")
	}
	if modified, err := http.ParseTime(res.Header.Get("Last-Modified")); err == nil {
		if err := os.Chtimes(file.Name(), modified, modified); err != nil {
			return false, err
		}
	}
	return true, os.Rename(file.Name(), cell.path)
}
