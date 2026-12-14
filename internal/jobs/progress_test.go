package jobs

import (
	"io"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
)

func TestProgressWritesAreThrottledAndFlushedBeforeStepReset(t *testing.T) {
	database, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := Store{database}
	if _, err := store.Queue(t.Context(), "elevation", "build"); err != nil {
		t.Fatal(err)
	}
	job, err := store.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`CREATE TABLE progress_writes (step TEXT, done INTEGER);
		CREATE TRIGGER track_progress AFTER UPDATE OF progress_done ON jobs BEGIN
			INSERT INTO progress_writes (step,done) VALUES (NEW.step, NEW.progress_done);
		END`); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	p := &Reporter{ctx: t.Context(), store: store, id: job.ID, log: io.Discard, now: func() time.Time { return now }}
	if err := p.Step("download", "Downloading"); err != nil {
		t.Fatal(err)
	}
	p.Start("Downloading DEM", "cells", 20, 100)
	for i := range 20 {
		p.Update(int64(21 + i))
		now = now.Add(50 * time.Millisecond)
		p.flush(false)
	}
	checkWrites := func(want int) {
		t.Helper()
		var count int
		if err := database.QueryRow("SELECT count(*) FROM progress_writes").Scan(&count); err != nil || count != want {
			t.Fatalf("progress writes = %d, want %d: %v", count, want, err)
		}
	}
	checkWrites(1)
	now = now.Add(time.Second)
	p.flush(false)
	checkWrites(2)
	p.Update(41)
	p.flush(false)
	checkWrites(2)
	if err := p.Step("build", "Building"); err != nil {
		t.Fatal(err)
	}
	checkWrites(4)
	var finalDone int
	if err := database.QueryRow("SELECT done FROM progress_writes WHERE step='download' ORDER BY rowid DESC LIMIT 1").Scan(&finalDone); err != nil || finalDone != 41 {
		t.Fatalf("final download snapshot = %d, want 41: %v", finalDone, err)
	}
	job, err = store.Get(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Step != "build" || job.ProgressLabel != "Building" || job.ProgressDone != 0 || job.ProgressTotal != nil ||
		job.ProgressUnit != "" || job.StepStarted == nil || *job.StepStarted != now.Unix() ||
		job.ProgressUpdated == nil || *job.ProgressUpdated != now.Unix() || job.progressRate != 0 {
		t.Fatalf("step did not reset progress: %+v", job)
	}
}

func TestProgressETAUsesSmoothedRateAndRequiresEnoughWork(t *testing.T) {
	database, err := db.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := Store{database}
	if _, err := store.Queue(t.Context(), "routing", "build"); err != nil {
		t.Fatal(err)
	}
	job, err := store.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	p := &Reporter{ctx: t.Context(), store: store, id: job.ID, log: io.Discard, now: func() time.Time { return now }}
	if err := p.Step("build", "Building"); err != nil {
		t.Fatal(err)
	}
	p.Start("Building tiles", "tiles", 0, 1300)
	now = now.Add(10 * time.Second)
	p.Update(100)
	p.flush(false)
	now = now.Add(20 * time.Second)
	p.Update(500)
	p.flush(false)
	job, err = store.Get(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 10 tiles/s then 20 tiles/s gives 12.5 tiles/s. The last 800 tiles take 64 s.
	job.describeProgress(now.Unix())
	want := now.Unix() + 64
	if job.ETA == nil || *job.ETA != want || job.StepNumber != 3 || job.StepCount != 5 {
		t.Fatalf("job progress = %+v, want ETA %d and step 3 of 5", job, want)
	}
	nullCases := map[string]func(*Job){
		"unknown total":    func(j *Job) { j.ProgressTotal = nil },
		"below 2 percent":  func(j *Job) { j.ProgressDone = 25 },
		"under 30 seconds": func(j *Job) { late := now.Unix() - 29; j.progressStarted = &late },
		"no rate":          func(j *Job) { j.progressRate = 0 },
		"step complete":    func(j *Job) { j.ProgressDone = *j.ProgressTotal },
		"finished job":     func(j *Job) { j.State = "succeeded" },
	}
	for name, change := range nullCases {
		t.Run(name, func(t *testing.T) {
			copy := job
			change(&copy)
			if got := copy.estimateFinish(now.Unix()); got != nil {
				t.Fatalf("unexpected ETA %d", *got)
			}
		})
	}
	if got := job.estimateFinish(want); got != nil {
		t.Fatalf("expired ETA %d", *got)
	}
}
