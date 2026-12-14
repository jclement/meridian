// System status exposes safe operator configuration and local resource availability.
package server

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/jclement/meridian/internal/config"
	"github.com/jclement/meridian/internal/httpx"
	"github.com/jclement/meridian/internal/jobs"
	"github.com/jclement/meridian/internal/routing"
)

type diskStatus struct {
	Path string `json:"path"`
	Free uint64 `json:"free_bytes"`
}

func systemStatus(cfg config.Config, version string, client *routing.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		disk := []diskStatus{}
		for _, suffix := range []string{"", "sources", "builds", "tiles", "valhalla", "elevation"} {
			path := filepath.Join(cfg.DataDir, suffix)
			available, err := jobs.FreeBytes(path)
			if os.IsNotExist(err) {
				available, err = jobs.FreeBytes(cfg.DataDir)
			}
			if err == nil {
				disk = append(disk, diskStatus{path, available})
			}
		}
		httpx.JSON(w, 200, map[string]any{
			"version": version, "go": runtime.Version(), "platform": runtime.GOOS + "/" + runtime.GOARCH,
			"valhalla": client.Status(r.Context()), "disk": disk, "process_bytes": memory.Sys, "host_memory_bytes": hostMemory(),
			"public_url": cfg.PublicURL.String(), "listen": cfg.Listen, "valhalla_url": cfg.ValhallaURL.String(),
			"worker_threads": cfg.WorkerThreads, "worker_java_xmx": cfg.WorkerJavaHeap,
			"trust_cloudflare": cfg.TrustCloudflare, "log_level": cfg.LogLevel.String(),
		})
	}
}

func hostMemory() *uint64 {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return nil
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.Fields(scanner.Text())
		if len(line) > 1 && line[0] == "MemTotal:" {
			if kib, err := strconv.ParseUint(line[1], 10, 64); err == nil {
				bytes := kib * 1024
				return &bytes
			}
		}
	}
	return nil
}
