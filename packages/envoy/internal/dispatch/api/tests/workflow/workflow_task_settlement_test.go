//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGeneratedMergerWaitsForItsOwnChecksNotAnotherPulls(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	const other = apitest.SettlementPull + 1
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, other, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "record each pull's branch and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = case when number = $3 then 'plain' else 'checked' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, other)
	document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("build", apitest.CiCheckOrdinary+` ci_check="build" branches="checked"`, "Build the protected change.")+"\n"+
			apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary+` branches="checked"`, "Exercise the protected change."))

	implementer := f.Worker(t, "session-scoped-implementer")
	work := f.Take(t, "work", f.Team)
	original := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the intended change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	tester := f.Worker(t, "session-scoped-tester")
	test := f.Take(t, "test", f.Team)
	binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	requireMerger := func(label string, ready bool) {
		t.Helper()
		view := f.Workflow(t)
		merge := false
		for _, slot := range view.Tasks {
			merge = merge || slot.Role == "merger" && slot.Ready
		}
		if merge != ready {
			t.Fatalf("%s: merger ready = %t, want %t: %+v", label, merge, ready, view.Tasks)
		}
	}
	publish := func(checked int, state, reason, ci string, manualFailure ...bool) {
		t.Helper()
		proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", Version: 1, State: "yes"})
		if len(manualFailure) != 0 && manualFailure[0] {
			(*apidelivery.CheckStateAtStateForTest(&proof)), (*apidelivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
		}
		set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
			PullRequests: []int{apitest.SettlementPull, other}, Checks: []string{"build", "proof"},
			States: []apidelivery.CheckStateAtForTest{*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", Version: 1, State: state, Reason: reason, CiCase: ci}), proof}})
		for _, number := range *apidelivery.HeadStatesPullRequestsForTest(&set) {
			scope := workflowstore.PullCheckScope{Repository: apitest.SettlementRepo, Number: number, Branch: "plain", Checks: []string{}}
			if number == checked {
				scope.Branch, scope.Checks = "checked", []string{"build", "proof"}
			}
			(*apidelivery.HeadStatesPullChecksForTest(&set)) = append((*apidelivery.HeadStatesPullChecksForTest(&set)), scope)
		}
		if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	publish(other, "no", "no_result", "not_completed")
	pass := f.ReportFor(t, test, binding, tester, report.Facts{
		Summary: "The tested behavior works", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	requireMerger("a different pull owes the check", true)
	publish(other, "no", "fail", "failure")
	unrelated := f.Workflow(t)
	if len(unrelated.CIFailures) != 0 || apitest.TaskSlotIn(t, unrelated, "work").Attempt != work {
		t.Fatalf("a failed check on pull %d started repair of pull %d: %+v", other, apitest.SettlementPull, unrelated.CIFailures)
	}
	requireMerger("a failed check belongs to a different pull", true)
	publish(other, "no", "fail", "failure", true)
	view := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, view, test); !got.PassStands || got.Report == nil || got.Report.ID != pass.ID ||
		len(view.FailureRounds) != 0 {
		t.Fatalf("a manual failure on pull %d replaced the passing tester report for pull %d: %+v", other, apitest.SettlementPull, view)
	}
	requireMerger("the manual failure belongs to a different pull", true)
	apitest.SeedExec(t, f.Database, "switch the pull branches without changing their head", `
		update pull_request_heads set head_ref = case when number = $3 then 'checked' else 'plain' end
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, apitest.SettlementPull)
	requireMerger("the same head now has a different applicability branch", false)
	publish(apitest.SettlementPull, "no", "no_result", "not_completed")
	requireMerger("the required check is pending on this pull", false)
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), test); !got.PassStands || got.Report == nil || got.Report.ID != pass.ID {
		t.Fatalf("the pending job changed the tester's authored pass: %+v", got)
	}
	publish(apitest.SettlementPull, "no", "fail", "failure")
	requireMerger("the required check failed on this pull", false)
	failed := f.Workflow(t)
	if len(failed.CIFailures) != 1 || failed.CIFailures[0].Source != work || failed.CIFailures[0].Head != apitest.TaskWorkflowHead ||
		failed.CIFailures[0].Fix != "" || apitest.TaskSlotIn(t, failed, "work").Attempt != work {
		t.Fatalf("the failed check did not leave one pending repair on the exact subject: %+v", failed)
	}
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", original, nil, "build")
	if active := f.Workflow(t); len(active.CIFailures) != 1 || active.CIFailures[0].Fix != fix {
		t.Fatalf("the signed return did not assign the exact repair: %+v", active.CIFailures)
	}
	f.ReportFor(t, fix, f.ConfirmAt(t, fix, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Requested a rerun without changing the revision", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	requireMerger("finishing the fix does not pass the failed check", false)
	publish(apitest.SettlementPull, "yes", "", "success")
	requireMerger("the current exact check passed", true)
}

func TestTaskTesterKeepsOnlyThePassOfItsProtectedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"exact delivery", "changed head", "changed branch", "different input", "replaced checks", "revoked tester", "unrelated merge", "unprotected merge",
		"after prune/changed head", "after prune/different input", "after prune/replaced checks", "after prune/revoked tester", "after prune/replaced launch",
		"after prune/attestation becomes a need", "after prune/a recorded defect loses its attestation"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			buildTask := map[string]any{"id": "build", "role": "implementer", "merges": true}
			testerTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}}
			var f testserver.TaskSettlementFixture
			var amendPlan func()
			defectCase := tc == "after prune/a recorded defect loses its attestation"
			if tc == "after prune/attestation becomes a need" || defectCase {
				f = testserver.NewTaskSettlementFixture(t)
				amendPlan = f.SelectSettlementAttestationPlan(t, buildTask, testerTask)
			} else {
				f = testserver.NewTaskSettlementFixture(t, buildTask, testerTask,
					map[string]any{"id": "other", "role": "implementer", "merges": false})
			}
			ctx := t.Context()
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
			apitest.SeedExec(t, f.Database, "record the protected branch for both merge controls", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			apitest.SeedExec(t, f.Database, "attribute the tested pull to this issue", `
				update pull_request_heads set attribution_complete = true, head_ref = 'legion/' || issue_key
				where repo = $1 and number = $2 and issue_key = $3`,
				apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			take := func(task string) string {
				t.Helper()
				if amendPlan == nil {
					return f.Take(t, task, f.Team)
				}
				slot := apitest.TaskSlotIn(t, f.Workflow(t), task)
				grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task+" by its selected block key",
					takeTaskApprovalFixture(t, f.TaskWorkflowRig, task, slot.Key, f.Team), http.StatusOK))
				if grant.Attempt == "" || grant.TeamRun != f.Team {
					t.Fatalf("take %s did not grant the fixture team an attempt: %+v", task, grant)
				}
				return grant.Attempt
			}
			source := take("build")
			author := f.Worker(t, "session-tested-work")
			f.ReportFor(t, source, f.ConfirmAt(t, source, author, apitest.TaskWorkflowHead), author, report.Facts{
				Summary: "The build is ready", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
			test := take("test")
			tester := f.Worker(t, "session-exact-tester")
			binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
			branch := "legion/" + f.Issue.Key
			if tc == "exact delivery" || tc == "changed branch" {
				document := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary+` branches="`+branch+`"`, "Exercise the tested change."))
				set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
					PullRequests: []int{apitest.SettlementPull}, Checks: []string{"proof"},
					States: []apidelivery.CheckStateAtForTest{*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", Version: 1, State: "yes"})},
					PullChecks: []workflowstore.PullCheckScope{
						{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: branch, Checks: []string{"proof"}},
					}})
				if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0,
					*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &document.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{set}})); err != nil {
					t.Fatal(err)
				}
			} else {
				f.PublishAt(t, apitest.TaskWorkflowHead, nil)
			}
			receipt := f.ReportFor(t, test, binding, tester, report.Facts{
				Summary: "I tested the original head", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
			})
			waiting := f.Workflow(t)
			standing := apitest.TaskAttemptIn(t, waiting, test)
			if !standing.PassStands || standing.Decision != "pass" || standing.CheckSerial != 1 ||
				!slices.Equal(standing.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) ||
				len(standing.Independent) != 1 {
				t.Fatalf("before finalization the exact independent tester did not stand at check serial 1: %+v", standing)
			}
			if slot := apitest.TaskSlotIn(t, waiting, "build"); slot.DeliveryReady == nil || *slot.DeliveryReady {
				t.Fatalf("the independent pass must not settle the required merge: %+v", slot)
			}

			finalize := func(number int, head, base, state string) {
				t.Helper()
				now := time.Now()
				merge := ""
				var mergedAt *time.Time
				if state == "merged" {
					merge, mergedAt = strings.Repeat("c", 40), &now
				}
				if err := delivery.UpsertPullRequestHead(ctx, f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: apitest.SettlementRepo, Number: number, HeadSHA: head, HeadRef: branch,
					BaseRef: base, IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: state, MergeCommitSHA: merge, MergedAt: mergedAt, EventAt: &now, CheckedAt: &now,
					VerifiedHeadRepository: apitest.SettlementRepo,
				})); err != nil {
					t.Fatal(err)
				}
			}
			changeInput := func() {
				t.Helper()
				other := f.Take(t, "other", f.Team)
				f.ReportFor(t, other, f.Confirm(t, other, f.Team, author), author,
					report.Facts{Summary: "Other work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
				apitest.SeedExec(t, f.Database, "replace the tester's recorded input for the fault control", `
					update workflow_task_attempt_inputs set input_attempt = $3 where issue_key = $1 and attempt = $2`,
					f.Issue.Key, test, other)
			}
			replaceChecks := func() {
				t.Helper()
				f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "new-check", State: "no", Reason: "no_result", Version: 1}))
			}
			revokeTester := func() {
				t.Helper()
				apitest.SeedExec(t, f.Database, "revoke the launch that reported the pass", `
					update workflow_run_launches set retired = true where issue_key = $1 and run_id = $2 and launch = 1`,
					f.Issue.Key, test)
			}
			afterPrune := strings.HasPrefix(tc, "after prune/")
			head, base, state := apitest.TaskWorkflowHead, "main", "merged"
			switch tc {
			case "changed head":
				head = apitest.LifecycleNextHead
			case "changed branch":
				branch = "renamed"
			case "different input":
				changeInput()
			case "replaced checks":
				replaceChecks()
			case "revoked tester":
				revokeTester()
			case "unrelated merge":
				state = "closed"
				finalize(apitest.SettlementPull+1, apitest.TaskWorkflowHead, "main", "merged")
			case "unprotected merge":
				base = "integration"
			}
			finalize(apitest.SettlementPull, head, base, state)
			before := f.Workflow(t)
			switch tc {
			case "exact delivery", "changed head", "unrelated merge", "unprotected merge":
				if !before.Open || apitest.TaskSlotIn(t, before, "other").Attempt != "" {
					t.Fatalf("the unrelated task did not keep the issue open: %+v", before)
				}
				slot := apitest.TaskSlotIn(t, before, "build")
				if slot.DeliveryReady == nil || *slot.DeliveryReady != (tc == "exact delivery") {
					t.Fatalf("%s: the original attempt %s has wrong delivery standing: %+v", tc, source, slot)
				}
			}
			if (tc == "exact delivery" || afterPrune) && (!apitest.TaskAttemptIn(t, before, source).Delivered ||
				!apitest.TaskAttemptIn(t, before, test).PassStands || len(before.Checks) != 1 || !before.Checks[0].Current) {
				t.Fatalf("before pruning, expected protected delivery and the current tested check set: %+v", before)
			}
			if tc == "changed branch" && (!apitest.TaskAttemptIn(t, before, source).Delivered ||
				apitest.TaskAttemptIn(t, before, test).PassStands || len(before.Checks) != 1 || !before.Checks[0].Current) {
				t.Fatalf("the protected merge changed only the applicability branch: %+v", before)
			}
			pruneMarks := f.ScopeMarks(t)
			if (tc == "exact delivery" || tc == "changed branch") && len(pruneMarks) == 0 {
				t.Fatal("the finalized pull left no applicability wake to prune")
			}
			computed, err := apidelivery.CheckStatesSettlerComputeForTest(f.Settler, ctx, f.Issue.Key)
			if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 0 {
				t.Fatalf("a closed pull is still a live check subject: %d heads, %v", len(apidelivery.CheckStatesComputedHeadsForTest(&computed)), err)
			}
			(*apidelivery.CheckStatesComputedPullScopeOwedForTest(&computed)) = pruneMarks
			for range 2 {
				if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
			}
			after := f.Workflow(t)
			if len(after.Checks) != 0 {
				t.Fatalf("pruning still exposes live check sets: %+v", after.Checks)
			}
			result := apitest.TaskAttemptIn(t, after, test)
			if result.Report == nil || result.Report.ID != receipt.ID || result.Report.Commit != standing.Report.Commit ||
				result.CheckSerial != standing.CheckSerial {
				t.Fatalf("the same report and check serial were not preserved: before %+v, after %+v", standing, result)
			}
			want := tc == "exact delivery" || afterPrune
			if result.PassStands != want || (result.Decision == "pass") != want {
				t.Fatalf("after the live check set was pruned, recorded tester pass stands=%t decision=%q, want standing=%t", result.PassStands, result.Decision, want)
			}
			if !afterPrune {
				return
			}
			requireNoStanding := func(stage string) {
				t.Helper()
				result := apitest.TaskAttemptIn(t, f.Workflow(t), test)
				if result.Report == nil || result.Report.ID != receipt.ID || result.PassStands || result.Decision != "waiting" {
					t.Fatalf("%s should invalidate the retained pass of receipt %s: %+v", stage, receipt.ID, result)
				}
			}
			switch tc {
			case "after prune/changed head":
				finalize(apitest.SettlementPull, apitest.LifecycleNextHead, "main", "merged")
			case "after prune/different input":
				changeInput()
			case "after prune/replaced checks":
				replaceChecks()
				requireNoStanding("publishing a replacement check set")
				if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
				if checks := f.Workflow(t).Checks; len(checks) != 0 {
					t.Fatalf("the replacement set survived pruning: %+v", checks)
				}
			case "after prune/revoked tester":
				revokeTester()
			case "after prune/replaced launch":
				revokeTester()
				apitest.SeedExec(t, f.Database, "record a replacement launch without a tester report", `
					insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					select issue_key, run_id, 2, task, kind, place, start_no, 'session-replacement-tester', gen_random_uuid()
					from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
					f.Issue.Key, test)
				result := apitest.TaskAttemptIn(t, f.Workflow(t), test)
				replacement := result.LatestLaunch()
				if replacement == nil || replacement.Number != 2 || replacement.Session != "session-replacement-tester" {
					t.Fatalf("replacement launch control did not become the latest launch: %+v", replacement)
				}
			case "after prune/attestation becomes a need", "after prune/a recorded defect loses its attestation":
				sourceKey := apitest.TaskSlotIn(t, after, "build").Key
				if !slices.Equal(result.Independent, []string{sourceKey}) {
					t.Fatalf("protected pruning did not preserve independence for %s: %+v", sourceKey, result)
				}
				if !apitest.TaskSlotIn(t, after, "consume").Ready {
					t.Fatal("the current protected tester pass did not satisfy its dependent task")
				}
				if defectCase {
					f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "replacement", State: "no", Reason: "fail", Version: 1}))
					failed := f.Workflow(t)
					if !slices.ContainsFunc(failed.Defects, func(defect workflowstore.TaskDefect) bool {
						return defect.Receipt == receipt.ID && defect.Attempt == source
					}) || !apitest.TaskAttemptIn(t, failed, test).PassStands {
						t.Fatalf("failure did not record the defect against the original delivered work and receipt: %+v", failed.Defects)
					}
				}
				amendPlan()
				read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the historical tester receipt after plan selection",
					f.Call(t, http.MethodGet, "/runs/"+test+"/reports/"+receipt.ID, tester, nil), http.StatusOK))
				if read.ID != receipt.ID || read.Run != test || read.Status != report.Accepted || read.Commit != apitest.TaskWorkflowHead {
					t.Fatalf("plan amendment changed the accepted tester receipt: %+v", read)
				}
				amended := f.Workflow(t)
				pull := apitest.TaskAttemptIn(t, amended, source)
				if !pull.Delivered || pull.TaskKey != sourceKey || apitest.TaskSlotIn(t, amended, "build").Attempt != source || !defectCase && len(amended.Checks) != 0 {
					t.Fatalf("plan amendment changed the delivered result or live checks: source %+v, checks %+v", pull, amended.Checks)
				}
				assertNoStanding := func(stage string) {
					t.Helper()
					got := apitest.TaskAttemptIn(t, f.Workflow(t), test)
					if got.Report == nil || got.Report.ID != receipt.ID || !got.Current || got.TaskKey != result.TaskKey ||
						!slices.Equal(got.Inputs, standing.Inputs) {
						t.Fatalf("%s did not keep the exact tester attempt and its historical inputs: %+v", stage, got)
					}
					if got.PassStands || got.Decision != "waiting" || slices.Contains(got.Independent, sourceKey) {
						t.Errorf("%s kept tester standing or independence for %s: %+v", stage, sourceKey, got)
					}
					state := f.Workflow(t)
					if apitest.TaskSlotIn(t, state, "consume").Ready {
						t.Errorf("%s made downstream work ready using the stale tester receipt", stage)
					}
					if apitest.TaskSlotIn(t, state, "test").Ready {
						t.Errorf("%s made the tester ready to take again before ending its old launch", stage)
					}
				}
				assertNoStanding("selecting the amended plan")
				if defectCase {
					if !slices.ContainsFunc(f.Workflow(t).Defects, func(defect workflowstore.TaskDefect) bool {
						return defect.Receipt == receipt.ID && defect.Attempt == source
					}) {
						t.Fatal("amending the plan erased the defect on the delivered source")
					}
					return
				}
				f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "replacement", State: "yes", Version: 1}))
				checks := f.Workflow(t).Checks
				if len(checks) != 1 || !checks[0].Current || checks[0].Head != apitest.TaskWorkflowHead || checks[0].Serial <= result.CheckSerial {
					t.Fatalf("replacement did not publish a newer current check set at the tested head: %+v", checks)
				}
				assertNoStanding("publishing a newer passing check set")
				path := "/tasks/" + url.PathEscape(result.TaskKey) + "/release/"
				closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the stale tester's exact grant",
					f.Call(t, http.MethodPost, path+"close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": test}), http.StatusOK))
				apitest.WantStatus(t, "open the tester's stale grant after the original session stops",
					f.Call(t, http.MethodPost, path+"open", testserver.TourPerson("alice"), map[string]any{
						"team_run": f.Team, "release_id": closed.ReleaseID, "ended": closed.Launches, "verified_team_stop": true,
					}), http.StatusOK)
				reopened := f.Workflow(t)
				slot := apitest.TaskSlotIn(t, reopened, "test")
				if slot.Attempt != "" || slot.ClosedAt != nil || slot.Key != result.TaskKey {
					t.Fatalf("the exact tester slot did not reopen: %+v", slot)
				}
				if !slot.Ready {
					raw, err := workflowstore.ReadTaskWorkflow(legionkit.TaskDependencyContextForTest(ctx, reopened.Project), f.Database.Pool, f.Issue.Key)
					if err != nil {
						t.Fatal(err)
					}
					_, definition := raw.MatchTask(slot.Key)
					if definition == nil {
						t.Fatalf("the reopened slot has no selected tester definition: %+v", slot)
					}
					inputs, ready := raw.CurrentInputs(*definition)
					t.Fatalf("the reopened tester cannot be taken: %+v, inputs ready=%t %+v, selected %+v, prior %+v",
						slot, ready, inputs, definition, raw.Attempt(test))
				}
				next := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, slot, f.Team)
				after := f.Workflow(t)
				fresh := apitest.TaskAttemptIn(t, after, next)
				old := apitest.TaskAttemptIn(t, after, test)
				if next == test || fresh.Previous != test || !slices.Equal(fresh.Inputs, []workflowstore.AttemptInput{{Attempt: source}}) ||
					old.Report == nil || old.Report.ID != receipt.ID || old.PassStands || len(old.Independent) != 0 {
					t.Fatalf("retake did not preserve the historical report and take the new needs: fresh %+v, historical %+v", fresh, old)
				}
				return
			}
			requireNoStanding(tc)
		})
	}
}

