package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The merge bot takes ci-ok from the window's stored checks of a head: the settlement the listener
// publishes from its CI record (cistore.SummaryOf), which the window stores
// (RecordWindowEnvelope) and its snapshot reads (LoadWindowSnapshot). contracts.CIOKEvidenceEnd,
// from which a ci-ok run proves no check to the results read, is no part of that path: a ci-ok
// success the record observed after it passes the merge bot's ci-ok gate (mergebot.Ready), and a
// settlement that holds no ci-ok leaves the pull request out for ci-ok (LeftOutCIOKNotPassed). So
// does one whose runs of ci-ok's job carry other names alone: ci.yaml posts `ci-ok (<why>)`,
// passing, where its run tested nothing at the head, and contracts.NamesCIOK reads it as ci-ok's.
// The facts the test does not hold to the gate, GitHub's mergeable answer, the delivery rank and
// the approval's carry, are given as the gate needs them.
func TestTheMergeBotTakesACIOKSuccessFromAfterTheEvidenceEndFromTheWindowsChecks(t *testing.T) {
	t.Parallel()
	after := contracts.CIOKEvidenceEnd.Add(time.Hour).Format(time.RFC3339)
	for _, row := range []struct {
		name   string
		checks map[string]cistore.Check
		want   mergebot.Readiness
	}{
		{name: "a ci-ok success the record observed after the end", want: mergebot.Readiness{Ready: true},
			checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 100, Status: "completed", Conclusion: "success", ObservedAt: after}}},
		{name: "a settlement holding no ci-ok", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed},
			checks: map[string]cistore.Check{"lint": {Name: "lint", CheckRunID: 101, Status: "completed", Conclusion: "success", ObservedAt: after}}},
		{name: "a settlement whose runs of ci-ok's job carry other names alone", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed},
			checks: map[string]cistore.Check{
				"ci-ok (run 8 tests this head)": {Name: "ci-ok (run 8 tests this head)", CheckRunID: 102, Status: "completed", Conclusion: "success", ObservedAt: after},
				"ci-ok (not tested: the merge window holds this pull request)": {Name: "ci-ok (not tested: the merge window holds this pull request)",
					CheckRunID: 103, Status: "completed", Conclusion: "success", ObservedAt: after},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			seedApprovedSeven(t, ctx, pool, "h1")
			settlement := cistore.SummaryOf(cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "h1", Generation: 1, Checks: row.checks})
			recordWindowSettlement(t, ctx, pool, settlement)
			snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, pool, "acme/widgets", time.Now())
			if err != nil {
				t.Fatalf("LoadWindowSnapshot: %v", err)
			}
			var pr mergewindow.PullRequest
			for _, held := range snapshot.PullRequests {
				if held.Number == 7 {
					pr = held
				}
			}
			if pr.Number != 7 || pr.ChecksHead != "h1" {
				t.Fatalf("the snapshot holds no checks of #7 at h1: %+v", snapshot.PullRequests)
			}
			pr.Mergeable = mergewindow.MergeableYes
			pr.Rank = mergewindow.DeliveryRank{Known: true}
			pr.GitHubReadiness = &mergewindow.GitHubReadiness{
				Head: pr.Head, Base: snapshot.BaseSHA, BaseRef: pr.BaseRef, Review: "APPROVED", Conflict: mergewindow.MergeableYes,
				Rules: &mergewindow.GitHubReadinessRules{Ref: pr.BaseRef, Required: snapshot.RequiredChecks,
					Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}}}},
				HeadChecks:  &mergewindow.GitHubReadinessChecks{Commit: pr.Head},
				MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "test-merge"},
			}
			for _, name := range pr.SuccessfulChecks {
				pr.GitHubReadiness.HeadChecks.Contexts = append(pr.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: name, App: 15368, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"})
			}
			got := mergebot.Ready(pr, mergewindow.Admission{Number: 7, Head: "h1", Kind: mergewindow.Free}, mergebot.IssueResults{Read: true}, snapshot.DefaultBranch, snapshot.BaseSHA)
			if got != row.want {
				t.Fatalf("the merge bot reads #7, whose successful checks at h1 are %v, as %+v; want %+v", pr.SuccessfulChecks, got, row.want)
			}
		})
	}
}
