package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const candidate = "2222222222222222222222222222222222222222"

// commandStart is when each fixture stream's Bazel command started.
var commandStart = time.Date(2026, 12, 15, 17, 0, 0, 0, time.UTC)

type result struct {
	label          string
	shard, attempt int
	seconds        float64
	// lead is the attempt's start, in seconds after commandStart.
	lead           float64
	cached, remote bool
	// tags, where set, are the label's tags in a TargetConfigured before the attempt.
	tags []string
	// status is the attempt's status, PASSED where empty; summary is the label's overall status in
	// the stream's TestSummary, PASSED where empty and no summary where "none".
	status, summary string
}

func (r result) line() string {
	if r.shard == 0 {
		r.shard = 1
	}
	if r.attempt == 0 {
		r.attempt = 1
	}
	start := commandStart.Add(time.Duration(r.lead * float64(time.Second)))
	event := map[string]any{
		"id": map[string]any{"testResult": map[string]any{"label": r.label, "run": 1, "shard": r.shard, "attempt": r.attempt}},
		"testResult": map[string]any{
			"status": cmp.Or(r.status, "PASSED"), "testAttemptStart": start.Format(time.RFC3339Nano), "testAttemptDuration": fmt.Sprintf("%gs", r.seconds),
			"cachedLocally": r.cached, "executionInfo": map[string]any{"cachedRemotely": r.remote},
		},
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

// runJSON writes a run's API object, concluded success.
func (f *fixture) runJSON(id int, event, head string) {
	f.t.Helper()
	f.runJSONConcluded(id, event, head, "success")
}

// runJSONConcluded writes a run's API object with its conclusion.
func (f *fixture) runJSONConcluded(id int, event, head, conclusion string) {
	f.t.Helper()
	meta, _ := json.Marshal(map[string]any{"id": id, "event": event, "head_sha": head, "path": workflowPath, "conclusion": conclusion})
	f.write(fmt.Sprintf("%d/run.json", id), string(meta))
}

// stream writes one leg's build-event file of a run; where started is true, it opens with a
// BuildStarted at commandStart.
func (f *fixture) stream(id int, name string, started bool, results []result) {
	f.t.Helper()
	var lines []string
	if started {
		event, _ := json.Marshal(map[string]any{
			"id":      map[string]any{"started": map[string]any{}},
			"started": map[string]any{"uuid": name, "command": "test", "startTime": commandStart.Format(time.RFC3339Nano)},
		})
		lines = append(lines, string(event))
	}
	configured := map[string]bool{}
	for _, result := range results {
		if result.tags != nil && !configured[result.label] {
			configured[result.label] = true
			event, _ := json.Marshal(map[string]any{
				"id":         map[string]any{"targetConfigured": map[string]any{"label": result.label}},
				"configured": map[string]any{"targetKind": "go_test rule", "testSize": "MEDIUM", "tag": result.tags},
			})
			lines = append(lines, string(event))
		}
		lines = append(lines, result.line())
	}
	// Each label's TestSummary, after its attempts, as Bazel writes it.
	summarized := map[string]bool{}
	for _, result := range results {
		if summarized[result.label] || result.summary == "none" {
			continue
		}
		summarized[result.label] = true
		event, _ := json.Marshal(map[string]any{
			"id":          map[string]any{"testSummary": map[string]any{"label": result.label}},
			"testSummary": map[string]any{"overallStatus": cmp.Or(result.summary, "PASSED")},
		})
		lines = append(lines, string(event))
	}
	f.write(fmt.Sprintf("%d/%s/ordinary/bep.json", id, name), strings.Join(lines, "\n")+"\n")
}

// run writes a train dispatch of the candidate whose streams each start at commandStart.
func (f *fixture) run(id int, streams map[string][]result) {
	f.t.Helper()
	f.runJSON(id, "workflow_dispatch", candidate)
	for name, results := range streams {
		f.stream(id, name, true, results)
	}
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

// rowOf returns the table's row of a label, failing the test where it has none.
func rowOf(t *testing.T, got *table, label string) *row {
	t.Helper()
	r := got.Targets[label]
	if r == nil {
		t.Fatalf("no row of %s in %+v", label, got.Targets)
	}
	return r
}

// leadOf prints a row's lead, or none.
func leadOf(r *row) string {
	if r.LeadSeconds == nil {
		return "none"
	}
	return fmt.Sprint(*r.LeadSeconds)
}

// Each row keeps its samples, oldest first, so a later write can add its own to them; a sample from
// a stream with no BuildStarted has no lead.
func TestTableKeepsEachRowsSamples(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:a", seconds: 0.3, lead: 12}}})
	f.stream(100, "bazel-bep-test-arm64-2", false, []result{{label: "//:z", seconds: 2}})
	f.run(101, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:a", seconds: 0.5, lead: 14}}})
	got, status, _, stderr := f.table("--group-runs", "101,100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:a"); r.UncachedSeconds != 0.4 || leadOf(r) != "13" || samplesOf(r) != "100:0.3:12 101:0.5:14" {
		t.Errorf("a row = %+v, samples %s", r, samplesOf(r))
	}
	if r := rowOf(t, got, "//:z"); r.UncachedSeconds != 2 || r.LeadSeconds != nil || samplesOf(r) != "100:2:none" {
		t.Errorf("z row = %+v, samples %s", r, samplesOf(r))
	}
	if strings.Join(got.Runs.Group, ",") != "101,100" {
		t.Errorf("runs = %+v, want the group runs as given", got.Runs)
	}
}

// samplesOf prints a row's samples as run:seconds:lead.
func samplesOf(r *row) string {
	var out []string
	for _, s := range r.Samples {
		lead := "none"
		if s.Lead != nil {
			lead = fmt.Sprint(*s.Lead)
		}
		out = append(out, fmt.Sprintf("%s:%g:%s", s.Run, s.Seconds, lead))
	}
	return strings.Join(out, " ")
}

func TestMeasuredNewTargetNeedsNoHistoricalOwner(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//new:target_test", seconds: 17.4}}})
	got, status, _, stderr := f.table("--group-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if len(got.Targets) != 1 || rowOf(t, got, "//new:target_test").UncachedSeconds != 17.4 {
		t.Fatalf("table = %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, obsolete := range []string{"\"slow\"", "\"owners\"", "\"pr_p90_s\"", "\"placement\"", "\"head\"", "\"supplemental_heads\"", "\"pack\""} {
		if bytes.Contains(data, []byte(obsolete)) {
			t.Errorf("table still has %s: %s", obsolete, data)
		}
	}
}

// A run's sample sums its executed attempts over shards and takes the stream with the largest
// sum; its lead is that stream's earliest executed attempt after the stream's BuildStarted.
func TestGroupSampleSumsAttemptsAndShardsOfItsLargestStream(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{
		"bazel-bep-test-arm64-1": {
			{label: "//:x", shard: 1, attempt: 1, seconds: 20, lead: 30},
			{label: "//:x", shard: 1, attempt: 2, seconds: 10, lead: 60},
			{label: "//:x", shard: 2, seconds: 25, lead: 35},
			{label: "//:x", shard: 3, seconds: 99, lead: 5, cached: true},
		},
		"bazel-bep-test-arm64-2": {{label: "//:x", seconds: 40, lead: 1}},
	})
	got, status, _, stderr := f.table("--group-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	r := rowOf(t, got, "//:x")
	if r.UncachedSeconds != 55 || r.LeadSeconds == nil || *r.LeadSeconds != 30 || strings.Join(r.UncachedRuns, ",") != "100" {
		t.Fatalf("row = %+v, lead %s; want 55 s from the first stream, with its earliest executed attempt 30 s after its start", r, leadOf(r))
	}
}

func TestRowIsTheMedianOfItsGroupRuns(t *testing.T) {
	f := newFixture(t)
	odd := []float64{10, 11, 14}
	even := []float64{10, 11, 13.04, 15}
	for i := range even {
		results := []result{{label: "//:even", seconds: even[i]}}
		if i < len(odd) {
			results = append(results, result{label: "//:odd", seconds: odd[i]})
		}
		f.run(100+i, map[string][]result{"bazel-bep-test-arm64-1": results})
	}
	got, status, _, stderr := f.table("--group-runs", "100,101,102,103")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:odd"); r.UncachedSeconds != 11 || strings.Join(r.UncachedRuns, ",") != "100,101,102" {
		t.Errorf("odd row = %+v, want the middle sample, 11 s", r)
	}
	// The mean of the middle two, 12.02, rounded to 0.1.
	if r := rowOf(t, got, "//:even"); r.UncachedSeconds != 12 || strings.Join(r.UncachedRuns, ",") != "100,101,102,103" {
		t.Errorf("even row = %+v, want the mean of the middle two, 12 s", r)
	}
	if strings.Contains(stderr, "left out") {
		t.Errorf("a sample within 1.5x of the median was left out: %s", stderr)
	}
}

func TestSampleMoreThanOneAndAHalfTimesOffTheMedianIsNamedAndLeftOut(t *testing.T) {
	f := newFixture(t)
	api := []float64{880, 900, 920, 1450, 2005}
	low := []float64{100, 95, 105, 40}
	for i := range api {
		results := []result{{label: "//:api", seconds: api[i]}}
		if i < len(low) {
			results = append(results, result{label: "//:low", seconds: low[i]})
		}
		f.run(100+i, map[string][]result{"bazel-bep-test-arm64-1": results})
	}
	got, status, _, stderr := f.table("--group-runs", "100,101,102,103,104")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:api"); r.UncachedSeconds != 900 || strings.Join(r.UncachedRuns, ",") != "100,101,102" {
		t.Errorf("api row = %+v, want the median of 880, 900 and 920 s", r)
	}
	if r := rowOf(t, got, "//:low"); r.UncachedSeconds != 100 || strings.Join(r.UncachedRuns, ",") != "100,101,102" {
		t.Errorf("low row = %+v, want the median of 100, 95 and 105 s", r)
	}
	for _, line := range []string{
		"test-times: //:api: run 103 measured 1450.0 s, more than 1.5x off the median 920.0 s; left out\n",
		"test-times: //:api: run 104 measured 2005.0 s, more than 1.5x off the median 920.0 s; left out\n",
		"test-times: //:low: run 103 measured 40.0 s, more than 1.5x off the median 97.5 s; left out\n",
	} {
		if !strings.Contains(stderr, line) {
			t.Errorf("stderr lacks %q:\n%s", line, stderr)
		}
	}
	if n := strings.Count(stderr, "left out"); n != 3 {
		t.Errorf("%d samples named as left out, want 3:\n%s", n, stderr)
	}
}

// Two samples 4 times apart are each more than 1.5 times off their mean; no run is the slow one.
func TestSamplesAllFarFromTheirMedianAreAllKept(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:split", seconds: 100}}})
	f.run(101, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:split", seconds: 400}}})
	got, status, _, stderr := f.table("--group-runs", "100,101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:split"); r.UncachedSeconds != 250 || strings.Join(r.UncachedRuns, ",") != "100,101" {
		t.Errorf("split row = %+v, want the median of both runs", r)
	}
	if line := "test-times: //:split: no run within 1.5x of the median 250.0 s; all 2 kept\n"; strings.Count(stderr, line) != 1 || strings.Contains(stderr, "left out") {
		t.Errorf("stderr lacks one %q, or names a run as left out:\n%s", line, stderr)
	}
}

func TestLeadIsTheMedianOfItsKeptRunsLeads(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 10, lead: 30}, {label: "//:early", seconds: 1, lead: -5}}})
	f.run(101, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 10, lead: 50.04}}})
	f.run(102, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 10, lead: 200}}})
	// Left out: its time is 4 times the median.
	f.run(103, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 40, lead: 5}}})
	// Kept, with no lead: its stream has no BuildStarted.
	f.runJSON(104, "workflow_dispatch", candidate)
	f.stream(104, "bazel-bep-test-arm64-1", false, []result{{label: "//:x", seconds: 10, lead: 7}, {label: "//:unstarted", seconds: 3, lead: 7}})
	got, status, _, stderr := f.table("--group-runs", "100,101,102,103,104")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	// The median of 30, 50.04 and 200, rounded to 0.1.
	if r := rowOf(t, got, "//:x"); r.LeadSeconds == nil || *r.LeadSeconds != 50 || strings.Join(r.UncachedRuns, ",") != "100,101,102,104" {
		t.Errorf("x row = %+v, lead %s; want lead 50 s from the kept runs with a BuildStarted", r, leadOf(r))
	}
	if r := rowOf(t, got, "//:early"); r.LeadSeconds == nil || *r.LeadSeconds != 0 {
		t.Errorf("early row = %+v, lead %s; want a start before BuildStarted floored at 0", r, leadOf(r))
	}
	if r := rowOf(t, got, "//:unstarted"); r.LeadSeconds != nil {
		t.Errorf("unstarted row has lead %s; its stream has no BuildStarted", leadOf(r))
	}
}

