package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The merge bot takes ci-ok from the window's view of a head's checks: the view the window takes
// from Dispatch's CI record of the head (recordWindowView), which its snapshot reads
// (LoadWindowSnapshot). The repository requires ci-ok (seedWindowRepository), so the view judges it
// as GitHub's required check judges it, by its newest run; contracts.CIOKEvidenceEnd, from which a
// ci-ok run proves no check to the results read, is no part of that judgment. A ci-ok success that
// started after the end passes the merge bot's ci-ok gate (mergebot.Ready), and a record that holds
// no ci-ok leaves the pull request out for ci-ok (LeftOutCIOKNotPassed). So does one whose run of
// ci-ok's job carries another name alone: ci.yaml posts `ci-ok (<why>)`, passing, where its run
// tested nothing at the head, and contracts.NamesCIOK reads it as ci-ok's. The facts the test does
// not hold to the gate, GitHub's mergeable answer, the delivery rank and the approval's carry, are
// given as the gate needs them.
func TestTheMergeBotTakesACIOKSuccessFromAfterTheEvidenceEndFromTheWindowsChecks(t *testing.T) {
	t.Parallel()
	after := contracts.CIOKEvidenceEnd.Add(time.Hour)
	for _, row := range []struct {
		name string
		run  cievidence.CheckRun
		want mergebot.Readiness
	}{
		{name: "a ci-ok success that started after the end", want: mergebot.Readiness{Ready: true},
			run: cievidence.CheckRun{ID: 100, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: after}},
		{name: "a record holding no ci-ok", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed},
			run: cievidence.CheckRun{ID: 101, Name: "lint", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: after}},
		{name: "a record whose run of ci-ok's job carries another name alone", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed},
			run: cievidence.CheckRun{ID: 103, Name: "ci-ok (not tested: the merge window holds this pull request)", AppID: 15368, CheckSuiteID: 1,
				Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: after}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedWindowRepository(t, ctx, pool)
			seedApprovedSeven(t, ctx, pool, "h1")
			recordWindowView(t, ctx, pool, 7, "h1", cievents.Head{Known: true, Generation: 1, Runs: []cievidence.CheckRun{row.run}})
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