func TestTaskTesterFailureAfterReportOpensOneFailureRound(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	producer := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	produced := f.ReportFor(t, producer, f.ConfirmAt(t, producer, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead,
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)

	ciPending := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, ciPending, proof)
	receipt := f.ReportFor(t, test, testBinding, tester, report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	if before := f.Workflow(t); len(before.FailureRounds) != 0 {
		t.Fatalf("a pending test opened failure rounds: %+v", before.FailureRounds)
	}

	(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, ciPending, proof)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, ciPending, proof)
	opened := f.Workflow(t).FailureRounds
	if len(opened) != 1 || len(opened[0].Members) != 2 || !slices.Contains(opened[0].Members, test) ||
		!slices.Contains(opened[0].Members, review) || !slices.Equal(opened[0].Failed, []string{producer}) {
		t.Fatalf("publishing and replaying the failure opened %+v, want one round holding the tester and reviewer", opened)
	}
	f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Review complete", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	settled := f.Workflow(t)
	if len(settled.FailureRounds) != 1 || settled.FailureRounds[0].ID != opened[0].ID || len(settled.Attempts) != 3 ||
		apitest.TaskSlotIn(t, settled, "join").Attempt != producer {
		t.Fatalf("the owed review changed the return before the daemon requested it: %+v", settled)
	}
	replacement := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, []string{receipt.ID})
	finished := f.Workflow(t)
	if len(finished.FailureRounds) != 0 || len(finished.Attempts) != 4 ||
		apitest.TaskSlotIn(t, finished, "join").Attempt != replacement {
		t.Fatalf("the signed return did not reopen the producer once: %+v", finished)
	}
}