// Bazel runs an exclusive test after every other test and all build work have ended, so its
// attempt start is its place in that serial phase, not a build lead. CI's legs run tests locally,
// so exclusive-if-local is exclusive there.
func TestExclusiveTestHasNoLead(t *testing.T) {
	f := newFixture(t)
	for i, lead := range []float64{877, 504, 610} {
		f.run(100+i, map[string][]result{"bazel-bep-test-x86_64-1": {
			{label: "//:serial", seconds: 60, lead: lead, tags: []string{"deadline:600", "exclusive", "external"}},
			{label: "//:serial_local", seconds: 30, lead: lead + 60, tags: []string{"exclusive-if-local", "external"}},
			{label: "//:parallel", seconds: 60, lead: 40, tags: []string{"external", "no-sandbox"}},
		}})
	}
	got, status, _, stderr := f.table("--group-runs", "100,101,102")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:serial"); r.LeadSeconds != nil || r.UncachedSeconds != 60 {
		t.Errorf("serial row = %+v, lead %s; want 60 s and no lead", r, leadOf(r))
	}
	if r := rowOf(t, got, "//:serial_local"); r.LeadSeconds != nil || r.UncachedSeconds != 30 {
		t.Errorf("serial_local row = %+v, lead %s; want 30 s and no lead", r, leadOf(r))
	}
	if r := rowOf(t, got, "//:parallel"); r.LeadSeconds == nil || *r.LeadSeconds != 40 {
		t.Errorf("parallel row = %+v, lead %s; want lead 40 s", r, leadOf(r))
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), `"lead_seconds"`); n != 1 {
		t.Errorf("%d rows with lead_seconds, want only //:parallel's:\n%s", n, data)
	}
}

