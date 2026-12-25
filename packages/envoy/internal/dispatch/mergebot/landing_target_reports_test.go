package mergebot_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type landingTargetProof bool

func (p landingTargetProof) Proves(number int, head string, check mergebot.GroupTargetCheck) (selected, passed bool) {
	return true, bool(p) && number == 2 && head == "head-2" && check.Target == "//pkg:test" && check.Test == "TestSpec"
}

func TestMergeBotPostsOnlyWhereTheGroupProvesTheIssuesChecks(t *testing.T) {
	for _, row := range []struct {
		name        string
		proof       mergebot.GroupTargetEvidence
		wantMerges  int
		wantOwnFail bool
	}{
		{name: "reached_missing", proof: landingTargetProof(false), wantOwnFail: true},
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
			if row.wantMerges == 0 && len(github.posts()) != 0 {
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
