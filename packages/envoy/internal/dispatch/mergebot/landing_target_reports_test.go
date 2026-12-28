package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type landingTargetProof bool

func (p landingTargetProof) Proves(number int, head string, check mergebot.GroupTargetCheck) (selected, passed bool) {
	return true, bool(p) && number == 2 && head == "head-2" && check.Target == "//pkg:test" && check.Test == "TestSpec"
}

type unselectedLandingTargetProof struct{}

func (unselectedLandingTargetProof) Proves(int, string, mergebot.GroupTargetCheck) (bool, bool) {
	return false, false
}

func TestMergeBotPostsOnlyWhereTheGroupProvesTheIssuesChecks(t *testing.T) {
	for _, row := range []struct {
		name        string
		proof       mergebot.GroupTargetEvidence
		wantMerges  int
		wantOwnFail bool
	}{
		{name: "reached_missing", proof: landingTargetProof(false), wantOwnFail: true},
		{name: "target_omitted", proof: unselectedLandingTargetProof{}, wantOwnFail: true},
		{name: "all_proved_pass", proof: landingTargetProof(true), wantMerges: 3},
		{name: "batch_incomplete"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, github, _ := newIssueLandingRig(t, 3)
			staging := r.first(t)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tester='build' where repo=$1 and id=$2`, stagingRepo, staging.ID); err != nil {
				t.Fatal(err)
			}
			resultsAt := r.b.Results
			r.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				results, err := resultsAt(ctx, issue, head, repo, base, number)
				if number == 2 {
					results.Failing = append(results.Failing, "c-exact")
					results.GroupTargets = []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:test", Test: "TestSpec"}}
				}
				return results, err
			}
			r.b.GroupTargets = func(_ context.Context, got mergebot.Staging, n int) (mergebot.GroupTargetEvidence, error) {
				if got.Repo != stagingRepo || got.ID != staging.ID || got.SHA != staging.SHA || n != staging.Pushes[len(staging.Pushes)-1].N {
					t.Fatalf("group proof reads %+v push %d, want staging %s at %s", got, n, staging.ID, staging.SHA)
				}
				return row.proof, nil
			}
			r.step(t)
			if merges := github.merges(); len(merges) != row.wantMerges {
				t.Fatalf("merges = %v, want %d", merges, row.wantMerges)
			}
			if row.wantOwnFail {
				want := []string{"post #1 head-1 failure", "post #2 head-2 failure", "post #3 head-3 failure"}
				if got := github.posts(); !slices.Equal(got, want) {
					t.Fatalf("rejected group's checks = %v, want %v", got, want)
				}
			} else if row.wantMerges == 0 && len(github.posts()) != 0 {
				t.Fatalf("posted before every member had group proof: %v", github.posts())
			}
			var excluded bool
			if err := r.p.QueryRow(t.Context(), `select exists(select from merge_bot_staging_left
where repo=$1 and staging=$2 and number=2 and head='head-2' and reason='own_failure' and test='c-exact')`, stagingRepo, staging.ID).Scan(&excluded); err != nil {
				t.Fatal(err)
			}
			if excluded != row.wantOwnFail {
				t.Fatalf("group check c-exact recorded as own failure: %t, want %t", excluded, row.wantOwnFail)
			}
		})
	}
}

func TestResumedLandingBindsThePreviouslyProvedTargetChecks(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "same checks"
		if changed {
			name = "edited selector"
		}
		t.Run(name, func(t *testing.T) {
			r, github, _ := newIssueLandingRig(t, 3)
			staging := r.first(t)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tester='build' where repo=$1 and id=$2`, stagingRepo, staging.ID); err != nil {
				t.Fatal(err)
			}
			testCase := "TestSpec"
			resultsAt := r.b.Results
			r.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				results, err := resultsAt(ctx, issue, head, repo, base, number)
				if number == 2 {
					results.Failing = append(results.Failing, "c-exact")
					results.GroupTargets = []mergebot.GroupTargetCheck{{ID: "c-exact", Target: "//pkg:test", Test: testCase}}
				}
				return results, err
			}
			proofReads := 0
			r.b.GroupTargets = func(context.Context, mergebot.Staging, int) (mergebot.GroupTargetEvidence, error) {
				proofReads++
				return landingTargetProof(true), nil
			}
			github.lose[1] = true
			r.step(t)
			if got := github.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || proofReads != 1 {
				t.Fatalf("setup merged %v and read proof %d times; want only #1 and one read", got, proofReads)
			}
			if changed {
				testCase = "TestNotInTheAcceptedRun"
			}
			r.step(t)
			if changed {
				if got := github.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) ||
					slices.Contains(github.posts(), "post #2 head-2 success") || landingFailure(t, r) == "" {
					t.Fatalf("landing used an edited check: merges=%v posts=%v failure=%q", got, github.posts(), landingFailure(t, r))
				}
			} else if !landed(t, r) || len(github.merges()) != 3 {
				t.Fatalf("landing did not resume with the original checks: merges=%v failure=%q", github.merges(), landingFailure(t, r))
			}
			if proofReads != 1 {
				t.Fatalf("read the report %d times; want one before the first merge", proofReads)
			}
		})
	}
}