// A write over new runs adds their samples to each earlier row they measure, and keeps each
// earlier row they do not measure with its own runs and samples: the cache answered that test in
// every new run, so it has not changed since it was measured.
func TestRewriteAddsToMeasuredRowsAndKeepsTheRest(t *testing.T) {
	f := newFixture(t)
	f.runJSON(100, "workflow_dispatch", candidate)
	f.stream(100, "bazel-bep-test-arm64-1", true, []result{{label: "//:a", seconds: 10}, {label: "//:b", seconds: 20, lead: 5}})
	f.runJSON(101, "merge_group", strings.Repeat("3", 40))
	f.stream(101, "bazel-bep-test-arm64-1", true, []result{{label: "//:a", seconds: 12, lead: 4}, {label: "//:b", seconds: 99, remote: true}})
	if _, status, _, stderr := f.table("--fresh-runs", "100"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	got, status, _, stderr := f.table("--group-runs", "101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:a"); r.UncachedSeconds != 11 || leadOf(r) != "4" || strings.Join(r.UncachedRuns, ",") != "100,101" || samplesOf(r) != "100:10:none 101:12:4" {
		t.Errorf("a row = %+v, lead %s, samples %s; want the median of run 100's 10 s and run 101's 12 s", r, leadOf(r), samplesOf(r))
	}
	if r := rowOf(t, got, "//:b"); r.UncachedSeconds != 20 || r.LeadSeconds != nil || strings.Join(r.UncachedRuns, ",") != "100" || samplesOf(r) != "100:20:none" {
		t.Errorf("b row = %+v, lead %s; want run 100's row as it was", r, leadOf(r))
	}
	if !strings.Contains(stderr, "test-times: 1 earlier rows the runs did not measure are kept as they were\n") ||
		strings.Contains(stderr, "no executed measurement") {
		t.Errorf("stderr = %s", stderr)
	}
	f.write("population.txt", "//:a\n")
	got, status, _, stderr = f.table("--group-runs", "101", "--population", filepath.Join(f.dir, "population.txt"))
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if got.Targets["//:b"] != nil || !strings.Contains(stderr, "1 earlier rows are dropped, as the population does not hold their tests: //:b") {
		t.Errorf("rows = %+v, stderr = %s; want //:b dropped and named", got.Targets, stderr)
	}
	// Run 101 read again replaces its own earlier sample rather than adding a second.
	if r := rowOf(t, got, "//:a"); samplesOf(r) != "100:10:none 101:12:4" {
		t.Errorf("a samples after reading run 101 again = %s", samplesOf(r))
	}
}

// A row keeps its 5 most recent samples: a sample from a test's sixth most recent run no longer
// sets it.
func TestRowKeepsItsFiveMostRecentSamples(t *testing.T) {
	f := newFixture(t)
	for i, seconds := range []float64{100, 10, 10, 10, 10, 10} {
		f.groupRun(100+i, result{label: "//:x", seconds: seconds})
		if _, status, _, stderr := f.table("--group-runs", fmt.Sprint(100+i)); status != 0 {
			t.Fatalf("run %d: status %d: %s", 100+i, status, stderr)
		}
	}
	got, status, _, stderr := f.table("--group-runs", "105")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); samplesOf(r) != "101:10:0 102:10:0 103:10:0 104:10:0 105:10:0" || strings.Join(r.UncachedRuns, ",") != "101,102,103,104,105" {
		t.Errorf("x row = %+v, samples %s; want runs 101-105 alone", r, samplesOf(r))
	}
}

