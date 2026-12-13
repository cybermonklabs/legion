package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	startHeadSHA = "1111111111111111111111111111111111111111"
	candidate    = "2222222222222222222222222222222222222222"
	mainHead     = "3333333333333333333333333333333333333333"
	mainHead2    = "7777777777777777777777777777777777777777"
)

// lintHeads are the heads of the cut's own draft runs.
var lintHeads = []string{"4444444444444444444444444444444444444444", "5555555555555555555555555555555555555555", "6666666666666666666666666666666666666666"}

// currentCI is ci.yaml at every head of the test legs' current form: the three families share
// their steps through an anchor, as ci.yaml's do, beside a job that is no test leg.
const currentCI = `
jobs:
  targets:
    runs-on: ubuntu-24.04-arm
  test-arm64:
    runs-on: ubuntu-24.04-arm
    timeout-minutes: 40
    strategy: {matrix: {leg: [1, 2, 3]}}
    steps: &leg
      - run: bash .github/scripts/ci-leg.sh ordinary
  test-x86_64:
    runs-on: ubuntu-24.04
    strategy: {matrix: {leg: [1, 2]}}
    steps: *leg
  test-browser:
    runs-on: ubuntu-24.04
    container: browser
    strategy: {matrix: {leg: [1, 2]}}
    steps: *leg
`

// legScript is ci-leg.sh at every head of the current form.
const legScript = "#!/usr/bin/env bash\n# A test leg's steps.\n"

// result is one TestResult event of a fixture stream.
type result struct {
	label          string
	shard, attempt int
	seconds        float64
	cached, remote bool
	status         string
}

func (r result) line() string {
	payload := map[string]any{
		"status":              r.status,
		"testAttemptDuration": fmt.Sprintf("%gs", r.seconds),
		"cachedLocally":       r.cached,
		"executionInfo":       map[string]any{"cachedRemotely": r.remote},
	}
	if r.status == "" {
		payload["status"] = "PASSED"
	}
	shard := r.shard
	if shard == 0 {
		shard = 1
	}
	attempt := r.attempt
	if attempt == 0 {
		attempt = 1
	}
	event := map[string]any{
		"id":         map[string]any{"testResult": map[string]any{"label": r.label, "run": 1, "shard": shard, "attempt": attempt, "configuration": map[string]any{"id": "k8-fastbuild"}}},
		"testResult": payload,
	}
	data, _ := json.Marshal(event)
	return string(data)
}

type fixture struct {
	t         *testing.T
	artifacts string
	plan      string
	// root is the checkout, whose .github/ci/test-times.json is the previous table when it holds one.
	root string
	// files are the start head's files; trees are those of the other commits, by commit.
	files map[string]string
	trees map[string]map[string]string
	// stdout is what the last table run printed there.
	stdout string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, artifacts: filepath.Join(dir, "runs"), plan: filepath.Join(dir, "plan", "configured-plan.json"), root: filepath.Join(dir, "checkout"), files: map[string]string{}, trees: map[string]map[string]string{}}
	for _, head := range append([]string{candidate, mainHead, mainHead2}, lintHeads...) {
		f.trees[head] = map[string]string{workflowPath: currentCI, legPath: legScript}
	}
	f.writePlan(standardPlan)
	f.files[startHeadHeldBackPath] = `{"daemon-go": {"daemon-go-legs": [1, 3]}, "lint": {"lint": null}}`
	f.files[workflowPath] = `
jobs:
  lint:
    if: ${{ !cancelled() && !github.event.pull_request.draft }}
    uses: ./.github/workflows/ci-job-lint.yaml
  daemon-go:
    if: ${{ !cancelled() && (needs.changes.result != 'success' || needs.changes.outputs.daemon_go_tests == 'true') }}
    uses: ./.github/workflows/ci-job-daemon-go.yaml
  test:
    if: ${{ !cancelled() }}
    uses: ./.github/workflows/ci-job-test.yaml
  step-models-chain:
    if: ${{ !cancelled() && github.event_name != 'pull_request' && !github.event.pull_request.draft }}
    uses: ./.github/workflows/ci-job-plugin-pack.yaml
  envoy-go:
    if: needs.changes.outputs.envoy_go == 'true'
    uses: ./.github/workflows/ci-job-envoy-go.yaml
  dispatch-two-builds:
    if: github.event_name != 'pull_request' && needs.changes.outputs.dispatch_two_builds == 'true'
    uses: ./.github/workflows/ci-job-dispatch-two-builds.yaml
`
	f.files[".github/workflows/ci-job-lint.yaml"] = "jobs:\n  lint:\n    if: github.event_name != 'pull_request'\n"
	f.files[".github/workflows/ci-job-daemon-go.yaml"] = "jobs:\n  daemon-go-legs:\n    runs-on: ubuntu-24.04\n"
	f.files[".github/workflows/ci-job-test.yaml"] = "jobs:\n  test:\n    runs-on: ubuntu-24.04-arm\n"
	f.files[".github/workflows/ci-job-plugin-pack.yaml"] = "jobs:\n  plugin-pack:\n    runs-on: ubuntu-24.04\n"
	f.files[".github/workflows/ci-job-envoy-go.yaml"] = "jobs:\n  envoy-go-alone:\n    if: (github.event_name == 'merge_group' || github.event_name == 'schedule')\n"
	f.files[".github/workflows/ci-job-dispatch-two-builds.yaml"] = "jobs:\n  dispatch-two-builds:\n    runs-on: ubuntu-24.04\n"
	return f
}

// standardPlan is the start head's plan: lint's go-notices, daemon-go's legs 1 and 2 (leg 1 held
// by the policy), the always-run test job, the step-models-chain job its caller holds off pull
// requests, and envoy-go's alone unit, whose own job refuses pull requests.
var standardPlan = []planFixture{
	{"lint", "go-notices", 1, ".github/workflows/ci-job-lint.yaml", "lint", nil, []string{"//:lint_check"}},
	{"daemon-go", "legs", 1, ".github/workflows/ci-job-daemon-go.yaml", "daemon-go-legs", map[string]any{"leg": 1}, []string{"//d:one_test", "//d:shared_test"}},
	{"daemon-go", "legs", 2, ".github/workflows/ci-job-daemon-go.yaml", "daemon-go-legs", map[string]any{"leg": 2}, []string{"//d:two_test", "//d:shared_test"}},
	{"test", "test", 1, ".github/workflows/ci-job-test.yaml", "test", nil, []string{"//t:fast_test", "//t:sampled_test"}},
	{"step-models-chain", "step-models-chain", 1, ".github/workflows/ci-job-plugin-pack.yaml", "plugin-pack", nil, []string{"//s:chain_test"}},
	{"envoy-go", "alone", 1, ".github/workflows/ci-job-envoy-go.yaml", "envoy-go-alone", nil, []string{"//e:alone_test"}},
	{"dispatch-two-builds", "basebuild", 1, ".github/workflows/ci-job-dispatch-two-builds.yaml", "dispatch-two-builds", nil, []string{"//p:old_test"}},
}

type planFixture struct {
	caller, unit  string
	leg           int
	workflow, job string
	matrix        map[string]any
	labels        []string
}

