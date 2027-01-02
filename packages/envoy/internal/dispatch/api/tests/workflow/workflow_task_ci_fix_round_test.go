//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ciFixRound is implementation work, reported at apitest.TaskWorkflowHead, whose required job
// failed there while the named checks of it ran: Dispatch started fix, the one CI fix of the
// round, and its author confirmed fix at the same head.
type ciFixRound struct {
	testserver.TaskSettlementFixture
	work, fix             string
	implementer           testserver.TourCaller
	fixBinding            string
	checks, checkBindings map[string]string
	checkers              map[string]testserver.TourCaller
	opened                workflowstore.TaskWorkflow
	produced              report.Receipt
}

func newCIFixRound(t *testing.T, f testserver.TaskSettlementFixture, checks ...string) ciFixRound {
	t.Helper()
	r := newCIFixRoundBeforeTheFailure(t, f, checks...)
	r.failTheBuild(t)
	return r
}

func newCIFixRoundBeforeTheFailure(t *testing.T, f testserver.TaskSettlementFixture, checks ...string) ciFixRound {
	t.Helper()
	r := ciFixRound{TaskSettlementFixture: f, checks: map[string]string{}, checkBindings: map[string]string{}, checkers: map[string]testserver.TourCaller{}}
	// A task of a plan document is taken by its stable key; a default plan's key works as well.
	take := func(task string) string {
		t.Helper()
		return testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), task), f.Team)
	}
	r.work = take("work")
	r.implementer = f.Worker(t, "session-ci-fix-implementer")
	produced := f.ReportFor(t, r.work, f.ConfirmAt(t, r.work, r.implementer, apitest.TaskWorkflowHead), r.implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	for _, check := range checks {
		r.checks[check] = take(check)
		r.checkers[check] = f.Worker(t, "session-ci-fix-"+check)
		r.checkBindings[check] = f.ConfirmAt(t, r.checks[check], r.checkers[check], apitest.TaskWorkflowHead)
	}
	r.produced = produced
	return r
}

func (r *ciFixRound) failTheBuild(t *testing.T) {
	t.Helper()
	f := r.TaskSettlementFixture
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	f.TaskWorkflowRig.TakeReturned(t, "work", "", r.produced, nil, "build")
	r.opened = f.Workflow(t)
	if len(r.opened.CIFailures) != 1 || r.opened.CIFailures[0].Source != r.work || len(r.opened.FailureRounds) != 1 {
		t.Fatalf("UNKNOWN: the failed job did not start one fix of %s: failures=%+v rounds=%+v", r.work, r.opened.CIFailures, r.opened.FailureRounds)
	}
	r.fix = r.opened.CIFailures[0].Fix
	for check, id := range r.checks {
		if !slices.Contains(r.opened.FailureRounds[0].Members, id) {
			t.Fatalf("UNKNOWN: the running %s %s is not in the fix's round: %+v", check, id, r.opened.FailureRounds[0])
		}
	}
	r.fixBinding = f.ConfirmAt(t, r.fix, r.implementer, apitest.TaskWorkflowHead)
}

func (r ciFixRound) reportCheck(t *testing.T, check, verdict string) report.Receipt {
	t.Helper()
	return r.ReportFor(t, r.checks[check], r.checkBindings[check], r.checkers[check],
		report.Facts{Summary: check + " " + verdict, Verdict: verdict, Commit: apitest.TaskWorkflowHead, Body: "{}"})
}

// requireFixHolds fails unless the round is still open with the fix as work's unreported current
// attempt, the one CI failure still names that fix, and no attempt was added.
func (r ciFixRound) requireFixHolds(t *testing.T, after string) workflowstore.TaskWorkflow {
	t.Helper()
	view := r.Workflow(t)
	fix := apitest.TaskAttemptIn(t, view, r.fix)
	if len(view.FailureRounds) != 1 || view.FailureRounds[0].ID != r.opened.FailureRounds[0].ID ||
		!slices.Contains(view.FailureRounds[0].Members, r.fix) || len(view.CIFailures) != 1 || view.CIFailures[0].Fix != r.fix ||
		apitest.TaskSlotIn(t, view, "work").Attempt != r.fix || !fix.Current || fix.Report != nil || len(view.Attempts) != len(r.opened.Attempts) {
		t.Fatalf("after %s the fix lost its round or its place as work's current attempt: rounds=%+v failures=%+v fix=%+v attempts=%d, want %d",
			after, view.FailureRounds, view.CIFailures, fix, len(view.Attempts), len(r.opened.Attempts))
	}
	return view
}

