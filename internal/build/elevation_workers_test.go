package build

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRasterWorkerLimit(t *testing.T) {
	for _, example := range []struct {
		threads int
		memory  uint64
		want    int
	}{
		{8, 22 << 30, 8},
		{16, 22 << 30, 14},
		{8, 5 << 30, 2},
		{1, 22 << 30, 1},
	} {
		if got := rasterWorkerLimit(example.threads, example.memory, terrainWorkerMemory); got != example.want {
			t.Errorf("%d threads with %d Bytes = %d terrain workers, want %d", example.threads, example.memory, got, example.want)
		}
	}
}

func TestParallelRasterReportsCompletedWorkInOrder(t *testing.T) {
	const jobs = 24
	var ran [jobs]atomic.Int32
	var reports []int64
	err := parallelRaster(t.Context(), jobs, 4, func(_ context.Context, i int) error {
		ran[i].Add(1)
		return nil
	}, func(done int64) { reports = append(reports, done) })
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != jobs {
		t.Fatalf("got %d progress updates, want %d", len(reports), jobs)
	}
	for i, count := range reports {
		if count != int64(i+1) || ran[i].Load() != 1 {
			t.Fatalf("item %d ran %d times and reported %d completed, want %d", i, ran[i].Load(), count, i+1)
		}
	}
}

func TestParallelRasterStopsAllWorkers(t *testing.T) {
	for _, reason := range []string{"operator cancellation", "first worker error"} {
		t.Run(reason, func(t *testing.T) {
			const workers = 3
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started := make(chan struct{}, workers)
			trigger := make(chan struct{})
			finished := make(chan error, 1)
			failure := errors.New("fixture GDAL failed")
			var exited atomic.Int32
			go func() {
				finished <- parallelRaster(ctx, 12, workers, func(ctx context.Context, index int) error {
					defer exited.Add(1)
					if index == 0 && reason == "first worker error" {
						started <- struct{}{}
						select {
						case <-trigger:
							return failure
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					cmd := builderCommand(ctx, "sleep", "60")
					if err := cmd.Start(); err != nil {
						return err
					}
					started <- struct{}{}
					return cmd.Wait()
				}, nil)
			}()
			for range workers {
				select {
				case <-started:
				case err := <-finished:
					t.Fatalf("pool exited before all workers started: %v", err)
				case <-time.After(5 * time.Second):
					t.Fatal("workers did not start")
				}
			}
			want := error(context.Canceled)
			if reason == "first worker error" {
				want = failure
				close(trigger)
			} else {
				cancel()
			}
			select {
			case err := <-finished:
				if !errors.Is(err, want) || exited.Load() != workers {
					t.Fatalf("returned %v after %d workers exited, want %v after %d", err, exited.Load(), want, workers)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("workers did not stop")
			}
		})
	}
}
