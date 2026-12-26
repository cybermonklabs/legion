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
	wholeTreeMarkdown = "docs/solutions/github/join-a-job-to-the-ci-router.md"
	wholeTreeDesign   = "packages/design/BUILD.bazel"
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
    "inputs": ["BUILD.bazel", "docs/solutions/github/join-a-job-to-the-ci-router.md", "packages/design/BUILD.bazel"],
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
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, wholeTreeGazelle, 1)
		requireWholeTreeRecord(t, r, mergebot.CauseSplits, []string{wholeTreeGazelle}, nil)
	})
	testWholeTreeNamedPaths(t)
	testWholeTreeExistingBase(t)
	testWholeTreeBuildBase(t)
	t.Run("github_failed_staging_base_match_holds", func(t *testing.T) {
		r := markdownWholeTreeRig(t, 1)
		r.setWholeTreeChange(1, wholeTreeDesign)
		const baseRun = 701
		r.recordBaseStagingRun(t, baseRun)
		r.g.baseRuns = map[int64]mergebot.GroupRun{baseRun: {ID: baseRun, Attempt: 1, Completed: true}}
		r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CICheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure",
			Steps: 1, FailedSteps: 1, FailedInGroupsStep: true}}
		r.g.failures[100] = wholeTreeFailures(mergebot.CICheck, wholeTreeLegFile(t))
		r.g.failures[baseRun] = wholeTreeFailures(mergebot.CICheck, wholeTreeLegFile(t))
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, wholeTreeGazelle, 1)
		requireWholeTreeRecord(t, r, mergebot.CauseLeaves, []string{wholeTreeGazelle}, nil)
	})
}

const (
	wholeTreeLauncher = "packages/daemon/internal/launcher/BUILD.bazel"
	wholeTreeLeg      = "test-arm64 (10)"
)

