package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const candidate = "2222222222222222222222222222222222222222"

type result struct {
	label          string
	shard, attempt int
	seconds        float64
	cached, remote bool
}

func (r result) line() string {
	if r.shard == 0 {
		r.shard = 1
	}
	if r.attempt == 0 {
		r.attempt = 1
	}
	event := map[string]any{
		"id":         map[string]any{"testResult": map[string]any{"label": r.label, "run": 1, "shard": r.shard, "attempt": r.attempt}},
		"testResult": map[string]any{"status": "PASSED", "testAttemptDuration": fmt.Sprintf("%gs", r.seconds), "cachedLocally": r.cached, "executionInfo": map[string]any{"cachedRemotely": r.remote}},
	}
	data, _ := json.Marshal(event)
	return string(data)
}

type fixture struct {
	t   *testing.T
	dir string
}

func newFixture(t *testing.T) *fixture { return &fixture{t: t, dir: t.TempDir()} }
func (f *fixture) write(path, value string) {
	f.t.Helper()
	path = filepath.Join(f.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// run writes a run's run.json, a leg artifact for each stream, and ci-targets/selection.json
// naming exactly those legs, as the targets job writes it; selection, where given, replaces the
// manifest's legs.<job>.<leg>.
func (f *fixture) run(id int, head string, streams map[string][]result, selection ...map[string]map[string]any) {
	f.t.Helper()
	meta, _ := json.Marshal(map[string]any{"id": id, "event": "workflow_dispatch", "head_sha": head, "path": workflowPath})
	f.write(fmt.Sprintf("%d/run.json", id), string(meta))
	legs := map[string]map[string]any{}
	for name, results := range streams {
		var lines []string
		for _, result := range results {
			lines = append(lines, result.line())
		}
		f.write(fmt.Sprintf("%d/%s/ordinary/bep.json", id, name), strings.Join(lines, "\n")+"\n")
		job, leg := name[len("bazel-bep-"):strings.LastIndex(name, "-")], name[strings.LastIndex(name, "-")+1:]
		if legs[job] == nil {
			legs[job] = map[string]any{}
		}
		legs[job][leg] = map[string]any{"labels": []string{}}
	}
	if len(selection) > 0 {
		legs = selection[0]
	}
	manifest, _ := json.Marshal(map[string]any{"run_id": id, "run_attempt": 1, "complete": true, "legs": legs})
	f.write(fmt.Sprintf("%d/ci-targets/selection.json", id), string(manifest))
}
func (f *fixture) table(args ...string) (*table, int, string, string) {
	f.t.Helper()
	out := filepath.Join(f.dir, "table.json")
	var stdout, stderr bytes.Buffer
	status := run(append([]string{"table", "--artifacts", f.dir, "--out", out}, args...), &stdout, &stderr)
	if status != 0 {
		return nil, status, stdout.String(), stderr.String()
	}
	data, err := os.ReadFile(out)
	if err != nil {
		f.t.Fatal(err)
	}
	var got table
	if err := json.Unmarshal(data, &got); err != nil {
		f.t.Fatal(err)
	}
	return &got, status, stdout.String(), stderr.String()
}

func TestTableWritesBiomeJSON(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:z", seconds: 2},
		{label: "//:a", seconds: 0.3},
	}})
	f.run(101, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:a", seconds: 0.2}}})
	_, status, _, stderr := f.table("--pack-runs", "100,101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "head": "2222222222222222222222222222222222222222",
  "runs": {
    "pack": ["100", "101"],
    "ordinary": [],
    "pair": []
  },
  "targets": {
    "//:a": {
      "uncached_seconds": 0.3,
      "uncached_runs": ["100", "101"]
    },
    "//:z": {
      "uncached_seconds": 2,
      "uncached_runs": ["100"]
    }
  },
  "limits": {
    "test-arm64": {
      "ordinary_minutes": null,
      "pair_minutes": null,
      "setup_minutes": null
    },
    "test-browser": {
      "ordinary_minutes": null,
      "pair_minutes": null,
      "setup_minutes": null
    },
    "test-x86_64": {
      "ordinary_minutes": null,
      "pair_minutes": null,
      "setup_minutes": null
    }
  }
}
`
	if string(data) != want {
		t.Fatalf("table output:\n%s\nwant:\n%s", data, want)
	}
}

func TestTableWritesLongRunArraysOnSeparateLines(t *testing.T) {
	f := newFixture(t)
	ids := []int{12345678901, 12345678902, 12345678903, 12345678904, 12345678905, 12345678906, 12345678907}
	for _, id := range ids {
		f.run(id, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:a", seconds: 1}}})
	}
	_, status, _, stderr := f.table("--pack-runs", "12345678901,12345678902,12345678903,12345678904,12345678905,12345678906,12345678907")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `    "pack": [
      "12345678901",
      "12345678902",
      "12345678903",
      "12345678904",
      "12345678905",
      "12345678906",
      "12345678907"
    ],`
	if !strings.Contains(string(data), want) {
		t.Fatalf("long run array was not wrapped:\n%s", data)
	}
}

func TestMeasuredNewTargetNeedsNoHistoricalOwner(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//new:target_test", seconds: 17.4}}})
	got, status, _, stderr := f.table("--pack-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if got.Head != candidate || len(got.Targets) != 1 || got.Targets["//new:target_test"].UncachedSeconds != 17.4 {
		t.Fatalf("table = %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, obsolete := range []string{"\"slow\"", "\"owners\"", "\"pr_p90_s\"", "\"placement\""} {
		if bytes.Contains(data, []byte(obsolete)) {
			t.Errorf("table still has %s: %s", obsolete, data)
		}
	}
}

func TestPackTimesSumAttemptsAndShardsAndTakeLargestRun(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:x", shard: 1, attempt: 1, seconds: 20},
		{label: "//:x", shard: 1, attempt: 2, seconds: 10},
		{label: "//:x", shard: 2, seconds: 25},
		{label: "//:x", shard: 3, seconds: 99, cached: true},
	}})
	f.run(101, candidate, map[string][]result{"bazel-bep-test-arm64-2": {{label: "//:x", seconds: 40}}})
	got, status, _, stderr := f.table("--pack-runs", "100,101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if row := got.Targets["//:x"]; row.UncachedSeconds != 55 || strings.Join(row.UncachedRuns, ",") != "100,101" {
		t.Fatalf("row = %+v", row)
	}
}

func TestUnmeasuredTargetsAreOmittedAndReported(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:measured", seconds: 3}, {label: "//:cached", seconds: 12, remote: true},
	}})
	f.write("population.txt", "//:measured\n//:cached\n//:not_reached\n")
	got, status, _, stderr := f.table("--pack-runs", "100", "--population", filepath.Join(f.dir, "population.txt"))
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if len(got.Targets) != 1 || got.Targets["//:measured"] == nil {
		t.Fatalf("rows = %+v", got.Targets)
	}
	for _, label := range []string{"//:cached", "//:not_reached"} {
		if !strings.Contains(stderr, label) {
			t.Errorf("warning lacks %s: %s", label, stderr)
		}
	}
}

func TestDifferentPackHeadsAreRefused(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	f.run(101, strings.Repeat("3", 40), map[string][]result{"bazel-bep-test-x86_64-1": {{label: "//:y", seconds: 1}}})
	_, status, _, stderr := f.table("--pack-runs", "100,101")
	if status != 1 || !strings.Contains(stderr, "one candidate head") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestNoExecutedResultsIsNotAValidMeasurement(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:cached", seconds: 1, cached: true}}})
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "executed no tests") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestPopulationMustNotExcludeMeasuredTests(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	f.write("population.txt", "//:other\n")
	_, status, _, stderr := f.table("--pack-runs", "100", "--population", filepath.Join(f.dir, "population.txt"))
	if status != 1 || !strings.Contains(stderr, "//:x") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestPackRunMayAlsoBoundPairAndOrdinaryLimits(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	f.write("100/jobs.json", `{"jobs":[{"name":"test-arm64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:30:00Z","steps":[{"name":"Run this leg's ordinary bazel test","started_at":"2026-12-10T10:05:00Z","completed_at":"2026-12-10T10:25:00Z"}]}]}`)
	got, status, _, stderr := f.table("--pack-runs", "100", "--pair-runs", "100", "--ordinary-runs", "101")
	if status != 1 || !strings.Contains(stderr, "101") {
		t.Fatalf("missing ordinary metadata: status %d: %s", status, stderr)
	}
	got, status, _, stderr = f.table("--pack-runs", "100", "--pair-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	l := got.Limits["test-arm64"]
	if l.PairMinutes == nil || *l.PairMinutes != 45 || l.OrdinaryMinutes != nil {
		t.Fatalf("limits = %+v", l)
	}
}

// A failed upload fails no test-arm64 or test-x86_64 leg, so a run can lack one leg's artifact and
// hold every other: only the run's selection says the sample is partial, and the table refuses it.
func TestRunShortOfASelectedLegIsPartialAndRefused(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}},
		map[string]map[string]any{"test-arm64": {"1": map[string]any{}}, "test-x86_64": {"2": map[string]any{}}})
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "run 100: UNKNOWN: its selection names bazel-bep-test-x86_64-2, and the run holds no such artifact, so its samples would be partial") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestRunWithNoCompleteSelectionOfItsOwnIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ manifest, want string }{
		"absent":     {"", "so which legs the run has is unknown"},
		"other run":  {`{"run_id": 101, "complete": true, "legs": {}}`, "ci-targets/selection.json names run 101"},
		"incomplete": {`{"run_id": 100, "complete": false, "legs": {}}`, "does not say its selection is complete"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
			path := filepath.Join(f.dir, "100", "ci-targets", "selection.json")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if c.manifest != "" {
				f.write("100/ci-targets/selection.json", c.manifest)
			}
			_, status, _, stderr := f.table("--pack-runs", "100")
			if status != 1 || !strings.Contains(stderr, "run 100: UNKNOWN: ") || !strings.Contains(stderr, c.want) {
				t.Fatalf("status %d: %s", status, stderr)
			}
		})
	}
}

func TestUsageRejectsObsoletePlacementFlags(t *testing.T) {
	for _, flag := range []string{"--replaces", "--pr-runs", "--lint-pr-runs", "--base-plan"} {
		var stdout, stderr bytes.Buffer
		status := run([]string{"table", flag, "x"}, &stdout, &stderr)
		if status != 2 {
			t.Errorf("%s: status %d, want 2: %s", flag, status, stderr.String())
		}
	}
}
