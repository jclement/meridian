// Subprocess output is copied unchanged to the job log before interpreting progress lines.
package build

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/jclement/meridian/internal/jobs"
)

type progressLog struct {
	log      io.Writer
	parse    func(string)
	pending  []byte
	overflow bool
}

func (w *progressLog) Write(data []byte) (int, error) {
	n, err := w.log.Write(data)
	data = data[:n]
	for len(data) > 0 {
		line, rest := data, []byte(nil)
		end := bytes.IndexAny(data, "\r\n")
		if end >= 0 {
			line, rest = data[:end], data[end+1:]
		}
		if !w.overflow {
			if len(w.pending)+len(line) > 32<<10 {
				w.overflow = true
			} else {
				w.pending = append(w.pending, line...)
			}
		}
		if end >= 0 {
			w.finishLine()
		}
		data = rest
	}
	return n, err
}

func (w *progressLog) finishLine() {
	if !w.overflow && len(w.pending) > 0 {
		w.parse(strings.TrimSpace(string(w.pending)))
	}
	w.pending = w.pending[:0]
	w.overflow = false
}

var (
	ansiCodes       = regexp.MustCompile("\\x1b\\[[0-9;]*m")
	planetLog       = regexp.MustCompile(`^\s*\d+:\d{2}:\d{2}\s+(?:(?:INF|DEB)\s+)?\[([\w:-]+)\]\s+(?:-\s+)?(.*)$`)
	planetPercent   = regexp.MustCompile(`([\w.-]+):\s*\[\s*(?:[\d.]+[kKMGTB]?\s*/\s*)?[\d.]+[kKMGTB]?\s+(100|[0-9]{1,2})%\s`)
	planetPass2     = regexp.MustCompile(`\b(nodes|ways|rels):\s*\[\s*(?:[\d.]+[kKMGTB]?\s+(100|[0-9]{1,2})%\s+|0\s+)<?[\d.]+[kKMGTB]?/s\s*\]`)
	planetSort      = regexp.MustCompile(`\bchunks:\s*\[\s*(\d+)\s*/\s*(\d+)\s+\d+%\s*\]`)
	valhallaLog     = regexp.MustCompile(`\[(?:INFO|DEBUG)\]\s+(.*)$`)
	valhallaCount   = regexp.MustCompile(`^Processed ([0-9]+) (nodes|ways|relations|tiles)(?: on ways)?[.]?$`)
	valhallaRatio   = regexp.MustCompile(`^(?:Built|Processed) ([0-9]+)\s*(?:/|of)\s*([0-9]+) (tiles|nodes|ways|relations)(?:[. ]|$)`)
	valhallaPercent = regexp.MustCompile(`^(?:Progress:\s*)?(100|[0-9]{1,2})\s*%\s*(?:complete[.]?)?$`)
)

type planetilerSample struct {
	stage, subphase, counter string
	done, total              int64
}

func parsePlanetiler(line string) planetilerSample {
	fields := planetLog.FindStringSubmatch(ansiCodes.ReplaceAllString(line, ""))
	if fields == nil {
		return planetilerSample{}
	}
	stage, message := fields[1], fields[2]
	if stage == "archive" || stage == "archive:write" {
		if strings.HasPrefix(message, "Building directories") ||
			strings.HasPrefix(message, "Tile data was not written in order") ||
			strings.HasPrefix(message, "Writing metadata and leaf directories") ||
			strings.HasPrefix(message, "Writing header") {
			return planetilerSample{stage: "archive", subphase: "finalizing"}
		}
	}
	if strings.Contains(stage, ":") {
		return planetilerSample{}
	}
	if strings.HasPrefix(message, "Starting...") {
		return planetilerSample{stage: stage}
	}
	switch stage {
	case "osm_pass1":
		// Pass 1 reports rates and counts without totals.
		return planetilerSample{}
	case "osm_pass2":
		return parsePlanetilerPass2(message)
	case "sort":
		if chunks := planetSort.FindStringSubmatch(message); chunks != nil {
			done, err := strconv.ParseInt(chunks[1], 10, 64)
			total, totalErr := strconv.ParseInt(chunks[2], 10, 64)
			if err == nil && totalErr == nil && total > 0 && done <= total {
				return planetilerSample{stage: stage, counter: "chunks", done: done, total: total}
			}
		}
		return planetilerSample{}
	}
	// Ignore CPU, GC and per-zoom statistics. The archive's features count tracks
	// tile encoding, while the tile writer can still be draining the queue at 100%.
	for _, counter := range planetPercent.FindAllStringSubmatch(message, -1) {
		if stage == "archive" && counter[1] != "features" {
			continue
		}
		percent, _ := strconv.ParseInt(counter[2], 10, 64)
		if stage == "archive" && percent == 100 {
			return planetilerSample{stage: stage, subphase: "writing tiles"}
		}
		return planetilerSample{stage: stage, counter: counter[1], done: percent, total: 100}
	}
	return planetilerSample{}
}

