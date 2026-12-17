package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"time"

	"github.com/jclement/meridian/internal/geocode"
	"golang.org/x/sys/unix"
)

func (r *run) geocode(ctx context.Context) (string, error) {
	started := time.Now()
	staged := filepath.Join(r.stage, "geocode")
	if err := os.MkdirAll(staged, 0750); err != nil {
		return "", err
	}
	filtered := filepath.Join(r.stage, "geocode-filtered.osm.pbf")
	defer os.Remove(filtered)
	locations := filepath.Join(r.stage, "geocode-locations.idx")
	defer os.Remove(locations)
	filterProgress, err := r.osmiumProgress("Filtering OSM for geocoding", r.pbf)
	if err != nil {
		return "", err
	}
	addresses := r.config.GeocodeAddresses
	if err := r.observeCommand(ctx, filterProgress, "osmium", append(
		[]string{"tags-filter", "--progress", "--remove-tags", "-o", filtered, r.pbf},
		geocode.OSMFilters(addresses)...)...); err != nil {
		return "", err
	}

	_, _ = fmt.Fprintf(r.log, "Geocode source filter finished after %s\n", time.Since(started).Round(time.Millisecond))
	var trails geocode.HikingTrails
	if err := r.hikingTrails(ctx, filtered, &trails); err != nil {
		return "", err
	}

	_, _ = fmt.Fprintf(r.log, "Geocode hiking geometry finished after %s\n", time.Since(started).Round(time.Millisecond))
	path := filepath.Join(staged, geocode.Filename)
	export := func(consume func(io.Reader) error) error {
		_, _ = fmt.Fprintf(r.log, "Geocode export starts after %s\n", time.Since(started).Round(time.Millisecond))
		exportProgress, err := r.osmiumProgress("Exporting geocoding geometries", filtered)
		if err != nil {
			return err
		}
		return r.streamOsmium(ctx, exportProgress, consume, "export", "--progress", "-f", "geojsonseq",
			"-a", "type,id", "-i", "sparse_file_array,"+locations, filtered)
	}
	label := ""
	err = geocode.Build(ctx, path, geocode.BuildOptions{Addresses: addresses, Trails: &trails}, export, func(next string, done, total int64) {
		if label != next {
			_, _ = fmt.Fprintf(r.log, "%s after %s\n", next, time.Since(started).Round(time.Millisecond))
			unit := "rows"
			if total == 0 {
				unit = ""
			}
			r.progress.Start(next, unit, done, total)
			label = next
			return
		}
		r.progress.Update(done)
	})
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(r.log, "Geocode database built in %s\n", time.Since(started).Round(time.Millisecond))
	if err := r.progress.Step("validate", "Validating the geocode database"); err != nil {
		return "", err
	}
	if err := geocode.Validate(ctx, path, r.coverage); err != nil {
		return "", err
	}
	if err := r.writeCoverage(path); err != nil {
		return "", err
	}
	if err := syncDirectory(staged); err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(r.log, "Geocode validation finished after %s\n", time.Since(started).Round(time.Millisecond))
	_, _ = fmt.Fprintf(r.log, "Geocode peak RSS bytes (worker / largest child): %d / %d\n", peakRSS(unix.RUSAGE_SELF), peakRSS(unix.RUSAGE_CHILDREN))
	return staged, nil
}

// Osmium's ordinary export supports multipolygon and boundary relations. Export
// hiking ways separately so untagged members can contribute without exporting
// every node in the main geocode extract.
func (r *run) hikingTrails(ctx context.Context, input string, trails *geocode.HikingTrails) error {
	filtered := filepath.Join(r.stage, "geocode-hiking.osm.pbf")
	defer os.Remove(filtered)
	progress, err := r.osmiumProgress("Finding hiking route members", input)
	if err != nil {
		return err
	}
	if err := r.observeCommand(ctx, progress, "osmium", "tags-filter", "--progress", "--remove-tags", "-o", filtered, input, "r/route=hiking"); err != nil {
		return err
	}
	ignore := func(string) {}
	if err := r.streamOsmium(ctx, ignore, trails.ReadRelations, "cat", "-t", "relation", "-f", "osm", filtered); err != nil {
		return err
	}
	locations := filepath.Join(r.stage, "geocode-hiking.idx")
	defer os.Remove(locations)
	progress, err = r.osmiumProgress("Exporting hiking route geometries", filtered)
	if err != nil {
		return err
	}
	return r.streamOsmium(ctx, progress, func(src io.Reader) error { return trails.ReadWays(ctx, src) },
		"export", "--progress", "-f", "geojsonseq", "-a", "type,id", "--geometry-types=linestring",
		"--keep-untagged", "-i", "sparse_file_array,"+locations, filtered)
}

func (r *run) streamOsmium(ctx context.Context, progress func(string), consume func(io.Reader) error, args ...string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := builderCommand(ctx, "osmium", args...)
	cmd.Dir = r.stage
	cmd.Env = append(os.Environ(), "TMPDIR="+r.stage)
	_, _ = fmt.Fprintln(r.log, "$", cmd.String())
	log := &progressLog{log: r.log, parse: progress}
	cmd.Stderr = log
	defer log.finishLine()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	consumeErr := consume(stdout)
	if consumeErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if consumeErr != nil || waitErr != nil {
		return fmt.Errorf("osmium %s: %w", args[0], errors.Join(consumeErr, waitErr))
	}
	return nil
}

var osmiumPercent = regexp.MustCompile(`^\[[=> .-]+\]\s+(\d{1,3})%`)

func (r *run) osmiumProgress(label, input string) (func(string), error) {
	info, err := os.Stat(input)
	if err != nil {
		return nil, err
	}
	total := info.Size()
	r.progress.Start(label, "bytes", 0, total)
	var last int64
	return func(line string) {
		if fields := osmiumPercent.FindStringSubmatch(line); fields != nil {
			percent, _ := strconv.ParseInt(fields[1], 10, 64)
			done := total * min(percent, 100) / 100
			if done < last {
				r.progress.Start(label, "bytes", done, total)
			} else {
				r.progress.Update(done)
			}
			last = done
		}
	}, nil
}

func peakRSS(who int) int64 {
	var usage unix.Rusage
	if unix.Getrusage(who, &usage) != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(usage.Maxrss)
	}
	return int64(usage.Maxrss) * 1024
}
