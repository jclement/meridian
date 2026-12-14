// Startup tests cover the shared database contract across process reopen.
package db

import (
	"testing"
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