// A row keeps its 5 newest samples by run, whatever order the runs were read in: an older run read
// late over a row of 5 newer samples leaves the row as it was, one read among them enters it, and
// one read again replaces its own sample rather than adding a second.
func TestRowKeepsItsNewestSamplesWhateverOrderRunsAreRead(t *testing.T) {
	f := newFixture(t)
	for i := range 5 {
		f.groupRun(110+i, result{label: "//:x", seconds: 10})
		if _, status, _, stderr := f.table("--group-runs", fmt.Sprint(110+i)); status != 0 {
			t.Fatalf("run %d: status %d: %s", 110+i, status, stderr)
		}
	}
	f.groupRun(100, result{label: "//:x", seconds: 900})
	got, status, _, stderr := f.table("--group-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); r.UncachedSeconds != 10 || samplesOf(r) != "110:10:0 111:10:0 112:10:0 113:10:0 114:10:0" {
		t.Errorf("x row after old run 100 = %+v, samples %s; want runs 110-114 as they were", r, samplesOf(r))
	}
	f.groupRun(112, result{label: "//:x", seconds: 11})
	f.groupRun(115, result{label: "//:x", seconds: 12})
	if got, status, _, stderr = f.table("--group-runs", "112,115"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); samplesOf(r) != "111:10:0 112:11:0 113:10:0 114:10:0 115:12:0" {
		t.Errorf("x samples after runs 112 again and 115 = %s; want 110 out, 112 replaced and 115 in", samplesOf(r))
	}
}

