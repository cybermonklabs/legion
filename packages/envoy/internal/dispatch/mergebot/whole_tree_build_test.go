package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func testWholeTreeBuildBase(t *testing.T) {
	const currentJob = "mbb-current-1-test-p1"
	const baseJob = "mbb-ahead-1-test-p2"
	const (
		viaMain        = "main"
		viaPredecessor = "predecessor"
	)
	type editFiles func(group, base *mergebot.FailedTargetsFile)
	dropRecords := func(group, _ *mergebot.FailedTargetsFile) {
		group.Targets[0].NamedPaths, group.Targets[0].Records = nil, nil
	}
	sameNeighbour := func(group, base *mergebot.FailedTargetsFile) {
		for _, f := range []*mergebot.FailedTargetsFile{group, base} {
			f.Targets = append(f.Targets, mergebot.FailedTarget{Label: "//packages/envoy/testwait:envoy_gofmt_test", Status: "FAILED",
				Inputs: []string{"packages/envoy/testwait/BUILD.bazel"}, Records: []string{"gofmt: changed.go"}})
		}
	}
	for _, tc := range []struct {
		name        string
		via         string
		baseOutcome string
		otherOption bool
		badPart     bool
		github      bool
		otherCommit bool
		otherBase   bool
		notParent   bool
		missing     bool
		disagree    bool
		mainPassed  bool
		lands       bool
		compared    bool
		change      string
		incomplete  bool
		edit        editFiles
	}{
		{name: "base_same_failure_lands", via: viaPredecessor, baseOutcome: "failed", lands: true},
		{name: "main_full_run_used", via: viaMain, baseOutcome: "failed", lands: true},
		{name: "base_reordered_records_same", via: viaPredecessor, baseOutcome: "failed", change: "scripts/e2e/lib/start-settings.test.ts", lands: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Label, target.NamedPaths = wholeTreeBiome, []string{"scripts/e2e/lib/start-settings.test.ts"}
				target.Records = make([]string, 586)
				for i := range target.Records {
					target.Records[i] = fmt.Sprintf("scripts/e2e/lib/start-settings.test.ts:%d:2 lint/style", i+1)
				}
			}
			slices.Reverse(base.Targets[0].Records)
		}},
		{name: "base_extra_record_named", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, wholeTreeDesign+"\n@@ -30,2 +30,1 @@\n-    \"//example:removed\",")
		}},
		{name: "repeated_record_named", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, group.Targets[0].Records[0])
		}},
		{name: "moved_hunk_named", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			base.Targets[0].Records[0] = wholeTreeDesign + "\n@@ first\n+same line"
			base.Targets[0].Records = append(base.Targets[0].Records, wholeTreeLauncher+"\n@@ first\n+other line")
			group.Targets[0].Records[0] = wholeTreeLauncher + "\n@@ first\n+same line"
		}},
		{name: "empty_records_not_same", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			dropRecords(group, base)
			sameNeighbour(group, base)
		}},
		{name: "unplaced_line_not_same", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			dropRecords(group, base)
			group.Reason = "Gazelle output contains a line before its first diff"
			sameNeighbour(group, base)
		}},
		{name: "build_failure_not_left_out", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Status, target.Class, target.Exit, target.Log = "FAILED_TO_BUILD", "spawn.NON_ZERO_EXIT", 1, "compiler exited with an error"
				target.NamedPaths = nil
			}
			sameNeighbour(group, base)
		}},
		{name: "base_same_failure_drops_defect", via: viaPredecessor, baseOutcome: "failed", change: wholeTreeMarkdown, lands: true},
		{name: "leg_defect_still_incomplete", via: viaPredecessor, baseOutcome: "failed", change: wholeTreeMarkdown, compared: true, incomplete: true,
			edit: func(group, _ *mergebot.FailedTargetsFile) { group.LegDefects = &[]string{"a target ran to no result"} }},
		{name: "leg_list_missing_stays_incomplete", via: viaPredecessor, baseOutcome: "failed", change: wholeTreeMarkdown, compared: true, incomplete: true,
			edit: func(group, _ *mergebot.FailedTargetsFile) { group.LegDefects = nil }},
		{name: "ordinary_target_extra_record_names", via: viaPredecessor, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Label, target.WholeTree, target.NamedPaths = "//packages/envoy/testwait:envoy_gofmt_test", false, nil
				target.Records = []string{"gofmt: changed.go"}
			}
			group.Targets[0].Records[0] += "\nadditional.go"
		}},
		{name: "base_other_layout_used", via: viaMain, baseOutcome: "failed", lands: true},
		{name: "base_invalid_file_not_used", via: viaMain, baseOutcome: "failed", edit: func(_, base *mergebot.FailedTargetsFile) {
			base.Infrastructure = "the remote executor was unavailable"
		}},
		{name: "unlinked_ended_staging_not_used", baseOutcome: "failed"},
		{name: "base_sources_disagree_not_used", via: viaPredecessor, baseOutcome: "failed", disagree: true},
		{name: "base_pass_disagrees_with_predecessor_failure", via: viaPredecessor, baseOutcome: "failed", mainPassed: true},
		{name: "base_options_differ_not_used", via: viaMain, baseOutcome: "failed", otherOption: true},
		{name: "base_run_not_accepted_not_used", via: viaMain, baseOutcome: "none"},
		{name: "base_run_not_ended_no_wait", via: viaPredecessor},
		{name: "base_github_run_not_used", github: true},
		{name: "base_failed_part_unreadable_not_used", via: viaMain, baseOutcome: "failed", badPart: true},
		{name: "base_other_commit_not_used", via: viaMain, baseOutcome: "failed", otherCommit: true},
		{name: "base_predecessor_other_commit_not_used", via: viaPredecessor, baseOutcome: "failed", otherCommit: true},
		{name: "base_main_other_base_not_used", via: viaMain, baseOutcome: "failed", otherBase: true},
		{name: "base_main_not_parent_not_used", baseOutcome: "failed", notParent: true},
		{name: "base_run_missing_none_started", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markdownWholeTreeRig(t, 1)
			change := wholeTreeDesign
			if tc.change != "" {
				change = tc.change
			}
			r.setWholeTreeChange(1, change)
			tester := &mergebot.BuildTester{Journal: r.s}
			createdJobs := mergebot.RecordBuildJobsForTest(tester)
			r.b.BuildTester = tester
			staging := startWholeTreeBuildStaging(t, r)
			group, base := wholeTreeLegFile(t), wholeTreeLegFile(t)
			if tc.edit != nil {
				tc.edit(group, base)
			}
			if tc.otherOption {
				base.BazelOptions = append(base.BazelOptions, "--test_filter=other")
			}
			var baseRun mergebot.BuildRunRef
			var predecessor mergebot.BuildPredecessor
			mainRuns := map[string][]mergebot.BuildRunRef{}
			switch {
			case tc.missing:
			case tc.name == "main_full_run_used":
				baseRun = recordTesterBuildBase(t, r, base)
			case tc.notParent:
				baseRun = recordTesterBuildBaseOn(t, r, base, "not-the-parent")
			case tc.github:
				const githubRun = 701
				r.recordBaseStagingRun(t, githubRun)
				r.g.failures[githubRun] = wholeTreeFailures(currentJob, base)
			default:
				sha := r.group.BaseSHA
				if tc.otherCommit {
					sha = "some-other-base"
				}
				baseID := recordWholeTreeBuildBase(t, r, sha, baseJob)
				baseRun = mergebot.BuildRunRef{Staging: baseID, Push: 1}
				if tc.via == viaMain {
					intentBase := "earlier-main"
					if tc.otherBase {
						intentBase = "another-parent"
					}
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildMainIntent,
						MainCommit: sha, MainBase: intentBase, MainTree: "base-tree"})
				}
				parts := []mergebot.BuildFailedPart{{Job: baseJob, File: base}}
				if tc.badPart {
					parts = append(parts, mergebot.BuildFailedPart{Job: "mbb-ahead-1-test-p3", DecodeError: "unreadable failed-target file"})
				}
				if tc.baseOutcome != "" {
					result := mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildResult, Result: tc.baseOutcome, FailedParts: parts}
					if tc.via == viaMain {
						result.MainCommit, result.MainBase, result.MainTree = sha, "earlier-main", "base-tree"
					}
					appendWholeTreeBuildEvent(t, r, result)
				} else {
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildEvidence, Job: baseJob, GroupExit: "3",
						Objects:     []mergebot.BuildObjectRef{{Name: mergebot.BuildFailedObject, Generation: 7, Size: 120, SHA256: "unaccepted"}},
						FailedParts: parts})
				}
				switch tc.via {
				case viaMain:
					mainRuns[staging.BaseSHA] = []mergebot.BuildRunRef{{Staging: baseID, Push: 1}}
				case viaPredecessor:
					predecessor = mergebot.BuildPredecessor{Run: baseRun, Commit: sha}
				}
				if tc.disagree || tc.mainPassed {
					otherID := recordWholeTreeBuildBase(t, r, sha, baseJob)
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: otherID, Push: 1, Kind: mergebot.BuildMainIntent,
						MainCommit: sha, MainBase: "earlier-main", MainTree: "base-tree"})
					otherResult := mergebot.BuildEvent{Staging: otherID, Push: 1, Kind: mergebot.BuildResult, Result: "passed",
						MainCommit: sha, MainBase: "earlier-main", MainTree: "base-tree"}
					if !tc.mainPassed {
						other := wholeTreeLegFile(t)
						other.Targets[0].Records = append(other.Targets[0].Records, "one more record from the full run on main")
						otherResult.Result = "failed"
						otherResult.FailedParts = []mergebot.BuildFailedPart{{Job: baseJob, File: other}}
					}
					appendWholeTreeBuildEvent(t, r, otherResult)
					mainRuns[sha] = []mergebot.BuildRunRef{{Staging: otherID, Push: 1}}
				}
			}
			tester.MainRunsAt = func(_ context.Context, _, sha string) ([]mergebot.BuildRunRef, error) {
				return mainRuns[sha], nil
			}
			if tc.name == "main_full_run_used" || tc.notParent {
				tester.MainRunsAt = r.s.MainBuildRunsAt
			}
			tester.PredecessorRunAt = func(_ context.Context, s mergebot.Staging) (mergebot.BuildPredecessor, error) {
				if s.Repo != stagingRepo || s.ID != staging.ID {
					t.Errorf("the predecessor seam was asked about staging %s of %q; want %s of %q", s.ID, s.Repo, staging.ID, stagingRepo)
				}
				return predecessor, nil
			}
			appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: staging.ID, Push: 1, Kind: mergebot.BuildResult, Result: "failed",
				TargetReportsDigest: "c4f4cf9ca930cc49fa45fc6b5f3f0c0a65f12ba4d91ece0eaa762287b80126a2",
				FailedParts:         []mergebot.BuildFailedPart{{Job: currentJob, File: group}}})
			r.step(t)
			switch {
			case tc.lands:
				requireDepartures(t, r, mergebot.StagingLands)
			case tc.incomplete:
				if s := r.first(t); s.Verdict != mergebot.StagingUnknown || len(recoveryLeft(t, r)) != 0 {
					t.Fatalf("the staging ended %q with departures %+v; want it unknown, to run once more alone on main", s.Verdict, recoveryLeft(t, r))
				}
			default:
				requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, group.Targets[0].Label, 1)
			}
			ended := r.first(t)
			push := ended.Pushes
			if len(push) != 1 || push[0].Run != 0 || push[0].SentAt.IsZero() ||
				len(r.builder.sent) != 1 || r.builder.sent[0].Ref != push[0].Ref || r.builder.sent[0].Base != staging.BaseSHA {
				t.Fatalf("pushes %+v, worker pushes %+v; want only the tested staging push", push, r.builder.sent)
			}
			if len(push[0].BaseRuns) != 0 {
				t.Fatalf("the push named the GitHub base runs %+v", push[0].BaseRuns)
			}
			builds := recordedBaseBuilds(t, r, staging.ID)
			want := 0
			switch {
			case tc.disagree:
				want = 2
			case tc.lands || tc.compared:
				want = 1
			}
			if len(builds) != want || (want == 1 && builds[0] != baseRun) {
				t.Fatalf("the recorded cause compared the base builds %+v; want %d with primary base %v", builds, want, baseRun)
			}
			for _, job := range createdJobs() {
				if job.Commit == "" || job.Commit != ended.SHA {
					t.Fatalf("the tester started Job %s (role %q) for commit %q; want Jobs for the staging's commit %q alone, none for its base %q",
						job.Name, job.Role, job.Commit, ended.SHA, staging.BaseSHA)
				}
			}
		})
	}
}

