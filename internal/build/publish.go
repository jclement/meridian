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
	case "geocode":
		return filepath.Join(p.Dir, "geocode"), id
	default:
		return filepath.Join(p.Dir, "elevation"), id
	}
}

// Recover brings SQLite and the routing restart marker in line with published pointers.
func (p Publisher) Recover(ctx context.Context) error {
	for _, dataset := range jobs.Datasets() {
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
	if err := moveArtifact(staged, filepath.Join(dir, target), false); err != nil {
		return err
	}
	if err := moveArtifact(staged+geo.CoverageSuffix, filepath.Join(dir, target)+geo.CoverageSuffix, true); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(staged)); err != nil {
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

// moveArtifact resumes a rename interrupted before activation and never overwrites a destination.
func moveArtifact(src, dst string, optional bool) error {
	_, sourceErr := os.Lstat(src)
	_, destErr := os.Lstat(dst)
	switch {
	case sourceErr == nil && destErr == nil:
		return fmt.Errorf("publish destination already exists: %s", dst)
	case sourceErr == nil && os.IsNotExist(destErr):
		return os.Rename(src, dst)
	case os.IsNotExist(sourceErr) && (destErr == nil || optional && os.IsNotExist(destErr)):
		return nil
	default:
		return errors.Join(sourceErr, destErr)
	}
}

func stagedArtifact(dir, dataset string) string {
	if dataset == "basemap" {
		return filepath.Join(dir, "basemap.pmtiles")
	}
	return filepath.Join(dir, dataset)
}

func (b *Builder) publishValidated(ctx context.Context, dataset, stage string, plan jobs.PublishPlan, progress *jobs.Reporter) (string, error) {
	if !validPublishGeneration(plan.Generation) {
		return "", fmt.Errorf("invalid retained generation ID")
	}
	if plan.Expired(time.Now()) {
		return "", fmt.Errorf("the original publish retention period ended")
	}
	if err := progress.Step("publish", "Publishing the new generation"); err != nil {
		return "", err
	}
	current, err := b.Store.Dataset(ctx, dataset)
	if err != nil {
		return "", err
	}
	if plan.SupersededBy(current.Current) {
		return "", fmt.Errorf("a newer generation is already published")
	}
	staged := stagedArtifact(stage, dataset)
	sizePath := staged
	if _, err := os.Lstat(staged); os.IsNotExist(err) {
		dir, target := b.location(dataset, plan.Generation)
		sizePath = filepath.Join(dir, target)
	} else if err != nil {
		return "", err
	}
	size, err := artifactBytes(sizePath)
	if err != nil {
		return "", err
	}
	g := jobs.Generation{ID: plan.Generation, Built: plan.ValidatedAt, Source: plan.Source, Duration: plan.Duration,
		Bytes: size, Fingerprint: plan.Fingerprint, Regions: plan.Regions, SourceHosts: plan.SourceHosts}
	if err := b.Publish(ctx, dataset, staged, g); err != nil {
		return "", err
	}
	return "Published " + dataset + " generation " + g.ID, nil
}

// DiscardPublish removes a retained artifact already moved out of the build directory.
func (p Publisher) DiscardPublish(ctx context.Context, job jobs.Job, stage string) error {
	id := job.PublishPlan.Generation
	if !validPublishGeneration(id) {
		return fmt.Errorf("invalid retained generation ID")
	}
	catalog, err := p.Store.Dataset(ctx, job.Dataset)
	if err != nil {
		return err
	}
	for _, generation := range []*jobs.Generation{catalog.Current, catalog.Previous} {
		if generation != nil && generation.ID == id {
			return nil
		}
	}
	dir, target := p.location(job.Dataset, id)
	link, err := os.Readlink(filepath.Join(dir, "current"))
	if link == target {
		return nil
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	registered, err := p.Store.Generation(ctx, job.Dataset, id)
	if err != nil || registered == nil {
		return err
	}
	// If the source still exists, a colliding destination was never moved by this job.
	staged := stagedArtifact(stage, job.Dataset)
	for _, suffix := range []string{"", geo.CoverageSuffix} {
		if _, err := os.Lstat(staged + suffix); !os.IsNotExist(err) {
			if err != nil {
				return err
			}
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, target) + suffix); err != nil {
			return err
		}
	}
	return p.Store.ForgetGeneration(ctx, job.Dataset, id)
}

func validPublishGeneration(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id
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
