// Package server wires the public API and embedded operator interface.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jclement/mapsrv"
	"github.com/jclement/mapsrv/internal/auth"
	"github.com/jclement/mapsrv/internal/config"
	"github.com/jclement/mapsrv/internal/elevation"
	"github.com/jclement/mapsrv/internal/httpx"
	"github.com/jclement/mapsrv/internal/jobs"
	"github.com/jclement/mapsrv/internal/routing"
	"github.com/jclement/mapsrv/internal/stats"
	"github.com/jclement/mapsrv/internal/styles"
	"github.com/jclement/mapsrv/internal/tiles"
)

// New constructs the HTTP handler for a configured gateway.
func New(cfg config.Config, version string, admin *auth.Admin, access *auth.Access, datasets *tiles.Tiles, usage *stats.Aggregator, catalog jobs.Store) http.Handler {
	mux := http.NewServeMux()
	routingClient := routing.New(cfg.ValhallaURL)
	registerUI(mux)
	if admin != nil {
		admin.Register(mux)
		mux.HandleFunc("GET /admin/api/system", admin.Require(systemStatus(cfg, version, routingClient)))

		if catalog.DB != nil {
			jobs.Register(mux, admin.Require, catalog, cfg.DataDir)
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
		_, _ = w.Write([]byte(strings.ReplaceAll(mapsrv.AgentsGuide, "{{BASE_URL}}", cfg.PublicURL.String())))
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if access != nil {
			policy, err := access.Store.Policy(r.Context())
			if err == nil && policy.Groups["tiles"] == "public" {
				serveUI(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("mapsrv — vector tiles, routing and elevation. See /AGENTS.md.\n"))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// Run listens until shutdown or a listener failure.
func Run(ctx context.Context, address string, handler http.Handler) error {
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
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
