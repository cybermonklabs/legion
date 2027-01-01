package delivery

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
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
		runs []cievidence.CheckRun
		want mergebot.Readiness
	}{
		{name: "a ci-ok success that started after the end", want: mergebot.Readiness{Ready: true},
			runs: []cievidence.CheckRun{{ID: 100, Name: "ci-ok"}}},
		{name: "a record holding no ci-ok", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed, Copied: true},
			runs: []cievidence.CheckRun{{ID: 101, Name: "lint"}}},
		{name: "the ci-ok job posted only qualified names", want: mergebot.Readiness{Reason: mergebot.LeftOutCIOKNotPassed, Copied: true},
			runs: []cievidence.CheckRun{
				{ID: 102, Name: "ci-ok (run 8 tests this head)"},
				{ID: 103, Name: "ci-ok (not tested: the merge window holds this pull request)"},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, mode := range []string{"legacy", "event"} {
				t.Run(mode, func(t *testing.T) {
					t.Parallel()
					pool, ctx := deliveryTestPool(t)
					seedWindowRepository(t, ctx, pool)
					seedApprovedSeven(t, ctx, pool, "h1")
					if mode == "legacy" {
						settlement := legacyWindowAppsRecord(t, "h1", func(wire map[string]any) {
							wire["generation"] = 1
							delete(wire, "checks_by_app")
							checks := make(map[string]any, len(row.runs))
							for _, run := range row.runs {
								checks[run.Name] = map[string]any{"name": run.Name, "check_run_id": run.ID, "status": "completed",
									"conclusion": "success", "observed_at": after.Format(time.RFC3339)}
							}
							wire["checks"] = checks
						})
						recordWindowSettlement(t, ctx, pool, cirecord.SummaryOf(settlement))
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
					got := mergebot.Ready(pr, mergewindow.Admission{Number: 7, Head: "h1", Kind: mergewindow.Free}, mergebot.IssueResults{Read: true}, snapshot.DefaultBranch, snapshot.BaseSHA, 0)
					if got != row.want {
						t.Fatalf("the merge bot reads #7, whose successful checks at h1 are %v, as %+v; want %+v", pr.SuccessfulChecks, got, row.want)
					}
				})
			}
		})
	}
}
