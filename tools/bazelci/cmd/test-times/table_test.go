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

// run writes a run's run.json, a leg artifact for each stream, and ci-targets/selection.json in
// the shape the targets job writes it: run_id and run_attempt strings, every test job with at
// least one leg (a job no stream is of gets one empty leg its route did not start), and each
// stream's job started, its leg's labels the targets the stream ran. manifest, where given,
// replaces the manifest's keys it names.
func (f *fixture) run(id int, head string, streams map[string][]result, manifest ...map[string]any) {
	f.t.Helper()
	meta, _ := json.Marshal(map[string]any{"id": id, "event": "workflow_dispatch", "head_sha": head, "path": workflowPath})
	f.write(fmt.Sprintf("%d/run.json", id), string(meta))
	legs := map[string]map[string]any{}
	started := []string{}
	for name, results := range streams {
		var lines []string
		labels := []string{}
		for _, result := range results {
			lines = append(lines, result.line())
			labels = append(labels, result.label)
		}
		f.write(fmt.Sprintf("%d/%s/ordinary/bep.json", id, name), strings.Join(lines, "\n")+"\n")
		job, leg := name[len("bazel-bep-"):strings.LastIndex(name, "-")], name[strings.LastIndex(name, "-")+1:]
		if legs[job] == nil {
			legs[job] = map[string]any{}
			started = append(started, job)
		}
		legs[job][leg] = map[string]any{"labels": labels}
	}
	for _, job := range []string{"test-arm64", "test-x86_64", "test-browser"} {
		if legs[job] == nil {
			legs[job] = map[string]any{"1": map[string]any{"labels": []string{}}}
		}
	}
	selection := map[string]any{"run_id": fmt.Sprint(id), "run_attempt": "1", "complete": true, "started": started, "legs": legs}
	if len(manifest) > 0 {
		for key, value := range manifest[0] {
			selection[key] = value
		}
	}
	data, _ := json.Marshal(selection)
	f.write(fmt.Sprintf("%d/ci-targets/selection.json", id), string(data))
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

// A pack run's leg that kept process samples gives each executed test the 90th percentile of the
// cores it held in the latest pack run that saw it; a test the samples never saw, and a run whose
// legs kept none, give none.
func TestCoresAreTheNinetiethPercentileOfALegsProcessSamples(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:x", seconds: 30}, {label: "//:y", seconds: 10}, {label: "//:cached", seconds: 5, remote: true},
	}})
	f.run(101, candidate, map[string][]result{"bazel-bep-test-arm64-2": {{label: "//:x", seconds: 20}}})
	var lines []string
	for n := 1; n <= 10; n++ {
		lines = append(lines, fmt.Sprintf(`{"t": %d, "groups": {"//:x": [%d.5, 900], "//:cached": [3.0, 50], "bazel": [6.0, 4000]}}`, n, n))
	}
	f.write("100/bazel-bep-test-arm64-1/ordinary/proc-samples.jsonl", strings.Join(lines, "\n")+"\n")
	f.write("101/bazel-bep-test-arm64-2/ordinary/proc-samples.jsonl", `{"t": 1, "groups": {"//:x": [2.25, 900]}}`+"\n")
	got, status, _, stderr := f.table("--pack-runs", "100,101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if row := got.Targets["//:x"]; row.Cores == nil || *row.Cores != 2.25 {
		t.Fatalf("//:x: want cores 2.25, run 101's, not run 100's larger 9.5: %+v", row)
	}
	if row := got.Targets["//:y"]; row.Cores != nil {
		t.Fatalf("//:y, which no sample saw: want no cores: %+v", row)
	}
	if _, ok := got.Targets["//:cached"]; ok {
		t.Fatalf("//:cached ran from the cache: want no row: %+v", got.Targets)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"cores": 2.25`)) || bytes.Count(data, []byte(`"cores"`)) != 1 {
		t.Fatalf("want one cores field, 2.25: %s", data)
	}
	f.write("100/bazel-bep-test-arm64-1/ordinary/proc-samples.jsonl", "{not json\n")
	if _, status, _, stderr := f.table("--pack-runs", "100,101"); status != 1 || !strings.Contains(stderr, "proc-samples.jsonl line 1") {
		t.Fatalf("an unreadable sample line: want a refusal that names it: status %d: %s", status, stderr)
	}
}

// Every shard of a target carries the target's TEST_TARGET, so the sampler counts the shards of
// one leg in one group: a row's cores are that group's over the shards the leg ran.
func TestAShardedTestsCoresAreThatLegsGroupOverItsShards(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:sharded", shard: 1, seconds: 40}, {label: "//:sharded", shard: 2, seconds: 40},
		{label: "//:sharded", shard: 3, seconds: 40}, {label: "//:sharded", shard: 4, seconds: 40},
		{label: "//:whole", seconds: 40},
	}})
	f.write("100/bazel-bep-test-arm64-1/ordinary/proc-samples.jsonl",
		`{"t": 1, "groups": {"//:sharded": [3.6, 900], "//:whole": [0.9, 100]}}`+"\n")
	got, status, _, stderr := f.table("--pack-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if row := got.Targets["//:sharded"]; row.Cores == nil || *row.Cores != 0.9 {
		t.Fatalf("//:sharded: want 3.6 cores over its 4 shards, 0.9: %+v", row)
	}
	if row := got.Targets["//:sharded"]; row.UncachedSeconds != 160 {
		t.Fatalf("//:sharded: want its shards' 160 s summed, which one leg runs: %+v", row)
	}
	if row := got.Targets["//:whole"]; row.Cores == nil || *row.Cores != 0.9 {
		t.Fatalf("//:whole, of one shard: want its group's 0.9: %+v", row)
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

func TestOrdinaryRunsSetTheOrdinaryLimit(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	_, status, _, stderr := f.table("--pack-runs", "100", "--ordinary-runs", "101")
	if status != 1 || !strings.Contains(stderr, "101") {
		t.Fatalf("missing ordinary metadata: status %d: %s", status, stderr)
	}
	f.run(101, candidate, nil)
	f.write("101/jobs.json", `{"jobs":[{"name":"test-arm64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:30:00Z","steps":[{"name":"Run this leg's ordinary bazel test","started_at":"2026-12-10T10:05:00Z","completed_at":"2026-12-10T10:25:00Z"}]}]}`)
	got, status, _, stderr := f.table("--pack-runs", "100", "--ordinary-runs", "101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	l := got.Limits["test-arm64"]
	if l.OrdinaryMinutes == nil || *l.OrdinaryMinutes != 45 || l.SetupMinutes == nil || *l.SetupMinutes != 10 {
		t.Fatalf("limits = %+v", l)
	}
}

// A run can lack one started leg's artifact and hold every other (a cancelled leg, a failed
// upload): only the run's selection says the sample is partial.
func TestRunShortOfAStartedLegIsPartialAndRefused(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}},
		map[string]any{
			"started": []string{"test-arm64", "test-x86_64"},
			"legs": map[string]any{
				"test-arm64":   map[string]any{"1": map[string]any{"labels": []string{"//:x"}}},
				"test-x86_64":  map[string]any{"2": map[string]any{"labels": []string{"//:y"}}},
				"test-browser": map[string]any{"1": map[string]any{"labels": []string{}}},
			},
		})
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "run 100: UNKNOWN: its selection says its route started bazel-bep-test-x86_64-2, and the run holds no such artifact, so its samples would be partial") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

// The producer writes a partition entry for every test job, an empty leg where the route selected
// no test of it, and a named or release dispatch starts one of them: the others owe no artifact.
func TestRunOfOneStartedJobIsReadWithTheOthersUnstarted(t *testing.T) {
	for name, started := range map[string]string{"named test-arm64": "test-arm64", "release": "test-x86_64"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			legs := map[string]any{
				"test-arm64":   map[string]any{"1": map[string]any{"labels": []string{}}},
				"test-x86_64":  map[string]any{"1": map[string]any{"labels": []string{}}},
				"test-browser": map[string]any{"1": map[string]any{"labels": []string{}}},
			}
			legs[started] = map[string]any{"1": map[string]any{"labels": []string{"//:x"}}}
			f.run(100, candidate, map[string][]result{"bazel-bep-" + started + "-1": {{label: "//:x", seconds: 1}}},
				map[string]any{"started": []string{started}, "legs": legs})
			got, status, _, stderr := f.table("--pack-runs", "100")
			if status != 0 {
				t.Fatalf("status %d: %s", status, stderr)
			}
			if _, measured := got.Targets["//:x"]; !measured {
				t.Fatalf("the started job's test is not in the table: %+v", got.Targets)
			}
		})
	}
}

// A started leg with targets owes its ordinary invocation, and one that ran no test its own
// empty-part record; without it the leg says nothing of what it ran.
func TestStartedLegHoldsItsInvocationOrItsEmptyPartRecord(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{
		"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}},
		"bazel-bep-test-arm64-2": {},
	})
	if err := os.RemoveAll(filepath.Join(f.dir, "100", "bazel-bep-test-arm64-2", "ordinary")); err != nil {
		t.Fatal(err)
	}
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "bazel-bep-test-arm64-2 ran no test and holds no empty-part record") {
		t.Fatalf("an empty leg with no record: status %d: %s", status, stderr)
	}
	f.write("100/bazel-bep-test-arm64-2/empty-part", strings.Repeat("0", 64)+"\n")
	if _, status, _, stderr = f.table("--pack-runs", "100"); status != 0 {
		t.Fatalf("with the empty-part record: status %d: %s", status, stderr)
	}
	if err := os.Remove(filepath.Join(f.dir, "100", "bazel-bep-test-arm64-1", "ordinary", "bep.json")); err != nil {
		t.Fatal(err)
	}
	f.write("100/bazel-bep-test-arm64-1/empty-part", strings.Repeat("0", 64)+"\n")
	_, status, _, stderr = f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "bazel-bep-test-arm64-1 ran 1 target(s) and holds no ordinary/bep.json") {
		t.Fatalf("a leg with targets that kept only an empty-part record: status %d: %s", status, stderr)
	}
}

// Every label of a started leg's part has a test result in its ordinary build-event file, read at
// ordinary/bep.json and not through the copy the Go ledger keeps; a label with none is named.
func TestEveryLabelOfAStartedLegHasAResultInItsOrdinaryFile(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}},
		map[string]any{"legs": map[string]any{
			"test-arm64":   map[string]any{"1": map[string]any{"labels": []string{"//:x", "//:y"}}},
			"test-x86_64":  map[string]any{"1": map[string]any{"labels": []string{}}},
			"test-browser": map[string]any{"1": map[string]any{"labels": []string{}}},
		}})
	// The ledger's copy names //:y too; it is no evidence of the leg's ordinary run.
	f.write("100/bazel-bep-test-arm64-1/ordinary/go-test-events/bazel/test-arm64-1/bep.json",
		strings.Join([]string{result{label: "//:x", seconds: 1}.line(), result{label: "//:y", seconds: 1}.line()}, "\n")+"\n")
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 1 || !strings.Contains(stderr, "bazel-bep-test-arm64-1's ordinary/bep.json holds no test result for 1 label(s) of its part: //:y") {
		t.Fatalf("status %d: %s", status, stderr)
	}
	f.write("100/bazel-bep-test-arm64-1/ordinary/bep.json",
		strings.Join([]string{result{label: "@@//:x", seconds: 1}.line(), result{label: "//:y", seconds: 1}.line()}, "\n")+"\n")
	if _, status, _, stderr = f.table("--pack-runs", "100"); status != 0 {
		t.Fatalf("with every label's result, one under the main repository's @@: status %d: %s", status, stderr)
	}
}

// A manifest from before the `started` key cannot say which jobs ran; its jobs that kept an
// artifact are read as the ones that started, and the reader says so.
func TestOlderManifestReadsTheJobsThatKeptAnArtifact(t *testing.T) {
	f := newFixture(t)
	f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}},
		map[string]any{
			"started": nil,
			"legs": map[string]any{
				"test-arm64":   map[string]any{"1": map[string]any{"labels": []string{"//:x"}}},
				"test-browser": map[string]any{"1": map[string]any{"labels": []string{}}},
			},
		})
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 0 || !strings.Contains(stderr, "run 100's selection predates the `started` key") ||
		!strings.Contains(stderr, "test-arm64 started") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

// A pull request's run whose newest gate record decided that it tests nothing started no test job,
// whatever its selection's `started` says: its inventory reads clean and empty, with the line that
// says why; without the gate record the same run owes every leg; the newest attempt's record
// governs (attempt 10 over attempt 9); and a record of another run, of another attempt than its
// artifact, of a decision no gate writes, not JSON, or missing from its artifact is refused, so
// no such record suppresses an owed leg.
func TestRunWhoseGateTestsNothingStartedNoLeg(t *testing.T) {
	write := func(t *testing.T, files map[string]string) string {
		dir := t.TempDir()
		files["ci-targets/selection.json"] = `{"run_id": "100", "complete": true, "started": ["test-arm64", "test-x86_64"], "legs": {` +
			`"test-arm64": {"1": {"labels": ["//:x"]}}, "test-x86_64": {"1": {"labels": []}}}}`
		for name, text := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if text == "" {
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	record := func(decision string) string {
		return `{"run_id": "100", "run_attempt": "1", "decision": "` + decision + `"}`
	}
	attempt := func(n, decision string) string {
		return `{"run_id": "100", "run_attempt": "` + n + `", "decision": "` + decision + `"}`
	}
	for _, decision := range []string{"unapproved", "draft", "held", "stale", "testing-now", "tested-before"} {
		legs, why, err := startedLegs(write(t, map[string]string{"ci-gate-1/gate.json": record(decision)}), "100")
		if err != nil || len(legs) != 0 || !strings.Contains(why, "gate decided "+decision+", so it started no test job") {
			t.Fatalf("%s: legs %v, why %q, err %v", decision, legs, why, err)
		}
	}
	for name, c := range map[string]struct {
		files map[string]string
		legs  int
	}{
		"test":      {map[string]string{"ci-gate-1/gate.json": record("test")}, 2},
		"no record": {map[string]string{}, 2},
		"re-run tested": {map[string]string{"ci-gate-1/gate.json": record("unapproved"),
			"ci-gate-2/gate.json": attempt("2", "test")}, 2},
		"newest held": {map[string]string{"ci-gate-9/gate.json": attempt("9", "test"),
			"ci-gate-10/gate.json": attempt("10", "held")}, 0},
	} {
		legs, _, err := startedLegs(write(t, c.files), "100")
		if err != nil || len(legs) != c.legs {
			t.Fatalf("%s: legs %v, err %v", name, legs, err)
		}
	}
	for gate, want := range map[string]string{
		`{"run_id": "101", "run_attempt": "1", "decision": "held"}`: "is no gate record of run 100",
		// A record of another attempt, or of a decision no gate writes, suppresses no leg.
		`{"run_id": "100", "run_attempt": "2", "decision": "held"}`: "names attempt 2, not the 1 its artifact does",
		`{"run_id": "100", "run_attempt": "1", "decision": "tset"}`: `holds the decision "tset", which no gate writes`,
		`{"run_id": "100", "run_attempt": "1", "decision": ""}`:     `holds the decision "", which no gate writes`,
		`{`: "ci-gate-1/gate.json", "": "ci-gate-1/gate.json"} {
		files := map[string]string{"ci-gate-1/gate.json": gate}
		if gate == "" {
			files = map[string]string{"ci-gate-1/.keep": ""}
		}
		if _, _, err := startedLegs(write(t, files), "100"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("gate %q: err %v, want %q", gate, err, want)
		}
	}
}

func TestRunWithNoCompleteSelectionOfItsOwnIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ manifest, want string }{
		"absent":    {"", "gh run download 100 -p ci-targets -D "},
		"other run": {`{"run_id": "101", "complete": true, "started": ["test-arm64"], "legs": {"test-arm64": {"1": {"labels": ["//:x"]}}}}`, "ci-targets/selection.json names run 101"},
		"incomplete": {`{"run_id": "100", "complete": false, "started": ["test-arm64"], "legs": {"test-arm64": {"1": {"labels": ["//:x"]}}}}`,
			"does not say its selection is complete"},
		"no legs":          {`{"run_id": "100", "complete": true, "started": ["test-arm64"]}`, "holds no legs.<job>.<leg>"},
		"started, no legs": {`{"run_id": "100", "complete": true, "started": ["test-x86_64"], "legs": {"test-arm64": {"1": {"labels": ["//:x"]}}}}`, "says its route started test-x86_64, for which it holds no leg"},
		// The three cases leg_selection.py refuses and this reader once read differently.
		"no labels key": {`{"run_id": "100", "complete": true, "started": ["test-arm64"], "legs": {"test-arm64": {"1": {}}}}`, "leg 1 of test-arm64 holds no labels"},
		"a job with no leg": {`{"run_id": "100", "complete": true, "started": ["test-arm64"], "legs": {"test-arm64": {"1": {"labels": ["//:x"]}}, "test-browser": {}}}`,
			"holds no legs.<job>.<leg>"},
		"an unowed artifact": {`{"run_id": "100", "complete": true, "started": ["test-x86_64"], "legs": {"test-x86_64": {"1": {"labels": ["//:x"]}}, "test-arm64": {"1": {"labels": []}}}}`,
			"bazel-bep-test-arm64-1 is no leg the run's selection says its route started: the manifest and the evidence disagree"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.run(100, candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
			if err := os.Remove(filepath.Join(f.dir, "100", "ci-targets", "selection.json")); err != nil {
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
