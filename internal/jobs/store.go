// Package jobs owns queue transitions, schedules and the current dataset catalog.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/robfig/cron/v3"
)

var datasetOrder = []string{"elevation", "basemap", "routing", "geocode"}

// Datasets returns dataset names in their default refresh order.
func Datasets() []string { return slices.Clone(datasetOrder) }

var ErrConflict = errors.New("There is already an active job for this dataset.")

type Store struct{ DB *sql.DB }

type Job struct {
	ID              int64        `json:"id"`
	Dataset         string       `json:"dataset"`
	Action          string       `json:"action"`
	State           string       `json:"state"`
	Scheduled       bool         `json:"scheduled"`
	Step            string       `json:"step"`
	Message         string       `json:"message"`
	Queued          int64        `json:"queued"`
	Started         *int64       `json:"started"`
	Finished        *int64       `json:"finished"`
	CancelRequested bool         `json:"cancel_requested"`
	ProgressDone    int64        `json:"progress_done"`
	ProgressTotal   *int64       `json:"progress_total"`
	ProgressUnit    string       `json:"progress_unit"`
	ProgressLabel   string       `json:"progress_label"`
	StepStarted     *int64       `json:"step_started"`
	ProgressUpdated *int64       `json:"progress_updated"`
	StepNumber      int          `json:"step_number"`
	StepCount       int          `json:"step_count"`
	ETA             *int64       `json:"eta"`
	Retryable       bool         `json:"retryable"`
	PublishPlan     *PublishPlan `json:"-"`
	publishUntil    int64
	progressStarted *int64
	progressRate    float64
}

type Dataset struct {
	Name     string      `json:"name"`
	Schedule string      `json:"schedule"`
	NextRun  int64       `json:"next_run"`
	Current  *Generation `json:"current"`
	Previous *Generation `json:"previous"`
	Running  *Job        `json:"running_job,omitempty"`
}

type Generation struct {
	ID          string   `json:"id"`
	Built       int64    `json:"built"`
	Source      int64    `json:"source_timestamp"`
	SourceHosts []string `json:"source_hosts,omitempty"`
	Duration    int64    `json:"duration_seconds"`
	Bytes       int64    `json:"bytes"`
	Fingerprint string   `json:"-"`
	Regions     []string `json:"-"`
}

const jobColumns = `id,dataset,action,state,scheduled,step,message,queued,started,finished,cancel_requested,
	progress_done,progress_total,progress_unit,progress_label,step_started,progress_updated,progress_started,progress_rate,
	publish_plan,publish_until`

func scanJob(scanner interface{ Scan(...any) error }) (Job, error) {
	var job Job
	var publish sql.NullString
	err := scanner.Scan(&job.ID, &job.Dataset, &job.Action, &job.State, &job.Scheduled, &job.Step, &job.Message,
		&job.Queued, &job.Started, &job.Finished, &job.CancelRequested, &job.ProgressDone, &job.ProgressTotal,
		&job.ProgressUnit, &job.ProgressLabel, &job.StepStarted, &job.ProgressUpdated, &job.progressStarted, &job.progressRate,
		&publish, &job.publishUntil)
	if err == nil && publish.Valid {
		err = json.Unmarshal([]byte(publish.String), &job.PublishPlan)
		job.Retryable = job.State == "failed" && job.PublishPlan != nil && job.publishUntil > time.Now().Unix()
	}
	return job, err
}

// ValidDataset reports whether name matches a fixed dataset identifier.
func ValidDataset(name string) bool {
	for _, dataset := range datasetOrder {
		if name == dataset {
			return true
		}
	}
	return false
}

