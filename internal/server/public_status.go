// Public status publishes a deliberately small view of gateway state and traffic.
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/geocode"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/routing"
	"github.com/jclement/meridian/internal/stats"
	"github.com/jclement/meridian/internal/tiles"
)

const statusInterval = 30 * time.Second

var processStarted = time.Now()

var statusServices = [...]string{"tiles", "routing", "elevation", "geocode"}
var publicGenerationID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,79}$`)

type statusSnapshot struct {
	Version       string            `json:"version"`
	BaseURL       string            `json:"base_url"`
	State         string            `json:"state"`
	GeneratedAt   int64             `json:"generated_at"`
	UptimeSeconds int64             `json:"uptime_seconds"`
	DataBytes     int64             `json:"data_bytes"`
	Services      []statusService   `json:"services"`
	Coverage      statusCoverage    `json:"coverage"`
	Usage         stats.PublicUsage `json:"usage"`
}

type statusService struct {
	Name        string            `json:"name"`
	State       string            `json:"state"`
	Public      bool              `json:"public"`
	Generation  *statusGeneration `json:"generation"`
	NextRefresh *int64            `json:"next_refresh"`
	Build       *statusBuild      `json:"build"`
}

type statusGeneration struct {
	ID       string `json:"id"`
	BuiltAt  *int64 `json:"built_at"`
	SourceAt *int64 `json:"source_at"`
}

type statusBuild struct {
	Phase   string `json:"phase"`
	Percent *int   `json:"percent"`
	ETA     *int64 `json:"eta"`
}

type statusResponse struct {
	data []byte
	rate int
}

type publicStatus struct {
	version, baseURL, dataDir string
	started                   time.Time
	policy                    auth.Store
	catalog                   jobs.Store
	tiles                     *tiles.Tiles
	routing                   *routing.Client
	geocode                   *geocode.Client
	usage                     *stats.Aggregator
	response                  atomic.Pointer[statusResponse]
	mapGeneration             string
	coverage                  statusCoverage
}

func (s *publicStatus) initial(now time.Time) statusSnapshot {
	result := statusSnapshot{Version: s.version, BaseURL: s.baseURL, State: "loading",
		GeneratedAt: now.Unix(), UptimeSeconds: int64(now.Sub(s.started).Seconds()), Coverage: s.coverage,
		Usage: stats.PublicUsage{Hourly: []stats.PublicHour{}}}
	for _, name := range statusServices {
		result.Services = append(result.Services, statusService{Name: name, State: "no_data"})
	}
	return result
}

func (s *publicStatus) run(ctx context.Context) {
	ticker := time.NewTicker(statusInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.refresh(ctx, now)
		}
	}
}

func (s *publicStatus) refresh(parent context.Context, now time.Time) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	snapshot, rate, err := s.collect(ctx, now)
	if err != nil {
		if parent.Err() == nil {
			slog.Warn("refreshing public status", "error", err)
		}
		return
	}
	s.publish(snapshot, rate)
}

func (s *publicStatus) publish(snapshot statusSnapshot, rate int) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		slog.Warn("encoding public status", "error", err)
		return
	}
	s.response.Store(&statusResponse{data, rate})
}

func (s *publicStatus) handler(access *auth.Access) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		snapshot := s.response.Load()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if !access.AllowPublic(w, r, snapshot.rate) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=30")
		if r.Method != http.MethodHead {
			_, _ = w.Write(snapshot.data)
		}
	}
}

func (s *publicStatus) collect(ctx context.Context, now time.Time) (statusSnapshot, int, error) {
	result := s.initial(now)
	policy, err := s.policy.Policy(ctx)
	if err != nil {
		return result, 0, err
	}
	catalog, err := s.catalog.ListDatasets(ctx)
	if err != nil {
		return result, 0, err
	}
	job, err := s.catalog.Running(ctx, now)
	if err != nil {
		return result, 0, err
	}
	if s.usage != nil {
		result.Usage, err = s.usage.PublicUsage(ctx, now)
		if err != nil {
			return result, 0, err
		}
	}
	loaded := map[string]tiles.LoadedArchive{}
	if s.tiles != nil {
		loaded = s.tiles.Loaded()
	}
	healthy := s.routing.Healthy(ctx)
	live := map[string]*jobs.Generation{}
	up, required := 0, len(statusServices)-1
	degraded := false
	for i, name := range statusServices {
		datasetName := name
		if name == "tiles" {
			datasetName = "basemap"
		}
		dataset := datasetByName(catalog, datasetName)
		card := &result.Services[i]
		card.NextRefresh = statusTime(dataset.UpcomingRefresh(now))
		card.Public = policy.Groups[name] == "public"
		if job != nil && job.Dataset == datasetName {
			card.Build = publicBuild(*job)
		}
		generation := dataset.Current
		serving := generation != nil && healthy
		switch name {
		case "geocode":
			var loadedID string
			if s.geocode != nil {
				loadedID = s.geocode.Loaded()
			}
			serving = loadedID != ""
			if serving && (generation == nil || generation.ID != loadedID) {
				generation, err = s.catalog.Generation(ctx, datasetName, loadedID)
				if err != nil {
					return result, 0, err
				}
			}
			if generation != nil || serving {
				required++
			}
		case "tiles", "elevation":
			archive := loaded["basemap"]
			if name == "elevation" {
				archive = loaded["terrain"]
			}
			serving = archive.ID != "" && (name == "tiles" || healthy)
			// The gateway can still have a different archive open during a publish.
			if archive.ID != "" && (generation == nil || archive.ID != generation.ID) {
				generation, err = s.catalog.Generation(ctx, datasetName, archive.ID)
				if err != nil {
					return result, 0, err
				}
			}
		}
		if generation != nil && publicGenerationID.MatchString(generation.ID) {
			card.Generation = &statusGeneration{generation.ID, statusTime(generation.Built), statusTime(generation.Source)}
			result.DataBytes += generation.Bytes
			live[name] = generation
		}
		switch {
		case serving:
			card.State = "up"
			up++
		case generation != nil || card.Build != nil:
			card.State = "loading"
			degraded = degraded || generation != nil
		}
	}
	switch {
	case up == required:
		result.State = "operational"
	case degraded:
		result.State = "degraded"
	}
	result.Coverage = s.publishedCoverage(ctx, loaded, live)
	return result, policy.PublicRate, nil
}

func datasetByName(items []jobs.Dataset, name string) jobs.Dataset {
	for _, item := range items {
		if item.Name == name {
			return item
		}
	}
	return jobs.Dataset{}
}

func statusTime(value int64) *int64 {
	if value <= 0 {
		return nil
	}
	return &value
}

func publicBuild(job jobs.Job) *statusBuild {
	build := &statusBuild{Phase: "Preparing dataset", ETA: job.ETA}
	switch job.Step {
	case "download":
		build.Phase = "Downloading source data"
	case "merge":
		build.Phase = "Preparing OSM extracts"
	case "build":
		build.Phase = "Building " + datasetByJob(job.Dataset)
	case "validate":
		build.Phase = "Validating the dataset"
	case "publish":
		build.Phase = "Publishing the dataset"
	}
	for _, phase := range []string{"Converting elevation cells to HGT", "Rendering terrain patches",
		"Merging terrain overviews", "Packing terrain as PMTiles", "Filtering OSM for geocoding", "Exporting geocoding geometries",
		"Adding geocoding context", "Indexing geocoding rows", "Compacting geocode database"} {
		if job.ProgressLabel == phase {
			build.Phase = phase
		}
	}
	for _, entry := range []struct{ raw, label string }{
		{"Planetiler: osm pass1", "Planetiler · reading OSM"},
		{"Planetiler: osm pass2", "Planetiler · building features"},
		{"Planetiler: sort", "Planetiler · sorting features"},
		{"Planetiler: archive", "Planetiler · writing tiles"},
		{"Valhalla: parsing OSM data", "Valhalla · reading OSM"},
		{"Valhalla: building tiles", "Valhalla · building tiles"},
		{"Valhalla: enhancing and finalizing tiles", "Valhalla · finalizing tiles"},
		{"Valhalla: packing tiles", "Valhalla · packing tiles"},
	} {
		if strings.HasPrefix(job.ProgressLabel, entry.raw) {
			build.Phase = entry.label
			break
		}
	}
	if job.ProgressTotal != nil && *job.ProgressTotal > 0 {
		percent := int(100 * min(1, max(0, float64(job.ProgressDone)/float64(*job.ProgressTotal))))
		build.Percent = &percent
	}
	return build
}

func datasetByJob(dataset string) string {
	switch dataset {
	case "basemap":
		return "vector tiles"
	case "routing":
		return "the routing graph"
	case "elevation":
		return "elevation data"
	case "geocode":
		return "geocoding data"
	default:
		return "the dataset"
	}
}