func TestRepositoryCorrectionKeepsTheRunningCIFixWithItsFailure(t *testing.T) {
	t.Parallel()
	r := newCIFixRound(t, testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true}))
	old := apitest.TaskAttemptIn(t, r.Workflow(t), r.fix)
	if old.FixCheck != "build" || old.LatestLaunch() == nil || old.LatestLaunch().Session == "" {
		t.Fatalf("the original fix did not have a running worker on the failed build: %+v", old)
	}
	const corrected = "acme/gadgets"
	r.ServeRepositoryRead(corrected)
	apitest.WantStatus(t, "correct the issue repository", r.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"repo": corrected}), http.StatusOK)
	view := r.Workflow(t)
	next := apitest.TaskAttemptIn(t, view, apitest.TaskSlotIn(t, view, "work").Attempt)
	if next.ID == old.ID || next.FixCheck != "build" || next.Report != nil || !next.Current ||
		len(view.CIFailures) != 1 || view.CIFailures[0].Fix != next.ID || view.CIFailures[0].Repository != apitest.SettlementRepo ||
		len(view.FailureRounds) != 1 || !slices.Contains(view.FailureRounds[0].Members, next.ID) {
		t.Fatalf("the replacement lost the build failure's fix: attempt=%+v failures=%+v rounds=%+v", next, view.CIFailures, view.FailureRounds)
	}
	launched := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the replacement fix in the corrected repository",
		r.Call(t, http.MethodPut, "/runs/"+next.ID+"/launches/1"+apitest.DurableReportBind, r.Daemon, report.Binding{
			BindingID: uuid.NewString(), TeamRun: r.Team, ReadinessRevision: r.LaunchRevision(t, next.ID), Repository: corrected,
		}), http.StatusOK))
	if launched.Placement == nil || launched.Placement.Repository != corrected || launched.Placement.PullRequest != 0 {
		t.Fatalf("replacement fix placement = %+v, want %s without the old pull request", launched.Placement, corrected)
	}
}

// TestATesterPassDuringACIFixLeavesTheFixAndItsRoundOpen fails the required job at the head that
// work reported while test and review of work run. The tester's own pass, and then the review's,
// do not settle the failed job: each check's decision is a pass, but the round stays open with the
// fix as work's current, unreported attempt until the fix reports, and only then does it close.
func TestATesterPassDuringACIFixLeavesTheFixAndItsRoundOpen(t *testing.T) {
	t.Parallel()
	r := newCIFixRound(t, testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}), "test", "review")
	tested := r.reportCheck(t, "test", "pass")
	view := r.requireFixHolds(t, "the tester's pass")
	if got := apitest.TaskAttemptIn(t, view, r.checks["test"]); got.Report == nil || got.Report.ID != tested.ID || got.Decision != report.TaskPass {
		t.Fatalf("UNKNOWN: the tester's report is not a pass, so the open round shows nothing: %+v", got)
	}
	r.reportCheck(t, "review", "pass")
	r.requireFixHolds(t, "the tester's and the reviewer's passes")
	r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
		report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
	if finished := r.Workflow(t); len(finished.FailureRounds) != 0 || apitest.TaskSlotIn(t, finished, "work").Attempt != r.fix {
		t.Fatalf("the fix's report and both passes did not close the round on the fix: %+v", finished.FailureRounds)
	}
}

