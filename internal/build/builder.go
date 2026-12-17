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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/geofabrik"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/sourcehttp"
	"github.com/peterstace/simplefeatures/geom"
)

type Builder struct {
	Config config.Config
	Source *geofabrik.Client
	Publisher
}

type run struct {
	job            jobs.Job
	stage          string
	id             string
	config         config.Config
	log            io.Writer
	progress       *jobs.Reporter
	regions        []geofabrik.Region
	coverage       geom.Geometry
	limits         jobs.Limits
	elevationID    string
	pbf            string
	mergePaths     []string
	sourceStamp    int64
	sourceHosts    []string
	signature      string
	downloadSizes  []int64
	dem            []demCell
	patches        []terrainPatch
	hgtWorkers     int
	terrainWorkers int
}

// New binds the worker build tools to an installation.
func New(cfg config.Config, store jobs.Store) *Builder {
	source := geofabrik.New(cfg.DataDir)
	source.Mirrors = cfg.OSMMirrors
	return &Builder{cfg, source, Publisher{cfg.DataDir, store}}
}

// Build executes or rolls back a dataset. Every physical artifact is validated before publish.
func (b *Builder) Build(ctx context.Context, job jobs.Job, dir string, log io.Writer, progress *jobs.Reporter) (string, error) {
	// A previous failed catalog write must be reconciled before any later build or rollback.
	if err := b.Recover(ctx); err != nil {
		return "", fmt.Errorf("reconciling dataset catalog: %w", err)
	}
	if job.PublishPlan != nil {
		_, _ = fmt.Fprintln(log, "Retrying publication of validated output")
		return b.publishValidated(ctx, job.Dataset, dir, *job.PublishPlan, progress)
	}
	if job.Action == "rollback" {
		if err := progress.Step("publish", "Rolling back the published generation"); err != nil {
			return "", err
		}
		id, err := b.Rollback(ctx, job.Dataset)
		return "Rolled back to " + id, err
	}
	if err := progress.Step("download", "Checking coverage and sources"); err != nil {
		return "", err
	}
	ctx = sourcehttp.WithRetryLog(ctx, log)
	start := time.Now()
	run, err := b.prepare(ctx, job, dir, log, start)
	if err != nil {
		return "", err
	}
	run.progress = progress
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
	if _, err := run.build(ctx); err != nil {
		return "", err
	}
	plan := jobs.PublishPlan{
		Generation: run.id, ValidatedAt: time.Now().Unix(), Source: run.sourceStamp, SourceHosts: run.sourceHosts,
		Duration: int64(time.Since(start).Seconds()), Fingerprint: run.signature,
	}
	if current.Current != nil {
		plan.Base = current.Current.ID
	}
	for _, region := range run.regions {
		plan.Regions = append(plan.Regions, region.Properties.Name)
	}
	if err := progress.CheckpointPublish(dir, plan); err != nil {
		return "", fmt.Errorf("recording validated output: %w", err)
	}
	return b.publishValidated(ctx, job.Dataset, dir, plan, progress)
}

func (b *Builder) prepare(ctx context.Context, job jobs.Job, dir string, log io.Writer, now time.Time) (*run, error) {
	if job.Dataset == "elevation" {
		log = &synchronizedLog{writer: log}
	}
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
	r.coverage, err = geofabrik.Coverage(r.regions)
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

func (b *Builder) sources(ctx context.Context, r *run) error {
	if r.job.Dataset == "elevation" {
		return r.demSources(ctx)
	}
	var total int64
	for _, region := range r.regions {
		if mirror := b.Source.Mirrors[region.Properties.ID]; mirror != "" {
			_, _ = fmt.Fprintf(r.log, "Using OSM mirror for %s: %s\n", region.Properties.ID, mirror)
		}
		size, err := b.Source.Size(ctx, region)
		if err != nil {
			return err
		}
		total += size
		r.downloadSizes = append(r.downloadSizes, size)
	}
	if err := b.checkSourceSpace(ctx, r, total); err != nil {
		return err
	}
	parts := []string{"coverage-polygons-v2", r.job.Dataset, r.elevationID, r.coverage.AsText()}
	hosts := make(map[string]struct{})
	for i, region := range r.regions {
		_, _ = fmt.Fprintln(r.log, "Checking source", region.Properties.Name)
		allowance := r.downloadSizes[i] + max(25<<20, r.downloadSizes[i]/20)
		label := "Downloading OSM: " + region.Properties.Name
		r.progress.Start("Checking OSM: "+region.Properties.Name, "", 0, 0)
		source, err := b.Source.Download(ctx, region, allowance, func(done, total int64) {
			if done == 0 {
				r.progress.Start(label, "bytes", 0, total)
			} else {
				r.progress.Update(done)
			}
		})
		if err != nil {
			return err
		}
		stamp := source.Timestamp
		if mirror := b.Source.Mirrors[region.Properties.ID]; mirror != "" {
			parts = append(parts, region.Properties.ID+" mirror="+mirror)
		} else if value, err := r.capture(ctx, "osmium", "fileinfo", "-g", "header.option.osmosis_replication_timestamp", source.Path); err == nil {
			if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(string(value))); err == nil {
				stamp = parsed.Unix()
			}
		}
		r.mergePaths = append(r.mergePaths, source.Path)
		hosts[source.Host] = struct{}{}
		r.sourceStamp = max(r.sourceStamp, stamp)
		parts = append(parts, region.Properties.ID+"="+source.Digest)
	}
	r.sourceHosts = slices.Sorted(maps.Keys(hosts))
	if r.job.Dataset == "geocode" {
		parts = append(parts, "geocode-index-v3", strconv.FormatBool(r.config.GeocodeAddresses))
	}
	if r.job.Dataset == "routing" {
		raw, _ := json.Marshal(r.limits)
		parts = append(parts, "valhalla-matrix-limit-v2", string(raw))
	}
	r.signature = fingerprint(parts)
	return nil
}

