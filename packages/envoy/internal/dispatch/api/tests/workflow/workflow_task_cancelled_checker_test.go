//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestCancellingANamedCheckerKeepsTheIndependentPassAndApprovedChecksAtTheMerge cancels named, a
// confirmed review of join that has not reported, on join's delivered pull request, and reads the
// required Dispatch check (GateReader.ResultsAt) and the merge bot's decision with every other
// fact passing. The cancellation removes named's wait, but nothing else: with no other review,
// join still lacks an independent pass and the merge stays blocked; with other's independent pass
// it can proceed; and an approved Verification check whose result at the head is a failure still
// blocks it beside that independent pass.
func TestCancellingANamedCheckerKeepsTheIndependentPassAndApprovedChecksAtTheMerge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                  string
		other, proof          bool
		failingBefore, failed []string
	}{
		{"no_other_independent_pass", false, false, []string{"task_check:named", "independent_pass:join"}, []string{"independent_pass:join"}},
		{"another_independent_pass", true, false, []string{"task_check:named"}, nil},
		{"approved_check_unresolved", true, true, []string{"proof", "task_check:named"}, []string{"proof"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tasks := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("named")}
			if c.other {
				tasks = append(tasks, apitest.ReviewOfJoin("other"))
			}
			f := testserver.NewTaskSettlementFixture(t, tasks...)
			apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			if c.proof {
				verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the delivered work at the pull request head."))
				testserver.AwaitSettled(t, f.Database, verification.Artifact.ID)
				// A check with no result at the head keeps no pull request out of the bot's group
				// under the owner's interim (mergebot.Ready), so the unresolved check holds a failure.
				apitest.WantStatus(t, "record proof's failure at the head", testserver.RecordResult(t, f.Handler, f.Issue.Key,
					apitest.ResultBody("proof", "fail", apitest.TaskWorkflowHead, map[string]any{"role": "", "observed": "The delivered work failed."})),
					http.StatusCreated)
				settleRounds(t, f.Settler, f.Issue.Key)
			}
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			var retained report.Receipt
			if c.other {
				other := f.Take(t, "other", f.Team)
				reviewer := f.Worker(t, "session-other-reviewer")
				retained = f.ReportReview(t, other, f.ConfirmAt(t, other, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			}
			named := f.Take(t, "named", f.Team)
			f.ConfirmAt(t, named, f.Worker(t, "session-named-reviewer"), apitest.TaskWorkflowHead)
			gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			require := func(stage string, failing []string) {
				t.Helper()
				results, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
				if err != nil || !results.Read || !results.AcceptancePassed || !sameIDs(results.Failing, failing...) {
					t.Fatalf("%s: the Dispatch check at %s = %+v, %v; want it read and failing exactly %q", stage, apitest.TaskWorkflowHead, results, err, failing)
				}
				readiness := mergeBotReadiness(f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementPull, results)
				if want := len(failing) == 0; readiness.Ready != want || !want && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
					t.Fatalf("%s: the merge bot decided %+v on the Dispatch check failing %q; want ready=%t", stage, readiness, failing, want)
				}
			}
			require("before the cancellation", c.failingBefore)
			readPublication := func() report.TaskPullAttestation {
				t.Helper()
				snapshot := apitest.DecodeBody[testerPublication](t, apitest.WantStatus(t, "read the retained review publication",
					f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
				if rows := snapshot.PullAttestations; len(rows) == 1 && rows[0].Receipt == retained.ID &&
					rows[0].Step == retained.Run && rows[0].Generation == 1 && rows[0].Attempt == 1 {
					return rows[0]
				}
				t.Fatalf("the accepted review %s has no sole publication on its original step: %+v", retained.ID, snapshot.PullAttestations)
				return report.TaskPullAttestation{}
			}
			var published report.TaskPullAttestation
			if c.other && !c.proof {
				published = readPublication()
			}

			remaining := []map[string]any{apitest.JoinedTask()}
			if c.other {
				remaining = append(remaining, apitest.ReviewOfJoin("other"))
			}
			apitest.WantStatus(t, "cancel the named reviewer", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
				"source": "default", "generation": 2, "tasks": remaining,
				"cancellations": []map[string]string{{"task": "named", "reason": "The plan no longer waits for this reviewer."}},
			}), http.StatusOK)
			if slot := apitest.TaskSlotIn(t, f.Workflow(t), "named"); !slot.Cancelled {
				t.Fatalf("the named reviewer's slot is not cancelled: %+v", slot)
			}
			settleRounds(t, f.Settler, f.Issue.Key)
			require("after the cancellation", c.failed)
			if c.other && !c.proof {
				if after := readPublication(); after != published {
					t.Fatalf("selecting generation 2 changed the retained publication: before %+v; after %+v", published, after)
				}
			}
		})
	}
}