func TestTaskTesterSettlesWhenOnlyVerificationBasisClears(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pass := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pass)
	var basis string
	if err := f.Database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.Issue.Key).Scan(&basis); err != nil || basis == "" {
		t.Fatalf("mark the existing verification basis owed: %q %v", basis, err)
	}
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	events := f.PublishAt(t, apitest.TaskWorkflowHead, &basis, pass)
	if slices.ContainsFunc(events, func(e model.Event) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the fixture changed a check state instead of clearing only the basis: %+v", events)
	}
	var owed bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select basis_owed is not null from check_state_serials where issue_key = $1`, f.Issue.Key).
		Scan(&owed); err != nil || owed {
		t.Fatalf("the verification basis was not cleared: owed=%t err=%v", owed, err)
	}
	f.RequireStoredDecision(t, receipt.ID, "pass")
	if len(events) != 1 || events[0].Type != report.TaskChangedEvent || events[0].IssueKey == nil || *events[0].IssueKey != f.Issue.Key {
		t.Fatalf("settling the stored decision emitted %+v, want one task wake for %s", events, f.Issue.Key)
	}
	workflow := f.Workflow(t)
	if len(workflow.Attempts) != 1 || !workflow.Attempts[0].PassStands || len(workflow.FailureRounds) != 0 {
		t.Fatalf("the current test did not settle after a basis-only publication: %+v", workflow)
	}
}

// TestTaskTesterSettlesAsStaleAfterReleaseOfItsExactInput releases the exact input of a waiting
// tester. A release ends the stopped launch but keeps the input's accepted pass standing (spec.md:213:
// a release waives no evidence; TestTaskStopKeepsItsSelectedPassButRefusesItsLaunchUntilRelease), so
// the tester's inputs stay current and its waiting report settles as pass once its check passes.
func TestTaskTesterSettlesAsStaleAfterReleaseOfItsExactInput(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	joined := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	joinBinding := f.ConfirmAt(t, joined, joiner, apitest.TaskWorkflowHead)
	f.ReportFor(t, joined, joinBinding, joiner, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Tested the original input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	release := testserver.CloseReportedTask(t, f, "join", joined)
	ended := slices.Clone(release.Launches)
	ended[0].BindingID = joinBinding
	apitest.WantStatus(t, "release the exact input before the test checks settle", f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon,
		report.TaskOpenInput{TeamRun: f.Team, ReleaseID: release.ReleaseID, Ended: ended}), http.StatusOK)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1}))
	f.RequireStoredDecision(t, receipt.ID, "pass")
	workflow := f.Workflow(t)
	if input := apitest.TaskAttemptIn(t, workflow, joined); !input.PassStands {
		t.Fatalf("the release dropped the exact input's accepted pass: %+v", input)
	}
	got := apitest.TaskAttemptIn(t, workflow, attempt)
	if !got.PassStands || got.Report == nil || got.Report.ID != receipt.ID {
		t.Fatalf("the tester's report on its released but standing input did not settle as its pass: %+v", got)
	}
}

func TestTaskCIFailureOnFixHeadOpensNewRoundAfterPriorRoundCloses(t *testing.T) {
	const fixedHead = "abcdef0123456789abcdef0123456789abcdef01"
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	original := f.ReportFor(t, producer, f.ConfirmAt(t, producer, worker, apitest.TaskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	failedCI := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failedCI)
	first := f.Workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || first.CIFailures[0].Source != producer ||
		first.CIFailures[0].Fix != "" {
		t.Fatalf("the first CI failure did not record one pending repair: %+v", first)
	}
	prior := first.CIFailures[0]
	firstFix := f.TaskWorkflowRig.TakeReturned(t, "join", "", original, nil, "build")
	fixed := f.ReportFor(t, firstFix, f.ConfirmAt(t, firstFix, worker, apitest.TaskWorkflowHead), worker,
		report.Facts{Summary: "Applied the first CI fix", Verdict: "pass", Commit: fixedHead})
	if closed := f.Workflow(t); len(closed.FailureRounds) != 0 {
		t.Fatalf("the first fix left a round open: %+v", closed.FailureRounds)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, fixedHead, "open", f.Issue.Key)
	f.PublishAt(t, fixedHead, nil, failedCI)
	secondFix := f.TaskWorkflowRig.TakeReturned(t, "join", "", fixed, nil, "build")
	f.PublishAt(t, fixedHead, nil, failedCI)
	after := f.Workflow(t)
	if len(after.CIFailures) != 2 || len(after.FailureRounds) != 1 || len(after.Attempts) != 3 {
		t.Fatalf("the new CI failure and its replay did not open exactly one new fix: %+v", after)
	}
	next := after.CIFailures[1]
	if after.CIFailures[0].Fix != firstFix || next.Source != firstFix || next.Fix != secondFix ||
		next.Fix == firstFix || next.Head != fixedHead || next.Round == prior.Round {
		t.Fatalf("new failure %+v did not start a different round and fix on %s after %+v", next, fixedHead, prior)
	}
}

func TestTaskProducerConsumesCIRecordedBeforeItsReport(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	binding := f.ConfirmAt(t, producer, worker, apitest.TaskWorkflowHead)
	failedCI := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
	events := f.PublishAt(t, apitest.TaskWorkflowHead, nil, failedCI)
	if len(events) == 0 {
		t.Fatal("the fixture did not publish the CI failure")
	}
	if pending := f.Workflow(t); len(pending.CIFailures) != 0 || len(pending.FailureRounds) != 0 {
		t.Fatalf("CI opened a fix before the producer reported its matching revision: %+v", pending)
	}
	facts := report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead}
	first := f.ReportFor(t, producer, binding, worker, facts)
	wantRepositoryID, wantPullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	var repositoryID, pullID int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id from workflow_run_reports where id = $1`,
		first.ID).Scan(&repositoryID, &pullID); err != nil || repositoryID != wantRepositoryID || pullID != wantPullID {
		t.Fatalf("report placement identity = (%d, %d), want (%d, %d): %v", repositoryID, pullID, wantRepositoryID, wantPullID, err)
	}
	if replay := f.ReportFor(t, producer, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("report replay returned %s, want %s", replay.ID, first.ID)
	}
	pending := f.Workflow(t)
	if len(pending.CIFailures) != 1 || len(pending.FailureRounds) != 1 || len(pending.Attempts) != 1 ||
		pending.CIFailures[0].Source != producer || pending.CIFailures[0].Head != apitest.TaskWorkflowHead ||
		pending.CIFailures[0].Fix != "" {
		t.Fatalf("the producer's report did not retain exactly one pending repair from the earlier CI failure: %+v", pending)
	}
	var published int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
		f.Issue.Key, model.CheckStateChangedEventType).Scan(&published); err != nil || published != len(events) {
		t.Fatalf("reporting published %d check events, want the same %d events from the earlier publication: %v", published, len(events), err)
	}

	fix := f.TaskWorkflowRig.TakeReturned(t, "join", "", first, nil, "build")
	after := f.Workflow(t)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || len(after.Attempts) != 2 ||
		after.CIFailures[0].Source != producer || after.CIFailures[0].Head != apitest.TaskWorkflowHead || after.CIFailures[0].Fix != fix {
		t.Fatalf("the signed return did not consume exactly one recorded CI failure: %+v", after)
	}
	f.ReportFor(t, fix, f.ConfirmAt(t, fix, worker, apitest.TaskWorkflowHead), worker,
		report.Facts{Summary: "Fix kept the same revision", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failedCI)
	unchanged := f.Workflow(t)
	if len(unchanged.CIFailures) != 1 || len(unchanged.FailureRounds) != 0 || len(unchanged.Attempts) != 2 {
		t.Fatalf("the same reported revision and check started a second fix: %+v", unchanged)
	}
	for i, result := range []struct{ state, reason, ci string }{
		{state: "yes", ci: "success"},
		{state: "no", reason: "fail", ci: "failure"},
	} {
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
			Check: "build", State: result.state, Reason: result.reason, CiCase: result.ci, Version: i + 2,
		}))
		view := f.Workflow(t)
		if !slices.ContainsFunc(view.Checks, func(set report.TaskCheckSet) bool {
			return set.Head == apitest.TaskWorkflowHead && set.Repository == apitest.SettlementRepo &&
				slices.ContainsFunc(set.Checks, func(check report.TaskCheck) bool { return check.ID == "build" && check.State == result.state })
		}) {
			t.Fatalf("build at %s did not record %s: %+v", apitest.TaskWorkflowHead, result.state, view.Checks)
		}
		if len(view.CIFailures) != 1 || view.CIFailures[0].Fix != fix || len(view.Attempts) != 2 {
			t.Fatalf("build at the same revision recorded %s and changed the fix: %+v", result.state, view.CIFailures)
		}
		t.Logf("build at %s is %s with one fix %s", apitest.TaskWorkflowHead, result.state, fix)
	}
}