func (b *Builder) checkSourceSpace(ctx context.Context, r *run, input int64) error {
	if r.job.Dataset == "geocode" {
		return requireSpace(r.config.DataDir, input*4+(512<<20))
	}
	if r.job.Dataset != "routing" {
		return requireSpace(r.config.DataDir, input*3+(256<<20))
	}
	catalog, err := b.Store.Dataset(ctx, "routing")
	if err != nil {
		return err
	}
	needed, retained := routingSpace(input, len(r.regions) > 1, catalog)
	_, _ = fmt.Fprintf(r.log, "Routing disk budget: %.1f GiB total, including %.1f GiB in retained graphs\n",
		float64(needed+retained)/(1<<30), float64(retained)/(1<<30))
	// The existing generations already occupy disk. Compare remaining allocations to free space.
	return requireSpace(r.config.DataDir, needed)
}

func routingSpace(input int64, merged bool, catalog jobs.Dataset) (needed, retained int64) {
	// The loose graph and its archive coexist until validation. Use prior observed graph
	// sizes as a floor, and estimate 2.5 times the compressed input for a new coverage area.
	graph := input * 5 / 2
	for _, generation := range []*jobs.Generation{catalog.Current, catalog.Previous} {
		if generation != nil {
			graph = max(graph, generation.Bytes)
			retained += generation.Bytes
		}
	}
	needed = 2*graph + input + (256 << 20)
	if merged {
		needed += input
	}
	return needed, retained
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

func (r *run) build(ctx context.Context) (string, error) {
	if r.job.Dataset != "elevation" {
		label := "Using a single OSM extract"
		if len(r.mergePaths) > 1 {
			label = "Merging OSM extracts with osmium"
		}
		if err := r.progress.Step("merge", label); err != nil {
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
	if err := r.progress.Step("build", "Preparing the dataset build"); err != nil {
		return "", err
	}
	switch r.job.Dataset {
	case "basemap":
		return r.basemap(ctx)
	case "routing":
		return r.routing(ctx)
	case "elevation":
		return r.elevation(ctx)
	case "geocode":
		return r.geocode(ctx)
	default:
		return "", fmt.Errorf("unknown dataset %q", r.job.Dataset)
	}
}

func (r *run) command(ctx context.Context, name string, args ...string) error {
	return r.runCommand(ctx, r.log, nil, name, args...)
}

func (r *run) observeCommand(ctx context.Context, parse func(string), name string, args ...string) error {
	log := &progressLog{log: r.log, parse: parse}
	defer log.finishLine()
	return r.runCommand(ctx, log, nil, name, args...)
}

func (r *run) runCommand(ctx context.Context, output io.Writer, env []string, name string, args ...string) error {
	_, _ = fmt.Fprintln(r.log, "$", name, strings.Join(args, " "))
	cmd := builderCommand(ctx, name, args...)
	cmd.Dir = r.stage
	cmd.Env = append(os.Environ(), "OMP_NUM_THREADS="+strconv.Itoa(r.config.WorkerThreads))
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

type synchronizedLog struct {
	mu     sync.Mutex
	writer io.Writer
}

func (log *synchronizedLog) Write(data []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.writer.Write(data)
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
