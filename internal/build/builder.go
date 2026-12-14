// Builder coordinates source resolution, validation, and immutable publication.
package build

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/mapsrv/internal/config"
	"github.com/jclement/mapsrv/internal/geofabrik"
	"github.com/jclement/mapsrv/internal/jobs"
)

type Builder struct {
	Config config.Config
	Source *geofabrik.Client
	Publisher
}

type run struct {
	job           jobs.Job
	stage         string
	id            string
	config        config.Config
	log           io.Writer
	regions       []geofabrik.Region
	bounds        geofabrik.Bounds
	limits        jobs.Limits
	elevationID   string
	pbf           string
	mergePaths    []string
	sourceStamp   int64
	signature     string
	downloadSizes []int64
	dem           []demCell
}

// New binds the worker build tools to an installation.
func New(cfg config.Config, store jobs.Store) *Builder {
	return &Builder{cfg, geofabrik.New(cfg.DataDir), Publisher{cfg.DataDir, store}}
}

// Build executes or rolls back a dataset. Every physical artifact is validated before publish.
func (b *Builder) Build(ctx context.Context, job jobs.Job, dir string, log io.Writer, step func(string) error) (string, error) {
	if job.Action == "rollback" {
		if err := step("publish"); err != nil {
			return "", err
		}
		id, err := b.Rollback(ctx, job.Dataset)
		return "Rolled back to " + id, err
	}
	start := time.Now()
	run, err := b.prepare(ctx, job, dir, log, start)
	if err != nil {
		return "", err
	}
	if err := step("download"); err != nil {
		return "", err
	}
	if err := b.sources(ctx, run); err != nil {
		return "", err
	}
	current, err := b.Store.Dataset(ctx, job.Dataset)
	if err != nil {
		return "", err
	}
	if job.Scheduled && current.Current != nil && current.Current.Fingerprint == run.signature {
		return "Sources unchanged. Skipped the scheduled build.", nil
	}
	artifact, err := run.build(ctx, step)
	if err != nil {
		return "", err
	}
	size, err := artifactBytes(artifact)
	if err != nil {
		return "", err
	}
	if err := step("publish"); err != nil {
		return "", err
	}
	g := jobs.Generation{ID: run.id, Built: time.Now().Unix(), Source: run.sourceStamp, Duration: int64(time.Since(start).Seconds()), Bytes: size, Fingerprint: run.signature}
	if err := b.Publish(ctx, job.Dataset, artifact, g); err != nil {
		return "", err
	}
	return "Published " + job.Dataset + " generation " + g.ID, nil
}

func (b *Builder) prepare(ctx context.Context, job jobs.Job, dir string, log io.Writer, now time.Time) (*run, error) {
	r := &run{job: job, stage: dir, id: now.UTC().Format("20060102T150405Z") + "-" + strconv.FormatInt(job.ID, 36), config: b.Config, log: log}
	coverage, err := b.Store.Coverage(ctx)
	if err != nil {
		return nil, err
	}
	index, err := b.Source.Index(ctx)
	if err != nil {
		return nil, err
	}
	r.regions, err = index.Select(coverage)
	if err != nil {
		return nil, err
	}
	r.bounds, err = span(r.regions)
	if err != nil {
		return nil, err
	}
	r.limits, err = b.Store.Limits(ctx)
	if err != nil {
		return nil, err
	}
	if job.Dataset == "routing" {
		elevation, err := b.Store.Dataset(ctx, "elevation")
		if err != nil {
			return nil, err
		}
		if elevation.Current != nil {
			r.elevationID = elevation.Current.ID
		}
	}
	return r, nil
}

func span(regions []geofabrik.Region) (geofabrik.Bounds, error) {
	union := geofabrik.Bounds{180, 90, -180, -90}
	for _, region := range regions {
		bounds, err := region.Bounds()
		if err != nil {
			return union, err
		}
		union[0], union[1] = min(union[0], bounds[0]), min(union[1], bounds[1])
		union[2], union[3] = max(union[2], bounds[2]), max(union[3], bounds[3])
	}
	return union, nil
}

func (b *Builder) sources(ctx context.Context, r *run) error {
	if r.job.Dataset == "elevation" {
		return r.demSources(ctx)
	}
	var total int64
	for _, region := range r.regions {
		size, err := b.Source.Size(ctx, region)
		if err != nil {
			return err
		}
		total += size
		r.downloadSizes = append(r.downloadSizes, size)
	}
	if err := requireSpace(r.config.DataDir, total*3+(256<<20)); err != nil {
		return err
	}
	parts := []string{r.job.Dataset, r.elevationID}
	for i, region := range r.regions {
		_, _ = fmt.Fprintln(r.log, "Checking source", region.Properties.Name)
		allowance := r.downloadSizes[i] + max(25<<20, r.downloadSizes[i]/20)
		source, err := b.Source.Download(ctx, region, allowance)
		if err != nil {
			return err
		}
		stamp := source.Timestamp
		if value, err := r.capture(ctx, "osmium", "fileinfo", "-g", "header.option.osmosis_replication_timestamp", source.Path); err == nil {
			if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(string(value))); err == nil {
				stamp = parsed.Unix()
			}
		}
		r.mergePaths = append(r.mergePaths, source.Path)
		r.sourceStamp = max(r.sourceStamp, stamp)
		parts = append(parts, region.Properties.ID+"="+source.Digest)
	}
	if r.job.Dataset == "routing" {
		raw, _ := json.Marshal(r.limits)
		parts = append(parts, string(raw))
	}
	r.signature = fingerprint(parts)
	return nil
}

func fingerprint(parts []string) string {
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

func requireSpace(dir string, required int64) error {
	free, err := jobs.FreeBytes(dir)
	if err != nil {
		return err
	}
	if required <= 0 || free < uint64(required) {
		return fmt.Errorf("disk guard: need %.1f GiB free, have %.1f GiB", float64(required)/(1<<30), float64(free)/(1<<30))
	}
	return nil
}

func (r *run) build(ctx context.Context, step func(string) error) (string, error) {
	if r.job.Dataset != "elevation" {
		if err := step("merge"); err != nil {
			return "", err
		}
		r.pbf = r.mergePaths[0]
		if len(r.mergePaths) > 1 {
			r.pbf = filepath.Join(r.stage, "merged.osm.pbf")
			args := append([]string{"merge", "-o", r.pbf}, r.mergePaths...)
			if err := r.command(ctx, "osmium", args...); err != nil {
				return "", err
			}
		}
	}
	if err := step("build"); err != nil {
		return "", err
	}
	switch r.job.Dataset {
	case "basemap":
		return r.basemap(ctx, step)
	case "routing":
		return r.routing(ctx, step)
	case "elevation":
		return r.elevation(ctx, step)
	default:
		return "", fmt.Errorf("unknown dataset %q", r.job.Dataset)
	}
}

func (r *run) command(ctx context.Context, name string, args ...string) error {
	_, _ = fmt.Fprintln(r.log, "$", name, strings.Join(args, " "))
	cmd := builderCommand(ctx, name, args...)
	cmd.Dir = r.stage
	cmd.Env = append(os.Environ(), "OMP_NUM_THREADS="+strconv.Itoa(r.config.WorkerThreads))
	cmd.Stdout, cmd.Stderr = r.log, r.log
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (r *run) capture(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := builderCommand(ctx, name, args...)
	cmd.Dir = r.stage
	cmd.Stderr = r.log
	body, err := cmd.Output()
	if err != nil {
		slog.Debug("builder tool failed", "tool", name, "error", err)
	}
	return body, err
}