func recordedBaseBuilds(t *testing.T, r *stagingRig, staging uuid.UUID) []mergebot.BuildRunRef {
	t.Helper()
	events, err := r.s.BuildEvents(t.Context(), stagingRepo, staging, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == mergebot.BuildEvidence && e.Job == "" && e.Cause != nil {
			return e.Cause.BaseBuilds
		}
	}
	t.Fatalf("the journal of staging %s holds no recorded cause, so it names no base build either way", staging)
	return nil
}

func startWholeTreeBuildStaging(t *testing.T, r *stagingRig) mergebot.Staging {
	t.Helper()
	ctx := t.Context()
	id := uuid.Must(uuid.NewV7())
	staging := mergebot.Staging{Repo: stagingRepo, ID: id, Group: r.group.ID, BaseSHA: r.group.BaseSHA,
		Members: r.group.Members, Tester: mergebot.TesterBuild, StartedMode: mergebot.ModeStage}
	if ok, err := r.s.StartStaging(ctx, staging, nil); !ok || err != nil {
		t.Fatalf("start build staging: %t, %v", ok, err)
	}
	if ok, err := r.s.RecordStagingBuild(ctx, stagingRepo, id, "sha", "tree", []string{"sha"}); !ok || err != nil {
		t.Fatalf("record staged commit: %t, %v", ok, err)
	}
	return staging
}

func recordWholeTreeBuildBase(t *testing.T, r *stagingRig, sha, failedJob string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings
 (repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,verdict,tester)
 values ($1,$2,$3,'earlier','[]',$4,'base-tree','[]',now()-interval '2 days',now()-interval '1 day','leaves','build')`,
		stagingRepo, id, uuid.New(), sha)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
 values($1,$2,1,$3,'first',now()-interval '2 days')`, stagingRepo, id, fmt.Sprintf("automation/merge-bot-build/%s/1", id))
	if err != nil {
		t.Fatal(err)
	}
	appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: id, Push: 1, Kind: mergebot.BuildJobIntent, Job: "mbb-ahead-1-test-p1", Part: 1, Role: mergebot.BuildRolePart})
	appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: id, Push: 1, Kind: mergebot.BuildJobIntent, Job: failedJob, Part: 2, Role: mergebot.BuildRolePart})
	return id
}

func appendWholeTreeBuildEvent(t *testing.T, r *stagingRig, e mergebot.BuildEvent) {
	t.Helper()
	e.Repo = stagingRepo
	if err := r.s.AppendBuildEvent(t.Context(), e); err != nil {
		t.Fatal(err)
	}
}