func parsePlanetilerPass2(message string) planetilerSample {
	const stage = "osm_pass2"
	counters := make(map[string]string, 3)
	for _, counter := range planetPass2.FindAllStringSubmatch(message, -1) {
		counters[counter[1]] = counter[2]
	}
	// Keep ways dominant to account for geometry assembly and feature rendering.
	// Planetiler omits percentages for element types with a zero total.
	var weighted, totalWeight int64
	var subphase string
	for _, phase := range []struct {
		counter, label string
		weight         int64
	}{{"nodes", "nodes", 25}, {"ways", "ways", 60}, {"rels", "relations", 15}} {
		percentage, found := counters[phase.counter]
		if !found {
			return planetilerSample{}
		}
		if percentage == "" {
			continue
		}
		percent, _ := strconv.ParseInt(percentage, 10, 64)
		if subphase == "" && percent < 100 {
			subphase = phase.label
		}
		weighted += phase.weight * percent
		totalWeight += phase.weight
	}
	if totalWeight == 0 {
		return planetilerSample{}
	}
	return planetilerSample{stage: stage, subphase: subphase, counter: "elements", done: weighted / totalWeight, total: 100}
}

func planetilerProgress(report interface {
	Start(label, unit string, done, total int64)
	Update(done int64)
}) func(string) {
	var current planetilerSample
	return func(line string) {
		next := parsePlanetiler(line)
		if next.stage == "" || next == current {
			return
		}
		if next.stage == current.stage {
			switch {
			case next.counter == "" && next.subphase == "":
				return // repeated stage announcement
			case current.stage == "archive" && (current.subphase == "finalizing" || current.subphase != "" && next.subphase == ""):
				return // later counter lines can arrive while the archive is finishing
			case current.counter != "" && next.counter != "" && (next.counter != current.counter || next.done < current.done):
				return
			}
		}
		if next.stage == current.stage && next.counter == current.counter && next.subphase == current.subphase && next.total == current.total {
			report.Update(next.done)
		} else {
			label := "Planetiler: " + strings.ReplaceAll(next.stage, "_", " ")
			if next.subphase != "" {
				label += " (" + next.subphase + ")"
			}
			unit := ""
			switch {
			case next.counter == "chunks":
				unit = "chunks"
			case next.total > 0:
				unit = "%"
			}
			report.Start(label, unit, next.done, next.total)
		}
		current = next
	}
}

func parseValhalla(line string) (unit string, done, total int64) {
	log := valhallaLog.FindStringSubmatch(ansiCodes.ReplaceAllString(line, ""))
	if log == nil {
		return "", 0, 0
	}
	message := log[1]
	if fields := valhallaRatio.FindStringSubmatch(message); fields != nil {
		done, err := strconv.ParseInt(fields[1], 10, 64)
		total, totalErr := strconv.ParseInt(fields[2], 10, 64)
		if err == nil && totalErr == nil && total > 0 && done <= total {
			return fields[3], done, total
		}
	}
	if fields := valhallaPercent.FindStringSubmatch(message); fields != nil {
		done, _ := strconv.ParseInt(fields[1], 10, 64)
		return "%", done, 100
	}
	if fields := valhallaCount.FindStringSubmatch(message); fields != nil {
		if done, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
			return fields[2], done, 0
		}
	}
	return "", 0, 0
}

func valhallaProgress(report *jobs.Reporter, label string) func(string) {
	var unit string
	var done, total int64
	return func(line string) {
		nextUnit, nextDone, nextTotal := parseValhalla(line)
		if nextUnit == "" || total > 0 && nextTotal == 0 {
			return
		}
		if unit != nextUnit || total != nextTotal {
			unit, done, total = nextUnit, nextDone, nextTotal
			report.Start(label, unit, done, total)
		} else if nextDone > done {
			done = nextDone
			report.Update(done)
		}
	}
}