func testWholeTreeNamedPaths(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		edit       func(*mergebot.FailedTarget)
	}{
		{name: "build_member_named", file: wholeTreeDesign},
		{name: "package_file_member_named", file: "packages/daemon/internal/launcher/new_test.go"},
		{name: "parent_build_member_named", file: "BUILD.bazel"},
		{name: "global_file_member_named", file: "packages/envoy/go.mod"},
		{name: "no_named_paths_reach_as_today", file: wholeTreeMarkdown, edit: func(target *mergebot.FailedTarget) { target.NamedPaths = nil }},
		{name: "unmarked_target_reach_as_today", file: wholeTreeMarkdown, edit: func(target *mergebot.FailedTarget) { target.WholeTree = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markdownWholeTreeRig(t, 1)
			file := wholeTreeLegFile(t)
			target := &file.Targets[0]
			if tc.edit != nil {
				tc.edit(target)
			}
			r.setWholeTreeChange(1, tc.file)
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

func testWholeTreeExistingBase(t *testing.T) {
	type fileEdit func(group, base *mergebot.FailedTargetsFile)
	unread := func(group, _ *mergebot.FailedTargetsFile) {
		group.Targets[0].Records = nil
		group.Targets[0].NamedPaths = nil
	}
	for _, tc := range []struct {
		name, file, leg, inputs                               string
		edit                                                  fileEdit
		main, disagree, running, lands, incomplete, noCompare bool
		attempt                                               int
	}{
		{name: "base_same_failure_lands", lands: true},
		{name: "main_run_file_used", main: true, inputs: `{"migration-base":"previous","fresh":false,"daily-comparison":"false"}`, lands: true},
		{name: "base_reordered_records_same", file: "scripts/e2e/lib/start-settings.test.ts", lands: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.NamedPaths = []string{"scripts/e2e/lib/start-settings.test.ts"}
				target.Records = make([]string, 586)
				for i := range target.Records {
					target.Records[i] = fmt.Sprintf("scripts/e2e/lib/start-settings.test.ts:%d:2 lint/style", i+1)
				}
			}
			slices.Reverse(base.Targets[0].Records)
		}},
		{name: "base_extra_record_named", edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, wholeTreeDesign+": @@ -30,2 +30,1 @@\n-    \"//example:removed\",")
		}},
		{name: "repeated_record_named", edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, group.Targets[0].Records[0])
		}},
		{name: "moved_hunk_named", edit: func(group, base *mergebot.FailedTargetsFile) {
			base.Targets[0].Records[0] = wholeTreeDesign + ": first\n+same line"
			base.Targets[0].Records = append(base.Targets[0].Records, wholeTreeLauncher+": first\n+other line")
			group.Targets[0].Records[0] = wholeTreeLauncher + ": first\n+same line"
		}},
		{name: "empty_records_not_same", edit: unread, noCompare: true},
		{name: "unplaced_line_not_same", edit: func(group, base *mergebot.FailedTargetsFile) {
			unread(group, base)
			group.Reason = "Gazelle output contains a line before its first diff"
		}, noCompare: true},
		{name: "build_failure_not_left_out", edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Status, target.Class, target.Exit, target.Log = "FAILED_TO_BUILD", "spawn.NON_ZERO_EXIT", 1, "compiler exited with an error"
				target.NamedPaths = nil
			}
			group.Targets = append(group.Targets, mergebot.FailedTarget{Label: "//z:other_test", Status: "FAILED", Inputs: []string{"z/BUILD.bazel"}, Records: []string{"new failure"}})
			base.Targets = append(base.Targets, mergebot.FailedTarget{Label: "//z:other_test", Status: "FAILED", Inputs: []string{"z/BUILD.bazel"}, Records: []string{"old failure"}})
		}},
		{name: "base_same_failure_drops_defect", file: wholeTreeMarkdown, lands: true},
		{name: "leg_defect_still_incomplete", file: wholeTreeMarkdown, incomplete: true, edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.LegDefects = &[]string{"a target ran to no result"}
		}},
		{name: "leg_list_missing_stays_incomplete", file: wholeTreeMarkdown, incomplete: true, edit: func(group, _ *mergebot.FailedTargetsFile) { group.LegDefects = nil }},
		{name: "base_other_leg_not_used", leg: "test-arm64 (11)", noCompare: true},
		{name: "legacy_github_base_options_differ_not_used", noCompare: true, edit: func(_, base *mergebot.FailedTargetsFile) {
			base.BazelOptions = []string{"--config=ci", "--test_filter=other"}
		}},
		{name: "base_newest_attempt_used", attempt: 2, edit: func(_, base *mergebot.FailedTargetsFile) {
			base.Targets[0].Records[0] = "another record after rerun"
		}},
		{name: "base_execution_input_not_used", main: true, inputs: `{"job":"test-arm64"}`, noCompare: true},
		{name: "base_request_label_used", main: true, inputs: `{"request_id":"labels-only"}`, lands: true},
		{name: "base_sources_disagree_not_used", disagree: true},
		{name: "base_invalid_file_not_used", noCompare: true, edit: func(_, base *mergebot.FailedTargetsFile) {
			base.Infrastructure = "the remote executor was unavailable"
		}},
		{name: "legacy_github_base_run_not_ended_no_wait", running: true, noCompare: true},
		{name: "ordinary_target_extra_record_names", edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Label, target.WholeTree, target.NamedPaths = "//packages/envoy/testwait:envoy_gofmt_test", false, nil
				target.Records = []string{"gofmt: changed.go"}
			}
			group.Targets[0].Records[0] += "\nadditional.go"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markdownWholeTreeRig(t, 1)
			file, leg := tc.file, tc.leg
			if file == "" {
				file = wholeTreeDesign
			}
			if leg == "" {
				leg = wholeTreeLeg
			}
			r.setWholeTreeChange(1, file)
			group, base := wholeTreeLegFile(t), wholeTreeLegFile(t)
			if tc.edit != nil {
				tc.edit(group, base)
			}
			r.g.failures[100] = wholeTreeFailures(wholeTreeLeg, group)

			const aheadRun, mainRun int64 = 701, 702
			r.g.baseRuns = make(map[int64]mergebot.GroupRun)
			r.g.attemptFailures = make(map[int]map[int64]mergebot.RunFailures)
			var compared []mergebot.BaseRun
			if !tc.main {
				r.recordBaseStagingRun(t, aheadRun)
				attempt := max(1, tc.attempt)
				r.g.baseRuns[aheadRun] = mergebot.GroupRun{ID: aheadRun, Attempt: attempt, Completed: !tc.running}
				r.g.failures[aheadRun] = wholeTreeFailures(leg, base)
				if attempt > 1 {
					r.g.failures[aheadRun] = wholeTreeFailures(leg, wholeTreeLegFile(t))
					r.g.attemptFailures[attempt] = map[int64]mergebot.RunFailures{aheadRun: wholeTreeFailures(leg, base)}
				}
				compared = append(compared, mergebot.BaseRun{Run: aheadRun, Attempt: attempt})
			}
			if tc.main || tc.disagree {
				r.g.baseRuns[mainRun] = mergebot.GroupRun{ID: mainRun, Attempt: 1, Completed: true}
				r.g.mainBaseSHA = r.group.BaseSHA
				r.g.mainRuns = []mergebot.StagingRun{{GroupRun: r.g.baseRuns[mainRun], Branch: "main"}}
				inputs := tc.inputs
				if tc.disagree {
					inputs = `{"request_id":"conflicting"}`
					base = wholeTreeLegFile(t)
					base.Targets[0].Records = append(base.Targets[0].Records, "one more record from main")
				}
				r.g.mainInputs = map[int64]json.RawMessage{mainRun: json.RawMessage(inputs)}
				r.g.failures[mainRun] = wholeTreeFailures(leg, base)
				compared = append(compared, mergebot.BaseRun{Run: mainRun, Attempt: 1})
			}
			if tc.noCompare {
				compared = nil
			}
			r.step(t)
			switch {
			case tc.lands:
				requireDepartures(t, r, mergebot.StagingLands)
				requireWholeTreeRecord(t, r, mergebot.CauseLands, nil, compared)
			case tc.incomplete:
				requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, "", 1)
				requireWholeTreeRecord(t, r, mergebot.CauseSplits, nil, compared)
			default:
				label := group.Targets[0].Label
				requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, label, 1)
				tests := []string{label}
				if tc.name == "build_failure_not_left_out" {
					tests = append(tests, "//z:other_test")
				}
				requireWholeTreeRecord(t, r, mergebot.CauseLeaves, tests, compared)
			}
		})
	}
}
