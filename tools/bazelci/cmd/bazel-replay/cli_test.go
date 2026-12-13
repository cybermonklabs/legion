package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReplayCLIDistinguishesCompleteAndIncompleteMeasurements(t *testing.T) {
	// All git traffic stays in repositories created by this test. Compact logs and BEP are
	// recorded captures; only the small run history, shard plan and artifact list are synthetic.
	cases := []struct {
		name, shape string
		withoutLog  bool
		status      int
		artifacts   string
	}{
		{name: "measured", shape: "cold", status: 0},
		{name: "hit-only", shape: "disk-hit", status: 3},
		{name: "missing log", shape: "cold", withoutLog: true, status: 3},
	}
	for i := range cases {
		tc := &cases[i]
		tc.artifacts = t.TempDir()
		nativeCapture(t, tc.artifacts, "ci", tc.shape)
		nativeCapture(t, tc.artifacts, "later", tc.shape)
		if tc.withoutLog {
			if err := os.Remove(filepath.Join(tc.artifacts, "later-0000", "execution-log.binpb.zst")); err != nil {
				t.Fatal(err)
			}
		}
	}
	f := newReplayCLIFixture(t)
	base, head, second := f.base, f.head, f.second
	runs := filepath.Join(f.work, "runs.json")
	// Three selected runs, two distinct merged changes. Scheduled, incomplete and outside-window
	// runs make using the unfiltered input observably different from using the replay's runs.
	listedRuns := []string{
		`{"id":10,"event":"pull_request","run_attempt":1,"head_sha":"` + head + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:07:00Z","updated_at":"2026-12-01T00:17:00Z","pull_requests":[{"number":7}]}`,
		`{"id":1,"event":"merge_group","run_attempt":1,"head_sha":"` + head + `","head_branch":"gh-readonly-queue/main/pr-7-` + base + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:10:00Z","updated_at":"2026-12-01T00:20:00Z"}`,
		`{"id":3,"event":"merge_group","run_attempt":1,"head_sha":"` + second + `","head_branch":"gh-readonly-queue/main/pr-8-` + head + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:21:00Z","updated_at":"2026-12-01T00:28:00Z"}`,
		`{"id":4,"event":"schedule","run_attempt":1,"head_sha":"` + head + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:09:00Z","updated_at":"2026-12-01T00:19:00Z"}`,
		`{"id":5,"event":"pull_request","run_attempt":1,"head_sha":"` + head + `","status":"in_progress","run_started_at":"2026-12-01T00:15:00Z","updated_at":"2026-12-01T00:25:00Z"}`,
		`{"id":6,"event":"pull_request","run_attempt":1,"head_sha":"` + head + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:10:00Z"}`,
	}
	writeFile(t, runs, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(listedRuns), strings.Join(listedRuns, ",")))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "estimate.json")
			argv := f.args(runs, tc.artifacts, outPath)
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), argv, &stdout, &stderr)
			if status != tc.status {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", status, tc.status, stdout.String(), stderr.String())
			}
			// All three starts are on December 1. Results last to March 1: the partial
			// December and March spans together make one month, plus January and February.
			// Cache lasts 30 of December's 31 days. Divide by two actual merged changes.
			wantGBMonths := map[string]float64{
				"bazel-results-*": 3.0 * 3 * 3 / 2,
				"bazel-cache-*":   3.0 * 1.5 * (30.0 / 31) / 2,
			}
			rows := familyRows(t, stdout.String())
			for family, want := range wantGBMonths {
				got := rows[family][3]
				if !(math.Abs(got-want) <= 0.0000005) {
					t.Errorf("%s: printed GB-months %v; want %.6f (3 selected runs / 2 merged changes)", family, got, want)
				}
			}
			data, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			var estimate Estimate
			if err := json.Unmarshal(data, &estimate); err != nil {
				t.Fatal(err)
			}
			if estimate.Complete != (tc.status == 0) || (len(estimate.Missing) == 0) != estimate.Complete || estimate.Merged != 2 || len(estimate.Paths) != 3 {
				t.Fatalf("CLI evidence certification: %+v", estimate)
			}
		})
	}
}

type replayCLIFixture struct {
	work, base, head, second, bare, query, plan, fixed, held, prototype string
}

