// The disk guard and downloader share the same definition of an existing DEM file.
package build

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDEMDiskBudgetCountsOnlyUncachedDownloads(t *testing.T) {
	dir := t.TempDir()
	cells := []demCell{
		{path: filepath.Join(dir, "cached.tif")},
		{path: filepath.Join(dir, "empty.tif")},
		{path: filepath.Join(dir, "missing.tif")},
	}
	if err := os.WriteFile(cells[0].path, []byte("cached"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cells[1].path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	want := int64(terrainScratchPerWorker + 3*demOutputPerCell + 2*maxDEMSize)
	if got, cached := demDiskBudget(cells, terrainScratchPerWorker); got != want || cached != 1 {
		t.Fatalf("disk budget = %d bytes with %d cached tiles, want %d bytes with 1 cached tile", got, cached, want)
	}
}
