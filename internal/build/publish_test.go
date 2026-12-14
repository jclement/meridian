// Publication tests inspect both the filesystem and SQLite after activation and rollback.
package build

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jclement/mapsrv/internal/db"
	"github.com/jclement/mapsrv/internal/jobs"
	"github.com/jclement/mapsrv/internal/tiles"
)

func TestPublishRollbackAndRecovery(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	p := Publisher{Dir: dir, Store: jobs.Store{DB: database}}
	for _, id := range []string{"one", "two", "three"} {
		staged := filepath.Join(dir, "staged")
		if err := os.WriteFile(staged, []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		if err := p.Publish(t.Context(), "basemap", staged, jobs.Generation{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(dir, "tiles", "basemap", "current")
	check := func(expected string) {
		t.Helper()
		content, err := os.ReadFile(current)
		dataset, dbErr := p.Store.Dataset(t.Context(), "basemap")
		if err != nil || dbErr != nil || dataset.Current == nil || dataset.Current.ID != expected || string(content) != expected {
			t.Fatalf("current expected %q: %q, %v, %+v, %v", expected, content, err, dataset, dbErr)
		}
	}
	check("three")
	if _, err := os.Stat(filepath.Join(filepath.Dir(current), "one.pmtiles")); !os.IsNotExist(err) {
		t.Fatalf("obsolete generation: %v", err)
	}
	if _, err := p.Rollback(t.Context(), "basemap"); err != nil {
		t.Fatal(err)
	}
	check("two")
	if err := flip(filepath.Dir(current), "three.pmtiles"); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("three")
}

func TestBasemapFixtureDecodes(t *testing.T) {
	archive, err := tiles.Open("../tiles/testdata/basemap.pmtiles")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if err := validateVectorTile(archive); err != nil {
		t.Fatal(err)
	}
}