// A scheduled run that did not conclude success gives a sample only for a target whose own result
// passed there: a failed target's time is its failure's, a cancelled one (no summary) is cut short,
// and a flaky one passed on its retry. A run that concluded success counts every executed target.
func TestRunThatDidNotSucceedCountsOnlyTargetsThatPassed(t *testing.T) {
	f := newFixture(t)
	f.runJSONConcluded(100, "schedule", candidate, "failure")
	f.stream(100, "bazel-bep-test-browser-1", true, []result{
		{label: "//:passed", seconds: 40},
		{label: "//:failed", seconds: 3600, status: "TIMEOUT", summary: "TIMEOUT"},
		{label: "//:cancelled", seconds: 12, summary: "none"},
		{label: "//:flaky", seconds: 5, status: "FAILED", summary: "FLAKY"},
		{label: "//:flaky", attempt: 2, seconds: 6, summary: "FLAKY"},
	})
	got, status, _, stderr := f.table("--group-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:passed"); r.UncachedSeconds != 40 {
		t.Errorf("passed row = %+v", r)
	}
	if r := rowOf(t, got, "//:flaky"); r.UncachedSeconds != 11 {
		t.Errorf("flaky row = %+v, want both attempts' 11 s", r)
	}
	for _, label := range []string{"//:failed", "//:cancelled"} {
		if r := got.Targets[label]; r != nil {
			t.Errorf("%s row = %+v; a target that did not pass in a run that failed gives no sample", label, r)
		}
	}
	f.runJSON(101, "schedule", candidate)
	f.stream(101, "bazel-bep-test-browser-1", true, []result{{label: "//:cancelled", seconds: 12, summary: "none"}})
	if got, status, _, stderr = f.table("--group-runs", "101"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:cancelled"); r.UncachedSeconds != 12 {
		t.Errorf("cancelled row after a run that succeeded = %+v, want its 12 s", r)
	}
}

// A scheduled run of main is a group run, and its legs bound the pair limits.
func TestScheduledRunIsAGroupAndPairRun(t *testing.T) {
	f := newFixture(t)
	f.runJSON(100, "schedule", candidate)
	f.stream(100, "bazel-bep-test-arm64-1", true, []result{{label: "//:x", seconds: 4}})
	f.write("100/jobs.json", `{"jobs":[{"name":"test-arm64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:30:00Z","steps":[]}]}`)
	got, status, _, stderr := f.table("--group-runs", "100", "--pair-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); r.UncachedSeconds != 4 {
		t.Errorf("row = %+v", r)
	}
	if l := got.Limits["test-arm64"]; l.PairMinutes == nil || *l.PairMinutes != 45 || strings.Join(l.PairRuns, ",") != "100" {
		t.Errorf("limits = %+v", l)
	}
	f.runJSON(101, "schedule", candidate)
	if _, status, _, stderr := f.table("--group-runs", "100", "--ordinary-runs", "101"); status != 1 || !strings.Contains(stderr, "run 101: a schedule run, where this list takes workflow_dispatch runs") {
		t.Errorf("a scheduled run as an ordinary run: status %d: %s", status, stderr)
	}
}

