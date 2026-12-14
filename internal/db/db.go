// Package db opens the shared WAL database and serializes startup migrations.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open creates the data directory, opens SQLite, and applies pending migrations.
func Open(ctx context.Context, dataDir string) (*sql.DB, error) {
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absolute, 0750); err != nil {
		return nil, fmt.Errorf("creating data directory: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(absolute, "meridian.db"),
		RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)&_txlock=immediate"}
	database, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("opening SQLite: %w", err)
	}
	database.SetMaxOpenConns(1)
	if err := migrate(ctx, database); err != nil {
		database.Close()
		return nil, fmt.Errorf("migrating SQLite: %w", err)
	}
	return database, nil
}

// OpenReader opens a read-only WAL pool after the writer has applied migrations.
func OpenReader(ctx context.Context, dataDir string) (*sql.DB, error) {
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(absolute, "meridian.db"),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)"}
	reader, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	reader.SetMaxOpenConns(8)
	if err := reader.PingContext(ctx); err != nil {
		reader.Close()
		return nil, err
	}
	return reader, nil
}

func migrate(ctx context.Context, database *sql.DB) error {
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS migrations (name TEXT PRIMARY KEY)")
	if err != nil {
		return err
	}
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	for _, name := range files {
		if err := apply(ctx, tx, name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return tx.Commit()
}

func apply(ctx context.Context, tx *sql.Tx, name string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM migrations WHERE name=?)", name).Scan(&exists); err != nil || exists {
		return err
	}
	body, err := migrations.ReadFile(name)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO migrations (name) VALUES (?)", name)
	return err
}
