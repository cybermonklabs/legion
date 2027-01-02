//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
)

// TestATestersVerdictLeavesTestReportedChecksToTheirOwnFix runs one story on real Dispatch for
// each answer of CI's test reports: an implementer reports its work on the pull request, a tester
// attests it at the same head, CI's stored test reports declare one check there and the real
// settler derives its state from them, and a person records the other check's result. A
// test_not_run, test_fail or test_unknown answer neither holds nor fails the tester, alone or beside
// a genuine failure of the other check, which alone the report names and which alone returns the
// work with that receipt. Only test_fail starts the producer's own CI fix, which names the declared
// check and leaves the tester's pass on the replaced work stale.
func TestATestersVerdictLeavesTestReportedChecksToTheirOwnFix(t *testing.T) {
	t.Parallel()
	const declaredCheck, manualCheck, declaringTest = "test-declared-proof", "manual-proof", "//pkg:declares_test"
	for _, declared := range []struct {
		name, state, reason string
		outcomes            []string
		fix                 bool
	}{
		{name: "test_not_run", state: "no", reason: "no_result", outcomes: []string{"not_run"}},
		{name: "test_fail", state: "no", reason: "fail", outcomes: []string{"fail"}, fix: true},
		{name: "test_unknown", state: "unknown", reason: "pass_and_fail", outcomes: []string{"fail", "pass"}},
	} {
		for _, genuine := range []bool{false, true} {
			name := declared.name + "_alone"
			if genuine {
				name = declared.name + "_beside_a_genuine_failure"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := testserver.NewTaskSettlementFixture(t,
					map[string]any{"id": "work", "role": "implementer", "merges": false},
					map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
				testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock(manualCheck, apitest.CiCheckOrdinary, "A person exercises the change at the head.")+"\n"+
						apitest.CheckStatesBlock(declaredCheck, apitest.CiCheckOrdinary, "The declaring test proves the change at the head."))
				testserver.AwaitSettledDocuments(t, f.Database)
				revision := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), declaredCheck).Version
				callers, err := f.Database.Pool.Leases()
				if err != nil {
					t.Fatalf("open the settlement lease pool: %v", err)
				}
				leases, err := callers.For("test-reported checks")
				if err != nil {
					t.Fatalf("reserve the settlement lease: %v", err)
				}
				settler := apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(f.Served)), leases,
					testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})

				producer := f.Worker(t, "session-implementer")
				work := f.Take(t, "work", f.Team)
				original := f.ReportFor(t, work, f.ConfirmAt(t, work, producer, apitest.TaskWorkflowHead), producer, report.Facts{
					Summary: "Produced the work", Commit: apitest.TaskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
				test := f.Take(t, "test", f.Team)
				tester := f.Worker(t, "session-tester")
				receipt := f.ReportFor(t, test, f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead), tester,
					report.Facts{Summary: "Ran the checks", Body: "{}"})

				var project string
				if err := f.Database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, f.Issue.Key).Scan(&project); err != nil {
					t.Fatalf("read the project of %s: %v", f.Issue.Key, err)
				}
				for i, outcome := range declared.outcomes {
					run := int64(801 + i)
					stored := cireport.Report{
						Project: project, Repository: apitest.SettlementRepo, RepositoryID: 7001, RepositoryOwnerID: 7002,
						Commit: apitest.TaskWorkflowHead, TestedCommit: apitest.MergeCommit, Workflow: ".github/workflows/ci.yaml",
						Publisher: ".github/workflows/test-report.yaml", Event: "pull_request", Ref: fmt.Sprintf("refs/pull/%d/merge", apitest.SettlementPull),
						CheckRunID: run, RunID: run, RunAttempt: 1, RunKind: "pull_request", Branch: "legion/work",
						PullRequest: apitest.SettlementPull, PayloadSHA256: fmt.Sprintf("%064x", run), Payload: []byte("{}"),
					}
					if err := pgx.BeginFunc(t.Context(), f.Database.Pool, func(tx pgx.Tx) error {
						_, _, err := cireport.Insert(t.Context(), tx, stored, []cireport.Binding{{
							Issue: f.Issue.Key, Block: declaredCheck, Revision: revision, TestID: declaringTest, Outcome: outcome, Branch: "legion/work"}})
						return err
					}); err != nil {
						t.Fatalf("store CI's %s report of run %d: %v", outcome, run, err)
					}
				}
				if _, err := f.Database.Pool.Exec(t.Context(), `select check_states_owe($1)`, f.Issue.Key); err != nil {
					t.Fatalf("mark %s owed as the report intake does: %v", f.Issue.Key, err)
				}
				manual := "pass"
				if genuine {
					manual = "fail"
				}
				apitest.WantStatus(t, "record the person's "+manual+" of "+manualCheck, apitest.DispatchRequest(t, f.Handler, http.MethodPost,
					"/api/v1/issues/"+f.Issue.Key+"/results", apitest.ResultBody(manualCheck, manual, apitest.TaskWorkflowHead, nil), "alice"),
					http.StatusCreated)
				testserver.SettleOwedBy(t, f.Database, settler)

				held := f.Workflow(t)
				var published *report.TaskCheck
				for _, set := range held.Checks {
					if set.Repository != apitest.SettlementRepo || set.Head != apitest.TaskWorkflowHead || !set.Current {
						continue
					}
					if i := slices.IndexFunc(set.Checks, func(check report.TaskCheck) bool { return check.ID == declaredCheck }); i >= 0 {
						published = &set.Checks[i]
					}
				}
				if published == nil || published.CI != declared.name || published.State != declared.state ||
					published.Reason != declared.reason || published.Cursor <= 0 {
					t.Fatalf("the settler published %s at the head as %+v from CI's %v reports, want state %s reason %s CI case %s",
						declaredCheck, published, declared.outcomes, declared.state, declared.reason, declared.name)
				}

				want, notPassed := "pass", []string(nil)
				if genuine {
					want, notPassed = "fail", []string{manualCheck}
				}
				f.RequireStoredDecision(t, receipt.ID, want)
				if got := testerAttemptView(t, f, test).ChecksNotPassed; !slices.Equal(got, notPassed) {
					t.Fatalf("beside CI's %s answer the tester's report names checks %v, want %v", declared.name, got, notPassed)
				}
				if apitest.TaskSlotIn(t, held, "work").Attempt != work || apitest.TaskSlotIn(t, held, "test").Attempt != test || len(held.Attempts) != 2 {
					t.Fatalf("CI's %s answer replaced an attempt before the holder asked for a return: %+v", declared.name, held)
				}
				var fixes []string
				for _, failure := range held.CIFailures {
					if failure.Source == work {
						if failure.Fix != "" {
							t.Fatalf("CI's %s answer assigned a fix before the return: %+v", declared.name, failure)
						}
						fixes = append(fixes, failure.Check)
					}
				}
				if declared.fix != slices.Equal(fixes, []string{declaredCheck}) || !declared.fix && len(fixes) != 0 {
					t.Fatalf("CI's %s answer gave the work CI failures %v; the producer's own fix starts only for test_fail: %t",
						declared.name, fixes, declared.fix)
				}

				var findings []string
				if genuine {
					findings = []string{receipt.ID}
				}
				next, wantAttempts := work, 2
				if genuine || declared.fix {
					next = f.TaskWorkflowRig.TakeReturned(t, "work", "", original, findings, fixes...)
					wantAttempts++
				}
				after := f.Workflow(t)
				f.RequireStoredDecision(t, receipt.ID, want)
				if !genuine && apitest.TaskAttemptIn(t, after, test).PassStands == declared.fix {
					t.Fatalf("after CI's %s answer alone the tester's pass stands=%t, want %t", declared.name, declared.fix, !declared.fix)
				}
				returned := apitest.TaskAttemptIn(t, after, next)
				if apitest.TaskSlotIn(t, after, "work").Attempt != next || next != work && returned.Previous != work ||
					apitest.TaskSlotIn(t, after, "test").Attempt != test || len(after.Attempts) != wantAttempts {
					t.Fatalf("CI's %s answer (beside a genuine failure: %t) moved the work %s to %s or the tester wrongly: %+v",
						declared.name, genuine, work, next, after)
				}
				if declared.fix && (returned.FixCheck != declaredCheck || len(after.CIFailures) != 1 ||
					after.CIFailures[0].Source != work || after.CIFailures[0].Fix != next) {
					t.Fatalf("the work's fix %s did not keep CI's failure of %s: attempt=%+v failures=%+v", next, declaredCheck, returned, after.CIFailures)
				}
				if !declared.fix && returned.FixCheck != "" {
					t.Fatalf("CI's %s answer made %s a fix of %s, want no CI fix", declared.name, next, returned.FixCheck)
				}
			})
		}
	}
}
