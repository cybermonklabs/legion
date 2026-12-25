package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The merge bot takes ci from the window's view of a head's checks: the view the window takes from
// Dispatch's CI record of the head (recordWindowView), which its snapshot reads
// (LoadWindowSnapshot). main's rules require ci from GitHub Actions, App 15368
// (seedWindowRepositoryRequiringCI), so a ci success passes the merge bot's gate (mergebot.Ready),
// and a record whose only success is ci-ok, from after contracts.CIOKEvidenceEnd, or that holds no
// ci, leaves the pull request out for ci (LeftOutCheckNotPassed). The facts the test does not hold
// to the gate, GitHub's mergeable answer, the delivery rank and the approval's carry, are given as
// the gate needs them.
func TestTheMergeBotTakesCIAndNotCIOKFromTheWindowsChecks(t *testing.T) {
	t.Parallel()
	after := contracts.CIOKEvidenceEnd.Add(time.Hour)
	for _, row := range []struct {
		name string
		runs []cievidence.CheckRun
		want mergebot.Readiness
	}{
		{name: "a ci success", want: mergebot.Readiness{Ready: true},
			runs: []cievidence.CheckRun{{ID: 100, Name: "ci"}}},
		{name: "a ci-ok success alone", want: mergebot.Readiness{Reason: mergebot.LeftOutCheckNotPassed, Check: "ci"},
			runs: []cievidence.CheckRun{{ID: 101, Name: "ci-ok"}}},
		{name: "a record holding no ci", want: mergebot.Readiness{Reason: mergebot.LeftOutCheckNotPassed, Check: "ci"},
			runs: []cievidence.CheckRun{{ID: 102, Name: "lint"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, mode := range []string{"legacy", "event"} {
				t.Run(mode, func(t *testing.T) {
					t.Parallel()
					pool, ctx := deliveryTestPool(t)
					seedWindowRepositoryRequiringCI(t, ctx, pool)
					seedApprovedSeven(t, ctx, pool, "h1")
					if mode == "legacy" {
						settlement := legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
							wire["generation"] = 1
							delete(wire, "checks_by_app")
							checks := make(map[string]any, len(row.runs))
							for _, run := range row.runs {
								checks[run.Name] = map[string]any{"name": run.Name, "check_run_id": run.ID, "status": "completed",
									"conclusion": "success", "observed_at": after.Format(time.RFC3339), "app_id": "15368"}
							}
							wire["checks"] = checks
						})
						recordWindowSettlement(t, ctx, pool, cistore.SummaryOf(settlement))
					} else {
						head := cievents.Head{Known: true, Generation: 1}
						for _, run := range row.runs {
							run.AppID, run.CheckSuiteID = 15368, 1
							run.Status, run.Conclusion, run.StartedAt = cievidence.RunCompleted, cievidence.ConclusionSuccess, after
							head.Runs = append(head.Runs, run)
						}
						recordWindowView(t, ctx, pool, 7, "h1", head)
					}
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
		})
	}
}
