package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReplayCLIDistinguishesCompleteAndIncompleteMeasurements(t *testing.T) {
	// All git traffic stays in repositories created by this test. Compact logs and BEP are
	// recorded captures; only the small run history, shard plan and artifact list are synthetic.
	query, err := filepath.Abs(queryDump)
	if err != nil {
		t.Fatal(err)
	}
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
	bare := filepath.Join(t.TempDir(), "repo.git")
	git(t, work, "clone", "-q", "--bare", work, bare)
	runs := filepath.Join(work, "runs.json")
	writeFile(t, runs, `{"total_count":1,"workflow_runs":[{"id":1,"event":"merge_group","run_attempt":1,"head_sha":"`+head+`","head_branch":"gh-readonly-queue/main/pr-7-`+base+`","status":"completed","conclusion":"success","run_started_at":"2026-12-01T00:10:00Z","updated_at":"2026-12-01T00:20:00Z"}]}`)
	plan := writeShardPlan(t, `{"head":"`+head+`","shard":[{"entry":"x86-64-1","architecture":"x86-64","groups":[{"configuration":"ci","command":"build","labels_file":"build.txt","count":1},{"configuration":"later","command":"test","labels_file":"test.txt","count":1}]}],"browser":[],"lint":[]}`,
		map[string]string{"build.txt": "//:gen\n", "test.txt": "//:pass_test\n"})
	fixed, held := filepath.Join(work, "fixed.json"), filepath.Join(work, "held.txt")
	writeFile(t, fixed, `{"upload_seconds":100,"cores":{"x86_64":1},"jobs":{"changes":{"start_to_first_action_seconds":20,"analysis_seconds":15},"default":{"start_to_first_action_seconds":120,"analysis_seconds":70}}}`)
	writeFile(t, held, "")
	// The change's own full run 2, as gh api lists its artifacts: the results and cache of each
	// job it starts, changes, the plan's one shard and browser-report.
	made := time.Date(2026, 12, 1, 0, 15, 0, 0, time.UTC)
	var listed []string
	for i, job := range []string{"changes", "shard-x86-64-1", "browser-report"} {
		listed = append(listed,
			listedJSON(int64(20+2*i), 2, "bazel-results-"+job+"-1", 4096, made, made.AddDate(0, 0, 90)),
			listedJSON(int64(21+2*i), 2, "bazel-cache-"+job+"-1", 8192, made, made.AddDate(0, 0, 30)))
	}
	prototype := filepath.Join(work, "prototype-artifacts.json")
	writeFile(t, prototype, pageJSON(len(listed), listed...))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "estimate.json")
			argv := []string{"bazel-replay", "--since=2026-12-01T00:05:00Z", "--until=2026-12-01T00:30:00Z", "--runs=" + runs,
				"--git-dir=" + bare, "--graph=" + query, "--shard-plan=" + plan, "--held-back=" + held, "--artifacts=" + tc.artifacts, "--fixed-costs=" + fixed, "--cost-out=" + outPath,
				"--prototype-run=2", "--prototype-artifacts=" + prototype}
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), argv, &stdout, &stderr)
			if status != tc.status {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", status, tc.status, stdout.String(), stderr.String())
			}
			data, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			var estimate Estimate
			if err := json.Unmarshal(data, &estimate); err != nil {
				t.Fatal(err)
			}
			if estimate.Complete != (tc.status == 0) || (len(estimate.Missing) == 0) != estimate.Complete || estimate.Merged != 1 || len(estimate.Paths) != 3 {
				t.Fatalf("CLI evidence certification: %+v", estimate)
			}
		})
	}
}
