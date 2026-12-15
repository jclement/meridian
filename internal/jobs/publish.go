// A durable publish plan describes output that has already passed validation.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const publishRetention = 7 * 24 * time.Hour
const publishCheckpoint = "publish-plan.json"

const keptMessage = "Validated artifacts were kept for retry."

var ErrNotRetryable = errors.New("This job has no retryable publish.")

type PublishPlan struct {
	Generation  string   `json:"generation"`
	Base        string   `json:"base"`
	ValidatedAt int64    `json:"validated_at"`
	Source      int64    `json:"source"`
	SourceHosts []string `json:"source_hosts,omitempty"`
	Duration    int64    `json:"duration"`
	Fingerprint string   `json:"fingerprint"`
	Regions     []string `json:"regions"`
}

func (p PublishPlan) deadline() int64 { return p.ValidatedAt + int64(publishRetention/time.Second) }

// Expired reports whether the plan is past its original retention deadline.
func (p PublishPlan) Expired(now time.Time) bool { return p.deadline() <= now.Unix() }

// CheckpointPublish preserves the plan before any operation that can move the validated output.
func (p *Reporter) CheckpointPublish(dir string, plan PublishPlan) error {
	p.publishPlan = &plan
	// Preserve even if shutdown or a cancellation arrives just after validation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 15*time.Second)
	defer cancel()
	if err := p.store.recordPublish(ctx, p.id, plan); err != nil {
		// The filesystem copy is used on restart if SQLite could not record the checkpoint.
		return errors.Join(err, writePublishCheckpoint(dir, plan))
	}
	return nil
}

func writePublishCheckpoint(dir string, plan PublishPlan) error {
	file, err := os.CreateTemp(dir, ".publish-plan-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(plan)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, publishCheckpoint)); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (s Store) recordPublish(ctx context.Context, id int64, plan PublishPlan) error {
	encoded, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	result, err := s.DB.ExecContext(ctx, `UPDATE jobs SET publish_plan=?,publish_until=? WHERE id=? AND state='running'`,
		string(encoded), plan.deadline(), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	return err
}

// RetryPublish puts the original failed job back on the queue for publication only.
// An optional dataset name binds the request to the existing operator build action.
func (s Store) RetryPublish(ctx context.Context, id int64, dataset string) (Job, error) {
	now := time.Now().Unix()
	job, err := scanJob(s.DB.QueryRowContext(ctx, `UPDATE jobs SET state='queued',step='publish',
		message='Publish retry queued.',queued=?,started=NULL,finished=NULL,cancel_requested=0
		WHERE id=? AND state='failed' AND publish_plan IS NOT NULL AND publish_until>?
		AND (?='' OR dataset=?) AND NOT EXISTS (
			SELECT 1 FROM jobs active WHERE active.dataset=jobs.dataset AND active.state IN ('queued','running')
		) RETURNING `+jobColumns, now, id, now, dataset, dataset))
	if !errors.Is(err, sql.ErrNoRows) {
		return job, err
	}
	existing, err := s.Get(ctx, id)
	switch {
	case err != nil:
		return Job{}, err
	case dataset != "" && existing.Dataset != dataset:
		return Job{}, sql.ErrNoRows
	case existing.publishUntil > now && existing.PublishPlan != nil:
		return Job{}, ErrConflict
	default:
		return Job{}, ErrNotRetryable
	}
}

func (s Store) retainedPublishes(ctx context.Context) ([]Job, error) {
	return s.listJobs(ctx, "SELECT "+jobColumns+" FROM jobs WHERE publish_plan IS NOT NULL AND state IN ('failed','queued')")
}

// retirePublish disables retry atomically before the worker removes retained files.
func (s Store) retirePublish(ctx context.Context, id int64, reason string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE jobs SET publish_until=0,state='failed',
		finished=coalesce(finished,?),message=CASE WHEN publish_until=0 THEN message ELSE message || ' ' || ? END
		WHERE id=? AND state IN ('failed','queued') AND publish_plan IS NOT NULL`, time.Now().Unix(), reason, id)
	return err
}

func (s Store) clearPublish(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE jobs SET publish_plan=NULL,publish_until=0 WHERE id=? AND publish_until=0", id)
	return err
}

func (w Worker) restorePublishCheckpoint(ctx context.Context) error {
	job, err := w.Store.Running(ctx, time.Now())
	if err != nil || job == nil || job.PublishPlan != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(JobDir(w.DataDir, job.ID), publishCheckpoint))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var plan PublishPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return fmt.Errorf("reading publish checkpoint for job %d: %w", job.ID, err)
	}
	return w.Store.recordPublish(ctx, job.ID, plan)
}

func (w Worker) prunePublishes(ctx context.Context, now time.Time) error {
	jobs, err := w.Store.retainedPublishes(ctx)
	if err != nil {
		return err
	}
	var pruneErr error
	for _, job := range jobs {
		if err := w.prunePublish(ctx, job, now); err != nil {
			pruneErr = errors.Join(pruneErr, fmt.Errorf("job %d: %w", job.ID, err))
		}
	}
	return pruneErr
}

func (w Worker) prunePublish(ctx context.Context, job Job, now time.Time) error {
	reason := "The seven-day publish retention period ended."
	if job.publishUntil > now.Unix() {
		dataset, err := w.Store.Dataset(ctx, job.Dataset)
		if err != nil {
			return err
		}
		if !job.PublishPlan.SupersededBy(dataset.Current) {
			return nil
		}
		reason = "A newer generation was published."
	}
	if err := w.Store.retirePublish(ctx, job.ID, reason); err != nil {
		return err
	}
	dir := JobDir(w.DataDir, job.ID)
	if err := w.Builder.DiscardPublish(ctx, job, dir); err != nil {
		return err
	}
	if err := cleanScratch(dir); err != nil {
		return err
	}
	return w.Store.clearPublish(ctx, job.ID)
}

// SupersededBy also handles generations validated within the same Unix second.
func (p PublishPlan) SupersededBy(live *Generation) bool {
	if live == nil || live.ID == p.Generation || live.ID == p.Base {
		return false
	}
	if live.Built != p.ValidatedAt {
		return live.Built > p.ValidatedAt
	}
	jobID := func(id string) int64 {
		_, suffix, found := strings.Cut(id, "-")
		if !found {
			return 0
		}
		n, _ := strconv.ParseInt(suffix, 36, 64)
		return n
	}
	return jobID(p.Generation) > 0 && jobID(live.ID) > jobID(p.Generation)
}
