// Package build stages, validates, and atomically publishes dataset generations.
package build

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/jobs"
)

type Publisher struct {
	Dir   string
	Store jobs.Store
}

func (p Publisher) location(dataset, id string) (dir, target string) {
	switch dataset {
	case "basemap":
		return filepath.Join(p.Dir, "tiles", "basemap"), id + ".pmtiles"
	case "routing":
		return filepath.Join(p.Dir, "valhalla"), id
	default:
		return filepath.Join(p.Dir, "elevation"), id
	}
}

// Recover brings SQLite and the routing restart marker in line with published pointers.
func (p Publisher) Recover(ctx context.Context) error {
	for _, dataset := range []string{"basemap", "routing", "elevation"} {
		if err := p.reconcile(ctx, dataset); err != nil {
			return err
		}
	}
	return nil
}

func (p Publisher) reconcile(ctx context.Context, dataset string) error {
	dir, _ := p.location(dataset, "")
	target, err := os.Readlink(filepath.Join(dir, "current"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if filepath.Base(target) != target || target == "." || target == ".." {
		return fmt.Errorf("invalid %s generation pointer", dataset)
	}
	if _, err := os.Stat(filepath.Join(dir, target)); err != nil {
		return err
	}
	id := target
	if dataset == "basemap" {
		id = strings.TrimSuffix(id, ".pmtiles")
	}
	if err := p.Store.Activate(ctx, dataset, id); err != nil {
		return err
	}
	if dataset == "routing" {
		return writeMarker(dir, id)
	}
	return nil
}

// Publish moves a validated artifact into its immutable destination and activates it.
func (p Publisher) Publish(ctx context.Context, dataset, staged string, g jobs.Generation) error {
	dir, target := p.location(dataset, g.ID)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.Store.RegisterGeneration(ctx, dataset, g); err != nil {
		return err
	}
	if err := os.Rename(staged, filepath.Join(dir, target)); err != nil {
		return err
	}
	if _, err := os.Stat(staged + geo.CoverageSuffix); err == nil {
		if err := os.Rename(staged+geo.CoverageSuffix, filepath.Join(dir, target)+geo.CoverageSuffix); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := syncDirectory(dir); err != nil {
		return err
	}
	if err := p.activate(dataset, dir, target); err != nil {
		return err
	}
	if err := p.prune(ctx, dataset); err != nil {
		slog.Warn("pruning old generations", "dataset", dataset, "error", err)
	}
	return nil
}

// Rollback swaps the current and previous generations for the named dataset.
func (p Publisher) Rollback(ctx context.Context, dataset string) (string, error) {
	info, err := p.Store.Dataset(ctx, dataset)
	if err != nil {
		return "", err
	}
	if info.Previous == nil {
		return "", fmt.Errorf("no previous generation is available")
	}
	id := info.Previous.ID
	dir, target := p.location(dataset, id)
	if _, err := os.Stat(filepath.Join(dir, target)); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return id, p.activate(dataset, dir, target)
}

func (p Publisher) activate(dataset, dir, target string) error {
	if err := flip(dir, target); err != nil {
		return err
	}
	// Once the link has moved, retry from the filesystem pointer even during shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		err := p.reconcile(ctx, dataset)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("reconciling published %s generation: %w", dataset, errors.Join(err, ctx.Err()))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("syncing directory %s: %w", path, err)
	}
	return nil
}

func flip(dir, target string) error {
	temp, err := os.MkdirTemp(dir, ".publish-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	link := filepath.Join(temp, "current")
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	if err := os.Rename(link, filepath.Join(dir, "current")); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func writeMarker(dir, id string) error {
	path := filepath.Join(dir, "GENERATION")
	if value, err := os.ReadFile(path); err == nil && string(value) == id+"\n" {
		return syncDirectory(dir)
	}
	file, err := os.CreateTemp(dir, ".generation-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(id + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func (p Publisher) prune(ctx context.Context, dataset string) error {
	obsolete, err := p.Store.ObsoleteGenerations(ctx, dataset)
	if err != nil {
		return err
	}
	for _, id := range obsolete {
		dir, target := p.location(dataset, id)
		if err := os.RemoveAll(filepath.Join(dir, target)); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, target) + geo.CoverageSuffix); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := p.Store.ForgetGeneration(ctx, dataset, id); err != nil {
			return err
		}
	}
	return nil
}

func artifactBytes(path string) (int64, error) {
	var size int64
	err := filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			data, err := entry.Info()
			if err != nil {
				return err
			}
			size += data.Size()
		}
		return nil
	})
	return size, err
}
