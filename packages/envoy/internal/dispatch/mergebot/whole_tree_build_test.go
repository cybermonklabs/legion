package mergebot_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func testWholeTreeBuildBase(t *testing.T) {
	const currentJob = "mbb-current-1-test-p1"
	const baseJob = "mbb-ahead-1-test-p2"
	const viaMain = "main"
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
		lands       bool
		compared    bool
		change      string
		incomplete  bool
		edit        editFiles
	}{
		{name: "base_same_failure_lands", via: viaMain, baseOutcome: "failed", lands: true},
		{name: "main_full_run_used", baseOutcome: "failed", lands: true},
		{name: "base_reordered_records_same", via: viaMain, baseOutcome: "failed", change: "scripts/e2e/lib/start-settings.test.ts", lands: true, edit: func(group, base *mergebot.FailedTargetsFile) {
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
		{name: "base_extra_record_named", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, wholeTreeDesign+"\n@@ -30,2 +30,1 @@\n-    \"//example:removed\",")
		}},
		{name: "repeated_record_named", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, _ *mergebot.FailedTargetsFile) {
			group.Targets[0].Records = append(group.Targets[0].Records, group.Targets[0].Records[0])
		}},
		{name: "moved_hunk_named", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			base.Targets[0].Records[0] = wholeTreeDesign + "\n@@ first\n+same line"
			base.Targets[0].Records = append(base.Targets[0].Records, wholeTreeLauncher+"\n@@ first\n+other line")
			group.Targets[0].Records[0] = wholeTreeLauncher + "\n@@ first\n+same line"
		}},
		{name: "empty_records_not_same", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			dropRecords(group, base)
			sameNeighbour(group, base)
		}},
		{name: "unplaced_line_not_same", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			dropRecords(group, base)
			group.Reason = "Gazelle output contains a line before its first diff"
			sameNeighbour(group, base)
		}},
		{name: "build_failure_not_left_out", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Status, target.Class, target.Exit, target.Log = "FAILED_TO_BUILD", "spawn.NON_ZERO_EXIT", 1, "compiler exited with an error"
				target.NamedPaths = nil
			}
			sameNeighbour(group, base)
		}},
		{name: "base_same_failure_drops_defect", via: viaMain, baseOutcome: "failed", change: wholeTreeMarkdown, lands: true},
		{name: "leg_defect_still_incomplete", via: viaMain, baseOutcome: "failed", change: wholeTreeMarkdown, compared: true, incomplete: true,
			edit: func(group, _ *mergebot.FailedTargetsFile) { group.LegDefects = &[]string{"a target ran to no result"} }},
		{name: "leg_list_missing_stays_incomplete", via: viaMain, baseOutcome: "failed", change: wholeTreeMarkdown, compared: true, incomplete: true,
			edit: func(group, _ *mergebot.FailedTargetsFile) { group.LegDefects = nil }},
		{name: "ordinary_target_extra_record_names", via: viaMain, baseOutcome: "failed", compared: true, edit: func(group, base *mergebot.FailedTargetsFile) {
			for _, f := range []*mergebot.FailedTargetsFile{group, base} {
				target := &f.Targets[0]
				target.Label, target.WholeTree, target.NamedPaths = "//packages/envoy/testwait:envoy_gofmt_test", false, nil
				target.Records = []string{"gofmt: changed.go"}
			}
			group.Targets[0].Records[0] += "\nadditional.go"
		}},
		{name: "base_invalid_file_not_used", via: viaMain, baseOutcome: "failed", edit: func(_, base *mergebot.FailedTargetsFile) {
			base.Infrastructure = "the remote executor was unavailable"
		}},
		{name: "unlinked_ended_staging_not_used", baseOutcome: "failed"},
		{name: "base_main_runs_disagree_not_used", via: viaMain, baseOutcome: "failed", disagree: true},
		{name: "base_options_differ_not_used", via: viaMain, baseOutcome: "failed", otherOption: true},
		{name: "base_run_not_accepted_not_used", via: viaMain, baseOutcome: "none"},
		{name: "base_github_run_not_used", github: true},
		{name: "base_failed_part_unreadable_not_used", via: viaMain, baseOutcome: "failed", badPart: true},
		{name: "base_other_commit_not_used", via: viaMain, baseOutcome: "failed", otherCommit: true},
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
			tester, _ := mergebot.NewBuildLandingRigForTest(t, r.s, nil)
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
			mainRuns := map[string][]mergebot.BuildRunRef{}
			switch {
			case tc.name == "main_full_run_used":
				baseRun = recordTesterBuildBase(t, r, base)
			case tc.notParent:
				baseRun = recordTesterBuildBaseOn(t, r, base, "not-the-parent")
			case tc.missing:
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
				result := mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildResult, Result: tc.baseOutcome, Bound: true, FailedParts: parts}
				if tc.via == viaMain {
					result.MainCommit, result.MainBase, result.MainTree = sha, "earlier-main", "base-tree"
				}
				appendWholeTreeBuildEvent(t, r, result)
				if tc.via == viaMain {
					mainRuns[staging.BaseSHA] = []mergebot.BuildRunRef{{Staging: baseID, Push: 1}}
				}
				if tc.disagree {
					// A second full run on main at the base, with another failure: the base has no one
					// accepted run, so neither is used.
					otherID := recordWholeTreeBuildBase(t, r, sha, baseJob)
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: otherID, Push: 1, Kind: mergebot.BuildMainIntent,
						MainCommit: sha, MainBase: "earlier-main", MainTree: "base-tree"})
					other := wholeTreeLegFile(t)
					other.Targets[0].Records = append(other.Targets[0].Records, "one more record from the full run on main")
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: otherID, Push: 1, Kind: mergebot.BuildResult, Result: "failed", Bound: true,
						MainCommit: sha, MainBase: "earlier-main", MainTree: "base-tree",
						FailedParts: []mergebot.BuildFailedPart{{Job: baseJob, File: other}}})
					mainRuns[sha] = append(mainRuns[sha], mergebot.BuildRunRef{Staging: otherID, Push: 1})
				}
			}
			if tc.via == viaMain {
				tester.MainRunsAt = func(_ context.Context, _, sha string) ([]mergebot.BuildRunRef, error) {
					return mainRuns[sha], nil
				}
			} else {
				tester.MainRunsAt = r.s.MainBuildRunsAt
			}
			var failed []string
			for _, target := range group.Targets {
				failed = append(failed, target.Label)
			}
			appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: staging.ID, Push: 1, Kind: mergebot.BuildResult, Result: "failed", Bound: true,
				TargetReportsDigest: wholeTreeReportsDigest,
				FailedParts:         []mergebot.BuildFailedPart{{Job: currentJob, File: group, Failed: failed}}})
			journaled := lastBuildJournalRow(t, r)
			r.step(t)
			pushes := 1
			if !tc.lands && !tc.incomplete {
				finishWholeTreeSecondRun(t, r, staging, currentJob, group)
				pushes = 2
			}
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
			second := 0
			if pushes == 2 && len(push) == 2 {
				second = push[1].N
			}
			starts := []string{mergebot.BuildJobIntent, mergebot.BuildJobCreated, mergebot.BuildJobUnknown}
			for _, row := range buildJournalRowsAfter(t, r, journaled) {
				own := row.Repo == stagingRepo && row.Staging == staging.ID.String() && (row.Push == 1 || row.Push == int64(second))
				if !own || row.Kind == mergebot.BuildMainIntent || (row.Push == 1 && slices.Contains(starts, row.Kind)) {
					t.Errorf("the step wrote build journal row %+v: a main build start, a Job start for push 1, or a write to a run other than staging %s push 1 or its second run; want no run started for the base %s",
						row, staging.ID, staging.BaseSHA)
				}
			}
			for _, name := range mergebot.BuildJobCreatesForTest(t, tester) {
				if ref, _ := mergebot.BuildPlanCheckoutForTest(t, tester, name); second == 0 || ref != ended.SHA {
					t.Errorf("the manager created Job %s at %q; want only Jobs of the staging's second run, at its commit %s, and none for the base %s",
						name, ref, ended.SHA, staging.BaseSHA)
				}
			}
			if len(push) != pushes || push[0].Run != 0 || push[0].SentAt.IsZero() ||
				len(r.builder.sent) != pushes || r.builder.sent[0].Ref != push[0].Ref || r.builder.sent[0].Base != staging.BaseSHA {
				t.Fatalf("pushes %+v, worker pushes %+v; want the tested staging push and only a second run of a new failure", push, r.builder.sent)
			}
			if second != 0 && (push[1].Reason != mergebot.PushSecondRun || r.builder.sent[1].Ref != push[1].Ref || r.builder.sent[1].Base != staging.BaseSHA) {
				t.Fatalf("second push %+v, worker push %+v; want the staging's second run, at its own commit", push[1], r.builder.sent[1])
			}
			if len(push[0].BaseRuns) != 0 {
				t.Fatalf("the push named the GitHub base runs %+v", push[0].BaseRuns)
			}
			builds := recordedBaseBuilds(t, r, staging.ID)
			want := 0
			if tc.lands || tc.compared {
				want = 1
			}
			if len(builds) != want || (want == 1 && builds[0] != baseRun) {
				t.Fatalf("the recorded cause compared the base builds %+v; want %d with primary base %v", builds, want, baseRun)
			}
		})
	}
}

