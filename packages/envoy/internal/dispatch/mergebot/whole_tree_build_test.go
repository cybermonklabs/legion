package mergebot_test

import (
	"context"
	"fmt"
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
	for _, tc := range []struct {
		name        string
		via         string
		baseOutcome string
		otherOption bool
		badPart     bool
		github      bool
		otherCommit bool
		disagree    bool
		mainPassed  bool
		lands       bool
	}{
		{name: "base_other_layout_used", via: viaMain, baseOutcome: "failed", lands: true},
		{name: "base_predecessor_used", via: viaPredecessor, baseOutcome: "failed", lands: true},
		{name: "unlinked_ended_staging_not_used", baseOutcome: "failed"},
		{name: "build_base_sources_disagree_not_used", via: viaPredecessor, baseOutcome: "failed", disagree: true},
		{name: "base_pass_disagrees_with_predecessor_failure", via: viaPredecessor, baseOutcome: "failed", mainPassed: true},
		{name: "base_options_differ_not_used", via: viaMain, baseOutcome: "failed", otherOption: true},
		{name: "base_run_not_accepted_not_used", via: viaMain, baseOutcome: "none"},
		{name: "base_run_not_ended_no_wait", via: viaMain},
		{name: "base_github_run_not_used", github: true},
		{name: "base_failed_part_unreadable_not_used", via: viaMain, baseOutcome: "failed", badPart: true},
		{name: "base_other_commit_not_used", via: viaMain, baseOutcome: "failed", otherCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markdownWholeTreeRig(t, 1)
			r.setWholeTreeChange(1, wholeTreeDesign)
			tester := &mergebot.BuildTester{Journal: r.s}
			r.b.BuildTester = tester
			staging := startWholeTreeBuildStaging(t, r)
			base := wholeTreeLegFile(t)
			if tc.otherOption {
				base.BazelOptions = append(base.BazelOptions, "--test_filter=other")
			}
			var baseID uuid.UUID
			predecessor := map[string]mergebot.BuildRunRef{}
			mainRuns := map[string][]mergebot.BuildRunRef{}
			if tc.github {
				const githubRun = 701
				r.recordBaseStagingRun(t, githubRun)
				r.g.baseRuns = map[int64]mergebot.GroupRun{githubRun: {ID: githubRun, Attempt: 1, Completed: true}}
				r.g.failures[githubRun] = wholeTreeFailures(currentJob, base)
			} else {
				sha := r.group.BaseSHA
				if tc.otherCommit {
					sha = "some-other-base"
				}
				baseID = recordWholeTreeBuildBase(t, r, sha, baseJob)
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
						Objects: []mergebot.BuildObjectRef{{Name: mergebot.BuildFailedObject, Generation: 7, Size: 120, SHA256: "unaccepted"}}})
				}
				switch tc.via {
				case viaMain:
					mainRuns[staging.BaseSHA] = []mergebot.BuildRunRef{{Staging: baseID, Push: 1}}
				case viaPredecessor:
					predecessor[sha] = mergebot.BuildRunRef{Staging: baseID, Push: 1}
				}
				if tc.disagree || tc.mainPassed {
					otherID := recordWholeTreeBuildBase(t, r, sha, baseJob)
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
			tester.PredecessorRunAt = func(_ context.Context, s mergebot.Staging) (mergebot.BuildRunRef, error) {
				if s.Repo != stagingRepo || s.ID != staging.ID {
					t.Errorf("the predecessor seam was asked about staging %s of %q; want %s of %q", s.ID, s.Repo, staging.ID, stagingRepo)
				}
				return predecessor[s.BaseSHA], nil
			}
			appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: staging.ID, Push: 1, Kind: mergebot.BuildResult, Result: "failed",
				TargetReportsDigest: "c4f4cf9ca930cc49fa45fc6b5f3f0c0a65f12ba4d91ece0eaa762287b80126a2",
				FailedParts:         []mergebot.BuildFailedPart{{Job: currentJob, File: wholeTreeLegFile(t)}}})
			r.step(t)
			if tc.lands {
				requireDepartures(t, r, mergebot.StagingLands)
			} else {
				requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, wholeTreeGazelle, 1)
			}
			push := r.first(t).Pushes
			if len(push) != 1 || push[0].Ref != fmt.Sprintf("automation/merge-bot-build/%s/1", staging.ID) ||
				len(r.builder.sent) != 0 {
				t.Fatalf("pushes %+v, builder sent %+v; want only the recorded staging push", push, r.builder.sent)
			}
			if len(push[0].BaseRuns) != 0 {
				t.Fatalf("the push named the GitHub base runs %+v", push[0].BaseRuns)
			}
			builds := recordedBaseBuilds(t, r, staging.ID)
			if !tc.lands {
				want := 0
				if tc.disagree {
					want = 2
				}
				if len(builds) != want {
					t.Fatalf("the recorded cause compared the base builds %+v; want %d of them", builds, want)
				}
				return
			}
			if len(builds) != 1 || builds[0].Staging != baseID || builds[0].Push != 1 {
				t.Fatalf("the recorded cause compared the base builds %+v; want %s/1", builds, baseID)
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
	_, err := r.p.Exec(ctx, `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at)
 values($1,$2,1,$3,'first',now())`, stagingRepo, id, fmt.Sprintf("automation/merge-bot-build/%s/1", id))
	if err != nil {
		t.Fatal(err)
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
