// Package server wires the public API and embedded operator interface.
package server

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jclement/meridian"
	"github.com/jclement/meridian/internal/auth"
	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/elevation"
	"github.com/jclement/meridian/internal/geocode"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/routing"
	"github.com/jclement/meridian/internal/stats"
	"github.com/jclement/meridian/internal/styles"
	"github.com/jclement/meridian/internal/tiles"
	"github.com/peterstace/simplefeatures/geom"
)

// New constructs the HTTP handler for a configured gateway.
func New(ctx context.Context, cfg config.Config, version string, admin *auth.Admin, access *auth.Access, datasets *tiles.Tiles, usage *stats.Aggregator, catalog jobs.Store, reader *sql.DB) http.Handler {
	mux := http.NewServeMux()
	routingClient := routing.New(cfg.ValhallaURL)
	geocoder := geocode.New(cfg.DataDir)
	context.AfterFunc(ctx, geocoder.Close)
	registerUI(mux)
	if admin != nil {
		admin.Register(mux, access)
		geocoder.Register(mux, "/admin/api", admin.Require)
		mux.HandleFunc("GET /admin/api/system", admin.Require(systemStatus(cfg, version, routingClient)))

		if catalog.DB != nil {
			jobs.Register(mux, admin.Require, catalog, cfg.DataDir, cfg.OSMMirrors)
		}
		if usage != nil {
			usage.Register(mux, admin.Require)
		}
		if datasets != nil {
			datasets.Register(mux, "/admin/api/map", "", admin.Require, true)
			styles.Register(mux, "/admin/api/map", "", cfg.DataDir, admin.Require, true)
		}
	}
	wrapGroup := func(group string) func(http.HandlerFunc) http.HandlerFunc {
		return func(next http.HandlerFunc) http.HandlerFunc {
			guarded := access.Guard(group, next)
			if usage != nil {
				return usage.Observe(group, cfg.TrustCloudflare, guarded)
			}
			return guarded
		}
	}
	if datasets != nil && access != nil {
		wrap := wrapGroup("tiles")
		datasets.Register(mux, "", cfg.PublicURL.String(), wrap, false)
		styles.Register(mux, "", cfg.PublicURL.String(), cfg.DataDir, wrap, false)
		for _, path := range []string{"/tiles/", "/styles/", "/styles", "/fonts/", "/sprites/"} {
			mux.HandleFunc("OPTIONS "+path, wrap(http.NotFound))
		}
	}
	if access != nil {
		routingClient.Register(mux, wrapGroup("routing"))
		elevation.Register(mux, routingClient, wrapGroup("elevation"))
		geocoder.Register(mux, "", wrapGroup("geocode"))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if datasets == nil || !datasets.Ready() || !routingClient.Healthy(r.Context()) {
			httpx.Unavailable(w, "Datasets or Valhalla are loading.")
			return
		}
		httpx.JSON(w, 200, map[string]string{"status": "ready"})
	})
	mux.HandleFunc("GET /AGENTS.md", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(strings.ReplaceAll(meridian.AgentsGuide, "{{BASE_URL}}", cfg.PublicURL.String())))
	})
	now := time.Now()
	status := &publicStatus{version: version, baseURL: cfg.PublicURL.String(), dataDir: cfg.DataDir,
		started: processStarted, policy: auth.Store{Reader: reader}, catalog: jobs.Store{DB: reader},
		tiles: datasets, routing: routingClient, geocode: geocoder, usage: usage,
		coverage: projectCoverage("", nil, geom.Geometry{}), mapGeneration: "/"}
	status.publish(status.initial(now), 1200)
	if reader != nil {
		status.refresh(ctx, now)
		go status.run(ctx)
	}
	statusAccess := access
	if statusAccess == nil {
		statusAccess = &auth.Access{TrustCloudflare: cfg.TrustCloudflare}
	}
	mux.HandleFunc("GET /api/v1/status", status.handler(statusAccess))
	mux.HandleFunc("GET /{$}", serveStatusUI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// Run listens until shutdown or a listener failure.
func Run(ctx context.Context, address string, handler http.Handler) error {
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	listening := make(chan error, 1)
	go func() { listening <- server.ListenAndServe() }()
	slog.Info("gateway listening", "address", address)
	select {
	case err := <-listening:
		if err != http.ErrServerClosed {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
		if err := <-listening; err != http.ErrServerClosed {
			return err
		}
	}
	return nil
}
