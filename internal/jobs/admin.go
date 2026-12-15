// The operator API exposes durable dataset state and resumable job logs.
package jobs

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jclement/meridian/internal/geofabrik"
	"github.com/jclement/meridian/internal/httpx"
)

type admin struct {
	store Store
	dir   string
	index *geofabrik.Client
}

type coverageInput struct {
	IDs []string `json:"ids"`
}

// Register mounts the operator's datasets, queue, schedules, limits and coverage APIs.
func Register(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc, store Store, dir string, mirrors map[string]string) {
	index := geofabrik.New(dir)
	index.Mirrors = mirrors
	a := admin{store: store, dir: dir, index: index}
	mux.HandleFunc("GET /admin/api/datasets", wrap(a.datasets))
	mux.HandleFunc("PUT /admin/api/datasets/{name}/schedule", wrap(a.schedule))
	mux.HandleFunc("POST /admin/api/datasets/{name}/build", wrap(a.queue("build")))
	mux.HandleFunc("POST /admin/api/datasets/{name}/rollback", wrap(a.queue("rollback")))
	mux.HandleFunc("GET /admin/api/jobs", wrap(a.history))
	mux.HandleFunc("POST /admin/api/jobs/{id}/cancel", wrap(a.cancel))
	mux.HandleFunc("GET /admin/api/jobs/{id}/log", wrap(a.stream))
	mux.HandleFunc("GET /admin/api/coverage", wrap(a.coverage))
	mux.HandleFunc("GET /admin/api/coverage/index", wrap(a.regions))
	mux.HandleFunc("POST /admin/api/coverage/estimate", wrap(a.estimate))
	mux.HandleFunc("PUT /admin/api/coverage", wrap(a.saveCoverage))
	mux.HandleFunc("GET /admin/api/limits", wrap(a.getLimits))
	mux.HandleFunc("PUT /admin/api/limits", wrap(a.saveLimits))
}

func (a admin) datasets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	result, err := a.store.ListDatasets(ctx)
	if err != nil {
		reply(w, 200, nil, err)
		return
	}
	job, err := a.store.Running(ctx, time.Now())
	if err != nil {
		reply(w, 200, nil, err)
		return
	}
	if job != nil {
		for i := range result {
			if result[i].Name == job.Dataset {
				result[i].Running = job
				break
			}
		}
	}
	reply(w, 200, result, nil)
}

func (a admin) schedule(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Schedule string `json:"schedule"`
	}
	if !httpx.Decode(w, r, &input) {
		return
	}
	if _, err := nextRun(input.Schedule, time.Now()); err != nil {
		httpx.Error(w, 400, "invalid_schedule", err.Error())
		return
	}
	err := a.store.Schedule(r.Context(), r.PathValue("name"), input.Schedule, time.Now())
	reply(w, 200, map[string]string{"schedule": input.Schedule}, err)
}

func (a admin) queue(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if action == "build" && r.ContentLength != 0 {
			var input struct {
				RetryPublish int64 `json:"retry_publish"`
			}
			if !httpx.Decode(w, r, &input) {
				return
			}
			if input.RetryPublish <= 0 {
				httpx.Error(w, 400, "invalid_job", "Provide a positive job ID to retry publication.")
				return
			}
			job, err := a.store.RetryPublish(r.Context(), input.RetryPublish, name)
			reply(w, 202, job, err)
			return
		}
		job, err := a.store.Queue(r.Context(), name, action)
		reply(w, 202, job, err)
	}
}

func (a admin) history(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.store.History(r.Context(), 100)
	reply(w, 200, jobs, err)
}

func (a admin) cancel(w http.ResponseWriter, r *http.Request) {
	id, err := jobID(r)
	if err != nil {
		reply(w, 404, nil, err)
		return
	}
	job, err := a.store.Cancel(r.Context(), id)
	reply(w, 202, job, err)
}

func (a admin) coverage(w http.ResponseWriter, r *http.Request) {
	ids, err := a.store.Coverage(r.Context())
	reply(w, 200, coverageInput{ids}, err)
}

func (a admin) regions(w http.ResponseWriter, r *http.Request) {
	index, err := a.index.Index(r.Context())
	if err != nil {
		httpx.Unavailable(w, "The Geofabrik index is temporarily unavailable.")
		return
	}
	httpx.JSON(w, 200, index)
}

