// Publication tests inspect both the filesystem and SQLite after activation and rollback.
package build

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/geo"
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

func TestPublishResumesAfterMovingArtifact(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	database, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	p := Publisher{Dir: dir, Store: jobs.Store{DB: database}}
	staged := filepath.Join(dir, "staged.pmtiles")
	if err := os.WriteFile(staged, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Publish(ctx, "basemap", staged, jobs.Generation{ID: "old"}); err != nil {
		t.Fatal(err)
	}

	generation := jobs.Generation{ID: "kept", Bytes: 4}
	if err := os.WriteFile(staged, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged+geo.CoverageSuffix, []byte("coverage"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Store.RegisterGeneration(ctx, "basemap", generation); err != nil {
		t.Fatal(err)
	}
	base, target := p.location("basemap", generation.ID)
	final := filepath.Join(base, target)
	if err := os.Rename(staged, final); err != nil {
		t.Fatal(err)
	}
	// Simulate interruption after the archive moved and before its sidecar or live pointer.
	for range 2 {
		if err := p.Publish(ctx, "basemap", staged, generation); err != nil {
			t.Fatal(err)
		}
	}
	coverage, err := os.ReadFile(final + geo.CoverageSuffix)
	if err != nil || string(coverage) != "coverage" {
		t.Fatalf("coverage was not moved with the kept archive: %q %v", coverage, err)
	}
	dataset, err := p.Store.Dataset(ctx, "basemap")
	if err != nil || dataset.Current == nil || dataset.Current.ID != "kept" ||
		dataset.Previous == nil || dataset.Previous.ID != "old" {
		t.Fatalf("resumed activation changed rollback history: %+v %v", dataset, err)
	}
	for _, id := range []string{"old", "kept"} {
		job := jobs.Job{Dataset: "basemap", PublishPlan: &jobs.PublishPlan{Generation: id}}
		if err := p.DiscardPublish(ctx, job, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(base, id+".pmtiles")); err != nil {
			t.Fatalf("retention cleanup removed a live or previous generation: %v", err)
		}
	}
}