const wholeTreeReportsDigest = "c4f4cf9ca930cc49fa45fc6b5f3f0c0a65f12ba4d91ece0eaa762287b80126a2"

func finishWholeTreeSecondRun(t *testing.T, r *stagingRig, staging mergebot.Staging, job string, group *mergebot.FailedTargetsFile) {
	t.Helper()
	finishSecondRun(t, r, func(s mergebot.Staging, failed *mergebot.FailedTargetsFile) {
		appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: s.ID, Push: s.Pushes[1].N, Kind: mergebot.BuildResult, Result: "failed", Bound: true,
			TargetReportsDigest: wholeTreeReportsDigest, FailedParts: []mergebot.BuildFailedPart{{Job: job, File: failed}}})
	}, staging, group)
	r.step(t)
}

func recordedBaseBuilds(t *testing.T, r *stagingRig, staging uuid.UUID) []mergebot.BuildRunRef {
	t.Helper()
	events, err := r.s.BuildEvents(t.Context(), stagingRepo, staging, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if compared := cmp.Or(e.Cause, e.BaseComparison); e.Kind == mergebot.BuildEvidence && e.Job == "" && compared != nil {
			return compared.BaseBuilds
		}
	}
	t.Fatalf("the journal of staging %s holds no recorded cause or comparison, so it names no base build either way", staging)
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

type buildJournalRow struct {
	ID                       int64
	Repo, Staging, Kind, Job string
	Push                     int64
}

func lastBuildJournalRow(t *testing.T, r *stagingRig) int64 {
	t.Helper()
	var id int64
	if err := r.p.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_bot_build_journal`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func buildJournalRowsAfter(t *testing.T, r *stagingRig, after int64) []buildJournalRow {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select id, repo, coalesce(staging::text, ''), kind, job, coalesce(push, 0)
		from merge_bot_build_journal where id>$1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (buildJournalRow, error) {
		var j buildJournalRow
		err := row.Scan(&j.ID, &j.Repo, &j.Staging, &j.Kind, &j.Job, &j.Push)
		return j, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return written
}
