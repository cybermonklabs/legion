package mergebot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	wholeTreeGazelle  = "//:gazelle_test"
	wholeTreeMarkdown = "README.md"
	wholeTreeDesign   = "packages/design/BUILD.bazel"
	wholeTreeBiome    = "//.github/scripts:check_biome_tree"
)

const markdownWholeTreeFile = `{
  "version": 2,
  "complete": false,
  "reason": "//:gazelle_test has tag no-sandbox",
  "bazel_options": ["--config=ci"],
  "leg_defects": [],
  "global_names": ["go.mod", "go.work"],
  "packages": ["", "packages/design"],
  "targets": [{
    "label": "//:gazelle_test", "status": "FAILED", "whole_tree": true,
    "inputs": ["BUILD.bazel", "README.md", "packages/design/BUILD.bazel"],
    "records": ["packages/design/BUILD.bazel: diff"],
    "named_paths": ["packages/design/BUILD.bazel"],
    "defects": ["no-sandbox"]
  }]
}`

type wholeTreeChanges struct {
	*stagingReads
	files map[int][]string
}

func (r wholeTreeChanges) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{Number: n, Files: r.files[n]}, nil
}

func markdownWholeTreeRig(t *testing.T, numbers ...int) *stagingRig {
	t.Helper()
	members := make([]mergebot.Member, 0, len(numbers))
	for _, n := range numbers {
		members = append(members, mergebot.Member{Number: n, Head: fmt.Sprintf("head-%d", n)})
	}
	r := redGroupRig(t, members, false, zTest)
	r.g.failures[100] = wholeTreeFailures(wholeTreeLeg, wholeTreeLegFile(t))
	r.b.StagingGitHub = wholeTreeChanges{r.g, map[int][]string{1: {wholeTreeMarkdown}, 2: {wholeTreeDesign}}}
	return r
}

func TestMergeBotWholeTreeTarget(t *testing.T) {
	t.Run("markdown_member_not_named", func(t *testing.T) {
		r := markdownWholeTreeRig(t, 1, 2)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, wholeTreeGazelle, 2)
		requireWholeTreeRecord(t, r, mergebot.CauseLeaves, []string{wholeTreeGazelle}, nil)
		r.step(t)
		staged := r.all(t)
		if len(staged) != 2 || !slices.Equal(stagedNumbers(staged[1]), []int{1}) ||
			len(staged[1].Pushes) != 1 || staged[1].Pushes[0].Ref != fmt.Sprintf("automation/merge-bot/%s/1", staged[1].ID) {
			t.Fatalf("stagings = %+v; want a second staging with only the Markdown member", staged)
		}
	})
	t.Run("markdown_single_not_own_failure", func(t *testing.T) {
		r := markdownWholeTreeRig(t, 1)
		r.step(t)
		if s := r.first(t); s.Verdict != mergebot.StagingUnknown || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("the staging ended %q with departures %+v; want it unknown, to run once more alone on main", s.Verdict, recoveryLeft(t, r))
		}
		requireWholeTreeRecord(t, r, mergebot.CauseSplits, []string{wholeTreeGazelle}, nil)
	})
	testWholeTreeNamedPaths(t)
	testWholeTreeBuildBase(t)
	t.Run("github_failed_staging_base_match_holds", func(t *testing.T) {
		for _, job := range []string{mergebot.CICheck, wholeTreeLeg} {
			t.Run(job, func(t *testing.T) {
				r := markdownWholeTreeRig(t, 1)
				r.setWholeTreeChange(1, wholeTreeDesign)
				const baseRun = 701
				r.recordBaseStagingRun(t, baseRun)
				// The job fails, and with it the listed check ci-ok, which sums up the run's jobs.
				r.g.jobs[100] = []mergebot.RunJob{{Name: job, HeadSHA: "sha", Status: "completed", Conclusion: "failure",
					Steps: 1, FailedSteps: 1, FailedInGroupsStep: true},
					{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}}
				r.g.failures[100] = wholeTreeFailures(job, wholeTreeLegFile(t))
				r.g.failures[baseRun] = wholeTreeFailures(job, wholeTreeLegFile(t))
				r.step(t)
				requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, wholeTreeGazelle, 1)
				requireWholeTreeRecord(t, r, mergebot.CauseLeaves, []string{wholeTreeGazelle}, nil)
			})
		}
	})
}

const (
	wholeTreeLauncher = "packages/daemon/internal/launcher/BUILD.bazel"
	wholeTreeLeg      = "test-arm64 (10)"
)

