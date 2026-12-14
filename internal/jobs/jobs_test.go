// Queue tests cover exclusivity, cancellation and dependency-ordered scheduled jobs.
package jobs

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
)

func TestQueueTransitions(t *testing.T) {
	db, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := Store{DB: db}
	now := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	if err := store.EnqueueDue(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueDue(t.Context(), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	first, err := store.Claim(t.Context())
	if err != nil || first.Dataset != "elevation" || !first.Scheduled {
		t.Fatalf("first claim: %+v, %v", first, err)
	}
	if _, err := store.Queue(t.Context(), "elevation", "build"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := store.Claim(t.Context()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second claim: %v", err)
	}
	if _, err := store.Cancel(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.startStep(t.Context(), first.ID, "publish", "Publishing", now.Unix()); err == nil {
		t.Fatal("cancelled job reached publish")
	}
	if err := store.Finish(t.Context(), first.ID, "cancelled", "test", nil); err != nil {
		t.Fatal(err)
	}
	second, err := store.Claim(t.Context())
	if err != nil || second.Dataset != "basemap" {
		t.Fatalf("second job: %+v, %v", second, err)
	}
	if err := store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovered, err := store.Get(t.Context(), second.ID)
	if err != nil || recovered.State != "failed" {
		t.Fatalf("recovered: %+v, %v", recovered, err)
	}
}
