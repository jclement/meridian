package build

import (
	"bytes"
	"reflect"
	"testing"
)

const northAmericaPass2 = "0:57:07 [osm_pass2]  nodes: [ 2.5B 100%    0/s ] 28G   ways: [  24M  11%  13k/s ] rels: [    0   0%    0/s ] features: [ 353M  57k/s ] 25G   blocks: [ 315k  93%    1/s ]"

func TestParsePlanetilerProgress(t *testing.T) {
	// The plain stage line is from the pinned v0.11.2 Monaco build. The compacted
	// counter cases use Planetiler's published planet logs, including archive and sort:
	// https://github.com/onthegomap/planetiler/blob/main/planet-logs/v0.10.1-planet-h4d-standard-192-with-building-merge.txt
	cases := []struct {
		line string
		want planetilerSample
	}{
		{"0:00:03 [osm_pass1] Starting...", planetilerSample{stage: "osm_pass1"}},
		{"0:01:33 INF [osm_pass1] - nodes: [ 10B 0/s ] 108G ways: [ 1.1B 32M/s ] rels: [ 4M 407k/s ] blocks: [ 50k 478/s ] gc: 7%", planetilerSample{}},
		{"0:02:37 INF [osm_pass2] - nodes: [ 7.3B 71% 167M/s ] ways: [ 0 0% 0/s ] rels: [ 0 0% 0/s ]", planetilerSample{"osm_pass2", "nodes", "elements", 17, 100}},
		{northAmericaPass2, planetilerSample{"osm_pass2", "ways", "elements", 31, 100}},
		{"0:07:42 INF [osm_pass2] - nodes: [ 10B 100% 0/s ] ways: [ 1.1B 100% 4.5M/s ] rels: [ 74k 1% 7.4k/s ]", planetilerSample{"osm_pass2", "relations", "elements", 85, 100}},
		{"0:09:12 INF [osm_pass2] - nodes: [ 10B 100% 0/s ] ways: [ 1.1B 100% 0/s ] rels: [ 14M 100% 947/s ]", planetilerSample{"osm_pass2", "", "elements", 100, 100}},
		{"0:00:06 [osm_pass2] nodes: [ 4000 100% 0/s ] ways: [ 50 50% 10/s ] rels: [ 0 0/s ]", planetilerSample{"osm_pass2", "ways", "elements", 64, 100}},
		{"0:00:06 [osm_pass2] nodes: [ 4000 100% 0/s ] blocks: [ 31 93% 1/s ]", planetilerSample{}},
		{"0:09:21 INF [sort] - Starting...", planetilerSample{stage: "sort"}},
		{"0:09:57 [sort] chunks: [ 48 / 239 20% ]", planetilerSample{"sort", "", "chunks", 48, 239}},
		{"0:13:03 INF [archive] - features: [ 825M 22% 6.1M/s ]", planetilerSample{"archive", "", "features", 22, 100}},
		{"0:11:13 INF [archive:write] - Starting z0", planetilerSample{}},
		{"last tile: 14/16383/0 (z14 100%)", planetilerSample{}},
		{"0:19:15 INF [archive] - features: [ 3.8B 100% 4.6M/s ]", planetilerSample{stage: "archive", subphase: "writing tiles"}},
		{"0:19:15 DEB [archive:write] - Building directories with 14591 entries per leaf, attempt 1...", planetilerSample{stage: "archive", subphase: "finalizing"}},
		{"\x1b[32m0:00:42 [natural_earth] read: [ 349k 100% 38k/s ]\x1b[0m", planetilerSample{"natural_earth", "", "read", 100, 100}},
	}
	for _, c := range cases {
		if got := parsePlanetiler(c.line); got != c.want {
			t.Errorf("parsePlanetiler(%q) = %+v, want %+v", c.line, got, c.want)
		}
	}
}

type planetilerReading struct {
	label, unit string
	done, total int64
}

type planetilerProgressRecorder struct {
	current planetilerReading
	updates []planetilerReading
}

func (r *planetilerProgressRecorder) Start(label, unit string, done, total int64) {
	r.current = planetilerReading{label, unit, done, total}
	r.updates = append(r.updates, r.current)
}

func (r *planetilerProgressRecorder) Update(done int64) {
	r.current.done = done
	r.updates = append(r.updates, r.current)
}

func TestPlanetilerReportsPhaseChanges(t *testing.T) {
	var recorder planetilerProgressRecorder
	observe := planetilerProgress(&recorder)
	for _, line := range []string{
		northAmericaPass2,
		"0:57:17 [osm_pass2] nodes: [ 2.5B 100% 0/s ] ways: [ 26M 12% 13k/s ] rels: [ 0 0% 0/s ]",
		northAmericaPass2, // stale sample
		"1:00:00 [osm_pass2] nodes: [ 2.5B 100% 0/s ] ways: [ 218M 100% 0/s ] rels: [ 300k 9% 420/s ]",
		"1:01:00 [sort] chunks: [ 108 / 239 45% ]",
		"1:02:00 [archive] Starting...",
		"1:02:05 [archive] features: [ 825M 22% 6.1M/s ]",
		"1:05:00 [archive] features: [ 3.8B 100% 4.6M/s ]",
		"1:05:01 [archive:write] Building directories with 14591 entries per leaf, attempt 1...",
		"1:05:02 [archive] features: [ 3.8B 100% 0/s ]",
	} {
		observe(line)
	}
	want := []planetilerReading{
		{"Planetiler: osm pass2 (ways)", "%", 31, 100},
		{"Planetiler: osm pass2 (ways)", "%", 32, 100},
		{"Planetiler: osm pass2 (relations)", "%", 86, 100},
		{"Planetiler: sort", "chunks", 108, 239},
		{"Planetiler: archive", "", 0, 0},
		{"Planetiler: archive", "%", 22, 100},
		{"Planetiler: archive (writing tiles)", "", 0, 0},
		{"Planetiler: archive (finalizing)", "", 0, 0},
	}
	if !reflect.DeepEqual(recorder.updates, want) {
		t.Fatalf("progress snapshots = %+v, want %+v", recorder.updates, want)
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

func TestProgressLogParsesCarriageReturnWithoutNewline(t *testing.T) {
	var log bytes.Buffer
	var lines []string
	writer := progressLog{log: &log, parse: func(line string) { lines = append(lines, line) }}
	for _, piece := range []string{"\r[ 17%] ", "working\r[ 38%] working", "\r[100%] working\r"} {
		if _, err := writer.Write([]byte(piece)); err != nil {
			t.Fatal(err)
		}
	}
	// Progress arrives during the build, before the subprocess closes its output.
	if want := []string{"[ 17%] working", "[ 38%] working", "[100%] working"}; !reflect.DeepEqual(lines, want) {
		t.Errorf("parsed lines = %q, want %q", lines, want)
	}
	if want := "\r[ 17%] working\r[ 38%] working\r[100%] working\r"; log.String() != want {
		t.Errorf("job log = %q, want %q", log.String(), want)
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
