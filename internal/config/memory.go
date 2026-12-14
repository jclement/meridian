// The worker validates the Java heap against the same memory budget Compose enforces.
package config

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
)

// ValidateWorkerMemory checks the optional worker memory cap and reserves headroom for native memory.
func (cfg Config) ValidateWorkerMemory() error {
	heap, err := memoryBytes(cfg.WorkerJavaHeap)
	if err != nil {
		return fmt.Errorf("MERIDIAN_WORKER_JAVA_XMX: %w", err)
	}
	raw := os.Getenv("MERIDIAN_WORKER_MEMORY_LIMIT")
	if raw == "" {
		return nil
	}
	limit, err := WorkerMemoryLimit()
	if err != nil {
		return err
	}
	headroom := max(uint64(256<<20), limit/10)
	if limit <= headroom || heap > limit-headroom {
		return fmt.Errorf("MERIDIAN_WORKER_JAVA_XMX (%s) exceeds the worker memory available for Java within MERIDIAN_WORKER_MEMORY_LIMIT (%s)", cfg.WorkerJavaHeap, raw)
	}
	return nil
}

// WorkerMemoryLimit returns the configured worker budget or the Compose default.
func WorkerMemoryLimit() (uint64, error) {
	limit, err := memoryBytes(env("MERIDIAN_WORKER_MEMORY_LIMIT", "22g"))
	if err != nil {
		return 0, fmt.Errorf("MERIDIAN_WORKER_MEMORY_LIMIT: %w", err)
	}
	return limit, nil
}

func memoryBytes(value string) (uint64, error) {
	raw := strings.ToLower(strings.TrimSpace(value))
	raw = strings.TrimSuffix(raw, "b")
	units := uint64(1)
	for suffix, multiplier := range map[string]uint64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40} {
		if amount, ok := strings.CutSuffix(raw, suffix); ok {
			raw, units = amount, multiplier
			break
		}
	}
	number, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || number == 0 || number > math.MaxUint64/units {
		return 0, fmt.Errorf("enter a positive memory size such as 16g")
	}
	return number * units, nil
}
