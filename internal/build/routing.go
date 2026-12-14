// Routing jobs build an isolated graph and route through a temporary Valhalla process.
package build

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/jclement/meridian/internal/geo"
	"github.com/jclement/meridian/internal/geofabrik"
	"github.com/jclement/meridian/internal/routing"
	"github.com/peterstace/simplefeatures/geom"
)

func (r *run) routing(ctx context.Context) (string, error) {
	output := filepath.Join(r.stage, "routing")
	if err := os.MkdirAll(output, 0750); err != nil {
		return "", err
	}
	raw, err := r.capture(ctx, "valhalla_build_config")
	if err != nil {
		return "", fmt.Errorf("creating Valhalla config: %w", err)
	}
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	buildConfig := filepath.Join(output, "valhalla.json")
	if err := r.writeRoutingConfig(config, output, buildConfig, "tcp://127.0.0.1:8002"); err != nil {
		return "", err
	}
	if err := r.buildGraph(ctx, output, buildConfig); err != nil {
		return "", err
	}
	active := filepath.Join(r.config.DataDir, "valhalla", "current")
	if err := r.writeRoutingConfig(config, active, buildConfig, "tcp://0.0.0.0:8002"); err != nil {
		return "", err
	}
	if err := os.RemoveAll(filepath.Join(output, "tiles")); err != nil {
		return "", err
	}
	if err := r.writeCoverage(filepath.Join(output, "valhalla_tiles.tar")); err != nil {
		return "", err
	}
	if err := r.progress.Step("validate", "Validating the routing output"); err != nil {
		return "", err
	}
	if err := r.validateRouting(ctx, output, config); err != nil {
		return "", err
	}
	return output, nil
}

func object(parent map[string]any, key string) map[string]any {
	if child, ok := parent[key].(map[string]any); ok {
		return child
	}
	child := map[string]any{}
	parent[key] = child
	return child
}

func (r *run) writeRoutingConfig(config map[string]any, dir, file, listen string) error {
	mjolnir := object(config, "mjolnir")
	mjolnir["tile_dir"] = filepath.Join(dir, "tiles")
	mjolnir["tile_extract"] = filepath.Join(dir, "valhalla_tiles.tar")
	mjolnir["admin"] = filepath.Join(dir, "admin.sqlite")
	mjolnir["timezone"] = filepath.Join(r.config.DataDir, "sources", "timezones.sqlite")
	mjolnir["concurrency"] = r.config.WorkerThreads
	delete(mjolnir, "traffic_extract")
	object(config, "additional_data")["elevation"] = filepath.Join(r.config.DataDir, "elevation", "current", "hgt")
	units := object(config, "service_limits")
	for _, item := range units {
		if mode, ok := item.(map[string]any); ok {
			if value, found := mode["max_locations"].(float64); found {
				mode["max_locations"] = min(value, float64(r.limits.Locations))
			}
			if value, found := mode["max_distance"].(float64); found {
				mode["max_distance"] = min(value, float64(r.limits.Distance))
			}
			if value, found := mode["max_matrix_location_pairs"].(float64); found {
				mode["max_matrix_location_pairs"] = min(value, float64(routing.MaxMatrixPairs))
			}
		}
	}
	object(units, "status")["allow_verbose"] = false
	isochrone := object(units, "isochrone")
	isochrone["max_contours"] = r.limits.Contours
	isochrone["max_time_contour"] = r.limits.Minutes
	service := object(object(config, "httpd"), "service")
	service["listen"] = listen
	body, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, body, 0640)
}

func (r *run) buildGraph(ctx context.Context, output, config string) error {
	const stages = 6
	r.progress.Start("Valhalla: preparing time zones (1/6)", "stage", 0, stages)
	if err := r.timezones(ctx); err != nil {
		return err
	}
	r.progress.Start("Valhalla: building administrative areas (2/6)", "stage", 1, stages)
	if err := r.command(ctx, "valhalla_build_admins", "-c", config, r.pbf); err != nil {
		return err
	}
	// Valhalla persists its intermediate files at these boundaries. Include buildareas
	// in the parsing run, and keep edge construction and local tile creation together.
	for i, stage := range []struct{ label, start, end string }{
		{"parsing OSM data", "initialize", "buildareas"},
		{"building tiles", "constructedges", "build"},
		{"enhancing and finalizing tiles", "enhance", "cleanup"},
	} {
		label := fmt.Sprintf("Valhalla: %s (%d/%d)", stage.label, i+3, stages)
		r.progress.Start(label, "", 0, 0)
		if err := r.observeCommand(ctx, valhallaProgress(r.progress, label),
			"valhalla_build_tiles", "-c", config, "-s", stage.start, "-e", stage.end, r.pbf); err != nil {
			return err
		}
	}
	r.progress.Start("Valhalla: packing tiles (6/6)", "stage", stages-1, stages)
	if err := r.command(ctx, "valhalla_build_extract", "-c", config); err != nil {
		return err
	}
	r.progress.Update(stages)
	stat, err := os.Stat(filepath.Join(output, "valhalla_tiles.tar"))
	if err != nil || stat.Size() == 0 {
		return fmt.Errorf("Valhalla graph archive is missing or empty")
	}
	return nil
}

