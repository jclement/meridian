package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jclement/meridian/internal/db"
	"github.com/jclement/meridian/internal/jobs"
)

func runOperator(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	command := root()
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetArgs(append([]string{"admin"}, args...))
	err := command.ExecuteContext(t.Context())
	return output.String(), err
}

func TestAdminBuildAndJobs(t *testing.T) {
	t.Setenv("MERIDIAN_DATA_DIR", t.TempDir())
	for _, args := range [][]string{{"build", "unknown"}, {"build", "elevation", "--action", "unknown"}, {"build", "elevation", "--action", "rollback"}} {
		if _, err := runOperator(t, args...); err == nil {
			t.Fatalf("invalid request was queued: %v", args)
		}
	}
	if out, err := runOperator(t, "build", "elevation"); err != nil || out != "1\n" {
		t.Fatalf("queue elevation = %q, %v", out, err)
	}
	if _, err := runOperator(t, "build", "elevation"); err != jobs.ErrConflict {
		t.Fatalf("duplicate elevation job: %v", err)
	}
	if out, err := runOperator(t, "build", "basemap", "--action", "build"); err != nil || out != "2\n" {
		t.Fatalf("queue basemap = %q, %v", out, err)
	}
	if out, err := runOperator(t, "build", "geocode"); err != nil || out != "3\n" {
		t.Fatalf("queue geocode = %q, %v", out, err)
	}
	if out, err := runOperator(t, "jobs", "--limit", "1", "--json"); err != nil {
		t.Fatal(err)
	} else {
		var items []jobs.Job
		if err := json.Unmarshal([]byte(out), &items); err != nil || len(items) != 1 || items[0].ID != 3 || items[0].Dataset != "geocode" || items[0].State != "queued" {
			t.Fatalf("jobs JSON = %q, %v", out, err)
		}
	}
	out, err := runOperator(t, "jobs")
	if err != nil || !strings.Contains(out, "ETA (UTC)") || !strings.Contains(out, "elevation") {
		t.Fatalf("jobs table = %q, %v", out, err)
	}
	if _, err := runOperator(t, "jobs", "--limit", "0"); err == nil {
		t.Fatal("jobs accepted a zero limit")
	}
}

func TestAdminDatasets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MERIDIAN_DATA_DIR", dir)
	database, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := jobs.Store{DB: database}
	for _, g := range []jobs.Generation{{ID: "previous", Built: 200, Source: 100}, {ID: "live", Built: 400, Source: 300}} {
		if err := store.RegisterGeneration(t.Context(), "routing", g); err != nil {
			t.Fatal(err)
		}
		if err := store.Activate(t.Context(), "routing", g.ID); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runOperator(t, "datasets", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var datasets []jobs.Dataset
	if err := json.Unmarshal([]byte(out), &datasets); err != nil || len(datasets) != 4 {
		t.Fatalf("datasets JSON = %q, %v", out, err)
	}
	if datasets[3].Name != "geocode" {
		t.Fatalf("geocode missing from %s", out)
	}
	routing := datasets[2]
	if routing.Name != "routing" || routing.Current == nil || routing.Current.ID != "live" || routing.Current.Built != 400 ||
		routing.Previous == nil || routing.Previous.ID != "previous" || routing.Previous.Source != 100 {
		t.Fatalf("routing generations = %+v", routing)
	}
	if out, err := runOperator(t, "datasets"); err != nil || !strings.Contains(out, commandTime(400)) || !strings.Contains(out, commandTime(100)) {
		t.Fatalf("datasets table = %q, %v", out, err)
	}
}

func TestAdminCancel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MERIDIAN_DATA_DIR", dir)
	database, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := jobs.Store{DB: database}
	for _, dataset := range []string{"geocode", "elevation"} {
		if _, err := store.Queue(t.Context(), dataset, "build"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Claim(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"0", "invalid", "42"} {
		if _, err := runOperator(t, "cancel", id); err == nil {
			t.Errorf("cancel accepted job ID %q", id)
		}
	}
	for _, id := range []string{"1", "2"} {
		if out, err := runOperator(t, "cancel", id); err != nil || out != id+"\n" {
			t.Fatalf("cancel %s = %q, %v", id, out, err)
		}
	}
	for _, want := range []struct {
		id    int64
		state string
	}{{1, "running"}, {2, "cancelled"}} {
		job, err := store.Get(t.Context(), want.id)
		if err != nil || job.State != want.state || !job.CancelRequested {
			t.Errorf("job %d after cancellation = %+v, %v", want.id, job, err)
		}
	}
	if _, err := runOperator(t, "cancel", "2"); err == nil {
		t.Error("cancel accepted a finished job")
	}
}

func TestAdminRetryPublish(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MERIDIAN_DATA_DIR", dir)
	database, err := db.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store := jobs.Store{DB: database}
	job, err := store.Queue(t.Context(), "elevation", "build")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"0", "42", "1"} {
		if _, err := runOperator(t, "retry-publish", id); err == nil {
			t.Fatalf("retry accepted ineligible job %s", id)
		}
	}
	now := time.Now().Unix()
	plan, err := json.Marshal(jobs.PublishPlan{Generation: "kept", ValidatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE jobs SET state='failed',step='publish',publish_plan=?,publish_until=? WHERE id=?`,
		string(plan), now+3600, job.ID); err != nil {
		t.Fatal(err)
	}
	if out, err := runOperator(t, "retry-publish", "1"); err != nil || out != "1\n" {
		t.Fatalf("retry publish = %q, %v", out, err)
	}
	retry, err := store.Claim(t.Context())
	if err != nil || retry.ID != job.ID || retry.Step != "publish" || retry.PublishPlan == nil || retry.PublishPlan.Generation != "kept" {
		t.Fatalf("retry queue = %+v, %v", retry, err)
	}
}
