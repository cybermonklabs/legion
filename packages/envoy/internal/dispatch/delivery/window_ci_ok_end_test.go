package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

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
			pr.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: "h1"}}
			got := mergebot.Ready(pr, mergewindow.Admission{Number: 7, Head: "h1", Kind: mergewindow.Free}, mergebot.IssueResults{Read: true},
				snapshot.RequiredChecks, snapshot.Rules.CheckApps, snapshot.DefaultBranch, snapshot.ApprovalCheck)
			if got != row.want {
				t.Fatalf("the merge bot reads #7, whose successful checks at h1 are %v, as %+v; want %+v", pr.SuccessfulChecks, got, row.want)
			}
		})
	}
}
