// Progress is sampled in the worker and read by the gateway through SQLite.
package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"
)

const progressInterval = 2 * time.Second

type progressSample struct {
	label, unit string
	done, total int64
}

// Reporter carries progress for one worker job. A zero total means the amount of work is unknown.
type Reporter struct {
	ctx         context.Context
	store       Store
	id          int64
	log         io.Writer
	now         func() time.Time
	publishPlan *PublishPlan

	mu                        sync.Mutex
	current                   progressSample
	dirty                     bool
	started, sampled, written time.Time
	sampledDone               int64
	rate                      float64
}

func (p *Reporter) run() func() {
	ticker := time.NewTicker(progressInterval)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-p.ctx.Done():
				return
			case <-ticker.C:
				p.mu.Lock()
				p.flush(false)
				p.mu.Unlock()
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		p.mu.Lock()
		defer p.mu.Unlock()
		p.flush(true)
	}
}

// Step flushes the previous step and starts an indeterminate snapshot for the next one.
func (p *Reporter) Step(step, label string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ctx.Err(); err != nil {
		return err
	}
	p.flush(true)
	now := p.now()
	if err := p.store.startStep(p.ctx, p.id, step, label, now.Unix()); err != nil {
		return err
	}
	p.start(label, "", 0, 0, now)
	p.dirty, p.written = false, now
	_, _ = fmt.Fprintf(p.log, "[%s] %s\n", now.Format(time.RFC3339), step)
	return nil
}

// Start changes the measured work within a step, resetting the rate and its sample baseline.
func (p *Reporter) Start(label, unit string, done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.start(label, unit, done, total, p.now())
}

func (p *Reporter) start(label, unit string, done, total int64, now time.Time) {
	p.current = progressSample{label, unit, done, total}
	p.dirty = true
	p.started, p.sampled, p.sampledDone, p.rate = now, now, done, 0
}

// Update replaces the latest count. The worker batches progress before writing it to SQLite.
func (p *Reporter) Update(done int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current.total > 0 {
		done = min(done, p.current.total)
	}
	if done != p.current.done {
		p.current.done = done
		p.dirty = true
	}
}

func (p *Reporter) flush(force bool) {
	now := p.now()
	if p.ctx.Err() != nil || !p.dirty ||
		!force && now.Sub(p.written) < progressInterval {
		return
	}
	rate := p.rate
	sample := p.current
	if sample.total > 0 && sample.unit != "stage" && sample.done > p.sampledDone && now.After(p.sampled) {
		instant := float64(sample.done-p.sampledDone) / now.Sub(p.sampled).Seconds()
		if rate == 0 {
			rate = instant
		} else {
			rate = 0.75*rate + 0.25*instant
		}
	}
	var total *int64
	if sample.total > 0 {
		total = &sample.total
	}
	p.written = now
	_, err := p.store.DB.ExecContext(p.ctx, `UPDATE jobs SET progress_done=?, progress_total=?, progress_unit=?,
		progress_label=?, progress_updated=?, progress_started=?, progress_rate=? WHERE id=? AND state='running' AND cancel_requested=0`,
		sample.done, total, sample.unit, sample.label, now.Unix(), p.started.Unix(), rate, p.id)
	if err != nil {
		if p.ctx.Err() == nil {
			slog.Warn("saving job progress", "job", p.id, "error", err)
		}
		return
	}
	p.dirty, p.rate = false, rate
	if sample.done > p.sampledDone {
		p.sampled, p.sampledDone = now, sample.done
	}
}

func (job *Job) describeProgress(now int64) {
	steps := []string{"download", "merge", "build", "validate", "publish"}
	switch {
	case job.Action == "rollback":
		steps = []string{"publish"}
	case job.Dataset == "elevation":
		steps = []string{"download", "build", "validate", "publish"}
	}
	job.StepCount = len(steps)
	job.StepNumber = slices.Index(steps, job.Step) + 1
	job.ETA = job.estimateFinish(now)
}

func (job Job) estimateFinish(now int64) *int64 {
	if job.State != "running" || job.ProgressTotal == nil || job.progressRate <= 0 ||
		job.progressStarted == nil || job.ProgressUpdated == nil || now-*job.progressStarted < 30 {
		return nil
	}
	total := *job.ProgressTotal
	if total <= 0 || job.ProgressDone >= total || float64(job.ProgressDone)/float64(total) < .02 {
		return nil
	}
	remaining := math.Ceil(float64(total-job.ProgressDone) / job.progressRate)
	if remaining >= float64(math.MaxInt64-*job.ProgressUpdated) || math.IsNaN(remaining) {
		return nil
	}
	finish := *job.ProgressUpdated + int64(remaining)
	if finish <= now {
		return nil
	}
	return &finish
}