func (a admin) selected(w http.ResponseWriter, r *http.Request) ([]geofabrik.Region, bool) {
	var input coverageInput
	if !httpx.Decode(w, r, &input) {
		return nil, false
	}
	index, err := a.index.Index(r.Context())
	if err != nil {
		httpx.Unavailable(w, "The Geofabrik index is temporarily unavailable.")
		return nil, false
	}
	regions, err := index.Select(input.IDs)
	if err != nil {
		httpx.Error(w, 400, "invalid_coverage", err.Error())
		return nil, false
	}
	return regions, true
}

func (a admin) estimate(w http.ResponseWriter, r *http.Request) {
	regions, ok := a.selected(w, r)
	if !ok {
		return
	}
	var download int64
	for _, region := range regions {
		length, err := a.index.Size(r.Context(), region)
		if err != nil {
			httpx.Unavailable(w, "An extract download size is temporarily unavailable.")
			return
		}
		download += length
	}
	coverage, err := geofabrik.Coverage(regions)
	if err != nil {
		reply(w, 500, nil, err)
		return
	}
	cells, err := geofabrik.FetchDEMCells(r.Context(), coverage)
	if err != nil {
		httpx.Unavailable(w, "The elevation catalog is temporarily unavailable.")
		return
	}
	// Download and scratch estimates use the same cells the worker will build.
	elevation := int64(len(cells)) * 8 << 20
	httpx.JSON(w, 200, map[string]int64{"download_bytes": download + elevation/2, "osm_bytes": download,
		"disk_bytes": download*3 + elevation, "ram_bytes": max(2<<30, download*2)})
}

func (a admin) saveCoverage(w http.ResponseWriter, r *http.Request) {
	regions, ok := a.selected(w, r)
	if !ok {
		return
	}
	ids := make([]string, 0, len(regions))
	for _, region := range regions {
		ids = append(ids, region.Properties.ID)
	}
	reply(w, 200, coverageInput{ids}, a.store.SetCoverage(r.Context(), ids))
}

func (a admin) getLimits(w http.ResponseWriter, r *http.Request) {
	limits, err := a.store.Limits(r.Context())
	reply(w, 200, limits, err)
}

func (a admin) saveLimits(w http.ResponseWriter, r *http.Request) {
	var limits Limits
	if !httpx.Decode(w, r, &limits) {
		return
	}
	if err := a.store.SetLimits(r.Context(), limits); err != nil {
		httpx.Error(w, 400, "invalid_limits", "Enter values within the supported service and retention ranges.")
		return
	}
	httpx.JSON(w, 200, limits)
}

func reply(w http.ResponseWriter, status int, data any, err error) {
	switch {
	case err == nil:
		httpx.JSON(w, status, data)
	case errors.Is(err, sql.ErrNoRows):
		httpx.Error(w, 404, "not_found", "The requested job or dataset transition is unavailable.")
	case errors.Is(err, ErrConflict), errors.Is(err, ErrNotRetryable):
		httpx.Error(w, 409, "conflict", err.Error())
	default:
		slog.Error("operator dataset request failed", "error", err)
		httpx.Error(w, 500, "internal_error", "Could not update or read the dataset catalog.")
	}
}

func jobID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, sql.ErrNoRows
	}
	return id, nil
}

func (a admin) stream(w http.ResponseWriter, r *http.Request) {
	id, err := jobID(r)
	if err != nil {
		reply(w, 404, nil, err)
		return
	}
	job, err := a.store.Get(r.Context(), id)
	if err != nil {
		reply(w, 404, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	if controller.Flush() != nil {
		return
	}
	offset, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	offset = max(0, offset)
	path := filepath.Join(JobDir(a.dir, id), "job.log")
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := streamFile(w, path, &offset); err != nil {
			return
		}
		if job.State != "queued" && job.State != "running" {
			if err := streamFile(w, path, &offset); err != nil {
				return
			}
			data, _ := json.Marshal(job)
			_, _ = fmt.Fprintf(w, "event: end\ndata: %s\n\n", data)
			_ = controller.Flush()
			return
		}
		if _, err := fmt.Fprint(w, ": tick\n\n"); err != nil || controller.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		job, err = a.store.Get(r.Context(), id)
		if err != nil {
			return
		}
	}
}

func streamFile(w io.Writer, path string, offset *int64) error {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Seek(*offset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReaderSize(file, 32<<10)
	for {
		line, readErr := reader.ReadSlice('\n')
		if len(line) > 0 {
			*offset += int64(len(line))
			data, _ := json.Marshal(string(line))
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", *offset, data); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil && readErr != bufio.ErrBufferFull {
			return readErr
		}
	}
}
