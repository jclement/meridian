// Publication tests inspect both the filesystem and SQLite after activation and rollback.
package build

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/tiles"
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

func TestPublishReconcilesAfterCatalogWriteFailure(t *testing.T) {
	dir := t.TempDir()
	database, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	publisher := Publisher{Dir: dir, Store: jobs.Store{DB: database}}
	if _, err := database.Exec(`CREATE TRIGGER block_activation BEFORE UPDATE OF current_generation ON datasets
		BEGIN SELECT RAISE(ABORT,'simulated catalog failure'); END`); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, "validated.pmtiles")
	if err := os.WriteFile(staged, []byte("data"), 0640); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- publisher.Publish(t.Context(), "basemap", staged, jobs.Generation{ID: "test"}) }()
	current := filepath.Join(dir, "tiles", "basemap", "current")
	deadline := time.Now().Add(3 * time.Second)
	for {
		if target, err := os.Readlink(current); err == nil && target == "test.pmtiles" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("current link did not change")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-result:
		t.Fatalf("publish returned before the catalog could recover: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := database.Exec("DROP TRIGGER block_activation"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	catalog, err := publisher.Store.Dataset(t.Context(), "basemap")
	if err != nil || catalog.Current == nil || catalog.Current.ID != "test" {
		t.Fatalf("catalog was not reconciled: %+v %v", catalog, err)
	}
}

func TestRoutingDiskBudgetIncludesTwoNewGraphsAndRetainedGraphs(t *testing.T) {
	const gib = int64(1 << 30)
	needed, retained := routingSpace(15*gib, false, jobs.Dataset{
		Current: &jobs.Generation{Bytes: 30 * gib}, Previous: &jobs.Generation{Bytes: 31 * gib},
	})
	if needed < 90*gib || retained != 61*gib {
		t.Fatalf("new budget %.1f GiB, retained %.1f GiB", float64(needed)/float64(gib), float64(retained)/float64(gib))
	}
}