func testWholeTreeNamedPaths(t *testing.T) {
	for _, tc := range []struct {
		name, file, other string
		edit              func(*mergebot.FailedTargetsFile)
	}{
		{name: "build_member_named", file: wholeTreeDesign},
		{name: "package_file_member_named", file: "packages/daemon/internal/launcher/new_test.go"},
		{name: "parent_build_member_named", file: "BUILD.bazel"},
		{name: "global_file_member_named", file: "packages/envoy/go.mod"},
		{name: "biome_config_member_named", file: "biome.json", edit: func(file *mergebot.FailedTargetsFile) {
			target := &file.Targets[0]
			target.Label, target.NamedPaths = wholeTreeBiome, []string{"packages/dispatch/src/app.ts"}
			target.Records = []string{"packages/dispatch/src/app.ts:1:2 lint/style"}
			file.GlobalNames = append(file.GlobalNames, "biome.json")
		}},
		{name: "no_path_declared_files_decide", file: wholeTreeMarkdown, other: "CONTRIBUTING.md", edit: func(file *mergebot.FailedTargetsFile) { file.Targets[0].NamedPaths = nil }},
		{name: "unmarked_target_reach_as_today", file: wholeTreeMarkdown, edit: func(file *mergebot.FailedTargetsFile) { file.Targets[0].WholeTree = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes, numbers := map[int][]string{1: {tc.file}}, []int{1}
			if tc.other != "" {
				changes[2], numbers = []string{tc.other}, append(numbers, 2)
			}
			r := markdownWholeTreeRig(t, numbers...)
			file := wholeTreeLegFile(t)
			if tc.edit != nil {
				tc.edit(file)
			}
			target := &file.Targets[0]
			if slices.Contains(target.Inputs, tc.other) {
				t.Fatalf("the second member's file %s is declared by %s", tc.other, target.Label)
			}
			r.b.StagingGitHub = wholeTreeChanges{r.g, changes}
			r.g.failures[100] = wholeTreeFailures(wholeTreeLeg, file)
			r.step(t)
			requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, target.Label, 1)
			requireWholeTreeRecord(t, r, mergebot.CauseLeaves, []string{target.Label}, nil)
		})
	}
}

func wholeTreeLegFile(t *testing.T) *mergebot.FailedTargetsFile {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal([]byte(markdownWholeTreeFile), &file); err != nil {
		t.Fatal(err)
	}
	file.Packages = append(file.Packages, "packages/daemon/internal/launcher", "packages/dispatch", "packages/envoy/internal/dispatch/api", "packages/pi-legion")
	target := &file.Targets[0]
	target.NamedPaths = append(target.NamedPaths, wholeTreeLauncher, "packages/dispatch/BUILD.bazel", "packages/envoy/internal/dispatch/api/BUILD.bazel", "packages/pi-legion/BUILD.bazel")
	target.Inputs = append(target.Inputs, target.NamedPaths[1:]...)
	target.Records = make([]string, 17)
	for i := range target.Records {
		target.Records[i] = fmt.Sprintf("%s: @@ -%d,1 +%d,2 @@\n+    \"//example:dependency\",", target.NamedPaths[i%len(target.NamedPaths)], i+1, i+1)
	}
	return &file
}

func (r *stagingRig) setWholeTreeChange(n int, file string) {
	r.b.StagingGitHub = wholeTreeChanges{r.g, map[int][]string{n: {file}}}
}

func wholeTreeFailures(leg string, file *mergebot.FailedTargetsFile) mergebot.RunFailures {
	return mergebot.RunFailures{Jobs: []mergebot.FailedJob{{Name: leg, Evidence: mergebot.FailedTargetEvidence{File: file}}}}
}

func requireWholeTreeRecord(t *testing.T, r *stagingRig, verdict mergebot.CauseVerdict, tests []string, refs []mergebot.BaseRun) {
	t.Helper()
	staging := r.first(t)
	causes, err := r.s.RunCausesBetween(t.Context(), stagingRepo, staging.StartedAt, staging.EndedAt.Add(time.Microsecond))
	if err != nil || len(causes) != 1 {
		t.Fatalf("run causes = %+v, %v; want one", causes, err)
	}
	if got := causes[0]; got.Run != 100 || got.Verdict != string(verdict) || !slices.Equal(got.Tests, tests) || !slices.Equal(got.BaseRuns, refs) {
		t.Fatalf("cause = %+v; want run 100, %s, tests %v, base runs %v", got, verdict, tests, refs)
	}
	if len(staging.Pushes) != 1 || staging.Pushes[0].Ref != fmt.Sprintf("automation/merge-bot/%s/1", staging.ID) ||
		!slices.Equal(staging.Pushes[0].BaseRuns, refs) || len(r.builder.sent) != 1 {
		t.Fatalf("pushes = %+v, %d sent; want only the staging push, with base runs %v", staging.Pushes, len(r.builder.sent), refs)
	}
}

func (r *stagingRig) recordBaseStagingRun(t *testing.T, run int64) {
	t.Helper()
	id := uuid.New()
	_, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings
 (repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,verdict)
 values ($1,$2,$3,'earlier','[]',$4,'base-tree','[]',now()-interval '2 days',now()-interval '1 day','lands')`,
		stagingRepo, id, uuid.New(), r.group.BaseSHA)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at,run)
 values($1,$2,1,$3,'first',now()-interval '2 days',$4)`, stagingRepo, id, fmt.Sprintf("automation/merge-bot/%s/1", id), run)
	if err != nil {
		t.Fatal(err)
	}
}