func TestAnUnchangedCIFixKeepsTheAuthoredTestPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-unchanged-implementer")
	original := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-unchanged-tester")
	binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1,
	}))
	pass := f.ReportFor(t, test, binding, tester, report.Facts{
		Summary: "Observed the expected behavior", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	failed := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failed)
	pending := f.Workflow(t)
	if len(pending.CIFailures) != 1 || pending.CIFailures[0].Source != work ||
		pending.CIFailures[0].Head != apitest.TaskWorkflowHead || pending.CIFailures[0].Fix != "" {
		t.Fatalf("the required job did not record one pending repair for the tested work: %+v", pending.CIFailures)
	}
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", original, nil, "build")
	view := f.Workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || view.CIFailures[0].Head != apitest.TaskWorkflowHead ||
		view.CIFailures[0].Fix != fix {
		t.Fatalf("the signed return did not open one fix for the tested work: %+v", view.CIFailures)
	}
	if got := apitest.TaskAttemptIn(t, view, test); got.Report == nil || got.Report.ID != pass.ID || got.Decision == "fail" {
		t.Fatalf("the failed CI job supplanted the tester's authored pass: %+v", got)
	}
	f.ReportFor(t, fix, f.ConfirmAt(t, fix, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Inspected the failure without changing the work", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failed)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "yes", CiCase: "success", Version: 1}))
	final := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, final, test); !got.Current || !got.PassStands || got.Report == nil || got.Report.ID != pass.ID {
		t.Fatalf("the passing rerun did not preserve the original test report: %+v", got)
	}
	if len(final.CIFailures) != 1 || len(final.FailureRounds) != 0 || len(final.Attempts) != 3 {
		t.Fatalf("the unchanged fix or its replay started other work: %d fixes, %d rounds, %d attempts",
			len(final.CIFailures), len(final.FailureRounds), len(final.Attempts))
	}
}

func TestUnchangedCIFixNotifiesOnlyItsArchitectWhileTheFailureStands(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name                      string
		passes, fork, leavesScope bool
	}{
		{name: "still failing"},
		{name: "passed before the fix reported", passes: true},
		{name: "still failing through a fork", fork: true},
		{name: "only the sibling still owes the failure", fork: true, leavesScope: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			const forkRepo = "acme-fork/widgets"
			const sibling = apitest.SettlementPull + 1
			var document string
			if example.fork {
				apitest.WriteHead(t, f.Database, forkRepo, sibling, apitest.TaskWorkflowHead, "open", f.Issue.Key)
				apitest.SeedExec(t, f.Database, "record the original pull as read through the fork", `
					update pull_request_heads set read_via = $3, head_ref = 'checked'
					where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, forkRepo)
				apitest.SeedExec(t, f.Database, "give the fork sibling the same required check", `
					update pull_request_heads set head_ref = 'checked'
					where repo = $1 and number = $2`, forkRepo, sibling)
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
				apitest.VerifyFixturePullRepository(t, f.Database, forkRepo, sibling)
				document = testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock("build", apitest.CiCheckOrdinary+` ci_check="unit" branches="checked"`, "Run the unit tests.")).ID
			}
			const architect = "session-unresolved-job-architect"
			apitest.WantStatus(t, "record the issue's assigned architect", f.Call(t, http.MethodPut,
				"/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": architect}}}), http.StatusOK)
			confirmed, err := core.CurrentTaskArchitectForTest(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil || confirmed != architect {
				t.Fatalf("fixture did not prove the assigned architect: %q (%v)", confirmed, err)
			}
			worker := f.Worker(t, "session-unresolved-job-implementer")
			work := f.Take(t, "work", f.Team)
			original := f.ReportFor(t, work, f.ConfirmAt(t, work, worker, apitest.TaskWorkflowHead), worker,
				report.Facts{Summary: "Implemented the work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			const logURL = "https://github.com/example-org/source/actions/runs/21/job/34"
			failed := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure",
				Version: 1, CiJobName: "unit", CiLogURL: logURL})
			publish := func(state apidelivery.CheckStateAtForTest, originalApplies bool) {
				t.Helper()
				if !example.fork {
					f.PublishAt(t, apitest.TaskWorkflowHead, nil, state)
					return
				}
				original := workflowstore.PullCheckScope{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "checked", Checks: []string{"build"}}
				if !originalApplies {
					original.Branch, original.Checks = "plain", []string{}
				}
				set := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{Repo: forkRepo, Head: apitest.TaskWorkflowHead, VerificationVersion: 1,
					PullRequests: []int{apitest.SettlementPull, sibling}, Checks: []string{"build"}, States: []apidelivery.CheckStateAtForTest{state},
					PullChecks: []workflowstore.PullCheckScope{
						original,
						{Repository: forkRepo, Number: sibling, Branch: "checked", Checks: []string{"build"}},
					}})
				if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
					*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{Artifact: &document, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{set}})); err != nil {
					t.Fatal(err)
				}
			}
			publish(failed, true)
			view := f.Workflow(t)
			if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || view.CIFailures[0].Head != apitest.TaskWorkflowHead ||
				view.CIFailures[0].Fix != "" {
				t.Fatalf("no exact pending repair for the reported head: %+v", view.CIFailures)
			}
			jobNotices := func() []taskCIDelivery {
				var selected []taskCIDelivery
				for _, notice := range taskCIFailureDeliveries(t, f) {
					if strings.Contains(notice.Body, logURL) {
						selected = append(selected, notice)
					}
				}
				return selected
			}
			fix := f.TaskWorkflowRig.TakeReturned(t, "work", architect, original, nil, "build")
			if active := f.Workflow(t); len(active.CIFailures) != 1 || active.CIFailures[0].Fix != fix {
				t.Fatalf("the signed return did not assign the exact repair: %+v", active.CIFailures)
			}
			binding := f.ConfirmAt(t, fix, worker, apitest.TaskWorkflowHead)
			if notices := jobNotices(); len(notices) != 0 {
				t.Fatalf("the repair had not reported but the job already had a notice: %+v", notices)
			}
			if example.passes {
				publish(*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "yes", CiCase: "success", Version: 1}), true)
			}
			if example.leavesScope {
				apitest.SeedExec(t, f.Database, "remove the check from the original pull without changing the head", `
					update pull_request_heads set head_ref = 'plain'
					where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
				publish(failed, false)
			}
			facts := report.Facts{Summary: "Inspected the job without changing the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			receipt := f.ReportFor(t, fix, binding, worker, facts)
			if replay := f.ReportFor(t, fix, binding, worker, facts); replay.ID != receipt.ID {
				t.Fatalf("same report replayed with a different receipt: %+v", replay)
			}
			notices := jobNotices()
			if example.passes || example.leavesScope {
				if len(notices) != 0 {
					t.Fatalf("a job no longer failing on the original pull sent an unresolved-failure notice: %+v", notices)
				}
				return
			}
			if len(notices) != 1 || notices[0].Target != "session:"+architect || notices[0].Type != report.Event ||
				!strings.Contains(notices[0].Body, receipt.ID) || !strings.Contains(notices[0].Body, apitest.TaskWorkflowHead) {
				t.Fatalf("the unchanged fix and its replay must send one exact notice to %s: %+v", architect, notices)
			}
		})
	}
}

type taskCIDelivery struct {
	Target  string
	Body    string
	Session string
	Type    string
	EventID int64
}

func taskCIFailureDeliveries(t *testing.T, f testserver.TaskSettlementFixture) []taskCIDelivery {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `
		select m.target, m.body, d.session_id, e.type, e.id
		from messages m
		join message_deliveries d on d.message_id = m.id
		join delivery_intents i on i.post_id = m.id and i.attempt = d.attempt
		join events e on e.id = i.event_id and e.issue_key = m.issue_key
		where m.issue_key = $1
		order by e.seq, m.id
	`, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []taskCIDelivery
	for rows.Next() {
		var notice taskCIDelivery
		if err := rows.Scan(&notice.Target, &notice.Body, &notice.Session, &notice.Type, &notice.EventID); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notices
}

func TestTaskCIActiveFixReceivesEachManualFinding(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	worker := f.Worker(t, "session-ci-findings-implementer")
	workReceipt := f.ReportFor(t, work, f.ConfirmAt(t, work, worker, apitest.TaskWorkflowHead), worker,
		report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
	tester, reviewer := f.Worker(t, "session-ci-findings-tester"), f.Worker(t, "session-ci-findings-reviewer")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	before := f.Workflow(t)
	if len(before.CIFailures) != 1 || before.CIFailures[0].Source != work || before.CIFailures[0].Fix != "" || len(before.FailureRounds) != 1 {
		t.Fatalf("CI did not record exactly one pending return for the held implementation %s: %+v", work, before.CIFailures)
	}
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", workReceipt, nil, "build")
	fixer := f.Worker(t, apitest.TourRecipient)
	fixBinding := f.ConfirmAt(t, fix, fixer, apitest.TaskWorkflowHead)
	view := f.Workflow(t)
	held := apitest.TaskAttemptIn(t, view, fix)
	launch := held.LatestLaunch()
	if !held.Current || held.Report != nil || launch == nil || launch.Session != fixer.Token || held.Previous != work ||
		len(view.CIFailures) != 1 || view.CIFailures[0].Fix != fix {
		t.Fatalf("UNKNOWN: the known recipient does not hold the live fix: %+v", held)
	}
	initialNotices := len(taskCIFailureDeliveries(t, f))
	var queued []model.DeliveryIntent
	for _, finding := range []struct {
		attempt, binding string
		author           testserver.TourCaller
		summary, body    string
	}{
		{test, testBinding, tester, "Independent tester observed a failing case", `{"finding":"specific test finding"}`},
		{review, reviewBinding, reviewer, "Reviewer found a missing edge case", `{"finding":"specific review finding"}`},
	} {
		facts := report.Facts{Summary: finding.summary, Verdict: "fail", FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: finding.body}
		receipt := f.ReportFor(t, finding.attempt, finding.binding, finding.author, facts)
		if replay := f.ReportFor(t, finding.attempt, finding.binding, finding.author, facts); replay.ID != receipt.ID {
			t.Fatalf("the same finding replaced receipt %s with %s", receipt.ID, replay.ID)
		}
		var eventID int64
		if err := f.Database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3`,
			f.Issue.Key, report.Event, receipt.ID).Scan(&eventID); err != nil || eventID == 0 {
			t.Fatalf("UNKNOWN: the accepted finding %s had no exact event: %d %v", receipt.ID, eventID, err)
		}
		var matching []taskCIDelivery
		for _, notice := range taskCIFailureDeliveries(t, f) {
			if notice.EventID == eventID {
				matching = append(matching, notice)
			}
		}
		if len(matching) != 1 || matching[0].Target != "session:"+fixer.Token || matching[0].Session != fixer.Token ||
			!strings.Contains(matching[0].Body, receipt.ID) || !strings.Contains(matching[0].Body, finding.summary) ||
			!strings.Contains(matching[0].Body, finding.body) {
			t.Errorf("manual report %s owed one direct finding to %s with its exact report evidence, got %+v",
				receipt.ID, fixer.Token, matching)
		} else {
			intents, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `event_id = $1 and state = 'pending'`, eventID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: the finding did not remain queued for the active repair: %+v %v", intents, err)
			}
			queued = append(queued, intents[0])
		}
	}
	if after := f.Workflow(t); len(after.CIFailures) != 1 || len(after.Attempts) != len(view.Attempts) ||
		len(after.FailureRounds) != 1 || apitest.TaskSlotIn(t, after, "work").Attempt != fix {
		t.Errorf("manual findings changed the current fix or created another return: %+v", after.CIFailures)
	}
	if notices := taskCIFailureDeliveries(t, f); len(notices) != initialNotices+2 {
		t.Errorf("two findings and their replays changed %d initial notices to %d, want exactly two additional notices", initialNotices, len(notices))
	}
	if len(queued) != 2 {
		return
	}
	relayTaskNoticeAtSendTurn(t, f, queued[0], func() {
		f.ReportFor(t, fix, fixBinding, fixer,
			report.Facts{Summary: "Finished the repairs", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"})
		settled := f.Workflow(t)
		if len(settled.FailureRounds) != 0 || apitest.TaskAttemptIn(t, settled, fix).Report == nil {
			t.Fatalf("UNKNOWN: the live fix's round did not finish: %+v", settled.FailureRounds)
		}
	})
	testserver.RelaySeededIntents(t, f.Served, f.Database, queued[1].PostID)
	for _, intent := range queued {
		delivery, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, intent.PostID, 1)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("finding %s reached a repair after the round finished: %+v %v", intent.PostID, delivery, err)
		}
		retry := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/messages/"+intent.PostID+"/deliveries",
			map[string]any{"delivery": "aside"}, "alice")
		if retry.Code != http.StatusCreated {
			t.Fatalf("UNKNOWN: the signed operator did not reach the mounted retry route: HTTP %d %s", retry.Code, retry.Body)
		}
		retryAttempt := apitest.DecodeBody[model.MessageDelivery](t, retry)
		if retryAttempt.Attempt != 2 || retryAttempt.Delivery != "aside" {
			t.Fatalf("UNKNOWN: the retry did not create the exact new-mode attempt: %+v", retryAttempt)
		}
		attempts, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool,
			`post_kind = 'message' and post_id = $1 and attempt = 2`, intent.PostID)
		if err != nil || len(attempts) != 1 {
			t.Fatalf("UNKNOWN: no exact retry intent for %s: %+v (%v)", intent.PostID, attempts, err)
		}
		retried := attempts[0]
		if intent.EventID == nil || retried.EventID == nil || *retried.EventID != *intent.EventID ||
			retried.EventSeq != intent.EventSeq || retried.DedupeID != intent.DedupeID {
			t.Errorf("the mounted retry lost the automatic finding's source or identity: original %+v, retry %+v", intent, retried)
		}
		testserver.RelaySeededIntents(t, f.Served, f.Database, intent.PostID)
		delivery, err = conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, intent.PostID, retryAttempt.Attempt)
		if err != nil || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
			t.Errorf("the mounted retry delivered a stale automatic finding: %+v (%v)", delivery, err)
		}
	}
}

func relayTaskNoticeAtSendTurn(t *testing.T, f testserver.TaskSettlementFixture, intent model.DeliveryIntent, whileHeld func()) {
	t.Helper()
	for _, statement := range []string{
		`create table notice_claims (intent text not null)`,
		`create function record_notice_claim() returns trigger language plpgsql as $$
			begin insert into notice_claims values (new.id::text); return null; end $$`,
		`create trigger record_notice_claim after update of claimed_at on delivery_intents
			for each row execute function record_notice_claim()`,
	} {
		apitest.SeedExec(t, f.Database, "record each claim of a delivery intent", statement)
	}
	blocked := model.NewSendTurn(nil)
	t.Cleanup(func() { blocked.Release(true) })
	turn := model.NewSendTurn(blocked)
	result := make(chan error, 1)
	go func() {
		_, err := api.ServerBackgroundForTest(f.Served).RelayIntent(t.Context(), intent, turn, model.Fence{})
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the outbox to renew its claim for the prepared delivery", "the held relay", result, func() (bool, bool) {
		var prepared bool
		// The relay claims the intent, renews the claim for the delivery it prepared, and then waits for
		// its turn. It writes the first try only after that turn, so no column tells the two claims apart.
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) >= 2 from notice_claims where intent = $1`,
			intent.ID).Scan(&prepared); err != nil {
			t.Fatal(err)
		}
		return prepared, prepared
	})
	whileHeld()
	blocked.Release(true)
	if err := testwait.Receive(t, "the task notice relay to finish", result); err != nil {
		t.Fatal(err)
	}
}

func TestTaskCIFindingMailboxRetryRequiresActiveRepair(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"active-repair", "finished-repair"} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work := f.Take(t, "work", f.Team)
			implementer := f.Worker(t, "session-mailbox-implementer")
			workReceipt := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
				report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-mailbox-reviewer")
			reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
			view := f.Workflow(t)
			if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || len(view.FailureRounds) != 1 ||
				view.CIFailures[0].Fix != "" {
				t.Fatalf("UNKNOWN: the provider did not record one exact pending repair: %+v", view.CIFailures)
			}
			fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", workReceipt, nil, "build")
			if active := f.Workflow(t); len(active.CIFailures) != 1 || active.CIFailures[0].Fix != fix || len(active.FailureRounds) != 1 {
				t.Fatalf("UNKNOWN: the signed return did not assign one exact repair: %+v", active.CIFailures)
			}
			fixer := f.Worker(t, apitest.TourRecipient)
			fixBinding := f.ConfirmAt(t, fix, fixer, apitest.TaskWorkflowHead)
			finding := f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{
				Summary: "Manual finding for the repair mailbox", Verdict: "fail", FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: "{}",
			})
			intents, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `event_id in (
				select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3) and state = 'pending'`,
				f.Issue.Key, report.Event, finding.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("UNKNOWN: no exact automatic intent for finding %s: %+v (%v)", finding.ID, intents, err)
			}
			original := intents[0]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+fixer.Token {
					core.WriteJSON(w, http.StatusOK, map[string]string{"session_id": fixer.Token, "state": dispatchenvoy.StateGone})
					return
				}
				t.Errorf("the gone-session fixture did not expect %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(listener.Close)
			api.ServerDepsForTest(f.Served).Envoy = dispatchenvoy.New(listener.URL)
			gone, err := api.ServerDepsForTest(f.Served).Envoy.SessionIncludingStopped(t.Context(), fixer.Token)
			if err != nil || gone.SessionID != fixer.Token || gone.State != dispatchenvoy.StateGone {
				t.Fatalf("UNKNOWN: the real registry client did not read the target as gone: %+v (%v)", gone, err)
			}
			api.ServerDepsForTest(f.Served).AgentPublisher = nil
			testserver.ExpireFindingTakeover(t, f, original.ID)
			testserver.RelaySeededIntents(t, f.Served, f.Database, original.PostID)
			delivery, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, original.PostID, 1)
			if err != nil || delivery.State != model.DeliveryStateFailed || delivery.EnvelopeID != nil ||
				delivery.Error == nil || !strings.HasPrefix(*delivery.Error, contracts.NoLiveSession) {
				t.Fatalf("UNKNOWN: the original attempt did not fail without a mailbox publisher: %+v (%v)", delivery, err)
			}
			if control == "finished-repair" {
				f.ReportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the repair", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"})
				if after := f.Workflow(t); len(after.FailureRounds) != 0 || apitest.TaskAttemptIn(t, after, fix).Report == nil {
					t.Fatalf("UNKNOWN: the repair's active round did not finish: %+v", after.FailureRounds)
				}
			}
			publisher := conversations.NewAgentPublishRecorder()
			api.ServerDepsForTest(f.Served).AgentPublisher = publisher
			retry := apitest.DecodeBody[model.MessageDelivery](t, apitest.WantStatus(t, "retry through the mounted route",
				apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/messages/"+original.PostID+"/deliveries",
					map[string]string{"delivery": "aside"}, "alice"), http.StatusCreated))
			retries, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `post_kind = 'message' and post_id = $1 and attempt = 2 and state = 'pending'`, original.PostID)
			if err != nil || retry.Attempt != 2 || len(retries) != 1 {
				t.Fatalf("UNKNOWN: no mounted retry pending for the exact finding: %+v (%v)", retries, err)
			}
			if retried := retries[0]; retried.EventID == nil || original.EventID == nil || *retried.EventID != *original.EventID ||
				retried.EventSeq != original.EventSeq || retried.DedupeID != original.DedupeID {
				t.Fatalf("UNKNOWN: the retry lost its original finding provenance: original %+v, retry %+v", original, retried)
			}
			testserver.ExpireFindingTakeover(t, f, retries[0].ID)
			testserver.RelaySeededIntents(t, f.Served, f.Database, original.PostID)
			published := publisher.Published()
			delivery, err = conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, original.PostID, 2)
			if err != nil {
				t.Fatal(err)
			}
			if control == "active-repair" {
				if len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(fixer.Token) ||
					published[0].DedupeKey != contracts.AgentSendDedupeKey(fixer.Token, original.DedupeID) ||
					!strings.Contains(published[0].PayloadSummary+published[0].Payload, finding.ID) ||
					delivery.State != model.DeliveryStateQueued || delivery.EnvelopeID == nil {
					t.Fatalf("UNKNOWN: the active repair's mailbox control did not publish its exact automatic finding: %+v with delivery %+v", published, delivery)
				}
			} else if len(published) != 0 || delivery.EnvelopeID != nil || delivery.State != model.DeliveryStateFailed {
				t.Fatalf("mailbox fallback published a finding after its repair finished: %+v with delivery %+v", published, delivery)
			}
		})
	}
}