func (r *run) timezones(ctx context.Context) error {
	dest := filepath.Join(r.config.DataDir, "sources", "timezones.sqlite")
	if stat, err := os.Stat(dest); err == nil && stat.Size() > 0 {
		return nil
	}
	temp := filepath.Join(r.stage, "timezones.sqlite")
	out, err := os.Create(temp)
	if err != nil {
		return err
	}
	cmd := builderCommand(ctx, "valhalla_build_timezones")
	cmd.Dir = r.stage
	cmd.Env = append(os.Environ(), "TMPDIR="+r.stage)
	cmd.Stdout, cmd.Stderr = out, r.log
	runErr := cmd.Run()
	closeErr := out.Close()
	if runErr != nil {
		return fmt.Errorf("building Valhalla timezone database: %w", runErr)
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp, dest)
}

func (r *run) validateRouting(parent context.Context, output string, config map[string]any) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	address := listener.Addr().String()
	listener.Close()
	probe := filepath.Join(r.stage, "validation.json")
	if err := r.writeRoutingConfig(config, output, probe, "tcp://"+address); err != nil {
		return err
	}
	cmd := builderCommand(ctx, "valhalla_service", probe, "1")
	cmd.Dir, cmd.Stdout, cmd.Stderr = r.stage, r.log, r.log
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() { cancel(); <-done }()
	endpoint, _ := url.Parse("http://" + address)
	client := routing.New(endpoint)
	for !client.Healthy(ctx) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("Valhalla test service failed to start: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	return r.sampleRoute(ctx, client)
}

func (r *run) sampleRoute(ctx context.Context, client *routing.Client) error {
	for _, region := range r.regions {
		shape, err := region.Coverage()
		if err != nil {
			return err
		}
		points := probePoints(region)
		for _, from := range points {
			for _, offset := range []float64{.003, .01, .001, .04} {
				to := geo.Point{Lat: from.Lat + offset, Lon: from.Lon + offset}
				if !geom.Intersects(shape, geom.NewPointXY(to.Lon, to.Lat).AsGeometry()) {
					continue
				}
				payload := map[string]any{"locations": []geo.Point{from, to}, "costing": "pedestrian"}
				res, err := client.Post(ctx, "route", payload)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					continue
				}
				success := routeAnswered(res.StatusCode, res.Body)
				res.Body.Close()
				if success {
					_, _ = fmt.Fprintln(r.log, "Validated route in", region.Properties.Name, from, to)
					return nil
				}
			}
		}
	}
	return fmt.Errorf("Valhalla validation could not route between sample points inside coverage")
}

func routeAnswered(status int, body io.Reader) bool {
	var response struct {
		Trip struct {
			Legs   []json.RawMessage
			Status int
		}
	}
	return status == 200 && json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(&response) == nil && response.Trip.Status == 0 && len(response.Trip.Legs) > 0
}

func probePoints(region geofabrik.Region) []geo.Point {
	shape, err := region.Coverage()
	if err != nil {
		return nil
	}
	known := []geo.Point{
		{Lat: 43.7339, Lon: 7.4201}, {Lat: 51.0447, Lon: -114.0719}, {Lat: 40.747, Lon: -73.994},
		{Lat: 37.777, Lon: -122.419}, {Lat: 48.858, Lon: 2.347}, {Lat: 51.502, Lon: -0.117},
		{Lat: 52.519, Lon: 13.398}, {Lat: 43.650, Lon: -79.381}, {Lat: 35.683, Lon: 139.762},
	}
	for _, piece := range shape.Dump() {
		bounds := geo.Box(piece.Envelope())
		for _, row := range []float64{.5, .25, .75, .1, .9} {
			for _, column := range []float64{.5, .25, .75, .1, .9} {
				known = append(known, geo.Point{Lon: bounds[0] + (bounds[2]-bounds[0])*column, Lat: bounds[1] + (bounds[3]-bounds[1])*row})
			}
		}
	}
	out := []geo.Point{}
	for _, point := range known {
		if geom.Intersects(shape, geom.NewPointXY(point.Lon, point.Lat).AsGeometry()) {
			out = append(out, point)
		}
	}
	return out
}