// ListDatasets returns the status and rollback candidate for each dataset.
func (s Store) ListDatasets(ctx context.Context) ([]Dataset, error) {
	out := make([]Dataset, 0, len(datasetOrder))
	for _, name := range datasetOrder {
		item, err := s.Dataset(ctx, name)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// Dataset reads a named catalog entry and its generation metadata in a snapshot.
func (s Store) Dataset(ctx context.Context, name string) (Dataset, error) {
	var item Dataset
	item.Name = name
	var current, previous sql.NullString
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return item, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT schedule,next_run,current_generation,previous_generation FROM datasets WHERE name=?", name).
		Scan(&item.Schedule, &item.NextRun, &current, &previous); err != nil {
		return item, err
	}
	item.Current, err = generation(ctx, tx, name, current)
	if err != nil {
		return item, err
	}
	item.Previous, err = generation(ctx, tx, name, previous)
	return item, err
}

// Generation reads the metadata for an immutable artifact by its identifier.
func (s Store) Generation(ctx context.Context, name, id string) (*Generation, error) {
	item, err := generation(ctx, s.DB, name, sql.NullString{String: id, Valid: true})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return item, err
}

func generation(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string, id sql.NullString) (*Generation, error) {
	if !id.Valid {
		return nil, nil
	}
	var result Generation
	var regions, hosts string
	err := q.QueryRowContext(ctx, `SELECT id,built,source_timestamp,duration_seconds,bytes,fingerprint,region_names,source_hosts
		FROM generations WHERE dataset=? AND id=?`, name, id.String).
		Scan(&result.ID, &result.Built, &result.Source, &result.Duration, &result.Bytes, &result.Fingerprint, &regions, &hosts)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(regions), &result.Regions); err != nil {
		return nil, err
	}
	return &result, json.Unmarshal([]byte(hosts), &result.SourceHosts)
}

// Queue adds an operator build or rollback unless the dataset already has a job.
func (s Store) Queue(ctx context.Context, name, action string) (Job, error) {
	if !ValidDataset(name) || (action != "build" && action != "rollback") {
		return Job{}, sql.ErrNoRows
	}
	if action == "rollback" {
		dataset, err := s.Dataset(ctx, name)
		if err != nil {
			return Job{}, err
		}
		if dataset.Previous == nil {
			return Job{}, sql.ErrNoRows
		}
	}
	job, err := scanJob(s.DB.QueryRowContext(ctx, `INSERT INTO jobs (dataset,action,state,scheduled,queued)
		VALUES (?,?,'queued',0,?) ON CONFLICT DO NOTHING RETURNING `+jobColumns, name, action, time.Now().Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrConflict
	}
	return job, err
}

// Claim takes the oldest queued job, preserving scheduler dependency order.
func (s Store) Claim(ctx context.Context) (Job, error) {
	return scanJob(s.DB.QueryRowContext(ctx, `UPDATE jobs SET state='running',started=? WHERE id=(
		SELECT id FROM jobs WHERE state='queued' AND NOT EXISTS(SELECT 1 FROM jobs WHERE state='running') ORDER BY queued,id LIMIT 1
	) RETURNING `+jobColumns, time.Now().Unix()))
}

// Running finds the active job and adds its current-step forecast.
func (s Store) Running(ctx context.Context, now time.Time) (*Job, error) {
	job, err := scanJob(s.DB.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE state='running'"))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job.describeProgress(now.Unix())
	return &job, nil
}

// Get reads one job for progress and log streaming.
func (s Store) Get(ctx context.Context, id int64) (Job, error) {
	return scanJob(s.DB.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE id=?", id))
}

// History lists recent jobs across datasets.
func (s Store) History(ctx context.Context, limit int) ([]Job, error) {
	items, err := s.listJobs(ctx, "SELECT "+jobColumns+" FROM jobs ORDER BY id DESC LIMIT ?", limit)
	now := time.Now().Unix()
	for i := range items {
		items[i].describeProgress(now)
	}
	return items, err
}

func (s Store) listJobs(ctx context.Context, query string, args ...any) ([]Job, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, job)
	}
	return items, rows.Err()
}

// Cancel cancels queued work or asks the live builder to terminate.
func (s Store) Cancel(ctx context.Context, id int64) (Job, error) {
	return scanJob(s.DB.QueryRowContext(ctx, `UPDATE jobs SET cancel_requested=1,
		state=CASE WHEN state='queued' THEN 'cancelled' ELSE state END,
		finished=CASE WHEN state='queued' THEN ? ELSE finished END
		WHERE id=? AND state IN ('queued','running') AND step!='publish' RETURNING `+jobColumns, time.Now().Unix(), id))
}

// startStep resets the progress snapshot unless the operator has requested a cancellation.
func (s Store) startStep(ctx context.Context, id int64, step, label string, now int64) error {
	result, err := s.DB.ExecContext(ctx, `UPDATE jobs SET step=?, step_started=?,
		progress_done=0, progress_total=NULL, progress_unit='', progress_label=?,
		progress_updated=?, progress_started=?, progress_rate=0
		WHERE id=? AND state='running' AND cancel_requested=0`, step, now, label, now, now, id)
	if err != nil {
		return err
	}
	updated, err := result.RowsAffected()
	if err == nil && updated == 0 {
		return context.Canceled
	}
	return err
}

// Finish applies a terminal state to a running job.
func (s Store) Finish(ctx context.Context, id int64, state, message string, plan *PublishPlan) error {
	var record any
	var until int64
	if plan != nil {
		encoded, err := json.Marshal(plan)
		if err != nil {
			return err
		}
		record, until = string(encoded), plan.deadline()
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE jobs SET state=?,message=?,finished=?,publish_plan=?,publish_until=?
		WHERE id=? AND state='running'`, state, message, time.Now().Unix(), record, until, id)
	return err
}

// Recover marks unfinished work failed after the worker lock is acquired.
func (s Store) Recover(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE jobs SET state='failed',finished=?,
		message=CASE WHEN publish_plan IS NOT NULL THEN 'Worker exited during the job. ' || ? ELSE 'Worker exited during the job.' END
		WHERE state='running'`, time.Now().Unix(), keptMessage)
	return err
}

// Schedule updates a dataset cron schedule. Empty disables the schedule.
func (s Store) Schedule(ctx context.Context, name, expression string, now time.Time) error {
	if !ValidDataset(name) {
		return sql.ErrNoRows
	}
	next, err := nextRun(expression, now)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "UPDATE datasets SET schedule=?,next_run=? WHERE name=?", expression, next, name)
	return err
}

// EnqueueDue queues schedules in dependency order and advances each next run.
func (s Store) EnqueueDue(ctx context.Context, now time.Time) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, name := range datasetOrder {
		if err := enqueueScheduled(ctx, tx, name, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func enqueueScheduled(ctx context.Context, tx *sql.Tx, name string, now time.Time) error {
	var expression string
	var due int64
	if err := tx.QueryRowContext(ctx, "SELECT schedule,next_run FROM datasets WHERE name=?", name).Scan(&expression, &due); err != nil {
		return err
	}
	if expression == "" || due > now.Unix() {
		return nil
	}
	if due != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs (dataset,action,state,scheduled,queued)
			VALUES (?,'build','queued',1,?) ON CONFLICT DO NOTHING`, name, now.Unix()); err != nil {
			return err
		}
	}
	next, err := nextRun(expression, now)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE datasets SET next_run=? WHERE name=?", next, name)
	return err
}

// UpcomingRefresh prefers the worker's persisted schedule and falls back to its cron expression.
func (d Dataset) UpcomingRefresh(now time.Time) int64 {
	if d.NextRun > now.Unix() {
		return d.NextRun
	}
	next, _ := nextRun(d.Schedule, now)
	return next
}

func nextRun(expression string, now time.Time) (int64, error) {
	if expression == "" {
		return 0, nil
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(expression)
	if err != nil {
		return 0, fmt.Errorf("enter a five-field cron schedule: %w", err)
	}
	next := schedule.Next(now)
	if next.IsZero() {
		return 0, fmt.Errorf("cron schedule has no upcoming occurrence")
	}
	return next.Unix(), nil
}

// Coverage returns the region IDs from the operator's current selection.
func (s Store) Coverage(ctx context.Context) ([]string, error) {
	var body string
	if err := s.DB.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='coverage'").Scan(&body); err != nil {
		return nil, err
	}
	var ids []string
	err := json.Unmarshal([]byte(body), &ids)
	return ids, err
}

// SetCoverage persists the validated region selection.
func (s Store) SetCoverage(ctx context.Context, ids []string) error {
	body, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, "UPDATE settings SET value=? WHERE name='coverage'", string(body))
	return err
}

// RegisterGeneration records the validated immutable artifact before updating a filesystem pointer.
func (s Store) RegisterGeneration(ctx context.Context, dataset string, g Generation) error {
	regions, err := json.Marshal(g.Regions)
	if err != nil {
		return err
	}
	hosts, err := json.Marshal(g.SourceHosts)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO generations
		(dataset,id,built,source_timestamp,duration_seconds,bytes,fingerprint,region_names,source_hosts)
		VALUES (?,?,?,?,?,?,?,?,?) ON CONFLICT(dataset,id) DO NOTHING`, dataset, g.ID, g.Built, g.Source, g.Duration, g.Bytes, g.Fingerprint, string(regions), string(hosts))
	return err
}

// Activate reconciles the catalog with the authoritative current filesystem pointer.
func (s Store) Activate(ctx context.Context, dataset, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE datasets SET previous_generation=current_generation,current_generation=?
		WHERE name=? AND current_generation IS NOT ? AND EXISTS (SELECT 1 FROM generations WHERE dataset=? AND id=?)`, id, dataset, id, dataset, id)
	if err != nil {
		return err
	}
	if found, err := res.RowsAffected(); err != nil || found > 0 {
		return err
	}
	var exists bool
	if err := s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM generations WHERE dataset=? AND id=?)", dataset, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("unregistered generation %s/%s", dataset, id)
	}
	return nil
}

// ObsoleteGenerations returns generation IDs that are no longer current or rollback targets.
func (s Store) ObsoleteGenerations(ctx context.Context, dataset string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM generations WHERE dataset=? AND
		id IS NOT (SELECT current_generation FROM datasets WHERE name=?) AND
		id IS NOT (SELECT previous_generation FROM datasets WHERE name=?) AND
		NOT EXISTS (SELECT 1 FROM jobs WHERE jobs.dataset=generations.dataset
			AND json_extract(jobs.publish_plan,'$.generation')=generations.id)`, dataset, dataset, dataset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var obsolete []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		obsolete = append(obsolete, id)
	}
	return obsolete, rows.Err()
}

// ForgetGeneration removes a catalog entry after its files are removed.
func (s Store) ForgetGeneration(ctx context.Context, dataset, id string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM generations WHERE dataset=? AND id=?", dataset, id)
	return err
}