// TestAFailedCIFixRetriesTheImplementationWithItsOwnReport has the fix agent report its own failure
// without naming another task, first at the unchanged head and then, from the retry, with a new
// commit. Each failure waits for the round's running test, then retries work once more with the
// failed report as its finding: an ordinary attempt that follows the failed one, not a second CI fix
// of the same job, while the tester keeps its one attempt and the job its one fix.
func TestAFailedCIFixRetriesTheImplementationWithItsOwnReport(t *testing.T) {
	r := newCIFixRound(t, testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}}), "test")
	failed := r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
		report.Facts{Summary: "The build still fails", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if held := r.Workflow(t); len(held.FailureRounds) != 1 || apitest.TaskSlotIn(t, held, "work").Attempt != r.fix {
		t.Fatalf("the failed fix retried work before the round's running test reported: %+v", held.FailureRounds)
	}
	r.reportCheck(t, "test", "pass")
	r.TaskWorkflowRig.TakeReturned(t, "work", "", failed, []string{failed.ID})
	requireRetry := func(previous, receipt, what string) string {
		t.Helper()
		view := r.Workflow(t)
		slot := apitest.TaskSlotIn(t, view, "work")
		retry := apitest.TaskAttemptIn(t, view, slot.Attempt)
		tests := slices.DeleteFunc(slices.Clone(view.Attempts), func(a workflowstore.TaskAttempt) bool { return a.Task != "test" })
		if slot.Attempt == previous || slot.TeamRun != r.Team || !slot.LaunchReady || retry.Previous != previous ||
			retry.FixCheck != "" || retry.Report != nil || !retry.Current || !slices.Contains(retry.Findings, receipt) {
			t.Fatalf("%s did not retry work with its report as an ordinary attempt after %s: slot=%+v retry=%+v", what, previous, slot, retry)
		}
		if len(view.FailureRounds) != 0 || len(view.CIFailures) != 1 || view.CIFailures[0].Fix != r.fix ||
			len(tests) != 1 || tests[0].ID != r.checks["test"] || apitest.TaskSlotIn(t, view, "test").Attempt != r.checks["test"] {
			t.Fatalf("%s scheduled a checker or a second CI fix: rounds=%+v failures=%+v tests=%+v", what, view.FailureRounds, view.CIFailures, tests)
		}
		return retry.ID
	}
	retry := requireRetry(r.fix, failed.ID, "the fix's failure at the unchanged head")
	changed := r.ReportFor(t, retry, r.ConfirmAt(t, retry, r.implementer, apitest.TaskWorkflowHead), r.implementer,
		report.Facts{Summary: "The new commit still fails", Verdict: "fail", Commit: apitest.LifecycleNextHead, Body: "{}"})
	r.TaskWorkflowRig.TakeReturned(t, "work", "", changed, []string{changed.ID})
	requireRetry(retry, changed.ID, "the retry's failure with a new commit")
}

// TestAFailureAtASupersededRevisionStartsNothing delivers a required job's failure at the head of
// an attempt that a later attempt of work has replaced, with no round open. While work's next
// attempt is already implementing on the same head, the failure starts no fix and leaves that
// attempt and its one launch alone; once a fix has reported a new head, a failure at the old head
// starts nothing either.
func TestAFailureAtASupersededRevisionStartsNothing(t *testing.T) {
	t.Parallel()
	requireNothing := func(t *testing.T, f testserver.TaskSettlementFixture, before workflowstore.TaskWorkflow, current string) {
		t.Helper()
		lint := testserver.FailedBuild()
		(*delivery.CheckStateAtCheckForTest(&lint)) = "lint"
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild(), lint)
		f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild(), lint)
		after := f.Workflow(t)
		attempt := apitest.TaskAttemptIn(t, after, current)
		if len(after.FailureRounds) != 0 || len(after.CIFailures) != len(before.CIFailures) || len(after.Attempts) != len(before.Attempts) ||
			apitest.TaskSlotIn(t, after, "work").Attempt != current || !attempt.Current ||
			len(attempt.Launches) != len(apitest.TaskAttemptIn(t, before, current).Launches) {
			t.Fatalf("a failure at the superseded head started work: rounds=%+v failures=%+v attempts=%d, want %d, slot=%+v current=%+v",
				after.FailureRounds, after.CIFailures, len(after.Attempts), len(before.Attempts), apitest.TaskSlotIn(t, after, "work"), attempt)
		}
	}
	t.Run("work already implementing", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true},
			map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
		work := f.Take(t, "work", f.Team)
		implementer := f.Worker(t, "session-superseded-implementer")
		produced := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
			report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
		review := f.Take(t, "review", f.Team)
		reviewer := f.Worker(t, "session-superseded-reviewer")
		failed := f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
		f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, []string{failed.ID})
		returned := apitest.TaskSlotIn(t, f.Workflow(t), "work").Attempt
		if returned == "" || returned == work {
			t.Fatalf("UNKNOWN: the failed review did not return work: %s", returned)
		}
		f.ConfirmAt(t, returned, implementer, apitest.TaskWorkflowHead)
		before := f.Workflow(t)
		if got := apitest.TaskAttemptIn(t, before, returned); len(before.FailureRounds) != 0 || len(before.CIFailures) != 0 ||
			got.Report != nil || len(got.Launches) != 1 {
			t.Fatalf("UNKNOWN: work's next attempt is not implementing with no round open: rounds=%+v attempt=%+v", before.FailureRounds, got)
		}
		requireNothing(t, f, before, returned)
	})
	t.Run("a fix reported a new head", func(t *testing.T) {
		t.Parallel()
		r := newCIFixRound(t, testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true}))
		r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
			report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
		apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", r.Issue.Key)
		before := r.Workflow(t)
		if len(before.FailureRounds) != 0 || apitest.TaskSlotIn(t, before, "work").Attempt != r.fix {
			t.Fatalf("UNKNOWN: the fix's new head left a round open: %+v", before.FailureRounds)
		}
		requireNothing(t, r.TaskSettlementFixture, before, r.fix)
	})
}