func (f *fixture) writePlan(entries []planFixture) {
	f.t.Helper()
	dir := filepath.Dir(f.plan)
	if err := os.MkdirAll(filepath.Join(dir, "configured-plan-labels"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	plan := map[string]any{"head": startHeadSHA}
	var list []any
	for i, e := range entries {
		file := fmt.Sprintf("configured-plan-labels/%d.txt", i)
		if err := os.WriteFile(filepath.Join(dir, file), []byte(strings.Join(e.labels, "\n")+"\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
		matrix := e.matrix
		if matrix == nil {
			matrix = map[string]any{}
		}
		list = append(list, map[string]any{
			"caller": e.caller, "unit": e.unit, "leg": e.leg, "workflow": e.workflow, "job": e.job,
			"matrix": matrix, "selected": true, "groups": []any{map[string]any{"labels_file": file}},
		})
	}
	plan["entries"] = list
	f.writeJSON(f.plan, plan)
}

func (f *fixture) writeJSON(path string, value any) {
	f.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(path, string(data))
}

func (f *fixture) write(path, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// run writes a run's run.json and one stream per artifact.
func (f *fixture) run(id int64, event, head string, streams map[string][]result) {
	f.t.Helper()
	dir := filepath.Join(f.artifacts, fmt.Sprint(id))
	f.writeJSON(filepath.Join(dir, "run.json"), map[string]any{"id": id, "event": event, "head_sha": head, "path": workflowPath})
	for artifact, results := range streams {
		var lines []string
		for _, r := range results {
			lines = append(lines, r.line())
		}
		f.write(filepath.Join(dir, artifact, "ordinary", "bep.json"), strings.Join(lines, "\n")+"\n")
	}
}

// jobs writes a run's jobs.json as two pages of the jobs API.
func (f *fixture) jobs(id int64, legs map[string][2]int) {
	f.t.Helper()
	var jobs []any
	for name, times := range legs {
		start := "2026-12-10T10:00:00Z"
		end := fmt.Sprintf("2026-12-10T10:%02d:00Z", times[0])
		test := fmt.Sprintf("2026-12-10T10:%02d:00Z", times[1])
		jobs = append(jobs, map[string]any{
			"name": name, "conclusion": "success", "started_at": start, "completed_at": end,
			"steps": []any{
				map[string]any{"name": "Set up job", "started_at": start, "completed_at": start},
				map[string]any{"name": ordinaryStep, "started_at": start, "completed_at": test},
			},
		})
	}
	half := len(jobs) / 2
	first, _ := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs[:half]})
	second, _ := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs[half:]})
	f.write(filepath.Join(f.artifacts, fmt.Sprint(id), "jobs.json"), string(first)+"\n"+string(second)+"\n")
}

// concluded writes a pull-request run's jobs.json: each job's conclusion.
func (f *fixture) concluded(id int64, conclusions map[string]string) {
	f.t.Helper()
	var jobs []any
	for name, conclusion := range conclusions {
		jobs = append(jobs, map[string]any{"name": name, "conclusion": conclusion})
	}
	f.writeJSON(filepath.Join(f.artifacts, fmt.Sprint(id), "jobs.json"), map[string]any{"total_count": len(jobs), "jobs": jobs})
}

func (f *fixture) deps() deps {
	return deps{
		resolve: func(rev string) (string, error) {
			if rev != "start" {
				return "", fmt.Errorf("unknown revision %s", rev)
			}
			return startHeadSHA, nil
		},
		show: func(sha, path string) ([]byte, error) {
			files := f.files
			if sha != startHeadSHA {
				tree, ok := f.trees[sha]
				if !ok {
					return nil, fmt.Errorf("fatal: bad object %s", sha)
				}
				files = tree
			}
			text, ok := files[path]
			if !ok {
				return nil, fmt.Errorf("%s: no such file at %s", path, sha)
			}
			return []byte(text), nil
		},
		plan: func(string) (string, func(), error) { return f.plan, func() {}, nil },
	}
}

// table runs `test-times table` with the arguments, and returns the table it wrote, its status and
// what it printed on stderr; what it printed on stdout is in f.stdout.
func (f *fixture) table(args ...string) (*table, int, string) {
	f.t.Helper()
	out := filepath.Join(filepath.Dir(f.artifacts), "test-times.json")
	var stdout, stderr bytes.Buffer
	status := run(append([]string{"table", "--base", "start", "--artifacts", f.artifacts, "--root", f.root, "--out", out}, args...), &stdout, &stderr, f.deps())
	f.stdout = stdout.String()
	if status != 0 {
		return nil, status, stderr.String()
	}
	data, err := os.ReadFile(out)
	if err != nil {
		f.t.Fatal(err)
	}
	var t table
	if err := json.Unmarshal(data, &t); err != nil {
		f.t.Fatal(err)
	}
	return &t, status, stderr.String()
}

// standard writes the runs of the full case: one pack run per test job at the candidate head,
// two pull-request runs of main, three of the cut's own, one ordinary and one pair dispatch.
func (f *fixture) standard() {
	f.run(100, "workflow_dispatch", candidate, map[string][]result{
		"bazel-bep-test-arm64-1": {
			{label: "//:lint_check", seconds: 30},
			{label: "//t:fast_test", seconds: 5},
			{label: "//t:sampled_test", seconds: 50},
			{label: "//e:alone_test", seconds: 640},
			// Two shards, the first retried: 20 + 10 on shard 1 and 25 on shard 2.
			{label: "//d:shared_test", shard: 1, attempt: 1, seconds: 20, status: "FAILED"},
			{label: "//d:shared_test", shard: 1, attempt: 2, seconds: 10},
			{label: "//d:shared_test", shard: 2, seconds: 25},
		},
	})
	f.run(101, "workflow_dispatch", candidate, map[string][]result{
		"bazel-bep-test-x86_64-1": {{label: "//d:one_test", seconds: 700}, {label: "//s:chain_test", seconds: 690}},
		"bazel-bep-test-x86_64-2": {{label: "//d:two_test", seconds: 60}, {label: "//p:new_test", seconds: 120}},
	})
	// Main's pull-request runs at two heads: sampled_test executed in both, fast_test served from
	// the cache in one; one_test, which pull requests held, never ran there.
	f.run(200, "pull_request", mainHead, map[string][]result{
		"bazel-bep-test-arm64-1": {{label: "//t:sampled_test", seconds: 610}, {label: "//t:fast_test", seconds: 4, remote: true}},
	})
	f.concluded(200, map[string]string{"test-arm64 (1)": "success", "ci-ok": "success"})
	f.run(201, "pull_request", mainHead2, map[string][]result{
		"bazel-bep-test-arm64-2": {{label: "//t:sampled_test", seconds: 300}, {label: "//t:fast_test", seconds: 6}},
	})
	f.concluded(201, map[string]string{"test-arm64 (2)": "success"})
	// The cut's own draft runs, at three heads: the lint check and a test only main's runs place.
	for i, head := range lintHeads {
		f.run(int64(300+i), "pull_request", head, map[string][]result{
			"bazel-bep-test-arm64-1": {{label: "//:lint_check", seconds: float64(100 * (i + 1))}, {label: "//e:alone_test", seconds: 5}},
		})
		f.concluded(int64(300+i), map[string]string{"test-arm64 (1)": "success"})
	}
	f.run(400, "workflow_dispatch", candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//t:fast_test", seconds: 5, cached: true}}})
	f.jobs(400, map[string][2]int{"test-arm64 (1)": {21, 15}, "test-arm64 (2)": {12, 9}, "test-x86_64 (1)": {40, 31}, "ci-ok": {59, 1}})
	f.run(500, "workflow_dispatch", candidate, map[string][]result{"bazel-bep-test-arm64-1": {{label: "//t:fast_test", seconds: 5, cached: true}}})
	f.jobs(500, map[string][2]int{"test-arm64 (1)": {33, 20}})
	f.write(filepath.Join(filepath.Dir(f.artifacts), "replaces.json"), `{"//p:new_test": ["dispatch-two-builds/basebuild"]}`)
	f.write(f.preHoldPath(), preHoldReadings)
}

// preHoldReadings are the standard case's readings before the hold: each start-head hold's
// pull-request p90, the runs it was read from (out of run order, which a row keeps) and its
// samples. Lint's hold is read only where its check target has no pull-request sample.
const preHoldReadings = `{
  "daemon-go/daemon-go-legs/1": {"p90_s": 823, "runs": ["804", "801"], "samples": 3},
  "step-models-chain": {"p90_s": 674, "runs": ["802"], "samples": 1},
  "envoy-go/envoy-go-alone": {"p90_s": 757, "runs": ["803"], "samples": 1},
  "lint/lint": {"p90_s": 1043, "runs": ["805"], "samples": 1}
}`

func (f *fixture) preHoldPath() string {
	return filepath.Join(filepath.Dir(f.artifacts), "pre-hold.json")
}

func (f *fixture) standardArgs() []string {
	return []string{
		"--pack-runs", "100,101", "--pr-runs", "200", "--pr-runs", "201", "--lint-pr-runs", "300 301 302",
		"--ordinary-runs", "400", "--pair-runs", "500",
		"--replaces", filepath.Join(filepath.Dir(f.artifacts), "replaces.json"),
		"--pre-hold-readings", f.preHoldPath(),
	}
}

// laterArgs are the arguments of a later table: main's pull-request run 210 in place of 200 and 201.
func (f *fixture) laterArgs() []string {
	return []string{
		"--pack-runs", "100,101", "--pr-runs", "210", "--lint-pr-runs", "300 301 302",
		"--ordinary-runs", "400", "--pair-runs", "500",
		"--replaces", filepath.Join(filepath.Dir(f.artifacts), "replaces.json"),
	}
}

// heldLabels names the targets a table holds, sorted.
func heldLabels(t *table) []string {
	var labels []string
	for label, r := range t.Targets {
		if r.Slow {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	return labels
}

// TestTableFromRuns writes the first table: with no previous one, its holds come from the evidence.
func TestTableFromRuns(t *testing.T) {
	f := newFixture(t)
	f.standard()
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if got.Base != startHeadSHA {
		t.Errorf("base %q", got.Base)
	}
	wantRuns := tableRuns{Pack: []string{"100", "101"}, PR: []string{"200", "201"}, LintPR: []string{"300", "301", "302"}, Ordinary: []string{"400"}, Pair: []string{"500"}}
	if !reflect.DeepEqual(got.Runs, wantRuns) {
		t.Errorf("runs %+v, want %+v", got.Runs, wantRuns)
	}
	if len(got.Targets) != 9 {
		t.Fatalf("%d targets, want the 9 the pack runs executed: %v", len(got.Targets), got.Targets)
	}

	shared := got.Targets["//d:shared_test"]
	if shared.PackS != 55 || !reflect.DeepEqual(shared.PackRuns, []string{"100"}) {
		t.Errorf("shared_test packs %v from %v, want the sum of its shards' attempts, 55, from run 100", shared.PackS, shared.PackRuns)
	}

	// A target with pull-request samples takes the nearest-rank p90 of one sample a run, and names
	// the first head of the current form it read from.
	sampled := got.Targets["//t:sampled_test"]
	if sampled.Placement != "pull_request" || sampled.PRP90S == nil || *sampled.PRP90S != 610 || !sampled.Slow ||
		sampled.PRSamples != 2 || !reflect.DeepEqual(sampled.PRRuns, []string{"200", "201"}) ||
		!reflect.DeepEqual(sampled.PRHeads, []string{mainHead, mainHead2}) ||
		!reflect.DeepEqual(sampled.PRProfiles, []string{"bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2"}) ||
		sampled.PRSince != mainHead {
		t.Errorf("sampled_test %+v", *sampled)
	}
	// A served result is no sample.
	fast := got.Targets["//t:fast_test"]
	if fast.Placement != "pull_request" || fast.PRSamples != 1 || *fast.PRP90S != 6 || fast.Slow || fast.PRSince != mainHead2 {
		t.Errorf("fast_test %+v", *fast)
	}

	// No samples: the work before the cut decides. Leg 1 of daemon-go's legs was held, leg 2 not. A
	// held row carries the reading of its hold before the hold; a row not held carries none.
	for label, want := range map[string]bool{
		"//d:one_test":     true,  // its one owner, leg 1, was held
		"//d:two_test":     false, // leg 2 ran on pull requests
		"//d:shared_test":  false, // held in leg 1, run in leg 2
		"//s:chain_test":   true,  // its caller's if: refuses pull_request
		"//p:new_test":     false, // the cut adds it; the work it replaces is dispatch-two-builds', a placement and no hold
		"//e:alone_test":   true,  // its job's own if: admits merge groups and schedules alone
		"//d:nothing_test": false,
	} {
		r := got.Targets[label]
		if label == "//d:nothing_test" {
			if r != nil {
				t.Errorf("a target no pack run executed has a row")
			}
			continue
		}
		if r.Placement != "pre-cut" || (r.PRP90S != nil) != want || r.PRSince != "" || r.Slow != want {
			t.Errorf("%s: placement %s, slow %v, want pre-cut and slow %v: %+v", label, r.Placement, r.Slow, want, r.Owners)
		}
	}
	// Each hold's reading, as the readings file gives it: its runs keep their order.
	for label, want := range map[string]struct {
		hold    string
		p90     float64
		runs    []string
		samples int
	}{
		"//d:one_test":   {"daemon-go/daemon-go-legs/1", 823, []string{"804", "801"}, 3},
		"//s:chain_test": {"step-models-chain", 674, []string{"802"}, 1},
		"//e:alone_test": {"envoy-go/envoy-go-alone", 757, []string{"803"}, 1},
	} {
		r := got.Targets[label]
		if r.PRP90S == nil || *r.PRP90S != want.p90 || !reflect.DeepEqual(r.PRRuns, want.runs) || r.PRSamples != want.samples ||
			len(r.Owners) != 1 || r.Owners[0].Hold != want.hold {
			t.Errorf("%s: %+v, want the reading of %s", label, *r, want.hold)
		}
	}
	if owners := got.Targets["//d:shared_test"].Owners; len(owners) != 2 || !owners[0].Held || owners[1].Held ||
		!strings.Contains(owners[0].Why, startHeadHeldBackPath) || owners[0].Hold != "daemon-go/daemon-go-legs/1" || owners[1].Hold != "" {
		t.Errorf("shared_test owners %+v", owners)
	}
	if owners := got.Targets["//p:new_test"].Owners; len(owners) != 1 || owners[0].Caller != "dispatch-two-builds" || owners[0].Unit != "basebuild" ||
		owners[0].Held || !strings.Contains(owners[0].Why, "merge-group-placement") {
		t.Errorf("new_test owners %+v", owners)
	}
	if held := heldLabels(got); !reflect.DeepEqual(held, []string{"//d:one_test", "//e:alone_test", "//s:chain_test", "//t:sampled_test"}) {
		t.Errorf("the first table holds %v", held)
	}
	unheldLines(t, f.stdout)

	// Lint's check target takes the cut's own pull-request runs; no other target does.
	lint := got.Targets["//:lint_check"]
	if lint.Placement != "pull_request" || *lint.PRP90S != 300 || lint.PRSamples != 3 || lint.Slow || len(lint.PRHeads) != 3 ||
		lint.PRSince != lintHeads[0] {
		t.Errorf("lint_check %+v", *lint)
	}
	// alone_test ran in those runs too, but its owner is not lint's: it keeps its pre-cut placement
	// and carries its hold's reading before the hold, with no run or head of the cut's own.
	if alone := got.Targets["//e:alone_test"]; alone.Placement != "pre-cut" || !reflect.DeepEqual(alone.PRRuns, []string{"803"}) ||
		len(alone.PRHeads) != 0 || alone.PRSince != "" {
		t.Errorf("alone_test took the cut's own runs: %+v", *alone)
	}

	// Limits: 1.5 x the longest leg, up to 5 minutes; setup is the leg outside its test step.
	want := map[string]limit{
		"test-arm64":   {OrdinaryMinutes: new(35), PairMinutes: new(50), SetupMinutes: new(6)},
		"test-x86_64":  {OrdinaryMinutes: new(60), SetupMinutes: new(9)},
		"test-browser": {},
	}
	for family, w := range want {
		l := got.Limits[family]
		if l == nil || !reflect.DeepEqual(*l, w) {
			t.Errorf("%s limits %s, want %s", family, show(l), show(&w))
		}
	}
}

func TestPackRunsCanAlsoBoundThePairLimit(t *testing.T) {
	f := newFixture(t)
	f.standard()
	f.jobs(100, map[string][2]int{"test-arm64 (1)": {30, 25}, "test-arm64 (2)": {20, 15}})
	f.jobs(101, map[string][2]int{"test-x86_64 (1)": {40, 35}})
	args := f.standardArgs()
	for i, arg := range args {
		if arg == "--pair-runs" {
			args[i+1] = "100,101"
		}
	}
	got, status, stderr := f.table(args...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if !reflect.DeepEqual(got.Runs.Pack, []string{"100", "101"}) || !reflect.DeepEqual(got.Runs.Pair, got.Runs.Pack) {
		t.Errorf("runs %+v", got.Runs)
	}
	if arm := got.Limits["test-arm64"]; arm.PairMinutes == nil || *arm.PairMinutes != 45 ||
		arm.OrdinaryMinutes == nil || *arm.OrdinaryMinutes != 35 {
		t.Errorf("arm64 limits %s: want pair 45 from the pack runs and ordinary 35 from run 400", show(arm))
	}
	if x86 := got.Limits["test-x86_64"]; x86.PairMinutes == nil || *x86.PairMinutes != 60 {
		t.Errorf("x86_64 limits %s: want pair 60 from the pack runs", show(x86))
	}
}

func show(l *limit) string {
	data, _ := json.Marshal(l)
	return string(data)
}

// Without the cut's own runs a lint check target keeps its pre-cut placement and carries its hold's
// reading; at 30 s of its own it is no test over 10 minutes, so it runs on pull requests.
func TestLintTargetsStayPreCutWithoutTheirRuns(t *testing.T) {
	f := newFixture(t)
	f.standard()
	args := f.standardArgs()
	args = append(args[:6], args[8:]...) // no --lint-pr-runs
	got, status, stderr := f.table(args...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	lint := got.Targets["//:lint_check"]
	if lint.Placement != "pre-cut" || lint.Slow || lint.Owners[0].Why != startHeadHeldBackPath+" holds lint's job lint" ||
		lint.Owners[0].Hold != "lint/lint" || lint.PRP90S == nil || *lint.PRP90S != 1043 || !reflect.DeepEqual(lint.PRRuns, []string{"805"}) {
		t.Errorf("lint_check %+v", *lint)
	}
	unheldLines(t, f.stdout, "test-times: carried hold lint/lint left unheld (the target's own pack_s is 600 s or less): //:lint_check")
}

// The start head's hold policy in the form that carries readings: each hold's p90 in seconds is
// the policy's, and the readings file gives its runs and samples, with a p90 of its own that agrees
// or none.
func TestAPreCutHoldTakesTheHoldPolicysReading(t *testing.T) {
	f := newFixture(t)
	f.standard()
	f.files[startHeadHeldBackPath] = `{"daemon-go": {"daemon-go-legs": {"1": 823, "3": 835}}, "step-models-chain": 674, "lint": {"lint": 1043}}`
	f.write(f.preHoldPath(), `{
  "daemon-go/daemon-go-legs/1": {"runs": ["804", "801"], "samples": 3},
  "step-models-chain": {"p90_s": 674, "runs": ["802"], "samples": 1},
  "envoy-go/envoy-go-alone": {"p90_s": 757, "runs": ["803"], "samples": 1},
  "lint/lint": {"runs": ["805"], "samples": 1}
}`)
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	one := got.Targets["//d:one_test"]
	if !one.Slow || one.PRP90S == nil || *one.PRP90S != 823 || !reflect.DeepEqual(one.PRRuns, []string{"804", "801"}) || one.PRSamples != 3 ||
		one.Owners[0].Hold != "daemon-go/daemon-go-legs/1" || one.Owners[0].Why != startHeadHeldBackPath+" holds daemon-go's job daemon-go-legs at 1" {
		t.Errorf("one_test %+v", *one)
	}
	chain := got.Targets["//s:chain_test"]
	if !chain.Slow || chain.PRP90S == nil || *chain.PRP90S != 674 || chain.Owners[0].Hold != "step-models-chain" ||
		chain.Owners[0].Why != startHeadHeldBackPath+" holds step-models-chain" {
		t.Errorf("chain_test %+v", *chain)
	}
	if two := got.Targets["//d:two_test"]; two.Slow || two.Owners[0].Held || two.PRP90S != nil {
		t.Errorf("two_test, whose leg the policy does not name, %+v", *two)
	}
	if held := heldLabels(got); !reflect.DeepEqual(held, []string{"//d:one_test", "//e:alone_test", "//s:chain_test", "//t:sampled_test"}) {
		t.Errorf("the first table holds %v", held)
	}
}

// A target whose work two holds held carries the lesser of their readings, the one its hold rests on.
func TestAPreCutHoldCarriesItsOwnersLeastReading(t *testing.T) {
	f := newFixture(t)
	f.standard()
	// shared_test packs above 600 s here, so the hold of its work carries over to it.
	f.run(100, "workflow_dispatch", candidate, map[string][]result{
		"bazel-bep-test-arm64-1": {
			{label: "//:lint_check", seconds: 30},
			{label: "//t:fast_test", seconds: 5},
			{label: "//t:sampled_test", seconds: 50},
			{label: "//e:alone_test", seconds: 640},
			{label: "//d:shared_test", seconds: 650},
		},
	})
	f.writePlan([]planFixture{
		{"lint", "go-notices", 1, ".github/workflows/ci-job-lint.yaml", "lint", nil, []string{"//:lint_check"}},
		{"daemon-go", "legs", 1, ".github/workflows/ci-job-daemon-go.yaml", "daemon-go-legs", map[string]any{"leg": 1}, []string{"//d:one_test", "//d:shared_test"}},
		{"daemon-go", "legs", 2, ".github/workflows/ci-job-daemon-go.yaml", "daemon-go-legs", map[string]any{"leg": 2}, []string{"//d:two_test"}},
		{"daemon-go", "legs", 3, ".github/workflows/ci-job-daemon-go.yaml", "daemon-go-legs", map[string]any{"leg": 3}, []string{"//d:shared_test"}},
		{"test", "test", 1, ".github/workflows/ci-job-test.yaml", "test", nil, []string{"//t:fast_test", "//t:sampled_test"}},
		{"step-models-chain", "step-models-chain", 1, ".github/workflows/ci-job-plugin-pack.yaml", "plugin-pack", nil, []string{"//s:chain_test"}},
		{"envoy-go", "alone", 1, ".github/workflows/ci-job-envoy-go.yaml", "envoy-go-alone", nil, []string{"//e:alone_test"}},
		{"dispatch-two-builds", "basebuild", 1, ".github/workflows/ci-job-dispatch-two-builds.yaml", "dispatch-two-builds", nil, []string{"//p:old_test"}},
	})
	f.write(f.preHoldPath(), strings.Replace(preHoldReadings, `"step-models-chain"`, `"daemon-go/daemon-go-legs/3": {"p90_s": 700, "runs": ["806"], "samples": 2},
  "step-models-chain"`, 1))
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	shared := got.Targets["//d:shared_test"]
	if !shared.Slow || shared.PRP90S == nil || *shared.PRP90S != 700 || !reflect.DeepEqual(shared.PRRuns, []string{"806"}) || shared.PRSamples != 2 ||
		len(shared.Owners) != 2 || shared.Owners[0].Hold != "daemon-go/daemon-go-legs/1" || shared.Owners[1].Hold != "daemon-go/daemon-go-legs/3" {
		t.Errorf("shared_test %+v, want leg 3's reading, the lesser", *shared)
	}
}

// R4 holds a test, not the job it came from: of two targets of one held job, the hold carries over
// to the one whose own pack_s is above 600 s, and the other runs on pull requests, with the reading
// it was read at in its row.
func TestACarriedHoldMarksOnlyItsTargetsAbove600S(t *testing.T) {
	f := newFixture(t)
	f.standard()
	plan := slices.Clone(standardPlan)
	for i, e := range plan {
		if e.caller == "step-models-chain" {
			plan[i].labels = []string{"//s:chain_test", "//s:chain_quick_test"}
		}
	}
	f.writePlan(plan)
	f.run(101, "workflow_dispatch", candidate, map[string][]result{
		"bazel-bep-test-x86_64-1": {{label: "//d:one_test", seconds: 700}, {label: "//s:chain_test", seconds: 690}, {label: "//s:chain_quick_test", seconds: 30}},
		"bazel-bep-test-x86_64-2": {{label: "//d:two_test", seconds: 60}, {label: "//p:new_test", seconds: 120}},
	})
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if chain := got.Targets["//s:chain_test"]; !chain.Slow || chain.PRP90S == nil || *chain.PRP90S != 674 {
		t.Errorf("chain_test, at 690 s, %+v", *chain)
	}
	quick := got.Targets["//s:chain_quick_test"]
	if quick.Slow || quick.Placement != "pre-cut" || quick.PRP90S == nil || *quick.PRP90S != 674 ||
		!reflect.DeepEqual(quick.PRRuns, []string{"802"}) || len(quick.Owners) != 1 || !quick.Owners[0].Held ||
		quick.Owners[0].Hold != "step-models-chain" {
		t.Errorf("chain_quick_test, at 30 s, %+v", *quick)
	}
	if held := heldLabels(got); !reflect.DeepEqual(held, []string{"//d:one_test", "//e:alone_test", "//s:chain_test", "//t:sampled_test"}) {
		t.Errorf("the first table holds %v", held)
	}
	unheldLines(t, f.stdout, "test-times: carried hold step-models-chain left unheld (the target's own pack_s is 600 s or less): //s:chain_quick_test")
}

// R4 holds a test only on a p90 above 600 s: a target whose hold was read at 600 s is not held,
// its row carries the reading that decided it, and the command names the hold it left unheld.
func TestAPreCutHoldReadAt600SHoldsNothing(t *testing.T) {
	f := newFixture(t)
	f.standard()
	f.write(f.preHoldPath(), strings.Replace(preHoldReadings, `"p90_s": 674`, `"p90_s": 600`, 1))
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	chain := got.Targets["//s:chain_test"]
	if chain.Slow || chain.Placement != "pre-cut" || chain.PRP90S == nil || *chain.PRP90S != 600 || !reflect.DeepEqual(chain.PRRuns, []string{"802"}) {
		t.Errorf("chain_test %+v", *chain)
	}
	if held := heldLabels(got); !reflect.DeepEqual(held, []string{"//d:one_test", "//e:alone_test", "//t:sampled_test"}) {
		t.Errorf("the first table holds %v", held)
	}
	unheldLines(t, f.stdout, "test-times: carried hold step-models-chain left unheld (read at 600 s on pull requests before the hold, not above 600 s): //s:chain_test")
}

// unheldLines checks that the command printed exactly these lines of the holds it left unheld.
func unheldLines(t *testing.T, stdout string, want ...string) {
	t.Helper()
	var got []string
	for line := range strings.Lines(stdout) {
		if strings.Contains(line, "left unheld") {
			got = append(got, strings.TrimSuffix(line, "\n"))
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("printed the unheld holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A carried hold with no reading before the hold, with the runs it was read from, is not carried
// over: the table is written, the targets it held run on pull requests, and the command names the
// hold, why, and those targets.
func TestACarriedHoldWithNoReadingIsLeftUnheld(t *testing.T) {
	const why = " left unheld (no pull-request reading before the hold, with the runs it was read from): "
	for _, c := range []struct {
		name  string
		edit  func(f *fixture, args []string) []string
		held  []string
		lines []string
	}{
		{"no readings at all", func(f *fixture, args []string) []string {
			return args[:len(args)-2] // no --pre-hold-readings
		}, []string{"//t:sampled_test"}, []string{
			"test-times: carried hold daemon-go/daemon-go-legs/1" + why + "//d:one_test",
			"test-times: carried hold envoy-go/envoy-go-alone" + why + "//e:alone_test",
			"test-times: carried hold step-models-chain" + why + "//s:chain_test",
		}},
		{"a hold the readings leave out", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"daemon-go/daemon-go-legs/1": {"p90_s": 823, "runs": ["804"], "samples": 1}, "envoy-go/envoy-go-alone": {"p90_s": 757, "runs": ["803"], "samples": 1}}`)
			return args
		}, []string{"//d:one_test", "//e:alone_test", "//t:sampled_test"}, []string{
			"test-times: carried hold step-models-chain" + why + "//s:chain_test",
		}},
		{"a hold policy's reading the readings give no runs", func(f *fixture, args []string) []string {
			f.files[startHeadHeldBackPath] = `{"daemon-go": {"daemon-go-legs": {"1": 823, "3": 835}}, "lint": {"lint": null}}`
			f.write(f.preHoldPath(), `{"step-models-chain": {"p90_s": 674, "runs": ["802"], "samples": 1}, "envoy-go/envoy-go-alone": {"p90_s": 757, "runs": ["803"], "samples": 1}}`)
			return args
		}, []string{"//e:alone_test", "//s:chain_test", "//t:sampled_test"}, []string{
			"test-times: carried hold daemon-go/daemon-go-legs/1" + why + "//d:one_test",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.standard()
			got, status, stderr := f.table(c.edit(f, f.standardArgs())...)
			if status != 0 {
				t.Fatalf("status %d: %s", status, stderr)
			}
			if held := heldLabels(got); !reflect.DeepEqual(held, c.held) {
				t.Errorf("the first table holds %v, want %v", held, c.held)
			}
			unheldLines(t, f.stdout, c.lines...)
			for _, line := range c.lines {
				label := line[strings.LastIndex(line, " ")+1:]
				if r := got.Targets[label]; r.Slow || r.Placement != "pre-cut" || r.PRP90S != nil || len(r.PRRuns) != 0 || !r.Owners[0].Held {
					t.Errorf("%s, whose held work had no reading: %+v", label, *r)
				}
			}
		})
	}
}

// The worker image's job ran in the merge group and the daily run alone, its caller's `if:`
// refusing pull_request: R8's image job, a placement its target keeps through the tag
// merge-group-placement, not a hold. So its owner was never held, and no hold is left unheld.
func TestTheWorkerImageJobIsAPlacement(t *testing.T) {
	f := newFixture(t)
	f.standard()
	f.writePlan(append(slices.Clone(standardPlan),
		planFixture{"worker-image", "worker-image", 1, ".github/workflows/worker-image.yaml", "build", nil, []string{"//packages/daemon:worker_image"}}))
	f.files[workflowPath] += `  worker-image:
    if: (github.event_name != 'merge_group' || github.run_attempt == '1') && (github.event_name == 'merge_group' || github.event_name == 'schedule') && needs.changes.outputs.worker_image == 'true'
    uses: ./.github/workflows/worker-image.yaml
`
	f.files[".github/workflows/worker-image.yaml"] = "jobs:\n  build:\n    runs-on: ubuntu-24.04\n"
	f.run(101, "workflow_dispatch", candidate, map[string][]result{
		"bazel-bep-test-x86_64-1": {{label: "//d:one_test", seconds: 700}, {label: "//s:chain_test", seconds: 690}},
		"bazel-bep-test-x86_64-2": {{label: "//d:two_test", seconds: 60}, {label: "//p:new_test", seconds: 120}, {label: "//packages/daemon:worker_image", seconds: 400}},
	})
	got, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	image := got.Targets["//packages/daemon:worker_image"]
	if image == nil || image.Placement != "pre-cut" || image.Slow || image.PRP90S != nil || len(image.Owners) != 1 ||
		image.Owners[0].Caller != "worker-image" || image.Owners[0].Held || image.Owners[0].Hold != "" ||
		!strings.Contains(image.Owners[0].Why, "merge-group-placement") {
		t.Errorf("worker_image %+v", image)
	}
	unheldLines(t, f.stdout)
}

// later writes the first table as the previous one, with its edit, and main's later pull-request
// run 210: sampled_test, held, ran in none of it; fast_test, never held, and chain_test ran above
// 600 s; one_test, held, ran fast once.
func (f *fixture) later(t *testing.T, edit func(*table)) (*table, string) {
	t.Helper()
	first, status, stderr := f.table(f.standardArgs()...)
	if status != 0 {
		t.Fatalf("the first table: status %d: %s", status, stderr)
	}
	edit(first)
	data, err := json.MarshalIndent(first, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	f.run(210, "pull_request", mainHead, map[string][]result{
		"bazel-bep-test-x86_64-1": {{label: "//t:fast_test", seconds: 900}, {label: "//s:chain_test", seconds: 800}, {label: "//d:one_test", seconds: 30}},
	})
	f.concluded(210, map[string]string{"test-x86_64 (1)": "success"})
	return first, string(data)
}

func TestALaterTableKeepsEachSlowRowAndMarksEveryNewlySlowOne(t *testing.T) {
	f := newFixture(t)
	f.standard()
	// The pull request that made chain_test fast set its slow to false in the table.
	first, previous := f.later(t, func(prev *table) { prev.Targets["//s:chain_test"].Slow = false })
	path := filepath.Join(filepath.Dir(f.artifacts), "previous.json")
	f.write(path, previous)
	got, status, stderr := f.table(append(f.laterArgs(), "--previous", path)...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if !reflect.DeepEqual(got.Runs.PR, []string{"210"}) {
		t.Errorf("pr runs %v, want this table's own", got.Runs.PR)
	}
	if slow := heldLabels(got); !reflect.DeepEqual(slow, []string{"//d:one_test", "//e:alone_test", "//s:chain_test", "//t:fast_test", "//t:sampled_test"}) {
		t.Errorf("the later table's slow rows are %v, want the previous table's and each row its runs read above 600 s", slow)
	}
	if !strings.Contains(f.stdout, "marked slow each row read above 600 s on pull requests") {
		t.Errorf("the report does not say a later table marks newly slow rows: %s", f.stdout)
	}

	// A slow row stays with the evidence it was read from, although the new runs hold no sample of it.
	sampled := got.Targets["//t:sampled_test"]
	if !sampled.Slow || sampled.Placement != "pull_request" || sampled.PRP90S == nil || *sampled.PRP90S != 610 ||
		sampled.PRSamples != 2 || !reflect.DeepEqual(sampled.PRRuns, []string{"200", "201"}) ||
		!reflect.DeepEqual(sampled.PRHeads, []string{mainHead, mainHead2}) ||
		!reflect.DeepEqual(sampled.PRProfiles, []string{"bazel-bep-test-arm64-1", "bazel-bep-test-arm64-2"}) ||
		sampled.PRSince != mainHead {
		t.Errorf("sampled_test %+v", *sampled)
	}
	// A fast new sample does not end a slow row either: one_test keeps its pre-cut placement, its
	// owners' reading from before the cut, and its owners. Nothing expires a slow row.
	one := got.Targets["//d:one_test"]
	if !one.Slow || one.Placement != "pre-cut" || one.PRP90S == nil || *one.PRP90S != 823 || one.PRSamples != 3 ||
		!reflect.DeepEqual(one.PRRuns, []string{"804", "801"}) || !reflect.DeepEqual(one.Owners, first.Targets["//d:one_test"].Owners) {
		t.Errorf("one_test %+v", *one)
	}
	// A row first read above 600 s in a later table becomes slow from that reading: fast_test runs in
	// merge groups from this table on, with the reading that placed it.
	fast := got.Targets["//t:fast_test"]
	if !fast.Slow || fast.Placement != "pull_request" || fast.PRP90S == nil || *fast.PRP90S != 900 || !reflect.DeepEqual(fast.PRRuns, []string{"210"}) ||
		fast.PRSince != mainHead {
		t.Errorf("fast_test %+v", *fast)
	}
	// A row made fast and then read above 600 s again is slow again, from the new reading.
	chain := got.Targets["//s:chain_test"]
	if !chain.Slow || chain.Placement != "pull_request" || chain.PRP90S == nil || *chain.PRP90S != 800 {
		t.Errorf("chain_test %+v", *chain)
	}
	// Packing is measured anew in every table.
	if shared := got.Targets["//d:shared_test"]; shared.PackS != 55 || shared.Slow {
		t.Errorf("shared_test %+v", *shared)
	}
}

func TestTheCheckoutsTableIsThePrevious(t *testing.T) {
	f := newFixture(t)
	f.standard()
	_, previous := f.later(t, func(*table) {})
	f.write(filepath.Join(f.root, ".github", "ci", "test-times.json"), previous)
	got, status, stderr := f.table(f.laterArgs()...)
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	if slow := heldLabels(got); !reflect.DeepEqual(slow, []string{"//d:one_test", "//e:alone_test", "//s:chain_test", "//t:fast_test", "//t:sampled_test"}) {
		t.Errorf("the later table's slow rows are %v, want the checkout's table's and fast_test, read above 600 s", slow)
	}
	if sampled := got.Targets["//t:sampled_test"]; sampled.PRP90S == nil || *sampled.PRP90S != 610 {
		t.Errorf("sampled_test %+v", *sampled)
	}
}

// sampledFrom checks which of main's runs placed sampled_test, its p90 and its first head.
func sampledFrom(t *testing.T, got *table, runs []string) {
	t.Helper()
	sampled := got.Targets["//t:sampled_test"]
	p90, since, slow := 300.0, mainHead2, false // run 201 alone
	if len(runs) == 2 {
		p90, since, slow = 610, mainHead, true
	}
	if !reflect.DeepEqual(sampled.PRRuns, runs) || sampled.PRSamples != len(runs) || sampled.PRP90S == nil ||
		*sampled.PRP90S != p90 || sampled.PRSince != since || sampled.Slow != slow {
		t.Errorf("sampled_test %+v, want it placed by runs %v", *sampled, runs)
	}
}

func TestASampleCountsOnlyAJobThatEnded(t *testing.T) {
	for conclusion, want := range map[string][]string{
		"cancelled":       {"201"},
		"timed_out":       {"201"},
		"skipped":         {"201"},
		"neutral":         {"201"},
		"action_required": {"201"},
		"failure":         {"200", "201"},
	} {
		t.Run(conclusion, func(t *testing.T) {
			f := newFixture(t)
			f.standard()
			f.concluded(200, map[string]string{"test-arm64 (1)": conclusion})
			got, status, stderr := f.table(f.standardArgs()...)
			if status != 0 {
				t.Fatalf("status %d: %s", status, stderr)
			}
			sampledFrom(t, got, want)
			if dropped := strings.Contains(stderr, `job "test-arm64 (1)" concluded "`+conclusion+`"`); dropped != (len(want) == 1) {
				t.Errorf("stderr %q: names the job %v, want %v", stderr, dropped, len(want) == 1)
			}
		})
	}
}

func TestASampleCountsOnlyTheJobsCurrentForm(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(f *fixture)
		want []string
	}{
		{"its job block changed", func(f *fixture) {
			f.trees[mainHead][workflowPath] = strings.Replace(currentCI, "timeout-minutes: 40", "timeout-minutes: 45", 1)
		}, []string{"201"}},
		{"the steps its block shares through an anchor changed", func(f *fixture) {
			f.trees[mainHead][workflowPath] = strings.Replace(currentCI, "ci-leg.sh ordinary", "ci-leg.sh ordinary --keep-going", 1)
		}, []string{"201"}},
		{"the leg script changed", func(f *fixture) {
			f.trees[mainHead][legPath] = legScript + "echo once more\n"
		}, []string{"201"}},
		{"its head has no such job", func(f *fixture) {
			f.trees[mainHead][workflowPath] = "jobs:\n  test:\n    runs-on: ubuntu-24.04-arm\n"
		}, []string{"201"}},
		{"its artifact is no test leg's", func(f *fixture) {
			if err := os.RemoveAll(filepath.Join(f.artifacts, "200", "bazel-bep-test-arm64-1")); err != nil {
				f.t.Fatal(err)
			}
			f.run(200, "pull_request", mainHead, map[string][]result{"bazel-bep-test-1": {{label: "//t:sampled_test", seconds: 610}}})
		}, []string{"201"}},
		{"another job's block changed", func(f *fixture) {
			f.trees[mainHead][workflowPath] = strings.Replace(currentCI, "container: browser", "container: browser-2", 1)
		}, []string{"200", "201"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.standard()
			c.edit(f)
			got, status, stderr := f.table(f.standardArgs()...)
			if status != 0 {
				t.Fatalf("status %d: %s", status, stderr)
			}
			sampledFrom(t, got, c.want)
		})
	}
}

func TestTableRefuses(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func(f *fixture, args []string) []string
		error string
	}{
		{"a served pack result", func(f *fixture, args []string) []string {
			f.run(101, "workflow_dispatch", candidate, map[string][]result{
				"bazel-bep-test-x86_64-1": {{label: "//d:one_test", seconds: 700, remote: true}, {label: "//s:chain_test", seconds: 90}},
				"bazel-bep-test-x86_64-2": {{label: "//d:two_test", seconds: 60}, {label: "//p:new_test", seconds: 120}},
			})
			return args
		}, "the pack runs reached //d:one_test and executed none of them"},
		{"a pack run of another head", func(f *fixture, args []string) []string {
			f.run(101, "workflow_dispatch", mainHead, map[string][]result{"bazel-bep-test-x86_64-1": {{label: "//d:one_test", seconds: 700}}})
			return args
		}, "the pack runs measure one candidate head"},
		{"a merge group as a pull-request sample", func(f *fixture, args []string) []string {
			f.run(200, "merge_group", mainHead, map[string][]result{"bazel-bep-test-1": {{label: "//t:sampled_test", seconds: 610}}})
			return args
		}, "run 200: a merge_group run, where this list takes pull_request runs"},
		{"a run named twice", func(f *fixture, args []string) []string {
			return append(args, "--pair-runs", "400")
		}, "run 400 is in --ordinary-runs and in --pair-runs"},
		{"lint runs at two heads", func(f *fixture, args []string) []string {
			f.run(302, "pull_request", "4444444444444444444444444444444444444444", map[string][]result{"bazel-bep-test-arm64-1": {{label: "//:lint_check", seconds: 1}}})
			return args
		}, "--lint-pr-runs tested 2 heads"},
		{"a new target with no owner", func(f *fixture, args []string) []string {
			f.write(filepath.Join(filepath.Dir(f.artifacts), "replaces.json"), `{}`)
			return args
		}, "//p:new_test have no pull-request sample and no owner at the start head"},
		{"a replacement of unknown work", func(f *fixture, args []string) []string {
			f.write(filepath.Join(filepath.Dir(f.artifacts), "replaces.json"), `{"//p:new_test": ["dispatch-two-builds/nothing"]}`)
			return args
		}, "no entry of the start head's plan is dispatch-two-builds/nothing"},
		{"a plan of another head", func(f *fixture, args []string) []string {
			f.writeJSON(f.plan, map[string]any{"head": candidate, "entries": []any{}})
			return args
		}, "not of the start head " + startHeadSHA},
		{"a population target no pack run executed", func(f *fixture, args []string) []string {
			path := filepath.Join(filepath.Dir(f.artifacts), "population.txt")
			labels := "//:lint_check\n//t:fast_test\n//t:sampled_test\n//e:alone_test\n//d:shared_test\n//d:one_test\n//s:chain_test\n//d:two_test\n//p:new_test\n//x:missing_test\n"
			f.write(path, labels)
			return append(args, "--population", path)
		}, "the pack runs executed no result of //x:missing_test, which the population holds"},
		{"a hold no pack run executed", func(f *fixture, args []string) []string {
			path := filepath.Join(filepath.Dir(f.artifacts), "previous.json")
			f.write(path, `{"targets": {"//x:gone_test": {"placement": "pull_request", "pr_p90_s": 700, "pr_runs": ["9"], "slow": true}}}`)
			return append(args, "--previous", path)
		}, "holds //x:gone_test, which no pack run executed"},
		{"a previous table that is not there", func(f *fixture, args []string) []string {
			return append(args, "--previous", filepath.Join(filepath.Dir(f.artifacts), "nothing.json"))
		}, "the previous table: open "},
		{"a previous table with no targets", func(f *fixture, args []string) []string {
			path := filepath.Join(filepath.Dir(f.artifacts), "previous.json")
			f.write(path, `{"base": "x"}`)
			return append(args, "--previous", path)
		}, "holds no targets"},
		{"a leg's job that jobs.json lacks", func(f *fixture, args []string) []string {
			f.concluded(200, map[string]string{"test-arm64 (9)": "success"})
			return args
		}, `run 200: jobs.json holds no job "test-arm64 (1)", whose artifact bazel-bep-test-arm64-1 the run has`},
		{"a run head the checkout lacks", func(f *fixture, args []string) []string {
			delete(f.trees, mainHead)
			return args
		}, "run 200: the definition of test-arm64 at its head (fetch the head where the checkout lacks it)"},
		{"a table head without a test leg job", func(f *fixture, args []string) []string {
			f.trees[candidate][workflowPath] = "jobs:\n  test-arm64:\n    runs-on: ubuntu-24.04-arm\n"
			return args
		}, "the table's head " + candidate + ": .github/workflows/ci.yaml holds no job test-x86_64"},
		{"a lint check at two heads once a cancelled leg is dropped", func(f *fixture, args []string) []string {
			f.concluded(301, map[string]string{"test-arm64 (1)": "cancelled"})
			return args
		}, "//:lint_check (2) rest on the cut's own runs at fewer than 3 heads"},
		{"a reading that disagrees with the hold policy's", func(f *fixture, args []string) []string {
			f.files[startHeadHeldBackPath] = `{"daemon-go": {"daemon-go-legs": {"1": 824, "3": 835}}, "lint": {"lint": null}}`
			return args
		}, "daemon-go/daemon-go-legs/1 reads 823 s, and the start head's .github/ci/pull-request-held-back.json reads it at 824 s"},
		{"a reading with no runs", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"step-models-chain": {"p90_s": 674, "runs": [], "samples": 1}}`)
			return args
		}, "step-models-chain names no runs it was read from"},
		{"a reading of a run that is no run id", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"step-models-chain": {"p90_s": 674, "runs": ["802", "x1"], "samples": 2}}`)
			return args
		}, `step-models-chain names a run that is no run id: ["802" "x1"]`},
		{"a reading with no samples", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"step-models-chain": {"p90_s": 674, "runs": ["802"]}}`)
			return args
		}, "step-models-chain names no samples"},
		{"a reading with no p90 the hold policy does not carry", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"step-models-chain": {"runs": ["802"], "samples": 1}}`)
			return args
		}, "step-models-chain names no p90_s, and the start head's .github/ci/pull-request-held-back.json carries no reading of it"},
		{"a reading with a field it does not know", func(f *fixture, args []string) []string {
			f.write(f.preHoldPath(), `{"step-models-chain": {"p90": 674, "runs": ["802"], "samples": 1}}`)
			return args
		}, `json: unknown field "p90"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.standard()
			_, status, stderr := f.table(c.edit(f, f.standardArgs())...)
			if status != 1 || !strings.Contains(stderr, c.error) {
				t.Fatalf("status %d, stderr %q, want 1 naming %q", status, stderr, c.error)
			}
		})
	}
}

func TestUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if status := run([]string{"table", "--pr-runs", "1"}, &stdout, &stderr, deps{}); status != 2 {
		t.Errorf("a table with no pack runs: status %d", status)
	}
	if status := run([]string{"table", "--pack-runs", "x1"}, &stdout, &stderr, deps{}); status != 2 {
		t.Errorf("a run id that is no number: status %d", status)
	}
	if status := run(nil, &stdout, &stderr, deps{}); status != 2 {
		t.Errorf("no verb: status %d", status)
	}
}

func TestRefusesPullRequest(t *testing.T) {
	for condition, want := range map[string]bool{
		"github.event_name != 'pull_request'":                                                                                                          true,
		"${{ !cancelled() && github.event_name != 'pull_request' && needs.x.outputs.y == 'true' }}":                                                    true,
		"(github.event_name != 'merge_group' || github.run_attempt == '1') && (github.event_name == 'merge_group' || github.event_name == 'schedule')": true,
		"github.event_name == 'schedule'":                                                                                                              true,
		"${{ !cancelled() && (needs.changes.outputs.pull_request == 'true' || github.event_name == 'schedule') }}":                                     false,
		"github.event_name == 'pull_request' || github.event_name == 'schedule'":                                                                       false,
		"${{ !cancelled() && !github.event.pull_request.draft }}":                                                                                      false,
		"github.event_name != 'pull_request' || inputs.force":                                                                                          false,
		"<nil>": false,
		"":      false,
	} {
		if got := refusesPullRequest(condition); got != want {
			t.Errorf("refusesPullRequest(%q) = %v, want %v", condition, got, want)
		}
	}
}

func TestNearestRankAndLimits(t *testing.T) {
	values := []float64{9, 1, 8, 2, 7, 3, 6, 4, 5, 10}
	if got := nearestRank(values, 0.9); got != 9 {
		t.Errorf("p90 of 1..10 = %v, want 9", got)
	}
	if got := nearestRank([]float64{42}, 0.9); got != 42 {
		t.Errorf("p90 of one sample = %v, want it", got)
	}
	if got := nearestRank([]float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, 0.9); got != 10 {
		t.Errorf("p90 of 1..11 = %v, want 10 (rank 10)", got)
	}
	for seconds, want := range map[float64]int{60: 5, 1200: 30, 1201: 35, 1400: 35} {
		if got := limitMinutes(seconds); got != want {
			t.Errorf("limitMinutes(%v) = %d, want %d", seconds, got, want)
		}
	}
}
