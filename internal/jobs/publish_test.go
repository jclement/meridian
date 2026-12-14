package jobs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
)

type retentionBuilder struct {
	discarded []int64
}

func (*retentionBuilder) Recover(context.Context) error { return nil }

func (*retentionBuilder) Build(_ context.Context, _ Job, dir string, _ io.Writer, _ *Reporter) (string, error) {
	if err := os.WriteFile(filepath.Join(dir, "scratch"), []byte("unvalidated"), 0600); err != nil {
		return "", err
	}
	return "", errors.New("validation failed")
}

func (b *retentionBuilder) DiscardPublish(_ context.Context, job Job, _ string) error {
	b.discarded = append(b.discarded, job.ID)
	return nil
}

func TestRetainedPublishSurvivesRecoveryAndHasBoundedLife(t *testing.T) {
	for _, cause := range []string{"expiry", "newer generation"} {
		t.Run(cause, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			database, err := db.Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			builder := &retentionBuilder{}
			w := Worker{Store: Store{DB: database}, DataDir: dir, Builder: builder}
			if _, err := w.Store.Queue(ctx, "elevation", "build"); err != nil {
				t.Fatal(err)
			}
			job, err := w.Store.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			stage := JobDir(dir, job.ID)
			if err := os.MkdirAll(stage, 0750); err != nil {
				t.Fatal(err)
			}
			artifact := filepath.Join(stage, "artifact")
			if err := os.WriteFile(artifact, []byte("validated"), 0600); err != nil {
				t.Fatal(err)
			}
			// Simulate SQLite failing at the checkpoint, then the process exiting.
			plan := PublishPlan{Generation: "kept", ValidatedAt: now.Unix()}
			if err := writePublishCheckpoint(stage, plan); err != nil {
				t.Fatal(err)
			}
			if err := w.restorePublishCheckpoint(ctx); err != nil {
				t.Fatal(err)
			}
			if err := w.Store.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if err := w.prunePublishes(ctx, now); err != nil {
				t.Fatal(err)
			}
			failed, err := w.Store.Get(ctx, job.ID)
			if err != nil || failed.State != "failed" || !failed.Retryable || !strings.Contains(failed.Message, keptMessage) {
				t.Fatalf("recovered publish = %+v %v", failed, err)
			}
			if _, err := os.Stat(artifact); err != nil {
				t.Fatal(err)
			}
			if cause == "expiry" {
				now = now.Add(publishRetention)
			} else {
				current := Generation{ID: "newer", Built: now.Unix() + 1}
				if err := w.Store.RegisterGeneration(ctx, job.Dataset, current); err != nil {
					t.Fatal(err)
				}
				// Retained rows must survive ordinary catalog pruning, even if their artifact was moved.
				if err := w.Store.RegisterGeneration(ctx, job.Dataset, Generation{ID: plan.Generation}); err != nil {
					t.Fatal(err)
				}
				if err := w.Store.Activate(ctx, job.Dataset, current.ID); err != nil {
					t.Fatal(err)
				}
				if obsolete, err := w.Store.ObsoleteGenerations(ctx, job.Dataset); err != nil || len(obsolete) != 0 {
					t.Fatalf("normal prune selected kept output: %v %v", obsolete, err)
				}
			}
			if err := w.prunePublishes(ctx, now); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(artifact); !os.IsNotExist(err) || len(builder.discarded) != 1 || builder.discarded[0] != job.ID {
				t.Fatalf("retention cleanup: %v, discarded %v", err, builder.discarded)
			}
			if _, err := w.Store.RetryPublish(ctx, job.ID, ""); !errors.Is(err, ErrNotRetryable) {
				t.Fatalf("retired job could be retried: %v", err)
			}
		})
	}
}

func TestUnvalidatedFailureRemovesScratch(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	database, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	w := Worker{Store: Store{DB: database}, DataDir: dir, Builder: &retentionBuilder{}}
	if _, err := w.Store.Queue(ctx, "basemap", "build"); err != nil {
		t.Fatal(err)
	}
	job, err := w.Store.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	stage := JobDir(dir, job.ID)
	if _, err := os.Stat(filepath.Join(stage, "scratch")); !os.IsNotExist(err) {
		t.Fatalf("kept unvalidated scratch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stage, "job.log")); err != nil {
		t.Fatal(err)
	}
	failed, err := w.Store.Get(ctx, job.ID)
	if err != nil || failed.Retryable || failed.State != "failed" {
		t.Fatalf("unvalidated failure = %+v %v", failed, err)
	}
}