// TestRemovingTheImplementationDuringItsCIFixNeedsADisposition selects a plan version that drops
// work, and test and review of it, while work's CI fix runs and its unmerged result stands at the
// tested head, and names no cancellation. Dispatch refuses the version: the selected plan, the
// fix, its round and the running checks stay as they were, and the fix and the checks still finish
// the round.
func TestRemovingTheImplementationDuringItsCIFixNeedsADisposition(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	const first = ":::plan_task{#work}\nImplement the change.\n:::\n\n:::plan_task{#test}\nTest the change.\n:::\n\n" +
		":::plan_task{#review}\nReview the change.\n:::\n"
	const second = ":::plan_task{#gate}\nReview the gate.\n:::\n"
	document := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, second)
	testserver.AwaitSettled(t, f.Database, document)
	plan := uuid.NewString()
	selectPlan := func(version int, tasks ...map[string]any) *httptest.ResponseRecorder {
		return f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
		})
	}
	apitest.WantStatus(t, "select the plan with work and its checks", selectPlan(1,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}), http.StatusOK)
	r := newCIFixRound(t, f, "test", "review")
	before := r.Workflow(t)
	events := len(apitest.PlanEventsOf(t, f.Database, f.Issue.Key))
	answer := selectPlan(2, map[string]any{"id": "gate", "role": "reviewer"})
	if answer.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code != apicode.PlanInput.Name() ||
		!strings.Contains(answer.Body.String(), "needs an explicit disposition") {
		t.Fatalf("removing work during its CI fix without a cancellation: HTTP %d %s, want PLAN_INPUT that asks for a disposition", answer.Code, answer.Body)
	}
	selected, err := workflowstore.NewestPlan(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || selected == nil || selected.ID != plan || selected.Document == nil || selected.Document.Version != 1 || len(selected.Tasks) != 3 ||
		len(apitest.PlanEventsOf(t, f.Database, f.Issue.Key)) != events {
		t.Fatalf("the refused version replaced the selected plan: %+v (%v)", selected, err)
	}
	if after := r.Workflow(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refused version changed the fix, its round or the checks:\nbefore %+v\nafter  %+v", before, after)
	}
	r.reportCheck(t, "test", "pass")
	r.reportCheck(t, "review", "pass")
	r.requireFixHolds(t, "the refused removal and both passes")
	r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
		report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
	if finished := r.Workflow(t); len(finished.FailureRounds) != 0 || apitest.TaskSlotIn(t, finished, "work").Attempt != r.fix {
		t.Fatalf("the fix and the checks did not finish the round after the refused removal: %+v", finished.FailureRounds)
	}
}