func TestTaskTesterRejectsReusedSourceSlugAfterProtectedPrune(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	ctx := t.Context()
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	apitest.SeedExec(t, f.Database, "record the protected branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.SeedExec(t, f.Database, "attribute the pull to the tested issue", `
		update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

	const build = ":::plan_task{#build}\nBuild the change.\n:::\n\n"
	const test = ":::plan_task{#test}\nTest the change.\n:::\n"
	movedBuild := strings.Replace(build, "{#build}", "{#build-original}", 1)
	plan := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", build+test)
	planID := uuid.NewString()
	selectPlan := func(version int, tasks []map[string]any, extra map[string]any) model.PlanRecord {
		t.Helper()
		testserver.AwaitSettled(t, f.Database, plan.ID)
		answer := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the exact plan version",
			f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, apitest.WithFields(map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version, "tasks": tasks,
			}, extra)), http.StatusOK))
		if answer.ID != planID || answer.ArtifactID == nil || *answer.ArtifactID != plan.ID ||
			answer.Version == nil || *answer.Version != version || len(answer.Tasks) != len(tasks) {
			t.Fatalf("plan version %d was not selected: %+v", version, answer)
		}
		return answer
	}
	upload := func(version int, text string) {
		t.Helper()
		draft := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md", text)
		if draft.Artifact.ID != plan.ID || draft.Version.Number != version {
			t.Fatalf("expected version %d of the same document: %+v", version, draft)
		}
	}
	buildTask := map[string]any{"id": "build", "role": "implementer", "merges": true}
	testTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"build"}}
	original := selectPlan(1, []map[string]any{buildTask, testTask}, nil)
	if original.Tasks[0].BlockID == "" || original.Tasks[1].BlockID == "" || !slices.Equal(original.Tasks[1].Attests, []string{"build"}) {
		t.Fatalf("initial plan lacks the source identity or attestation: %+v", original)
	}

	buildSlot := apitest.TaskSlotIn(t, f.Workflow(t), "build")
	source := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, buildSlot, f.Team)
	author := f.Worker(t, "session-original-build")
	f.ReportFor(t, source, f.ConfirmAt(t, source, author, apitest.TaskWorkflowHead), author, report.Facts{
		Summary: "The original build is ready", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	testSlot := apitest.TaskSlotIn(t, f.Workflow(t), "test")
	attempt := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, testSlot, f.Team)
	tester := f.Worker(t, "session-original-build-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil)
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{
		Summary: "I tested the original build", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	assertOriginalStanding := func(stage string, workflow workflowstore.TaskWorkflow) {
		t.Helper()
		got := apitest.TaskAttemptIn(t, workflow, attempt)
		if got.Report == nil || got.Report.ID != receipt.ID || got.CheckSerial != 1 || got.TaskKey != testSlot.Key || !got.Current ||
			!got.PassStands || got.Decision != "pass" || !slices.Equal(got.Independent, []string{buildSlot.Key}) ||
			!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) {
			t.Fatalf("%s did not preserve the original receipt, standing and independent source: %+v", stage, got)
		}
	}
	assertOriginalStanding("reporting the pass on live checks", f.Workflow(t))
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(ctx, f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/" + f.Issue.Key,
		BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: strings.Repeat("c", 40), MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	before := f.Workflow(t)
	if !apitest.TaskAttemptIn(t, before, source).Delivered || len(before.Checks) != 1 || !before.Checks[0].Current {
		t.Fatalf("the exact source was not protected and delivered with current checks: %+v", before)
	}
	computed, err := apidelivery.CheckStatesSettlerComputeForTest(f.Settler, ctx, f.Issue.Key)
	if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 0 {
		t.Fatalf("a merged pull is still a live check subject: %d heads, %v", len(apidelivery.CheckStatesComputedHeadsForTest(&computed)), err)
	}
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, ctx, f.Issue.Key, nil, 0, computed); err != nil {
		t.Fatal(err)
	}
	afterPrune := f.Workflow(t)
	if len(afterPrune.Checks) != 0 {
		t.Fatalf("protected settlement did not prune the live checks: %+v", afterPrune.Checks)
	}
	assertOriginalStanding("pruning the exact protected check set", afterPrune)

	upload(2, movedBuild+test)
	movedTask := apitest.WithFields(buildTask, map[string]any{"id": "build-original"})
	movedTestTask := apitest.WithFields(testTask, map[string]any{"attests": []string{"build-original"}})
	transfer := selectPlan(2, []map[string]any{movedTask, movedTestTask}, map[string]any{
		"transfers": []map[string]string{{"task": "build", "binding": "build-original"}},
	})
	if transfer.Tasks[0].ID != "build-original" || transfer.Tasks[1].BlockID != original.Tasks[1].BlockID ||
		!slices.Equal(transfer.Tasks[1].Attests, []string{"build-original"}) {
		t.Fatalf("transfer did not select the same tester and its original source under a new binding: %+v", transfer)
	}
	afterTransfer := f.Workflow(t)
	if moved := apitest.TaskSlotIn(t, afterTransfer, "build-original"); moved.Key != buildSlot.Key || moved.Attempt != source || moved.Cancelled {
		t.Fatalf("transfer did not retain the original source slot and attempt: %+v", moved)
	}
	assertOriginalStanding("transferring the source with its original edge", afterTransfer)

	upload(3, movedBuild+build+test)
	reused := selectPlan(3, []map[string]any{movedTask, buildTask, testTask}, nil)
	if reused.Tasks[0].BlockID != transfer.Tasks[0].BlockID || reused.Tasks[1].ID != "build" ||
		reused.Tasks[1].BlockID == "" || reused.Tasks[1].BlockID == original.Tasks[0].BlockID ||
		reused.Tasks[1].Text != original.Tasks[0].Text || reused.Tasks[2].BlockID != original.Tasks[1].BlockID ||
		!slices.Equal(reused.Tasks[2].Attests, []string{"build"}) {
		t.Fatalf("reused slug did not select different source work while retaining the tester: original %+v, selected %+v", original.Tasks, reused.Tasks)
	}
	after := f.Workflow(t)
	fresh, prior := apitest.TaskSlotIn(t, after, "build"), apitest.TaskSlotIn(t, after, "build-original")
	if fresh.Key == buildSlot.Key || fresh.Attempt != "" || fresh.Cancelled || prior.Key != buildSlot.Key ||
		prior.Attempt != source || prior.Cancelled || !apitest.TaskAttemptIn(t, after, source).Delivered || len(after.Checks) != 0 {
		t.Fatalf("the old delivery must remain selected under the transferred key and the new source must have no attempt: old %+v, new %+v, checks %+v",
			prior, fresh, after.Checks)
	}
	got := apitest.TaskAttemptIn(t, after, attempt)
	if got.Report == nil || got.Report.ID != receipt.ID || got.TaskKey != testSlot.Key || !got.Current ||
		!slices.Equal(got.Inputs, []workflowstore.AttemptInput{{Attempt: source, Attests: true}}) {
		t.Fatalf("reusing the source slug changed the tester's historical attempt or inputs: %+v", got)
	}
	if got.Decision != "waiting" || got.PassStands || len(got.Independent) != 0 {
		t.Fatalf("stale tester standing or independence survived reusing source slug build for a different task: %+v", got)
	}
}

// A tester, or a reviewer when no tester attests the work, passed check proof at the work's head. A
// person then approves a changed proof, which reads no result there: the checker's pass stops
// standing and its task is ready again, so a new attempt of it runs the changed check. The attempt
// that passed stays the task's current one until then. A rerun that reports with no result of the
// changed check does not make the task ready again, and a pass of the changed check stands.
func TestACheckerRunsAChangedCheckAgain(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"tester", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
				map[string]any{"id": "verify", "role": role, "attests": []string{"join"}})
			source := f.Take(t, "join", f.Team)
			f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			attempt := f.Take(t, "verify", f.Team)
			worker := f.Worker(t, "session-"+role)
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1}))
			f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Ran proof", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			before := f.Workflow(t)
			if a, slot := apitest.TaskAttemptIn(t, before, attempt), apitest.TaskSlotIn(t, before, "verify"); !a.PassStands || slot.Ready {
				t.Fatalf("the %s's attempt %+v and task %+v after its pass, want the pass standing and the task not ready", role, a, slot)
			}

			f.PublishAt(t, apitest.TaskWorkflowHead, nil,
				*apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "no", Reason: "no_result", Version: 2}))
			after := f.Workflow(t)
			if a := apitest.TaskAttemptIn(t, after, attempt); a.PassStands || !a.Current || a.Decision != "waiting" {
				t.Fatalf("the %s's attempt after the changed check = %+v, want its current attempt waiting with no standing pass", role, a)
			}
			if slot := apitest.TaskSlotIn(t, after, "verify"); !slot.Ready {
				t.Fatalf("the %s's task after the changed check = %+v, want it ready to run the changed check", role, slot)
			}
			again := f.Take(t, "verify", f.Team)
			if again == attempt {
				t.Fatalf("taking the ready %s again returned its old attempt %s", role, again)
			}
			rerun := f.Worker(t, "session-"+role+"-again")
			f.ReportFor(t, again, f.ConfirmAt(t, again, rerun, apitest.TaskWorkflowHead), rerun,
				report.Facts{Summary: "Reported before running proof", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			if slot := apitest.TaskSlotIn(t, f.Workflow(t), "verify"); slot.Ready {
				t.Fatalf("a rerun with no result of the changed check made the %s's task ready again: %+v", role, slot)
			}
			f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 2}))
			if a := apitest.TaskAttemptIn(t, f.Workflow(t), again); !a.PassStands {
				t.Fatalf("the %s's rerun after a pass of the changed check = %+v, want its pass standing", role, a)
			}
		})
		t.Run(role+"_interrupted", func(t *testing.T) {
			t.Parallel()
			checkInterruptedCheckerResults(t, role)
		})
	}
}