func newReplayCLIFixture(t *testing.T) replayCLIFixture {
	t.Helper()
	// Git is local; only the history, plan and artifact-list envelopes are synthetic.
	query, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	t.Chdir(work)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	git(t, work, "init", "-q", "-b", "main")
	t.Setenv("GIT_COMMITTER_DATE", "2026-12-01T00:00:00Z")
	writeFile(t, filepath.Join(work, "BUILD.bazel"), "base\n")
	git(t, work, "add", "BUILD.bazel")
	git(t, work, "commit", "-q", "--date=2026-12-01T00:00:00Z", "-m", "base")
	base := git(t, work, "rev-parse", "HEAD")
	t.Setenv("GIT_COMMITTER_DATE", "2026-12-01T00:40:00Z")
	writeFile(t, filepath.Join(work, "BUILD.bazel"), "changed\n")
	git(t, work, "add", "BUILD.bazel")
	git(t, work, "commit", "-q", "--date=2026-12-01T00:40:00Z", "-m", "change")
	head := git(t, work, "rev-parse", "HEAD")
	t.Setenv("GIT_COMMITTER_DATE", "2026-12-01T00:50:00Z")
	writeFile(t, filepath.Join(work, "BUILD.bazel"), "changed again\n")
	git(t, work, "add", "BUILD.bazel")
	git(t, work, "commit", "-q", "--date=2026-12-01T00:50:00Z", "-m", "second change")
	second := git(t, work, "rev-parse", "HEAD")
	bare := filepath.Join(t.TempDir(), "repo.git")
	git(t, work, "clone", "-q", "--bare", work, bare)
	plan := writeShardPlan(t, `{"head":"`+head+`","shard":[{"entry":"x86-64-1","architecture":"x86-64","groups":[{"configuration":"ci","command":"build","labels_file":"build.txt","count":1},{"configuration":"later","command":"test","labels_file":"test.txt","count":1}]}],"browser":[],"lint":[]}`,
		map[string]string{"build.txt": "//:gen\n", "test.txt": "//:pass_test\n"})
	fixed, held := filepath.Join(work, "fixed.json"), filepath.Join(work, "held.txt")
	writeFile(t, fixed, `{"upload_seconds":100,"cores":{"x86_64":1},"jobs":{"changes":{"start_to_first_action_seconds":20,"analysis_seconds":15},"default":{"start_to_first_action_seconds":120,"analysis_seconds":70}}}`)
	writeFile(t, held, "")
	// Run 2's full artifact cohort supplies every producer in the shard plan.
	made := time.Date(2026, 12, 1, 0, 15, 0, 0, time.UTC)
	var listed []string
	for i, job := range []string{"changes", "shard-x86-64-1", "browser-report"} {
		listed = append(listed,
			listedJSON(int64(20+2*i), 2, "bazel-results-"+job+"-1", gib, made, made.AddDate(0, 0, 90)),
			listedJSON(int64(21+2*i), 2, "bazel-cache-"+job+"-1", gib/2, made, made.AddDate(0, 0, 30)))
	}
	prototype := filepath.Join(work, "prototype-artifacts.json")
	writeFile(t, prototype, pageJSON(len(listed), listed...))
	return replayCLIFixture{
		work: work, base: base, head: head, second: second, bare: bare,
		query: query, plan: plan, fixed: fixed, held: held, prototype: prototype,
	}
}

func (f replayCLIFixture) args(runs, artifacts, estimate string) []string {
	return []string{"bazel-replay", "--since=2026-12-01T00:05:00Z", "--until=2026-12-01T00:30:00Z", "--runs=" + runs,
		"--git-dir=" + f.bare, "--graph=" + f.query, "--shard-plan=" + f.plan, "--held-back=" + f.held,
		"--artifacts=" + artifacts, "--fixed-costs=" + f.fixed, "--cost-out=" + estimate,
		"--prototype-run=2", "--prototype-artifacts=" + f.prototype}
}

func (f replayCLIFixture) mappingRuns(t *testing.T, unknownHead string) string {
	t.Helper()
	// Keep this two-run mapping cohort separate from the fixed three-run/two-merge table.
	rows := []string{
		`{"id":1,"event":"merge_group","run_attempt":1,"head_sha":"` + f.head + `","head_branch":"gh-readonly-queue/main/pr-7-` + f.base + `","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:10:00Z","updated_at":"2026-12-01T00:20:00Z"}`,
	}
	if unknownHead != "" {
		rows = append(rows, `{"id":99,"event":"pull_request","run_attempt":1,"head_sha":"`+unknownHead+`","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:21:00Z","updated_at":"2026-12-01T00:28:00Z","pull_requests":[{"number":9}]}`)
	}
	path := filepath.Join(t.TempDir(), "runs.json")
	writeFile(t, path, fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, len(rows), strings.Join(rows, ",")))
	return path
}