func TestArchitectCanCancelTheOnlyRunningTesterAndStillNeedsAnIndependentPass(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	apitest.SeedExec(t, f.Database, "attribute the tested pull to this issue", `
		update pull_request_heads set attribution_complete = true, head_ref = 'legion/' || issue_key
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	const work = ":::plan_task{#work}\nBuild the widget.\n:::\n"
	const test = "\n:::plan_task{#test}\nTest the widget.\n:::\n"
	artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", work+test, work)
	testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
	architect := f.Worker(t, "session-architect")
	path := "/plans/" + uuid.NewString()
	build := map[string]any{"id": "work", "role": "implementer", "type": "implementation", "merges": true}
	check := map[string]any{"id": "test", "role": "tester", "type": "testing", "attests": []string{"work"}}
	first := map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": []map[string]any{build, check}}
	apitest.WantStatus(t, "select the checked version", f.Call(t, http.MethodPut, path, architect, first), http.StatusOK)
	take := func(id string) string {
		t.Helper()
		return testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), id), f.Team)
	}
	producer := take("work")
	worker := f.Worker(t, "session-widget-implementer")
	delivered := f.ReportFor(t, producer, f.ConfirmAt(t, producer, worker, apitest.TaskWorkflowHead), worker, report.Facts{
		Summary: "The widget is ready to test", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	checking := take("test")
	f.ConfirmAt(t, checking, f.Worker(t, "session-widget-tester"), apitest.TaskWorkflowHead)
	gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	requireGate := func(failing ...string) {
		t.Helper()
		results, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
		if err != nil || !results.Read || !sameIDs(results.Failing, failing...) {
			t.Fatalf("merge gate = %+v, %v, want the failures %q", results, err, failing)
		}
		if readiness := mergeBotReadiness(f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementPull, results); readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
			t.Fatalf("the merge is not held for the missing check pass: %+v", readiness)
		}
	}
	requireGate("task_check:test", "independent_pass:work")
	amendment := apitest.WithFields(first, map[string]any{"version": 2, "tasks": []map[string]any{build}})
	refused := f.Call(t, http.MethodPut, path, architect, amendment)
	apitest.RequireRefused(t, refused, http.StatusBadRequest, "PLAN_INPUT")
	if !strings.Contains(refused.Body.String(), "no task checks work. Add a task whose attests names work.") ||
		apitest.TaskSlotIn(t, f.Workflow(t), "test").Attempt != checking {
		t.Fatalf("unchecked amendment did not leave the tester running: %s", refused.Body)
	}
	const why = "Stop this running test."
	cancel := apitest.WithFields(amendment, map[string]any{"cancellations": []map[string]string{{"task": "test", "reason": why}}})
	for range 2 {
		answer := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select or replay the explicit cancellation",
			f.Call(t, http.MethodPut, path, architect, cancel), http.StatusOK))
		if answer.Version == nil || *answer.Version != 2 {
			t.Fatalf("Dispatch selected %+v, want version 2", answer)
		}
	}
	after := f.Workflow(t)
	testSlot, workSlot := apitest.TaskSlotIn(t, after, "test"), apitest.TaskSlotIn(t, after, "work")
	saved := apitest.TaskAttemptIn(t, after, producer)
	if !testSlot.Cancelled || testSlot.CancelReason == nil || *testSlot.CancelReason != why ||
		saved.Report == nil || saved.Report.ID != delivered.ID || saved.Delivered || workSlot.DeliveryReady == nil || *workSlot.DeliveryReady {
		t.Fatalf("cancellation did not preserve the implementation's undelivered report: tester %+v, work %+v, attempt %+v",
			testSlot, workSlot, saved)
	}
	settleRounds(t, f.Settler, f.Issue.Key)
	requireGate("independent_pass:work")
}

func mergeBotReadiness(issue, head string, number int, results mergebot.IssueResults) mergebot.Readiness {
	priority := 1
	project := core.LegionProjectOfForTest(issue)
	own := deliveryrank.Base{Issue: issue, Project: project, Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "legion/" + issue, BaseRef: "main",
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue, Project: project, Priority: &priority, BoardRank: "a",
			Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	mergewindowtest.SetGitHubInputs(&pr, "base")
	return mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, "main", "base", 0)
}
