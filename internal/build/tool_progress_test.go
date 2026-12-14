package build

import (
	"bytes"
	"reflect"
	"testing"
)

func TestParsePlanetilerProgress(t *testing.T) {
	// The plain stage line is from the pinned v0.11.2 Monaco build. The compacted
	// counter cases use Planetiler's published planet logs, including archive and sort:
	// https://github.com/onthegomap/planetiler/blob/main/planet-logs/v0.10.1-planet-h4d-standard-192-with-building-merge.txt
	cases := []struct {
		line, stage, metric string
		percent             int64
	}{
		{"0:00:03 [osm_pass1] Starting...", "osm_pass1", "", 0},
		{"0:09:21 INF [sort] - Starting...", "sort", "", 0},
		{"0:09:57 INF [sort] - chunks: [ 48 / 239 20% ]", "sort", "chunks", 20},
		{"0:13:03 INF [archive] - features: [ 825M 22% 6.1M/s ]", "archive", "features", 22},
		{"0:09:57 [sort] chunks: [ 48 / 239 20% ]", "sort", "chunks", 20},
		{"0:01:43 INF [osm_pass1] - blocks: [ 50k 32/s ] cpus: 21.9 gc: 3%", "", "", 0},
		{"0:11:13 INF [archive:write] - Starting z0", "", "", 0},
		{"\x1b[32m0:00:42 [natural_earth] read: [ 349k 100% 38k/s ]\x1b[0m", "natural_earth", "read", 100},
	}
	for _, c := range cases {
		stage, metric, percent := parsePlanetiler(c.line)
		if stage != c.stage || metric != c.metric || percent != c.percent {
			t.Errorf("parsePlanetiler(%q) = (%q, %q, %d), want (%q, %q, %d)",
				c.line, stage, metric, percent, c.stage, c.metric, c.percent)
		}
	}
}

func TestProgressLogPreservesOutputAndParsesSplitLines(t *testing.T) {
	var log bytes.Buffer
	var lines []string
	writer := progressLog{log: &log, parse: func(line string) { lines = append(lines, line) }}
	for _, piece := range []string{"0:00:03 [osm_", "pass1] Starting...\n\n", "0:00:04 [sort] Starting..."} {
		if _, err := writer.Write([]byte(piece)); err != nil {
			t.Fatal(err)
		}
	}
	writer.finishLine()
	if want := "0:00:03 [osm_pass1] Starting...\n\n0:00:04 [sort] Starting..."; log.String() != want {
		t.Errorf("job log = %q, want %q", log.String(), want)
	}
	if want := []string{"0:00:03 [osm_pass1] Starting...", "0:00:04 [sort] Starting..."}; !reflect.DeepEqual(lines, want) {
		t.Errorf("parsed lines = %q, want %q", lines, want)
	}
}

func TestParseValhallaProgress(t *testing.T) {
	for _, c := range []struct {
		line, unit  string
		done, total int64
	}{
		{"2026-03-03 12:30:07.740169974 [INFO] Processed 3000000 nodes on ways", "nodes", 3000000, 0},
		{"[DEBUG] Processed 5000000 nodes on ways", "nodes", 5000000, 0},
		{"[INFO] Building 2 tiles with 2 threads...", "", 0, 0},
		{"[INFO] Built 2 of 6 tiles", "tiles", 2, 6},
		{"[INFO] Progress: 25% complete", "%", 25, 100},
	} {
		unit, done, total := parseValhalla(c.line)
		if unit != c.unit || done != c.done || total != c.total {
			t.Errorf("parseValhalla(%q) = (%q, %d, %d), want (%q, %d, %d)",
				c.line, unit, done, total, c.unit, c.done, c.total)
		}
	}
}
