// Startup tests cover the shared database contract across process reopen.
package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenReappliesNoMigrations(t *testing.T) {
	dir := t.TempDir()
	database, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("INSERT INTO settings (name,value) VALUES ('sample', 'kept')"); err != nil {
		t.Fatal(err)
	}
	database.Close()
	database, err = Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var result string
	if err := database.QueryRow("SELECT value FROM settings WHERE name='sample'").Scan(&result); err != nil || result != "kept" {
		t.Fatalf("read persisted setting: %q %v", result, err)
	}
}

func TestReaderDoesNotWaitForWriter(t *testing.T) {
	dir := t.TempDir()
	writer, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := OpenReader(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), "INSERT INTO settings (name,value) VALUES ('uncommitted','value')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var visible int
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE name='uncommitted'").Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("read pool could not read its WAL snapshot: %d %v", visible, err)
	}
	if _, err := reader.ExecContext(ctx, "INSERT INTO settings (name,value) VALUES ('read-only','value')"); err == nil {
		t.Fatal("read pool accepted a write")
	}
}

func TestJobProgressMigrationPreservesExistingJobs(t *testing.T) {
	dir := t.TempDir()
	database, err := sql.Open("sqlite", filepath.Join(dir, "meridian.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	tx, err := database.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("CREATE TABLE migrations (name TEXT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(migrations, "migrations/00[1-5]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if err := apply(t.Context(), tx, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO jobs (dataset,action,state,step,message,scheduled,queued,started,finished)
		VALUES ('routing','build','succeeded','publish','Built',0,10,20,30)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var state, step, message, unit, label string
	var done, finished int64
	var total, started, updated, phase sql.NullInt64
	var rate float64
	err = upgraded.QueryRow(`SELECT state,step,message,finished,progress_done,progress_total,progress_unit,progress_label,
		step_started,progress_updated,progress_started,progress_rate FROM jobs`).
		Scan(&state, &step, &message, &finished, &done, &total, &unit, &label, &started, &updated, &phase, &rate)
	if err != nil {
		t.Fatal(err)
	}
	if state != "succeeded" || step != "publish" || message != "Built" || finished != 30 {
		t.Fatalf("existing job changed: %s %s %q %d", state, step, message, finished)
	}
	if done != 0 || total.Valid || unit != "" || label != "" || started.Valid || updated.Valid || phase.Valid || rate != 0 {
		t.Fatal("legacy job did not receive the empty progress defaults")
	}
}
