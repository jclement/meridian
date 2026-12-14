// Startup tests cover the shared database contract across process reopen.
package db

import (
	"context"
	"testing"
	"time"
)

func TestOpenReappliesNoMigrations(t *testing.T) {
	dir := t.TempDir()
	database, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("INSERT INTO settings VALUES ('sample', 'kept')"); err != nil {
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
	if _, err := tx.ExecContext(t.Context(), "INSERT INTO settings VALUES ('uncommitted','value')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var visible int
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE name='uncommitted'").Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("read pool could not read its WAL snapshot: %d %v", visible, err)
	}
	if _, err := reader.ExecContext(ctx, "INSERT INTO settings VALUES ('read-only','value')"); err == nil {
		t.Fatal("read pool accepted a write")
	}
}
