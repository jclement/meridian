// Copernicus GLO-90 inputs are selected from the public catalog on its one-degree grid.
package build

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/geofabrik"
)

const (
	maxDEMSize              = 32 << 20
	demOutputPerCell        = 16 << 20
	hgtScratchPerWorker     = 64 << 20
	terrainScratchPerWorker = 2 << 30
	overviewScratchPerPatch = 24 << 20
)

type demCell struct {
	geofabrik.DEMCell
	path string
}

func (r *run) demSources(ctx context.Context) error {
	r.progress.Start("Reading the elevation tile catalog", "", 0, 0)
	catalog, err := geofabrik.FetchDEMCells(ctx, r.coverage)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Minute}
	if len(catalog) == 0 {
		return fmt.Errorf("Copernicus has no land DEM tiles for the chosen coverage")
	}
	dir := filepath.Join(r.config.DataDir, "sources", "dem", "copernicus-90")
	cells := make([]demCell, 0, len(catalog))
	for _, item := range catalog {
		cells = append(cells, demCell{DEMCell: item, path: filepath.Join(dir, item.Name+".tif")})
	}
	limit, err := config.WorkerMemoryLimit()
	if err != nil {
		return err
	}
	r.hgtWorkers = rasterWorkerLimit(r.config.WorkerThreads, limit, hgtWorkerMemory)
	r.terrainWorkers = rasterWorkerLimit(r.config.WorkerThreads, limit, terrainWorkerMemory)
	r.progress.Start("Planning terrain patches and disk use", "", 0, 0)
	r.patches, err = r.planTerrainPatches(ctx)
	if err != nil {
		return err
	}
	hgtScratch := int64(min(r.hgtWorkers, len(cells))) * hgtScratchPerWorker
	terrainScratch := int64(min(r.terrainWorkers, len(r.patches)))*terrainScratchPerWorker +
		int64(len(r.patches))*overviewScratchPerPatch
	required, cached := demDiskBudget(cells, max(hgtScratch, terrainScratch))
	if err := requireSpace(r.config.DataDir, required); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	parts := []string{"copernicus-glo90-terrain-webp-512-hgt3601-v3", r.coverage.AsText()}
	done := int64(cached)
	r.progress.Start("Downloading elevation tiles", "cells", done, int64(len(cells)))
	for _, cell := range cells {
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
			done++
			r.progress.Update(done)
			_, _ = fmt.Fprintln(r.log, "Downloaded DEM cell", cell.Name)
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", cell.Name, info.Size(), info.ModTime().Unix()))
		r.dem = append(r.dem, cell)
	}
	r.progress.Update(int64(len(cells)))
	r.signature = fingerprint(parts)
	return nil
}

func demDiskBudget(cells []demCell, scratch int64) (required int64, cached int) {
	// Cached inputs already occupy disk. Output and patch scratch still need room.
	required = int64(len(cells))*demOutputPerCell + scratch
	for _, cell := range cells {
		if demCached(cell.path) {
			cached++
		}
	}
	return required + int64(len(cells)-cached)*maxDEMSize, cached
}

func demCached(path string) bool {
	stat, err := os.Stat(path)
	return err == nil && stat.Mode().IsRegular() && stat.Size() > 0
}

func downloadDEM(ctx context.Context, client *http.Client, cell demCell) (bool, error) {
	if demCached(cell.path) {
		return false, nil
	}
	address := geofabrik.DEMBase + "/" + cell.Name + "/" + cell.Name + ".tif"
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
		return false, fmt.Errorf("Copernicus DEM %s returned HTTP %d", cell.Name, res.StatusCode)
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
