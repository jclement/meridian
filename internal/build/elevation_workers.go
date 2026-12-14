package build

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	gdalCacheMiB        = 128
	hgtWorkerMemory     = 512 << 20
	terrainWorkerMemory = 1536 << 20
	rasterMemoryReserve = 1 << 30
)

func rasterWorkerLimit(threads int, limit, perWorker uint64) int {
	available := limit - min(limit, rasterMemoryReserve)
	return min(threads, max(1, int(available/perWorker)))
}

func (r *run) gdal(ctx context.Context, name string, args ...string) error {
	// The outer pool owns the parallelism. Bound the cache, source pool and
	// native threads in each subprocess, including GDAL's Python utilities.
	env := []string{
		"GDAL_CACHEMAX=" + strconv.Itoa(gdalCacheMiB), "GDAL_MAX_DATASET_POOL_SIZE=64",
		"GDAL_MAX_DATASET_POOL_RAM_USAGE=134217728", "GDAL_NUM_THREADS=1",
		"OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1",
	}
	return r.runCommand(ctx, r.log, env, name, args...)
}

func (r *run) rasterProgress(label, unit string, total int) func(int64) {
	if r.progress == nil {
		return nil
	}
	r.progress.Start(label, unit, 0, int64(total))
	return r.progress.Update
}

// parallelRaster cancels sibling work on the first error and waits for all workers to exit.
func parallelRaster(parent context.Context, count, workers int, work func(context.Context, int) error, report func(int64)) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var group sync.WaitGroup
	var next atomic.Int64
	var progress sync.Mutex
	var done int64
	for range min(count, workers) {
		group.Go(func() {
			for ctx.Err() == nil {
				index := next.Add(1) - 1
				if index >= int64(count) {
					return
				}
				if err := work(ctx, int(index)); err != nil {
					cancel(err)
					return
				}
				if report != nil {
					progress.Lock()
					done++
					report(done)
					progress.Unlock()
				}
			}
		})
	}
	group.Wait()
	return context.Cause(ctx)
}
