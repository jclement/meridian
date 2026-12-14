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
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if !w.overflow {
			if len(w.pending)+len(line) > 32<<10 {
				w.overflow = true
			} else {
				w.pending = append(w.pending, line...)
			}
		}
		if complete {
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
	ansiCodes = regexp.MustCompile("\\x1b\\[[0-9;]*m")
	planetLog = regexp.MustCompile(`^\s*\d+:\d{2}:\d{2}\s+(?:INF\s+)?\[([\w:-]+)\]\s+(?:-\s+)?(.*)$`)
	// Planetiler's bracketed counters carry work percentages. CPU, GC and worker utilization
	// are outside those brackets. Exclude mixed counters and the per-zoom archive sublogger.
	planetPercent   = regexp.MustCompile(`([\w.-]+):\s*\[\s*(?:[\d.]+[kKMGTB]?\s*/\s*)?[\d.]+[kKMGTB]?\s+(100|[0-9]{1,2})%\s`)
	valhallaLog     = regexp.MustCompile(`\[(?:INFO|DEBUG)\]\s+(.*)$`)
	valhallaCount   = regexp.MustCompile(`^Processed ([0-9]+) (nodes|ways|relations|tiles)(?: on ways)?[.]?$`)
	valhallaRatio   = regexp.MustCompile(`^(?:Built|Processed) ([0-9]+)\s*(?:/|of)\s*([0-9]+) (tiles|nodes|ways|relations)(?:[. ]|$)`)
	valhallaPercent = regexp.MustCompile(`^(?:Progress:\s*)?(100|[0-9]{1,2})\s*%\s*(?:complete[.]?)?$`)
)

func parsePlanetiler(line string) (stage, metric string, percent int64) {
	fields := planetLog.FindStringSubmatch(ansiCodes.ReplaceAllString(line, ""))
	if fields == nil || strings.Contains(fields[1], ":") {
		return "", "", 0
	}
	if strings.HasPrefix(fields[2], "Starting...") {
		return fields[1], "", 0
	}
	if counter := planetPercent.FindStringSubmatch(fields[2]); counter != nil {
		value, _ := strconv.ParseInt(counter[2], 10, 64)
		return fields[1], counter[1], value
	}
	return "", "", 0
}

func planetilerProgress(report *jobs.Reporter) func(string) {
	var stage, metric string
	var last int64
	return func(line string) {
		next, counter, percent := parsePlanetiler(line)
		if next == "" {
			return
		}
		if next != stage || counter != "" && metric == "" {
			stage, metric, last = next, counter, percent
			label := "Planetiler: " + strings.ReplaceAll(stage, "_", " ")
			if metric == "" {
				report.Start(label, "", 0, 0)
			} else {
				report.Start(label, "%", percent, 100)
			}
		} else if counter != "" && counter == metric && percent > last {
			last = percent
			report.Update(percent)
		}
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
