// Package config reads the shared process environment for the gateway and worker.
package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type Config struct {
	AdminPassword, SessionSecret    string
	PublicURL, ValhallaURL          *url.URL
	Listen, DataDir, WorkerJavaHeap string
	TrustCloudflare                 bool
	WorkerThreads                   int
	LogLevel                        slog.Level
}

// Load parses the process defaults. Commands that serve traffic require an admin password.
func Load() (Config, error) {
	cfg := Config{
		AdminPassword:  os.Getenv("MAPSRV_ADMIN_PASSWORD"),
		SessionSecret:  os.Getenv("MAPSRV_SESSION_SECRET"),
		Listen:         env("MAPSRV_LISTEN", ":8080"),
		DataDir:        env("MAPSRV_DATA_DIR", "/data"),
		WorkerJavaHeap: env("MAPSRV_WORKER_JAVA_XMX", "16g"),
	}
	var err error
	cfg.DataDir, err = filepath.Abs(cfg.DataDir)
	if err != nil {
		return cfg, fmt.Errorf("MAPSRV_DATA_DIR: %w", err)
	}
	if cfg.PublicURL, err = parseURL("MAPSRV_PUBLIC_URL", "http://localhost:8080"); err != nil {
		return cfg, err
	}
	if cfg.ValhallaURL, err = parseURL("MAPSRV_VALHALLA_URL", "http://valhalla:8002"); err != nil {
		return cfg, err
	}
	cfg.WorkerThreads, err = strconv.Atoi(env("MAPSRV_WORKER_THREADS", strconv.Itoa(runtime.NumCPU())))
	if err != nil || cfg.WorkerThreads < 1 {
		return cfg, fmt.Errorf("MAPSRV_WORKER_THREADS must be a positive integer")
	}
	cfg.TrustCloudflare, err = strconv.ParseBool(env("MAPSRV_TRUST_CLOUDFLARE", "false"))
	if err != nil {
		return cfg, fmt.Errorf("MAPSRV_TRUST_CLOUDFLARE: %w", err)
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(env("MAPSRV_LOG_LEVEL", "info"))); err != nil {
		return cfg, fmt.Errorf("MAPSRV_LOG_LEVEL: %w", err)
	}
	return cfg, nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func parseURL(name, fallback string) (*url.URL, error) {
	value, err := url.Parse(env(name, fallback))
	if err != nil || value.Hostname() == "" || (value.Scheme != "http" && value.Scheme != "https") ||
		value.RawQuery != "" || value.ForceQuery || value.Fragment != "" || value.User != nil {
		return nil, fmt.Errorf("%s must be an HTTP(S) base URL without credentials, query or fragment", name)
	}
	value.Path = strings.TrimRight(value.Path, "/")
	return value, nil
}
