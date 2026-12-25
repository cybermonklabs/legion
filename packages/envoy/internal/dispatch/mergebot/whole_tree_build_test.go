package mergebot_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func testWholeTreeBuildBase(t *testing.T) {
	const currentJob = "mbb-current-1-test-p1"
	const baseJob = "mbb-ahead-1-test-p2"
	for _, tc := range []struct {
		name        string
		baseOutcome string
		otherOption bool
		badPart     bool
		github      bool
		otherCommit bool
		lands       bool
	}{
		{name: "base_other_layout_used", baseOutcome: "failed", lands: true},
		{name: "base_options_differ_not_used", baseOutcome: "failed", otherOption: true},
		{name: "base_run_not_accepted_not_used", baseOutcome: "none"},
		{name: "base_run_not_ended_no_wait"},
		{name: "base_github_run_not_used", github: true},
		{name: "base_failed_part_unreadable_not_used", baseOutcome: "failed", badPart: true},
		{name: "base_other_commit_not_used", baseOutcome: "failed", otherCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := markdownWholeTreeRig(t, 1)
			r.setWholeTreeChange(1, wholeTreeDesign)
			r.b.BuildTester = &mergebot.BuildTester{Journal: r.s}
			staging := startWholeTreeBuildStaging(t, r)
			base := wholeTreeLegFile(t)
			if tc.otherOption {
				base.BazelOptions = append(base.BazelOptions, "--test_filter=other")
			}
			var baseID uuid.UUID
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
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildResult, Result: tc.baseOutcome, FailedParts: parts})
				} else {
					appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: baseID, Push: 1, Kind: mergebot.BuildEvidence, Job: baseJob, GroupExit: "3",
						Objects: []mergebot.BuildObjectRef{{Name: mergebot.BuildFailedObject, Generation: 7, Size: 120, SHA256: "unaccepted"}}})
				}
			}
			appendWholeTreeBuildEvent(t, r, mergebot.BuildEvent{Staging: staging.ID, Push: 1, Kind: mergebot.BuildResult, Result: "failed",
				FailedParts: []mergebot.BuildFailedPart{{Job: currentJob, File: wholeTreeLegFile(t)}}})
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
			if !tc.lands {
				if len(push[0].BaseRuns) != 0 {
					t.Fatalf("verdict named ineligible base runs: %+v", push[0].BaseRuns)
				}
				return
			}
			data, err := json.Marshal(push[0].BaseRuns)
			if err != nil {
				t.Fatal(err)
			}
			var refs []struct {
				Staging uuid.UUID `json:"staging"`
				Push    int       `json:"push"`
			}
			if err := json.Unmarshal(data, &refs); err != nil || len(refs) != 1 || refs[0].Staging != baseID || refs[0].Push != 1 {
				t.Fatalf("build verdict's base runs %s, %v; want %s/1", data, err, baseID)
			}
		})
	}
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