// A family the runs do not bound keeps its earlier limits and their runs.
func TestRewriteKeepsEarlierLimitsTheRunsDoNotBound(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	f.write("100/jobs.json", `{"jobs":[{"name":"test-arm64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:30:00Z","steps":[{"name":"Run this leg's ordinary bazel test","started_at":"2026-12-10T10:05:00Z","completed_at":"2026-12-10T10:25:00Z"}]}]}`)
	if _, status, _, stderr := f.table("--fresh-runs", "100", "--pair-runs", "100"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	f.groupRun(101, result{label: "//:x", seconds: 2})
	got, status, _, stderr := f.table("--group-runs", "101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if l := got.Limits["test-arm64"]; l.PairMinutes == nil || *l.PairMinutes != 45 || strings.Join(l.PairRuns, ",") != "100" {
		t.Errorf("limits = %+v, want the earlier pair limit and its run", l)
	}
}

// A pair leg cancelled or timed out at the pair limit bounds it as a successful leg would, so the
// limit rises; a leg cancelled before it does not count, and an ordinary limit counts only
// successful legs.
func TestPairLegCutAtItsLimitRaisesIt(t *testing.T) {
	f := newFixture(t)
	f.runJSON(100, "schedule", candidate)
	f.write("100/jobs.json", `{"jobs":[{"name":"test-x86_64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:20:00Z","steps":[]}]}`)
	f.groupRun(99, result{label: "//:x", seconds: 1})
	if _, status, _, stderr := f.table("--group-runs", "99", "--pair-runs", "100"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if l := mustTable(t, f).Limits["test-x86_64"]; l.PairMinutes == nil || *l.PairMinutes != 30 {
		t.Fatalf("x86_64 limits = %+v, want 30 minutes", l)
	}
	// Run 101 is cut at 30 minutes on leg 1, and cancelled at 10 on leg 2, before its limit.
	f.runJSON(101, "schedule", candidate)
	f.write("101/jobs.json", `{"jobs":[`+
		`{"name":"test-x86_64 (1)","conclusion":"cancelled","started_at":"2026-12-11T10:00:00Z","completed_at":"2026-12-11T10:29:30Z","steps":[]},`+
		`{"name":"test-x86_64 (2)","conclusion":"cancelled","started_at":"2026-12-11T10:00:00Z","completed_at":"2026-12-11T10:10:00Z","steps":[]},`+
		`{"name":"test-x86_64 (3)","conclusion":"success","started_at":"2026-12-11T10:00:00Z","completed_at":"2026-12-11T10:05:00Z","steps":[]}]}`)
	got, status, _, stderr := f.table("--pair-runs", "101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if l := got.Limits["test-x86_64"]; l.PairMinutes == nil || *l.PairMinutes != 45 || strings.Join(l.PairRuns, ",") != "101" {
		t.Errorf("x86_64 limits = %+v, want 45 minutes, 1.5 times the cut leg's 29.5", l)
	}
	if !strings.Contains(stderr, "run 101: test-x86_64 (1) was cancelled after 1770 s, at its 30-minute limit") || strings.Contains(stderr, "test-x86_64 (2)") {
		t.Errorf("stderr = %s", stderr)
	}
	// The same cut leg sets no ordinary limit.
	f.runJSON(102, "workflow_dispatch", candidate)
	f.write("102/jobs.json", `{"jobs":[{"name":"test-x86_64 (1)","conclusion":"cancelled","started_at":"2026-12-11T10:00:00Z","completed_at":"2026-12-11T11:00:00Z","steps":[]}]}`)
	if got, status, _, stderr = f.table("--pair-runs", "101", "--ordinary-runs", "102"); status != 0 || got.Limits["test-x86_64"].OrdinaryMinutes != nil {
		t.Errorf("status %d, limits %+v: %s", status, got.Limits["test-x86_64"], stderr)
	}
}

// runs.read holds every group, fresh and unmeasured run recent writes read, whatever order the
// runs ended in, and keeps the readKeep newest; runs.unmeasured names this write's runs that kept
// no build events.
func TestReadRunsAreKeptAcrossWrites(t *testing.T) {
	f := newFixture(t)
	f.groupRun(200, result{label: "//:x", seconds: 1})
	if _, status, _, stderr := f.table("--group-runs", "200"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	// Run 150 ended after run 200 was read; run 160 kept no build events.
	f.groupRun(150, result{label: "//:x", seconds: 3})
	got, status, _, stderr := f.table("--group-runs", "150", "--unmeasured-runs", "160")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if strings.Join(got.Runs.Read, ",") != "150,160,200" || strings.Join(got.Runs.Unmeasured, ",") != "160" {
		t.Errorf("runs = %+v", got.Runs)
	}
	if r := rowOf(t, got, "//:x"); samplesOf(r) != "150:3:0 200:1:0" {
		t.Errorf("x samples = %s", samplesOf(r))
	}
	many := make([]string, readKeep+10)
	for i := range many {
		many[i] = fmt.Sprint(1000 + i)
	}
	if got, status, _, stderr = f.table("--unmeasured-runs", strings.Join(many, ",")); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if n, first := len(got.Runs.Read), got.Runs.Read[0]; n != readKeep || first != "1010" {
		t.Errorf("read keeps %d runs from %s, want the %d newest from 1010", n, first, readKeep)
	}
	if _, status, _, stderr = f.table("--group-runs", "150", "--unmeasured-runs", "150"); status != 1 || !strings.Contains(stderr, "run 150 is in --group-runs and in --unmeasured-runs") {
		t.Errorf("a run both measured and unmeasured: status %d: %s", status, stderr)
	}
}

// A rewrite over pair runs alone, or over group runs whose every test the cache answered, keeps
// every earlier row; a first table needs a measurement.
func TestRewriteWithNoMeasurementKeepsEarlierRows(t *testing.T) {
	f := newFixture(t)
	f.groupRun(100, result{label: "//:x", seconds: 7})
	if _, status, _, stderr := f.table("--group-runs", "100"); status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	f.groupRun(101, result{label: "//:x", seconds: 99, remote: true})
	f.runJSON(102, "schedule", candidate)
	f.write("102/jobs.json", `{"jobs":[{"name":"test-x86_64 (2)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:20:00Z","steps":[]}]}`)
	for _, args := range [][]string{{"--group-runs", "101"}, {"--pair-runs", "102"}} {
		got, status, _, stderr := f.table(args...)
		if status != 0 {
			t.Fatalf("%v: status %d: %s", args, status, stderr)
		}
		if r := rowOf(t, got, "//:x"); r.UncachedSeconds != 7 || samplesOf(r) != "100:7:0" {
			t.Errorf("%v: x row = %+v, samples %s; want run 100's row as it was", args, r, samplesOf(r))
		}
	}
	if l := mustTable(t, f).Limits["test-x86_64"]; l.PairMinutes == nil || *l.PairMinutes != 30 || strings.Join(l.PairRuns, ",") != "102" {
		t.Errorf("x86_64 limits = %+v, want the scheduled run's 30 minutes", l)
	}
	first := newFixture(t)
	first.groupRun(100, result{label: "//:x", seconds: 99, remote: true})
	if _, status, _, stderr := first.table("--group-runs", "100"); status != 1 || !strings.Contains(stderr, "executed no tests") {
		t.Errorf("a first table with no measurement: status %d: %s", status, stderr)
	}
}

// mustTable reads the fixture's table.
func mustTable(t *testing.T, f *fixture) *table {
	t.Helper()
	got, err := readTable(filepath.Join(f.dir, "table.json"))
	if err != nil || got == nil {
		t.Fatalf("table: %v", err)
	}
	return got
}

// The writer would drop a field it does not write, as it once dropped a hand-added
// supplemental_heads, so such a table refuses the rewrite and stays as it is.
func TestRewriteRefusesAFieldTheWriterDoesNotWrite(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	earlier := `{"targets": {}, "limits": {}, "supplemental_heads": {"100": "` + candidate + `"}}`
	f.write("table.json", earlier)
	_, status, _, stderr := f.table("--group-runs", "100")
	if status != 1 || !strings.Contains(stderr, `unknown field "supplemental_heads"`) {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if data, err := os.ReadFile(filepath.Join(f.dir, "table.json")); err != nil || string(data) != earlier {
		t.Fatalf("table = %s, %v; want it unchanged", data, err)
	}
}

func TestGroupRunsMayTestDifferentHeads(t *testing.T) {
	f := newFixture(t)
	for id, head := range map[int]string{100: candidate, 101: strings.Repeat("3", 40)} {
		f.runJSON(id, "workflow_dispatch", head)
		f.stream(id, "bazel-bep-test-arm64-1", true, []result{{label: "//:x", seconds: 1}})
	}
	got, status, _, stderr := f.table("--group-runs", "100,101")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); strings.Join(r.UncachedRuns, ",") != "100,101" {
		t.Fatalf("row = %+v, want both runs", r)
	}
}

func TestMergeGroupRunIsAGroupRun(t *testing.T) {
	f := newFixture(t)
	f.runJSON(100, "merge_group", candidate)
	f.stream(100, "bazel-bep-test-arm64-1", true, []result{{label: "//:x", seconds: 4}})
	got, status, _, stderr := f.table("--group-runs", "100")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:x"); r.UncachedSeconds != 4 || strings.Join(r.UncachedRuns, ",") != "100" {
		t.Fatalf("row = %+v", r)
	}
}

func TestPullRequestRunIsRefused(t *testing.T) {
	f := newFixture(t)
	f.runJSON(100, "pull_request", candidate)
	f.stream(100, "bazel-bep-test-arm64-1", true, []result{{label: "//:x", seconds: 4}})
	_, status, _, stderr := f.table("--group-runs", "100")
	if status != 1 || !strings.Contains(stderr, "run 100: a pull_request run") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestRowsFromFewerThanThreeRunsAreWrittenAndNamedOnce(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:one", seconds: 1}, {label: "//:two", seconds: 2}, {label: "//:three", seconds: 3}, {label: "//:dropped", seconds: 10}}})
	f.run(101, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:two", seconds: 2}, {label: "//:three", seconds: 3}, {label: "//:dropped", seconds: 10}}})
	// //:dropped's third sample is left out, so its row keeps two.
	f.run(102, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:three", seconds: 3}, {label: "//:dropped", seconds: 40}}})
	got, status, _, stderr := f.table("--group-runs", "100,101,102")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	for label, runs := range map[string]string{"//:one": "100", "//:two": "100,101", "//:three": "100,101,102", "//:dropped": "100,101"} {
		if r := rowOf(t, got, label); strings.Join(r.UncachedRuns, ",") != runs {
			t.Errorf("%s row = %+v, want runs %s", label, r, runs)
		}
	}
	var named []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "fewer than 3") {
			named = append(named, line)
		}
	}
	if want := "test-times: 3 targets have fewer than 3 kept runs: //:dropped, //:one, //:two"; len(named) != 1 || named[0] != want {
		t.Fatalf("lines naming rows with fewer than 3 runs: %q, want only %q", named, want)
	}
}

// groupRun writes a merge-group run with one stream that starts at commandStart.
func (f *fixture) groupRun(id int, results ...result) {
	f.t.Helper()
	f.runJSON(id, "merge_group", candidate)
	f.stream(id, "bazel-bep-test-arm64-1", true, results)
}

func TestFreshSampleIsIgnoredWhereThreeGroupRunsMeasured(t *testing.T) {
	f := newFixture(t)
	for i, seconds := range []float64{10, 11, 12} {
		f.groupRun(100+i, result{label: "//:a", seconds: seconds})
	}
	f.run(200, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:a", seconds: 13}}})
	got, status, _, stderr := f.table("--group-runs", "100,101,102", "--fresh-runs", "200")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:a"); r.UncachedSeconds != 11 || strings.Join(r.UncachedRuns, ",") != "100,101,102" {
		t.Fatalf("row = %+v, want the median of the three group runs alone", r)
	}
	if strings.Join(got.Runs.Fresh, ",") != "200" {
		t.Errorf("runs = %+v, want fresh run 200 recorded", got.Runs)
	}
}

func TestFreshSamplesFillInWhereFewerThanThreeGroupRunsMeasured(t *testing.T) {
	f := newFixture(t)
	f.groupRun(100, result{label: "//:b", seconds: 20})
	f.run(200, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:b", seconds: 30}}})
	f.run(201, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:b", seconds: 24}}})
	got, status, _, stderr := f.table("--group-runs", "100", "--fresh-runs", "200,201")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:b"); r.UncachedSeconds != 24 || strings.Join(r.UncachedRuns, ",") != "100,200,201" {
		t.Fatalf("row = %+v, want the median of the group run and both fresh runs", r)
	}
	if strings.Contains(stderr, "fewer than") {
		t.Errorf("a row with 3 kept runs was named: %s", stderr)
	}
}

// The cache answers many tests in every merge group, so only a fresh run executes them.
func TestTargetOnlyFreshRunsMeasuredGetsARow(t *testing.T) {
	f := newFixture(t)
	f.groupRun(100, result{label: "//:c", seconds: 7, remote: true}, result{label: "//:other", seconds: 5})
	f.run(200, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:c", seconds: 7, lead: 90}}})
	got, status, _, stderr := f.table("--group-runs", "100", "--fresh-runs", "200")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:c"); r.UncachedSeconds != 7 || r.LeadSeconds != nil || strings.Join(r.UncachedRuns, ",") != "200" {
		t.Fatalf("row = %+v, lead %s; want the fresh run's 7 s and no lead", r, leadOf(r))
	}
}

// A fresh run's legs hold hundreds of uncached tests, so an attempt's start there includes its wait
// for one of Bazel's action slots, not only its build.
func TestLeadComesFromGroupRunsOnly(t *testing.T) {
	f := newFixture(t)
	f.groupRun(100, result{label: "//:d", seconds: 10, lead: 30})
	f.run(200, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:d", seconds: 10, lead: 1300}}})
	f.run(201, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:d", seconds: 10, lead: 6000}}})
	got, status, _, stderr := f.table("--group-runs", "100", "--fresh-runs", "200,201")
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if r := rowOf(t, got, "//:d"); r.LeadSeconds == nil || *r.LeadSeconds != 30 || strings.Join(r.UncachedRuns, ",") != "100,200,201" {
		t.Fatalf("row = %+v, lead %s; want all three runs kept and the group run's lead, 30 s", r, leadOf(r))
	}
}

func TestFreshRunMustBeADispatch(t *testing.T) {
	f := newFixture(t)
	f.groupRun(100, result{label: "//:x", seconds: 1})
	_, status, _, stderr := f.table("--fresh-runs", "100")
	if status != 1 || !strings.Contains(stderr, "run 100: a merge_group run, where this list takes workflow_dispatch runs") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestUnmeasuredTargetsAreOmittedAndReported(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {
		{label: "//:measured", seconds: 3}, {label: "//:cached", seconds: 12, remote: true},
	}})
	f.write("population.txt", "//:measured\n//:cached\n//:not_reached\n")
	got, status, _, stderr := f.table("--group-runs", "100", "--population", filepath.Join(f.dir, "population.txt"))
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

func TestNoExecutedResultsIsNotAValidMeasurement(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:cached", seconds: 1, cached: true}}})
	_, status, _, stderr := f.table("--group-runs", "100")
	if status != 1 || !strings.Contains(stderr, "executed no tests") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestPopulationMustNotExcludeMeasuredTests(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	f.write("population.txt", "//:other\n")
	_, status, _, stderr := f.table("--group-runs", "100", "--population", filepath.Join(f.dir, "population.txt"))
	if status != 1 || !strings.Contains(stderr, "//:x") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}

func TestGroupOrFreshRunMayAlsoBoundPairLimits(t *testing.T) {
	for _, list := range []string{"--group-runs", "--fresh-runs"} {
		t.Run(list, func(t *testing.T) {
			f := newFixture(t)
			f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
			f.write("100/jobs.json", `{"jobs":[{"name":"test-arm64 (1)","conclusion":"success","started_at":"2026-12-10T10:00:00Z","completed_at":"2026-12-10T10:30:00Z","steps":[{"name":"Run this leg's ordinary bazel test","started_at":"2026-12-10T10:05:00Z","completed_at":"2026-12-10T10:25:00Z"}]}]}`)
			got, status, _, stderr := f.table(list, "100", "--pair-runs", "100", "--ordinary-runs", "101")
			if status != 1 || !strings.Contains(stderr, "101") {
				t.Fatalf("missing ordinary metadata: status %d: %s", status, stderr)
			}
			got, status, _, stderr = f.table(list, "100", "--pair-runs", "100")
			if status != 0 {
				t.Fatalf("status %d: %s", status, stderr)
			}
			l := got.Limits["test-arm64"]
			if l.PairMinutes == nil || *l.PairMinutes != 45 || l.OrdinaryMinutes != nil || strings.Join(l.PairRuns, ",") != "100" || len(l.OrdinaryRuns) != 0 {
				t.Fatalf("limits = %+v", l)
			}
			if l := got.Limits["test-x86_64"]; l.PairMinutes != nil || len(l.PairRuns) != 0 {
				t.Fatalf("x86_64 limits = %+v; run 100 has no x86_64 leg", l)
			}
		})
	}
}

func TestRunInGroupAndFreshListsIsRefused(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	_, status, _, stderr := f.table("--group-runs", "100", "--fresh-runs", "100")
	if status != 1 || !strings.Contains(stderr, "run 100 is in --group-runs and in --fresh-runs") {
		t.Fatalf("status %d: %s", status, stderr)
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

// A run that --group-runs would read is refused under the old flag, which has no alias.
func TestPackRunsIsAnUnknownFlag(t *testing.T) {
	f := newFixture(t)
	f.run(100, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:x", seconds: 1}}})
	_, status, _, stderr := f.table("--pack-runs", "100")
	if status != 2 || !strings.Contains(stderr, "flag provided but not defined: -pack-runs") {
		t.Fatalf("status %d: %s", status, stderr)
	}
}