func TestReplayCLIExitsIncompleteForUnmappedRuns(t *testing.T) {
	artifacts := t.TempDir()
	nativeCapture(t, artifacts, "ci", "cold")
	nativeCapture(t, artifacts, "later", "cold")
	f := newReplayCLIFixture(t)
	// A locally present unrelated root has no merge base, despite zero failed fetches.
	git(t, f.work, "checkout", "-q", "--orphan", "unrelated")
	git(t, f.work, "commit", "-q", "--date=2026-12-01T00:50:00Z", "-m", "unrelated root")
	unrelated := git(t, f.work, "rev-parse", "HEAD")
	git(t, f.work, "checkout", "-q", "main")
	git(t, f.work, "--git-dir="+f.bare, "fetch", "-q", "origin", "refs/heads/unrelated:refs/heads/unrelated")
	// The measured control runs before the gap cases, so each case can run alone.
	controlPath := filepath.Join(t.TempDir(), "estimate.json")
	var controlOut, controlErr bytes.Buffer
	if status := execute(t.Context(), f.args(f.mappingRuns(t, ""), artifacts, controlPath), &controlOut, &controlErr); status != 0 {
		t.Fatalf("control exit %d, want 0\nstdout:\n%s\nstderr:\n%s", status, &controlOut, &controlErr)
	}
	data, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	var complete Estimate
	if err := json.Unmarshal(data, &complete); err != nil {
		t.Fatal(err)
	}
	if !complete.Complete || len(complete.Missing) != 0 || complete.Merged != 1 || len(complete.Paths) != 3 {
		t.Fatalf("measured mapping control is incomplete: %+v", complete)
	}
	for _, tc := range []struct {
		name, head string
		status     int
		unfetched  int
	}{
		{name: "missing head", head: strings.Repeat("e", 40), status: 3, unfetched: 1},
		{name: "missing merge base", head: unrelated, status: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "estimate.json")
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), f.args(f.mappingRuns(t, tc.head), artifacts, outPath), &stdout, &stderr)
			if status != tc.status {
				t.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", status, tc.status, &stdout, &stderr)
			}
			data, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			var estimate Estimate
			if err := json.Unmarshal(data, &estimate); err != nil {
				t.Fatal(err)
			}
			if estimate.Complete || len(estimate.Missing) != 1 || !strings.Contains(estimate.Missing[0], "99") || !strings.Contains(estimate.Missing[0], tc.head) {
				t.Errorf("unknown run 99 at %s certified as %+v", tc.head, estimate)
			}
			if !strings.Contains(stdout.String(), "measurement status: incomplete (1 missing inputs)") ||
				!strings.Contains(stdout.String(), "missing:") || !strings.Contains(stdout.String(), tc.head) ||
				!strings.Contains(stdout.String(), "incomplete measurements: these differences cannot decide the 10-point threshold") {
				t.Errorf("unknown run is not an identified measurement gap:\n%s", &stdout)
			}
			if !strings.Contains(stdout.String(), "replayed 1 runs (1 with no tree skipped); 1 merge-group builds merged") ||
				!strings.Contains(stdout.String(), fmt.Sprintf("commits that could not be fetched (GitHub serves them no more, or the fetch failed): %d", tc.unfetched)) {
				t.Errorf("mapping and partial replay counts:\n%s", &stdout)
			}
			if estimate.Merged != complete.Merged || len(estimate.Paths) != len(complete.Paths) {
				t.Errorf("partial estimate has %d merged changes and %d paths; want %d and %d",
					estimate.Merged, len(estimate.Paths), complete.Merged, len(complete.Paths))
			}
			for path, want := range complete.Paths {
				got, ok := estimate.Paths[path]
				if !ok {
					t.Errorf("partial estimate omits path %q", path)
					continue
				}
				if got.PutRequests != want.PutRequests || got.GetRequests != want.GetRequests || got.DownloadedBytes != want.DownloadedBytes {
					t.Errorf("%s: partial request/byte counts changed: got %+v; control %+v", path, got, want)
				}
				if !near(got.StorageByteHours, want.StorageByteHours) || !near(got.StorageGBMonths, want.StorageGBMonths) ||
					!near(got.StorageDollars, want.StorageDollars) || !near(got.RequestDollars, want.RequestDollars) ||
					!near(got.EgressDollars, want.EgressDollars) || !near(got.Dollars, want.Dollars) {
					t.Errorf("%s: partial storage/cost figures changed: got %+v; control %+v", path, got, want)
				}
			}
		})
	}
}

func TestReplayDryRunReportsUnmappedRunsWithoutSimulation(t *testing.T) {
	f := newReplayCLIFixture(t)
	head := strings.Repeat("e", 40)
	outPath := filepath.Join(t.TempDir(), "estimate.json")
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), []string{"bazel-replay",
		"--since=2026-12-01T00:05:00Z", "--until=2026-12-01T00:30:00Z",
		"--runs=" + f.mappingRuns(t, head), "--git-dir=" + f.bare, "--dry-run", "--cost-out=" + outPath}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("diagnostic exit %d\nstdout:\n%s\nstderr:\n%s", status, &stdout, &stderr)
	}
	for _, want := range []string{
		"pull-request runs: 1 read, 0 mapped to changed files (0 cancelled, 0 from forks)",
		"merge-group builds: 1 read, 1 mapped to changed files (0 cancelled, 1 merged)",
		"commits that could not be fetched (GitHub serves them no more, or the fetch failed): 1",
		"dry run: no graph, build events or fixed costs read, so no run is simulated",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("diagnostic is missing %q:\n%s", want, &stdout)
		}
	}
	if strings.Contains(stdout.String(), "measurement status:") || strings.Contains(stdout.String(), "replayed ") {
		t.Errorf("mapping-only run certified a simulation:\n%s", &stdout)
	}
	if data, err := os.ReadFile(outPath); !os.IsNotExist(err) {
		t.Errorf("dry run wrote an estimate: %q, error %v", data, err)
	}
}