func checkInterruptedCheckerResults(t *testing.T, role string) {
	t.Helper()
	const head = apitest.TaskWorkflowHead
	const original = "Exercise the original proof."
	const revised = "Exercise the revised proof and inspect its receipt."
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "verify", "role": role, "attests": []string{"join"}})
	verification := apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, original) + "\n" +
		apitest.CheckStatesBlock("unchanged", apitest.CiCheckOrdinary, "Exercise the unchanged check.") + "\n" +
		apitest.CheckStatesBlock("missing", apitest.CiCheckOrdinary, "Exercise the check left unfinished.")
	ownerPath := "/api/v1/issues/" + f.Issue.Key
	document := apitest.UploadDocument(t, f.Handler, ownerPath, "verification.md", verification).Artifact.ID
	testserver.AwaitSettled(t, f.Database, document)
	apitest.ApproveVersion(t, f.Handler, document, "alice", 1)
	apitest.SeedExec(t, f.Database, "credit the verified pull to the issue", `
		update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)

	source := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	submission := report.Submission{Launch: 1, BindingID: f.ConfirmAt(t, source, joiner, head),
		Facts: report.Facts{Summary: "Joined work", Verdict: "pass", Commit: head}}
	requestKey := uuid.NewString()
	submit := func(replay bool) report.Receipt {
		t.Helper()
		request := f.ReportRequest(t, source, joiner, submission, requestKey)
		response := apitest.WantStatus(t, "submit the exact joined report", f.Serve(request), http.StatusOK)
		if apitest.Replayed(response) != replay {
			t.Errorf("joined report response replay header = %t, want %t", apitest.Replayed(response), replay)
		}
		return apitest.DecodeBody[report.Receipt](t, response)
	}
	accepted := submit(false)
	if accepted.ID == "" || accepted.Status != report.Accepted || accepted.Commit != head {
		t.Fatalf("joined report = %+v, want an accepted receipt at %s", accepted, head)
	}
	attempt := f.Take(t, "verify", f.Team)
	worker := f.Worker(t, "session-interrupted-"+role)
	f.ConfirmAt(t, attempt, worker, head)
	record := func(worker testserver.TourCaller, check string) {
		t.Helper()
		body := apitest.ResultBody(check, "pass", head, map[string]any{
			"actor": map[string]string{"kind": "session", "id": worker.Token}, "ran": true,
		})
		apitest.WantStatus(t, "commit "+check+"'s result", f.Call(t, http.MethodPost, "/results", worker, body), http.StatusCreated)
	}
	holdRole := func(worker testserver.TourCaller) {
		t.Helper()
		apitest.WantStatus(t, "publish the active checker session", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
			map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: role, Session: worker.Token}}}), http.StatusOK)
	}
	read := func() apitest.IssueResults {
		t.Helper()
		reply := apitest.DispatchRequest(t, f.Handler, http.MethodGet, ownerPath+"/results?at="+head, nil, "alice")
		return apitest.DecodeBody[apitest.IssueResults](t, apitest.WantStatus(t, "read results independently of the write response", reply, http.StatusOK))
	}
	holdRole(worker)
	record(worker, "proof")
	record(worker, "unchanged")
	before := read()
	var firstID, secondID string
	for _, check := range []string{"proof", "unchanged"} {
		block := apitest.CheckOf(t, before, check)
		if len(block.Results) != 1 || block.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("%s after recording = %+v, want one durable standing result", check, block)
		}
		saved := block.Results[0]
		if saved.ID == "" || saved.CheckVersion != 1 || saved.CommitSHA != head || saved.Session != worker.Token ||
			saved.Role != role || saved.CarriedFrom != nil || saved.Ran == nil || !*saved.Ran || saved.NegativeControl == "" {
			t.Fatalf("%s readback = %+v, want the original %s's fresh result at %s under definition version 1", check, saved, role, head)
		}
		if check == "proof" {
			firstID = saved.ID
		} else {
			secondID = saved.ID
		}
	}
	third := apitest.CheckOf(t, before, "missing")
	if len(third.Results) != 0 || third.PassStands.Reason != model.PassStandsReasonNoResult {
		t.Fatalf("interrupted check = %+v, want no durable result or standing pass", third)
	}
	apitest.WantStatus(t, "approve a new definition of only proof after the checker is interrupted",
		apitest.UploadVerification(t, f.Handler, f.Issue.Key, strings.Replace(verification, original, revised, 1)), http.StatusCreated)
	testserver.AwaitSettled(t, f.Database, document)
	apitest.ApproveVersion(t, f.Handler, document, "alice", 2)
	path := "/runs/" + attempt + "/launches/"
	apitest.WantStatus(t, "retire the interrupted launch without a checker report",
		f.Call(t, http.MethodDelete, path+"1?cancel=true", f.Daemon, nil), http.StatusOK)
	if replay := submit(true); replay.ID != accepted.ID || replay.Status != report.Accepted || replay.Commit != head {
		t.Fatalf("exact replay returned %+v, want the original joined receipt %s at %s", replay, accepted.ID, head)
	}

	requirePending := func(stage, check string, results apitest.IssueResults) {
		t.Helper()
		block := apitest.CheckOf(t, results, check)
		if block.PassStands.Answer != model.PassStandsNo || block.PassStands.Reason != model.PassStandsReasonNoResult {
			t.Errorf("%s: %s = %+v, want it to await a result under its current definition", stage, check, block.PassStands)
		}
	}
	requireUnchanged := func(stage string, results apitest.IssueResults) {
		t.Helper()
		block := apitest.CheckOf(t, results, "unchanged")
		if len(block.Results) != 1 || block.Results[0].ID != secondID || block.Results[0].CheckVersion != 1 ||
			block.PassStands.Answer != model.PassStandsYes || !slices.Equal(block.PassStands.Results, []string{secondID}) {
			t.Errorf("%s: unchanged check = %+v, want the single original result %s to keep standing", stage, block, secondID)
		}
	}
	after := read()
	requirePending("after exact replay", "proof", after)
	requirePending("after exact replay", "missing", after)
	requireUnchanged("after exact replay", after)
	if old := apitest.ResultRead(t, after, "proof", firstID); old.CheckVersion != 1 || old.CommitSHA != head {
		t.Errorf("the old proof result was rewritten during replay: %+v", old)
	}

	replacement := f.Worker(t, "session-resumed-"+role)
	binding := uuid.NewString()
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the replacement launch of the same assignment",
		f.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: replacement.Token, AgentKey: replacement.Token, BindingID: binding,
			ReadinessRevision: f.LaunchRevision(t, attempt), Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: head,
		}), http.StatusOK))
	if placement := confirmation.Placement; placement == nil || placement.Revision != head ||
		placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull {
		t.Fatalf("replacement launch placement = %+v, want the same joined pull at %s", placement, head)
	}
	holdRole(replacement)
	record(replacement, "proof")
	requirePending("after replacing the proof result", "missing", read())
	record(replacement, "missing")
	settleRounds(t, f.Settler, f.Issue.Key)
	final := read()
	requireUnchanged("after recording the remaining results", final)
	for _, check := range []struct {
		id              string
		version, stored int
	}{{"proof", 2, 2}, {"missing", 1, 1}} {
		block := apitest.CheckOf(t, final, check.id)
		if len(block.Results) != check.stored || block.PassStands.Answer != model.PassStandsYes || len(block.PassStands.Results) != 1 {
			t.Fatalf("replacement did not leave one standing result of %s with %d durable results: %+v", check.id, check.stored, block)
		}
		result := apitest.ResultRead(t, final, check.id, block.PassStands.Results[0])
		if result.ID == firstID || result.CheckVersion != check.version || result.CommitSHA != head || result.Session != replacement.Token ||
			result.Role != role || result.CarriedFrom != nil || result.Ran == nil || !*result.Ran || result.NegativeControl == "" {
			t.Errorf("replacement result of %s = %+v, want a fresh pass by %s at %s under definition version %d", check.id, result, replacement.Token, head, check.version)
		}
	}
	facts := report.Facts{Summary: "Recorded the revised and missing checks", Verdict: "pass", Commit: head, Body: "{}"}
	finished := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the replacement launch after the outstanding results pass",
		f.Serve(f.ReportRequest(t, attempt, replacement, report.Submission{Launch: 2, BindingID: binding, Facts: facts}, uuid.NewString())), http.StatusOK))
	workflow := f.Workflow(t)
	resumed := apitest.TaskAttemptIn(t, workflow, attempt)
	if joined := apitest.TaskAttemptIn(t, workflow, source); joined.Report == nil || joined.Report.ID != accepted.ID || !joined.PassStands {
		t.Errorf("the accepted joined report changed across exact replay and checker replacement: %+v", joined)
	}
	if len(workflow.Attempts) != 2 || !resumed.Current || !resumed.PassStands || resumed.Report == nil || resumed.Report.ID != finished.ID ||
		resumed.Report.Session != replacement.Token || resumed.Report.Launch != 2 || len(resumed.Launches) != 2 ||
		!resumed.Launches[0].Retired || apitest.TaskSlotIn(t, workflow, "verify").Ready {
		t.Errorf("the replacement did not settle exactly one checker assignment: %+v", resumed)
	}
}

func TestReviewDecidedDuringPullScopeSettlementRunsALaterCheck(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"direct report", "settled after CI"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			const head = apitest.TaskWorkflowHead
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			f.ReportJoin(t, f.Take(t, "join", f.Team), head, head)
			attempt := f.Take(t, "review", f.Team)
			worker := f.Worker(t, "session-review")
			binding := f.ConfirmAt(t, attempt, worker, head)
			settleTaskPullScope(t, f, nil)

			submit := func() report.Receipt {
				return f.ReportFor(t, attempt, binding, worker, report.Facts{
					Summary: "Reviewed the change", Verdict: "pass", Commit: head, Body: "{}",
				})
			}
			var receipt report.Receipt
			markAnotherTaskPull(t, f, apitest.SettlementPull+1)
			if path == "settled after CI" {
				ci := cieventstest.New(t, f.Database.Pool)
				run := cieventstest.Run{Repo: apitest.SettlementRepo, SHA: head, Name: "build", ID: 21, SuiteID: 20, Status: "in_progress"}
				ci.Runs(run)
				receipt = submit()
				if a := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); a.Decision != report.TaskWaiting {
					t.Fatalf("review while CI ran = %s, want waiting", a.Decision)
				}
				run.Conclusion, run.Status = "success", "completed"
				ci.Runs(run)
				settleTaskPullScope(t, f, func() { markAnotherTaskPull(t, f, apitest.SettlementPull+2) })
				if len(f.ScopeMarks(t)) == 0 {
					t.Fatal("the later pull update's mark did not survive the first publication")
				}
				if a := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !a.PassStands {
					t.Fatalf("the review did not settle when CI ended: %s", a.Decision)
				}
				settleTaskPullScope(t, f, nil)
			} else {
				settleTaskPullScope(t, f, func() { receipt = submit() })
			}
			before := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if before.Report == nil || before.Report.ID != receipt.ID || !before.PassStands {
				t.Fatalf("review after scope settlement = %+v, want the original receipt standing", before)
			}

			testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md",
				apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the change."))
			settleTaskPullScope(t, f, nil)
			after := f.Workflow(t)
			slot := apitest.TaskSlotIn(t, after, "review")
			if a := apitest.TaskAttemptIn(t, after, attempt); a.PassStands || a.Decision != report.TaskWaiting || !slot.Ready {
				t.Fatalf("after adding a manual check, review decision = %s, serial = %d, pass stands = %t, ready = %t; want the reviewer ready to run it",
					a.Decision, a.CheckSerial, a.PassStands, slot.Ready)
			}
			if next := f.Take(t, "review", f.Team); next == attempt {
				t.Fatal("taking the owed review reused the finished attempt")
			}
		})
	}
}

func TestDependentReportDuringPullScopeSettlementKeepsItsPass(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "consume", "role": "reviewer", "needs": []string{"test"}},
		map[string]any{"id": "next", "role": "implementer", "merges": false, "needs": []string{"consume"}})
	work := f.Take(t, "work", f.Team)
	worker := f.Worker(t, "session-work")
	f.ReportFor(t, work, f.ConfirmAt(t, work, worker, head), worker,
		report.Facts{Summary: "Implemented the change", Commit: head, Body: "{}"})
	settleTaskPullScope(t, f, nil)
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-test")
	f.ReportFor(t, test, f.ConfirmAt(t, test, tester, head), tester,
		report.Facts{Summary: "Tested the change", Commit: head, Body: "{}"})
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), test); !a.PassStands || a.CheckSerial == 0 {
		t.Fatalf("tester had no settled standing pass before the pull update: %+v", a)
	}
	attempt := f.Take(t, "consume", f.Team)
	reviewer := f.Worker(t, "session-consume")
	binding := f.ConfirmAt(t, attempt, reviewer, head)

	var receipt report.Receipt
	markAnotherTaskPull(t, f, apitest.SettlementPull+1)
	settleTaskPullScope(t, f, func() {
		if a := apitest.TaskAttemptIn(t, f.Workflow(t), test); a.PassStands {
			t.Fatal("test pass still counted while its pull scope was pending")
		}
		receipt = f.ReportFor(t, attempt, binding, reviewer,
			report.Facts{Summary: "Reviewed the tested change", Verdict: "pass", Commit: head, Body: "{}"})
		view := f.Workflow(t)
		if apitest.TaskAttemptIn(t, view, attempt).PassStands || apitest.TaskSlotIn(t, view, "next").Ready {
			t.Fatal("the dependent report released its successor before its input regained standing")
		}
	})
	after := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, after, test); !a.PassStands {
		t.Fatalf("the test did not regain standing after scope settlement: %+v", a)
	}
	a := apitest.TaskAttemptIn(t, after, attempt)
	retry, next := apitest.TaskSlotIn(t, after, "consume").Ready, apitest.TaskSlotIn(t, after, "next").Ready
	if a.Report == nil || a.Report.ID != receipt.ID || !a.PassStands || retry || !next {
		t.Fatalf("dependent after scope settlement: decision = %s, standing = %t, ready to rerun = %t, successor ready = %t; want the original pass to release its successor",
			a.Decision, a.PassStands, retry, next)
	}
}

func markAnotherTaskPull(t *testing.T, f testserver.TaskSettlementFixture, number int) {
	t.Helper()
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, number, apitest.NewHeadCommit, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, number)
}

func settleTaskPullScope(t *testing.T, f testserver.TaskSettlementFixture, during func()) {
	t.Helper()
	if len(f.ScopeMarks(t)) == 0 {
		t.Fatal("expected a pull scope mark before settling")
	}
	if during != nil {
		hook := core.CheckStatesHooksAfterComputeForTest(apidelivery.CheckStatesSettlerHooksForTest(f.Settler))
		*hook = func(issue string) {
			if issue != f.Issue.Key || len(f.ScopeMarks(t)) == 0 {
				t.Fatalf("settlement reached publication without the scope mark on %s", f.Issue.Key)
			}
			during()
			*hook = nil
		}
	}
	if _, err := apidelivery.CheckStatesSettlerSettleRoundForTest(f.Settler, t.Context(), f.Issue.Key); err != nil {
		t.Fatal(err)
	}
}

func TestARoleEditAfterLaunchCannotReassignTheRetainedReport(t *testing.T) {
	t.Parallel()
	t.Run("architect_session", func(t *testing.T) {
		t.Parallel()
		checkRetainedReportAfterRoleEdit(t, false)
	})
	t.Run("daemon_relay", func(t *testing.T) {
		t.Parallel()
		checkRetainedReportAfterRoleEdit(t, true)
	})
}

func checkRetainedReportAfterRoleEdit(t *testing.T, relay bool) {
	t.Helper()
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t)
	const text = ":::plan_task{#a}\nWrite the change.\n:::\n\n:::plan_task{#b}\nCheck the change.\n:::\n"
	artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", text, text+"\nCheck it as a tester.\n")
	testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
	architect := f.Worker(t, "session-architect")
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the architect's planning custody",
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" || custody.TeamRun != f.Team {
		t.Fatalf("the architect's team does not hold the plan: %+v", custody)
	}
	work := map[string]any{"id": "a", "role": "implementer", "merges": false, "agent": "writer"}
	check := map[string]any{"id": "b", "role": "reviewer", "agent": "checker", "needs": []string{"a"}, "attests": []string{"a"}}
	path := "/plans/" + uuid.NewString()
	selectVersion := func(version int, check map[string]any) {
		t.Helper()
		body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
			"artifact_id": artifact, "version": version, "tasks": []map[string]any{work, check}}
		caller := architect
		if relay {
			body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
			caller = f.Daemon
		}
		apitest.WantStatus(t, "select the plan version", f.Call(t, http.MethodPut, path, caller, body), http.StatusOK)
	}
	selectVersion(1, check)
	apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	take := func(task string) string {
		t.Helper()
		return testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), task), f.Team)
	}
	a := take("a")
	writer := f.Worker(t, "session-write-a")
	f.ReportFor(t, a, f.ConfirmAt(t, a, writer, head), writer, report.Facts{
		Summary: "Wrote the change", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	b := take("b")
	checker := f.Worker(t, "session-check-b")
	binding := f.ConfirmAt(t, b, checker, head)
	selectVersion(2, apitest.WithFields(check, map[string]any{"role": "tester", "agent": "replacement"}))
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	edited := *stored
	if selected := edited.Plan.TaskByKey(apitest.TaskSlotIn(t, edited, "b").Key); selected == nil ||
		selected.Role != "tester" || selected.Agent != "replacement" || edited.Plan.Document == nil || edited.Plan.Document.Version != 2 {
		t.Fatalf("premise: version 2 with b as a tester is not selected: %+v", edited.Plan)
	}
	retained := apitest.TaskAttemptIn(t, edited, b)
	launch := retained.LatestLaunch()
	if !retained.Current || retained.Definition.Role != "reviewer" || retained.Definition.Agent != "checker" ||
		apitest.TaskSlotIn(t, edited, "b").Attempt != b || len(retained.Launches) != 1 ||
		launch == nil || launch.Number != 1 || launch.Session != checker.Token {
		t.Fatalf("the edit replaced b's running attempt or launch: %+v", retained)
	}
	receipt := f.ReportReview(t, b, binding, checker, "pass")
	settled := apitest.TaskAttemptIn(t, f.Workflow(t), b)
	if settled.Report == nil || settled.Report.ID != receipt.ID || settled.Report.Session != checker.Token ||
		settled.Report.Run != b || settled.Report.Launch != 1 || settled.Definition.Role != "reviewer" ||
		settled.Definition.Agent != "checker" || !settled.PassStands ||
		!slices.Equal(settled.Independent, []string{apitest.TaskSlotIn(t, f.Workflow(t), "a").Key}) {
		t.Fatalf("the retained attempt's report %s settled as %+v; want its reviewer pass standing as the independent pass on a", receipt.ID, settled)
	}
	handoff := apitest.DecodeBody[model.Handoff](t, apitest.WantStatus(t, "read the retained reviewer's handoff",
		apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+f.Issue.Key+"/handoffs/review/latest", nil, "alice"), http.StatusOK))
	if handoff.ID != receipt.HandoffID || handoff.Phase != "review" || handoff.Author.ID != checker.Token {
		t.Fatalf("the original report %s does not hold its review handoff from %s: %+v", receipt.ID, checker.Token, handoff)
	}
}
