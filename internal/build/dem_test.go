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
	want := int64(demRasterScratch + 3*demOutputPerCell + 2*maxDEMSize)
	if got := demDiskBudget(cells); got != want {
		t.Fatalf("disk budget = %d bytes, want %d", got, want)
	}
}
