// The worker serializes resource-heavy jobs and keeps replayable log files.
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

type Builder interface {
	Build(context.Context, Job, string, io.Writer, *Reporter) (string, error)
	Recover(context.Context) error
	DiscardPublish(context.Context, Job, string) error
}

type Worker struct {
	Store   Store
	DataDir string
	Builder Builder
}

// JobDir is shared by the worker and SSE endpoint through the data directory.
func JobDir(dataDir string, id int64) string {
	return filepath.Join(dataDir, "builds", strconv.FormatInt(id, 10))
}

// Run owns the worker lock, repairs a prior startup, and processes the queue to cancellation.
func (w Worker) Run(ctx context.Context) error {
	lock, err := os.OpenFile(filepath.Join(w.DataDir, "worker.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("another worker owns this data directory: %w", err)
	}
	if err := w.Builder.Recover(ctx); err != nil {
		return err
	}
	if err := w.restorePublishCheckpoint(ctx); err != nil {
		return err
	}
	if err := w.Store.Recover(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	nextSchedule := time.Time{}
	for ctx.Err() == nil {
		if now := time.Now(); !now.Before(nextSchedule) {
			w.sweepPublishes(ctx, now)
			if err := w.Store.EnqueueDue(ctx, now); err != nil {
				return err
			}
			nextSchedule = now.Add(time.Minute)
		}
		job, err := w.Store.Claim(ctx)
		switch {
		case err == nil:
			if err := w.runJob(ctx, job); err != nil {
				return err
			}
		case !errors.Is(err, sql.ErrNoRows):
			if ctx.Err() != nil {
				return nil
			}
			return err
		default:
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}
	return nil
}

func (w Worker) runJob(parent context.Context, job Job) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); w.watchCancel(ctx, job.ID, cancel) }()
	dir := JobDir(w.DataDir, job.ID)
	message, plan, err := w.build(ctx, job, dir)
	cancel()
	<-done
	state := "succeeded"
	if err != nil {
		state, message = "failed", err.Error()
		if plan != nil {
			message += " " + keptMessage
		} else if errors.Is(err, context.Canceled) && parent.Err() == nil {
			state, message = "cancelled", "Cancelled by the operator."
		}
	} else {
		plan = nil
	}
	save, cancelSave := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelSave()
	if plan == nil {
		if err := cleanScratch(dir); err != nil {
			slog.Warn("cleaning build scratch", "job", job.ID, "error", err)
		}
	}
	if err := w.Store.Finish(save, job.ID, state, message, plan); err != nil {
		return err
	}
	if state == "succeeded" && job.Action == "build" {
		w.sweepPublishes(save, time.Now())
	}
	return nil
}

func (w Worker) sweepPublishes(ctx context.Context, now time.Time) {
	if err := w.prunePublishes(ctx, now); err != nil && ctx.Err() == nil {
		slog.Warn("removing retained publish artifacts", "error", err)
	}
}

func (w Worker) build(ctx context.Context, job Job, dir string) (string, *PublishPlan, error) {
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", job.PublishPlan, err
	}
	log, err := os.OpenFile(filepath.Join(dir, "job.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if err != nil {
		return "", job.PublishPlan, err
	}
	defer log.Close()
	progress := &Reporter{ctx: ctx, store: w.Store, id: job.ID, log: log, now: time.Now, publishPlan: job.PublishPlan}
	stopProgress := progress.run()
	defer stopProgress()
	result, err := w.Builder.Build(ctx, job, dir, log, progress)
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
	} else {
		_, _ = fmt.Fprintln(log, result)
	}
	return result, progress.publishPlan, err
}

func (w Worker) watchCancel(ctx context.Context, id int64, cancel context.CancelFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			job, err := w.Store.Get(ctx, id)
			if err == nil && job.CancelRequested {
				cancel()
				return
			}
		}
	}
}

func cleanScratch(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range entries {
		if item.Name() != "job.log" {
			if err := os.RemoveAll(filepath.Join(dir, item.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// FreeBytes returns free filesystem space available to the worker user.
func FreeBytes(dir string) (uint64, error) {
	var stats unix.Statfs_t
	if err := unix.Statfs(dir, &stats); err != nil {
		return 0, err
	}
	return uint64(stats.Bavail) * uint64(stats.Bsize), nil
}
