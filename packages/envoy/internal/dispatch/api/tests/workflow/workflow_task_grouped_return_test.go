//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/webhooktest"
)

// Two independent checks pinned to one implementation attempt at one head each fail it without
// naming it. In either report order the first failure holds the work in one round of both checks;
// the second report settles the round, and the work returns once with both reports.
func TestTwoUnnamedCheckFailuresReturnTheSoleAttestedAttemptOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	for _, testerFirst := range []bool{true, false} {
		name := "reviewer_first"
		if testerFirst {
			name = "tester_first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			work := f.Take(t, "work", f.Team)
			implementer := f.Worker(t, "session-pinned-implementer")
			produced := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
				report.Facts{Summary: "Implemented the work at the pinned head", Commit: head, Body: "{}"})
			test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
			tester, reviewer := f.Worker(t, "session-pinned-tester"), f.Worker(t, "session-pinned-reviewer")
			testBinding := f.ConfirmAt(t, test, tester, head)
			reviewBinding := f.ConfirmAt(t, review, reviewer, head)
			confirmed := f.Workflow(t)
			pinned := []workflowstore.AttemptInput{{Attempt: work, Attests: true}}
			for _, check := range []string{test, review} {
				if inputs := apitest.TaskAttemptIn(t, confirmed, check).Inputs; !slices.Equal(inputs, pinned) {
					t.Fatalf("check %s does not attest only the pinned attempt %s: %+v", check, work, inputs)
				}
			}

			ciPending := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
			proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
			f.PublishAt(t, head, nil, ciPending, proof)
			var testReceipt, reviewReceipt report.Receipt
			reportTest := func() {
				testReceipt = f.ReportFor(t, test, testBinding, tester,
					report.Facts{Summary: "The test fails the pinned work", Commit: head, Body: `{"finding":"test"}`})
				(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
				f.PublishAt(t, head, nil, ciPending, proof)
				f.RequireStoredDecision(t, testReceipt.ID, "fail")
			}
			reportReview := func() {
				reviewReceipt = f.ReportFor(t, review, reviewBinding, reviewer,
					report.Facts{Summary: "The review fails the pinned work", Verdict: "fail", Commit: head, Body: `{"finding":"review"}`})
			}
			first, second := reportReview, reportTest
			if testerFirst {
				first, second = reportTest, reportReview
			}

			first()
			held := f.Workflow(t)
			if len(held.FailureRounds) != 1 || !slices.Equal(held.FailureRounds[0].Failed, []string{work}) ||
				len(held.FailureRounds[0].Members) != 2 || !slices.Contains(held.FailureRounds[0].Members, test) ||
				!slices.Contains(held.FailureRounds[0].Members, review) {
				t.Fatalf("the first unnamed failure did not hold one round of both confirmed checks failing %s: %+v", work, held.FailureRounds)
			}
			requireTaskHeld(t, held, "work", work, "after the first report")

			second()
			findings := []string{testReceipt.ID, reviewReceipt.ID}
			slices.Sort(findings)
			settled := daemonTaskWorkflow(t, f.TaskWorkflowRig)
			requireTaskHeld(t, settled, "work", work, "after both reports and before the daemon requests a return")
			if len(settled.FailureRounds) != 1 || settled.FailureRounds[0].ID != held.FailureRounds[0].ID ||
				!slices.Equal(settled.FailureRounds[0].Failed, []string{work}) {
				t.Fatalf("both failures did not settle the original round for %s: %+v", work, settled.FailureRounds)
			}
			for _, check := range []string{test, review} {
				if state := apitest.TaskAttemptIn(t, settled, check).RoundState; state == nil || !slices.Equal(state.Failed, []string{work}) {
					t.Fatalf("the unnamed failure of %s did not target the sole attested attempt %s: %+v", check, work, state)
				}
			}
			replacement := f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, findings)
			var failed, members, reports []string
			if err := f.Database.Pool.QueryRow(t.Context(), `select failed::text[], members::text[], reports::text[]
				from workflow_task_failure_rounds where issue_key = $1 and id = $2 and finished_at is not null and merged_into is null`,
				f.Issue.Key, held.FailureRounds[0].ID).Scan(&failed, &members, &reports); err != nil {
				t.Fatalf("the round %s that held %s did not finish as itself: %v", held.FailureRounds[0].ID, work, err)
			}
			slices.Sort(reports)
			if !slices.Equal(failed, []string{work}) || len(members) != 2 || !slices.Equal(reports, findings) {
				t.Fatalf("the settled round did not name only the sole attested attempt %s with both reports %v: failed %v, members %v, reports %v",
					work, findings, failed, members, reports)
			}
			after := f.Workflow(t)
			for _, check := range []string{test, review} {
				if decision := apitest.TaskAttemptIn(t, after, check).Decision; decision != report.TaskFail {
					t.Fatalf("the unnamed failure of %s was recorded as %q, want a failure of %s", check, decision, work)
				}
			}
			returned := apitest.TaskAttemptIn(t, after, replacement)
			got := slices.Clone(returned.Findings)
			slices.Sort(got)
			if apitest.TaskSlotIn(t, after, "work").Attempt != replacement || returned.Previous != work || !slices.Equal(got, findings) ||
				taskAttemptCount(after, "work") != 2 || len(after.FailureRounds) != 0 {
				t.Fatalf("the settled round did not return %s once with both reports %v: slot %+v, replacement %+v, rounds %+v",
					work, findings, apitest.TaskSlotIn(t, after, "work"), returned, after.FailureRounds)
			}
		})
	}
}

func TestThePreviousDaemonCanTakeFailedWorkAfterItsChecksSettle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, release, firstVerdict, mode string
		upgrade                           bool
	}{
		{name: "both reviews fail", release: "50.0.3", firstVerdict: "fail"},
		{name: "only the last review fails", release: "50.0.3", firstVerdict: "pass"},
		{name: "51.0.0 takes after both reviews fail", release: "51.0.0", firstVerdict: "fail"},
		{name: "an unknown marker still offers the old take", release: "51.1.0", firstVerdict: "fail", mode: "unrecognized"},
		{name: "upgrade after the failure before the return", release: "51.0.0", firstVerdict: "fail", upgrade: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPreviousDaemonTakesAfterReviews(t, tc.release, tc.firstVerdict, tc.mode, tc.upgrade)
		})
	}
}

func assertPreviousDaemonTakesAfterReviews(t *testing.T, release, firstVerdict, mode string, upgrade bool) {
	t.Helper()
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "first", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "second", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-legacy-return-implementer")
	produced := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
		report.Facts{Summary: "Published the work", Commit: head, Body: "{}"})
	first := f.Take(t, "first", f.Team)
	second := f.Take(t, "second", f.Team)
	left := f.Worker(t, "session-legacy-return-first")
	right := f.Worker(t, "session-legacy-return-second")
	firstBinding := f.ConfirmAt(t, first, left, head)
	secondBinding := f.ConfirmAt(t, second, right, head)
	legacy := func(method, path string, caller testserver.TourCaller, body any) *httptest.ResponseRecorder {
		t.Helper()
		return previousTaskDaemonRequest(t, f.TaskWorkflowRig, release, mode, method, path, caller, body)
	}
	legacySlot := func(caller testserver.TourCaller) workflowstore.TaskSlot {
		t.Helper()
		public := apitest.WantStatus(t, "read the previous daemon's workflow", legacy(http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		requireInternalWorkflow(t, f.TaskWorkflowRig, mode, caller, public)
		return apitest.TaskSlotIn(t, apitest.DecodeBody[workflowstore.TaskWorkflow](t, public), "work")
	}
	firstReport := f.ReportReview(t, first, firstBinding, left, firstVerdict)
	if slot := legacySlot(f.Daemon); slot.Ready || slot.Attempt != work {
		t.Fatalf("the incomplete round offered a take or changed the held work: %+v", slot)
	}
	secondFailure := f.ReportReview(t, second, secondBinding, right, "fail")
	current := daemonTaskWorkflow(t, f.TaskWorkflowRig)
	requireInternalWorkflow(t, f.TaskWorkflowRig, report.GroupedTaskReturnMode, f.Daemon, f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil))
	if slot := apitest.TaskSlotIn(t, current, "work"); slot.Ready || slot.Attempt != work || len(current.FailureRounds) != 1 {
		t.Fatalf("the current workflow did not retain the held attempt and one round for Return: %+v", current)
	}
	if slot := legacySlot(testserver.TourPerson("alice")); slot.Ready {
		t.Fatalf("a person received the previous daemon's take readiness: %+v", slot)
	}
	ready := legacySlot(f.Daemon)
	if !ready.Ready || ready.Attempt != work || ready.ReadinessRevision <= 0 {
		t.Fatalf("the previous daemon cannot take the failed work after both checks settled: %+v", ready)
	}
	plain := apitest.TakeTaskBody(f.Team, uuid.NewString(), ready.ReadinessRevision)
	apitest.RequireRefused(t, f.Call(t, http.MethodPost, "/tasks/work/take", f.Daemon, plain),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	if upgrade {
		findings := []string{firstReport.ID, secondFailure.ID}
		slices.Sort(findings)
		key, request := f.TaskWorkflowRig.ReadTaskRetry(t, "work", "", produced, findings)
		grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "return the work after upgrading",
			postTaskRetry(t, f.TaskWorkflowRig, key, request), http.StatusOK))
		next := grant.Attempt
		ordinary := report.TaskTake{TeamRun: request.TeamRun, RequestID: request.RequestID, ReadinessRevision: request.ReadinessRevision,
			DependencyInputs: request.DependencyInputs}
		apitest.RequireRefused(t, f.Call(t, http.MethodPost, "/tasks/work/take", f.Daemon, ordinary),
			http.StatusConflict, "RUN_REPORT_CONFLICT")
		stale := ordinary
		stale.ReadinessRevision++
		apitest.RequireRefused(t, legacy(http.MethodPost, "/tasks/work/take", f.Daemon, stale),
			http.StatusConflict, "RUN_REPORT_CONFLICT")
		replay := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "recover the grouped grant after rolling back the daemon",
			legacy(http.MethodPost, "/tasks/work/take", f.Daemon, ordinary), http.StatusOK))
		if replay.Task != grant.Task || replay.TeamRun != grant.TeamRun || replay.Attempt != next {
			t.Fatalf("the rolled-back daemon found %+v, want the grouped grant %+v", replay, grant)
		}
		apitest.RequireRefused(t, legacy(http.MethodPost, "/tasks/work/take", f.Daemon, plain),
			http.StatusConflict, "RUN_REPORT_CONFLICT")
		after := daemonTaskWorkflow(t, f.TaskWorkflowRig)
		if taskAttemptCount(after, "work") != 2 || apitest.TaskSlotIn(t, after, "work").Attempt != next ||
			!slices.Equal(apitest.TaskAttemptIn(t, after, next).Findings, findings) {
			t.Fatalf("the replacement daemon did not keep exactly one Return with findings %v: %+v", findings, after.Attempts)
		}
		return
	}
	wrongTeam := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), ready.ReadinessRevision)
	apitest.RequireRefused(t, legacy(http.MethodPost, "/tasks/work/take", f.Daemon, wrongTeam),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	body := apitest.TakeTaskBody(f.Team, uuid.NewString(), ready.ReadinessRevision)
	take := func() report.TaskGrant {
		t.Helper()
		return apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take with the previous daemon's request",
			legacy(http.MethodPost, "/tasks/work/take", f.Daemon, body), http.StatusOK))
	}
	grant := take()
	after := f.Workflow(t)
	slot := apitest.TaskSlotIn(t, after, "work")
	if grant.Attempt == "" || grant.Attempt == work || slot.Attempt != grant.Attempt || grant.TeamRun != f.Team ||
		!slot.LaunchReady || taskAttemptCount(after, "work") != 2 {
		t.Fatalf("the previous daemon's take did not select exactly one launchable replacement: grant %+v, slot %+v", grant, slot)
	}
	replacement := apitest.TaskAttemptIn(t, after, grant.Attempt)
	findings := []string{secondFailure.ID}
	if firstVerdict == "fail" {
		findings = append(findings, firstReport.ID)
	}
	slices.Sort(findings)
	if replacement.Previous != work || !slices.Equal(replacement.Findings, findings) {
		t.Fatalf("replacement %+v did not keep the failed attempt and findings %v", replacement, findings)
	}
	if replay := take(); replay != grant || taskAttemptCount(f.Workflow(t), "work") != 2 {
		t.Fatalf("the same previous daemon take answered %+v, want the one saved grant %+v", replay, grant)
	}
}

// T attests A, W attests A and B, R attests B and C, and S attests C. T's failure of A and R's failure
// of B combine through W into one round, so neither A nor B returns while W or S is still open. After
// S settles, A and B each return once with the reports that failed them, and unnamed C does not return.
func TestOverlappingFailureGroupsCombineThroughTheSharedCheck(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	check := func(id string, attests ...string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "attests": attests}
	}
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "c", "role": "implementer"},
		check("t", "a"), check("w", "a", "b"), check("r", "b", "c"), check("s", "c"))
	attempts := make(map[string]string)
	produced := make(map[string]report.Receipt)
	for _, id := range []string{"a", "b", "c"} {
		attempts[id] = f.Take(t, id, f.Team)
		author := f.Worker(t, "session-overlap-implementer-"+id)
		produced[id] = f.ReportFor(t, attempts[id], f.ConfirmAt(t, attempts[id], author, head), author,
			report.Facts{Summary: "Implemented " + id, Commit: head, Body: "{}"})
	}
	bindings := make(map[string]string)
	workers := make(map[string]testserver.TourCaller)
	for _, id := range []string{"t", "w", "r", "s"} {
		attempts[id] = f.Take(t, id, f.Team)
		workers[id] = f.Worker(t, "session-overlap-check-"+id)
		bindings[id] = f.ConfirmAt(t, attempts[id], workers[id], head)
	}
	checkReport := func(id, verdict, summary string, named ...string) report.Receipt {
		return f.ReportFor(t, attempts[id], bindings[id], workers[id],
			report.Facts{Summary: summary, Verdict: verdict, Commit: head, Body: "{}", FailedTasks: named})
	}
	ids := func(tasks ...string) []string {
		out := make([]string, 0, len(tasks))
		for _, task := range tasks {
			out = append(out, attempts[task])
		}
		slices.Sort(out)
		return out
	}
	sorted := func(values []string) []string {
		out := slices.Clone(values)
		slices.Sort(out)
		return out
	}

	failedT := checkReport("t", "fail", "T finds A broken")
	opened := f.Workflow(t)
	if len(opened.FailureRounds) != 1 || !slices.Equal(sorted(opened.FailureRounds[0].Members), ids("t", "w")) ||
		!slices.Equal(opened.FailureRounds[0].Failed, ids("a")) {
		t.Fatalf("T's failure did not hold A with the confirmed checks T and W: %+v", opened.FailureRounds)
	}
	failedR := checkReport("r", "fail", "R finds B broken", "b")
	combined := f.Workflow(t)
	if len(combined.FailureRounds) != 1 || combined.FailureRounds[0].ID != opened.FailureRounds[0].ID ||
		!slices.Equal(sorted(combined.FailureRounds[0].Members), ids("t", "w", "r", "s")) ||
		!slices.Equal(sorted(combined.FailureRounds[0].Failed), ids("a", "b")) {
		t.Fatalf("the groups of A and B did not combine through W into one round of T, W, R and S: %+v", combined.FailureRounds)
	}
	requireHold := func(when string) {
		t.Helper()
		view := f.Workflow(t)
		for _, task := range []string{"a", "b", "c"} {
			requireTaskHeld(t, view, task, attempts[task], when)
		}
		if len(view.FailureRounds) != 1 || view.FailureRounds[0].ID != opened.FailureRounds[0].ID {
			t.Fatalf("the combined round did not stay open %s: %+v", when, view.FailureRounds)
		}
	}
	requireHold("before W reports")
	failedW := checkReport("w", "fail", "W finds A and B broken together", "a", "b")
	requireHold("while S is still open")
	checkReport("s", "pass", "S finds C sound")

	requireHold("after S reports and before a daemon requests a return")
	view := daemonTaskWorkflow(t, f.TaskWorkflowRig)
	if len(view.FailureRounds) != 1 || view.FailureRounds[0].ID != opened.FailureRounds[0].ID ||
		!slices.Equal(sorted(view.FailureRounds[0].Failed), ids("a", "b")) {
		t.Fatalf("the settled combined round should hold only A and B as failed: %+v", view.FailureRounds)
	}
	round := view.FailureRounds[0]
	slot, source := apitest.TaskSlotIn(t, view, "c"), apitest.TaskAttemptIn(t, view, attempts["c"])
	unnamed := report.TaskTake{TeamRun: slot.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
		TeamIssue: source.TeamIssue, DependencyInputs: slot.DependencyInputs,
		Retry: &report.TaskRetry{Attempt: source.ID, Receipt: produced["c"].ID, Round: &round,
			Inputs: append([]report.AttemptInput{}, source.Inputs...), Findings: []string{}}}
	refused := postTaskRetry(t, f.TaskWorkflowRig, slot.Key, unnamed)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, "the failure round changed") {
		t.Fatalf("the return of unnamed C was refused for the wrong reason: %s", refused.Body)
	}
	requireHold("after the refused return of C")

	own := map[string][]string{"a": sorted([]string{failedT.ID, failedW.ID}), "b": sorted([]string{failedR.ID, failedW.ID})}
	next := map[string]string{
		"a": f.TaskWorkflowRig.TakeReturned(t, "a", "", produced["a"], own["a"]),
		"b": f.TaskWorkflowRig.TakeReturned(t, "b", "", produced["b"], own["b"]),
	}
	after := f.Workflow(t)
	for _, task := range []string{"a", "b"} {
		returned := apitest.TaskAttemptIn(t, after, next[task])
		if apitest.TaskSlotIn(t, after, task).Attempt != next[task] || returned.Previous != attempts[task] ||
			!slices.Equal(sorted(returned.Findings), own[task]) || taskAttemptCount(after, task) != 2 {
			t.Fatalf("%s did not return once with only its findings %v: %+v", task, own[task], returned)
		}
	}
	requireTaskHeld(t, after, "c", attempts["c"], "after A and B returned")
	if len(after.FailureRounds) != 0 {
		t.Fatalf("the combined round stayed open after both returns: %+v", after.FailureRounds)
	}
}

// A CI repair is running when a test and a review of the same work fail it. Each finding goes to the
// repair agent's session once while the repair runs, and neither opens another return.
func TestTheRunningCIFixReceivesBothManualFindingsWithoutAnotherReturn(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-repair-implementer")
	produced := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
		report.Facts{Summary: "Implemented work", Commit: head, Body: "{}"})
	test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
	tester, reviewer := f.Worker(t, "session-repair-tester"), f.Worker(t, "session-repair-reviewer")
	testBinding := f.ConfirmAt(t, test, tester, head)
	reviewBinding := f.ConfirmAt(t, review, reviewer, head)
	f.PublishAt(t, head, nil, testserver.FailedBuild())
	failure := daemonTaskWorkflow(t, f.TaskWorkflowRig)
	requireTaskHeld(t, failure, "work", work, "after the CI failure and before the daemon requests a return")
	fix := f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, nil, "build")
	fixer := f.Worker(t, apitest.TourRecipient)
	f.ConfirmAt(t, fix, fixer, head)
	running := f.Workflow(t)
	if len(running.CIFailures) != 1 || running.CIFailures[0].Fix != fix || apitest.TaskSlotIn(t, running, "work").Attempt != fix ||
		apitest.TaskAttemptIn(t, running, fix).Report != nil || taskAttemptCount(running, "work") != 2 {
		t.Fatalf("UNKNOWN: the CI repair %s is not the running fix of %s: %+v", fix, work, running.CIFailures)
	}

	var mu sync.Mutex
	var sends []listenerwire.SendRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Errorf("decode a send to the repair agent: %v", err)
			}
			mu.Lock()
			sends = append(sends, send)
			mu.Unlock()
			core.WriteJSON(w, http.StatusOK, map[string]string{
				"event_id": "envelope-" + uuid.NewString(), "recipient": apitest.TourRecipient,
				"recipient_state": dispatchenvoy.StateLive, "state": dispatchenvoy.SendStateConnected,
			})
		case r.URL.Path == "/v1/registry/"+apitest.TourRecipient:
			core.WriteJSON(w, http.StatusOK, apitest.ReadAsBeforeLiveRow(apitest.TourRecipient, "repair agent", []string{"steer", "aside", "btw"}))
		default:
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "no live session", "state": dispatchenvoy.StateGone})
		}
	}))
	t.Cleanup(listener.Close)
	publisher := conversations.NewAgentPublishRecorder()
	(*api.ServerDepsForTest(f.Served)).Envoy = dispatchenvoy.New(listener.URL, dispatchenvoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listener.URL)))
	(*api.ServerDepsForTest(f.Served)).AgentPublisher = publisher

	type finding struct {
		receipt report.Receipt
		intent  model.DeliveryIntent
	}
	var findings []finding
	for _, manual := range []struct {
		attempt, binding string
		author           testserver.TourCaller
		summary, body    string
	}{
		{test, testBinding, tester, "The test names work while its repair runs", `{"finding":"test of work"}`},
		{review, reviewBinding, reviewer, "The review names work while its repair runs", `{"finding":"review of work"}`},
	} {
		receipt := f.ReportFor(t, manual.attempt, manual.binding, manual.author, report.Facts{
			Summary: manual.summary, Verdict: "fail", FailedTasks: []string{"work"}, Commit: head, Body: manual.body,
		})
		intents, err := testserver.ReadDeliveryIntents(t.Context(), f.Database.Pool, `state = 'pending' and event_id in (
			select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3)`, f.Issue.Key, report.Event, receipt.ID)
		if err != nil || len(intents) != 1 || !strings.HasPrefix(intents[0].DedupeID, legionkit.TaskFixFindingIntentPrefix) {
			t.Fatalf("the finding %s queued %+v (%v), want one finding for the running repair", receipt.ID, intents, err)
		}
		findings = append(findings, finding{receipt, intents[0]})
	}
	testserver.RelaySeededIntents(t, f.Served, f.Database, findings[0].intent.PostID, findings[1].intent.PostID)

	mu.Lock()
	received := slices.Clone(sends)
	mu.Unlock()
	if len(received) != len(findings) {
		t.Fatalf("the repair agent received %d sends, want one for each of the %d findings: %+v", len(received), len(findings), received)
	}
	for _, sent := range findings {
		i := slices.IndexFunc(received, func(send listenerwire.SendRequest) bool { return send.IdempotencyKey == sent.intent.DedupeID })
		if i < 0 || received[i].TargetSession != fixer.Token || !strings.Contains(received[i].Message, sent.receipt.ID) ||
			!strings.Contains(received[i].Message, sent.receipt.Summary) {
			t.Errorf("the repair agent %s did not receive finding %s once with its report: %+v", fixer.Token, sent.receipt.ID, received)
		}
		delivery, err := conversationkit.LoadCommentDeliveryForTest(t.Context(), f.Database.Pool, sent.intent.PostID, sent.intent.Target, 1)
		if err != nil || delivery.State != model.DeliveryStateSent || delivery.Error != nil {
			t.Errorf("finding %s was not sent to the running repair: %+v (%v)", sent.receipt.ID, delivery, err)
		}
	}
	if published := publisher.Published(); len(published) != 0 {
		t.Errorf("a finding for the live repair agent was queued instead of sent: %+v", published)
	}
	after := f.Workflow(t)
	if len(after.CIFailures) != 1 || after.CIFailures[0].Fix != fix || apitest.TaskSlotIn(t, after, "work").Attempt != fix ||
		taskAttemptCount(after, "work") != 2 || len(after.Attempts) != len(running.Attempts) || len(after.FailureRounds) != 1 {
		t.Fatalf("the manual findings opened another return during the running repair: slot %+v, CI %+v, rounds %+v",
			apitest.TaskSlotIn(t, after, "work"), after.CIFailures, after.FailureRounds)
	}
}

func TestAStaleReturnRequestKeepsItsRefusalAndChangesNothing(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	type custody struct {
		Task, Attempt, TeamRun string
		Attempts               []string
	}
	read := func(t *testing.T, f testserver.TaskSettlementFixture, task string) custody {
		t.Helper()
		view := f.Workflow(t)
		slot := apitest.TaskSlotIn(t, view, task)
		state := custody{Task: task, Attempt: slot.Attempt, TeamRun: slot.TeamRun}
		for _, attempt := range view.Attempts {
			state.Attempts = append(state.Attempts, attempt.ID)
		}
		slices.Sort(state.Attempts)
		return state
	}
	requireSame := func(t *testing.T, want, got custody, when string) {
		t.Helper()
		if want.Attempt != got.Attempt || want.TeamRun != got.TeamRun || !slices.Equal(want.Attempts, got.Attempts) {
			t.Fatalf("%s changed custody or attempts of %s: before %+v, after %+v", when, want.Task, want, got)
		}
	}
	refuse := func(t *testing.T, f testserver.TaskSettlementFixture, key string, take report.TaskTake, reason string) *httptest.ResponseRecorder {
		t.Helper()
		refused := postTaskRetry(t, f.TaskWorkflowRig, key, take)
		apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
		if _, got := testserver.RefusalOf(t, refused); !strings.Contains(got, reason) {
			t.Fatalf("the stale return was refused with %q, want %q: %s", got, reason, refused.Body)
		}
		return refused
	}

	t.Run("custody", func(t *testing.T) {
		f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"},
			map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
		work := f.Take(t, "work", f.Team)
		implementer := f.Worker(t, "session-stale-custody-implementer")
		workBinding := f.ConfirmAt(t, work, implementer, head)
		produced := f.ReportFor(t, work, workBinding, implementer, report.Facts{Summary: "Implemented work", Commit: head, Body: "{}"})
		review := f.Take(t, "review", f.Team)
		reviewer := f.Worker(t, "session-stale-custody-reviewer")
		failure := f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "fail")
		key, request := f.TaskWorkflowRig.ReadTaskRetry(t, "work", "", produced, []string{failure.ID})

		closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the failed work for its team",
			f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/release/close", f.Daemon,
				map[string]string{"team_run": f.Team, "attempt": work}), http.StatusOK))
		apitest.WantStatus(t, "release the failed work after its launch ended", f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/release/open", f.Daemon,
			map[string]any{"team_run": f.Team, "release_id": closed.ReleaseID,
				"ended": []workflowstore.LaunchEnd{{Attempt: work, Number: 1, BindingID: workBinding}}}), http.StatusOK)
		other := uuid.NewString()
		taken := f.Take(t, "work", other)
		before := read(t, f, "work")
		if before.Attempt != taken || before.TeamRun != other {
			t.Fatalf("UNKNOWN: the other team does not hold the work: %+v", before)
		}
		refused := refuse(t, f, key, request, "the failed attempt's holder changed")
		requireSame(t, before, read(t, f, "work"), "the refused stale return")

		takerSession := f.Worker(t, "session-stale-custody-taker")
		takerBinding := uuid.NewString()
		apitest.WantStatus(t, "the new holder confirms its own launch", f.Call(t, http.MethodPut, "/runs/"+taken+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": other, "session": takerSession.Token, "binding_id": takerBinding, "agent_key": takerSession.Token,
			"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": head, "readiness_revision": f.LaunchRevision(t, taken),
		}), http.StatusOK)
		f.ReportFor(t, taken, takerBinding, takerSession, report.Facts{Summary: "The new holder finished the work", Commit: head, Body: "{}"})
		changed := read(t, f, "work")
		replay := postTaskRetry(t, f.TaskWorkflowRig, key, request)
		if replay.Code != refused.Code || replay.Body.String() != refused.Body.String() {
			t.Fatalf("the stale request did not replay its saved refusal after the holder reported: %d %s, want %d %s",
				replay.Code, replay.Body, refused.Code, refused.Body)
		}
		requireSame(t, changed, read(t, f, "work"), "the replayed stale return")
		current := daemonTaskWorkflow(t, f.TaskWorkflowRig)
		if slices.ContainsFunc(current.FailureRounds, func(round report.TaskFailureRound) bool {
			return !round.Superseded && slices.Contains(round.Failed, taken)
		}) {
			t.Fatalf("a fresh decision on the current facts would return the new holder's work %s: %+v", taken, current.FailureRounds)
		}
	})

	t.Run("superseded input", func(t *testing.T) {
		f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "base", "role": "implementer"},
			map[string]any{"id": "work", "role": "implementer", "needs": []string{"base"}},
			map[string]any{"id": "check-base", "role": "reviewer", "attests": []string{"base"}},
			map[string]any{"id": "check-work", "role": "reviewer", "attests": []string{"work"}})
		base := f.Take(t, "base", f.Team)
		baseAuthor := f.Worker(t, "session-stale-input-base")
		baseReceipt := f.ReportFor(t, base, f.ConfirmAt(t, base, baseAuthor, head), baseAuthor,
			report.Facts{Summary: "Implemented the base", Commit: head, Body: "{}"})
		work := f.Take(t, "work", f.Team)
		workAuthor := f.Worker(t, "session-stale-input-work")
		produced := f.ReportFor(t, work, f.ConfirmAt(t, work, workAuthor, head), workAuthor,
			report.Facts{Summary: "Implemented the work on the base", Commit: head, Body: "{}"})
		checkWork := f.Take(t, "check-work", f.Team)
		workReviewer := f.Worker(t, "session-stale-input-work-reviewer")
		failure := f.ReportReview(t, checkWork, f.ConfirmAt(t, checkWork, workReviewer, head), workReviewer, "fail")
		key, request := f.TaskWorkflowRig.ReadTaskRetry(t, "work", "", produced, []string{failure.ID})

		checkBase := f.Take(t, "check-base", f.Team)
		baseReviewer := f.Worker(t, "session-stale-input-base-reviewer")
		baseFailure := f.ReportReview(t, checkBase, f.ConfirmAt(t, checkBase, baseReviewer, head), baseReviewer, "fail")
		nextBase := f.TaskWorkflowRig.TakeReturned(t, "base", "", baseReceipt, []string{baseFailure.ID})
		before := read(t, f, "work")
		if before.Attempt != work || before.TeamRun != f.Team {
			t.Fatalf("UNKNOWN: superseding the input changed the work's holder: %+v", before)
		}
		const inputsChanged = "the failed attempt or its inputs changed"
		refused := refuse(t, f, key, request, inputsChanged)
		requireSame(t, before, read(t, f, "work"), "the refused stale return")

		f.ReportFor(t, nextBase, f.ConfirmAt(t, nextBase, baseAuthor, head), baseAuthor,
			report.Facts{Summary: "Corrected the base", Commit: apitest.LifecycleNextHead, Body: "{}"})
		retaken := f.Take(t, "work", f.Team)
		changed := read(t, f, "work")
		if retaken == work || changed.Attempt != retaken {
			t.Fatalf("UNKNOWN: the team did not retake the work on the corrected base: %+v", changed)
		}
		replay := postTaskRetry(t, f.TaskWorkflowRig, key, request)
		if replay.Code != refused.Code || replay.Body.String() != refused.Body.String() {
			t.Fatalf("the stale request did not replay its saved refusal after the retake: %d %s, want %d %s",
				replay.Code, replay.Body, refused.Code, refused.Body)
		}
		requireSame(t, changed, read(t, f, "work"), "the replayed stale return")
		fresh := request
		fresh.RequestID = uuid.NewString()
		answered := refuse(t, f, key, fresh, "the failed attempt's holder changed")
		if answered.Body.String() == refused.Body.String() {
			t.Fatalf("a new request on the current facts got the saved answer: %s", answered.Body)
		}
		requireSame(t, changed, read(t, f, "work"), "the fresh refused return")
	})
}

func TestOnlyTheOutsideHolderReturnsItsFailedSourceTask(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"),
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	taker, outsideTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	if core.LegionProjectOfForTest(source.Issue.Key) == core.LegionProjectOfForTest(taker.Issue.Key) {
		t.Fatal("the source and taking team must be in different projects")
	}
	takeBody := apitest.OutsideTaskTakeBody(taker.Issue.Key, outsideTeam, source.Revision(t, "work"), "acme/source", "implementer")
	outside := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the outside team takes the source work",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, takeBody), http.StatusOK)).Attempt
	worker := taker.Worker(t, "session-outside-return-worker")
	binding := uuid.NewString()
	apitest.WantStatus(t, "the outside team confirms its launch for durable reports", source.Call(t, http.MethodPut,
		"/runs/"+outside+"/launches/1"+apitest.DurableReportBind, taker.Daemon, map[string]any{
			"team_run": outsideTeam, "session": worker.Token, "binding_id": binding,
			"readiness_revision": source.LaunchRevision(t, outside),
		}), http.StatusOK)
	produced := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the outside team reports the work",
		source.Submit(t, outside, binding, worker,
			report.Facts{Summary: "The outside team implemented the work", Commit: head, Body: "{}"}), http.StatusOK))
	team := uuid.NewString()
	review := source.Take(t, "review", team)
	reviewer := source.Worker(t, "session-outside-return-reviewer")
	failure := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the source team's review fails the outside work",
		source.Submit(t, review, source.Confirm(t, review, team, reviewer), reviewer,
			report.Facts{Summary: "The outside work misses a case", Verdict: "fail", Commit: head, Body: "{}"}), http.StatusOK))
	architect, _ := takeBody["architect_session"].(string)
	key, take := source.ReadTaskRetry(t, "work", architect, produced, []string{failure.ID})
	if take.TeamIssue != taker.Issue.Key || take.TeamRun != outsideTeam {
		t.Fatalf("UNKNOWN: the failed work is not held by the outside team: %+v", take)
	}
	requireTaskHeld(t, daemonTaskWorkflow(t, source), "work", outside, "after the review and before the daemon requests a return")
	substitute := take
	substitute.RequestID, substitute.TeamIssue, substitute.ArchitectSession = uuid.NewString(), "", ""
	foreign := take
	foreign.RequestID = uuid.NewString()
	for _, refusal := range []struct {
		name    string
		request report.TaskTake
		status  int
		code    string
		reason  string
	}{
		{"a substitute", substitute, http.StatusConflict, "RUN_REPORT_CONFLICT",
			"the failed attempt's holder changed"},
		{"the holder's evidence", foreign, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "the executing daemon must name its own team's issue"},
	} {
		refused := postTaskRetry(t, source, key, refusal.request)
		apitest.RequireRefused(t, refused, refusal.status, refusal.code)
		if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, refusal.reason) {
			t.Fatalf("the source issue's daemon sent %s for the outside team's work and got %d %s, want %q and no return",
				refusal.name, refused.Code, refused.Body, refusal.reason)
		}
		requireTaskHeld(t, daemonTaskWorkflow(t, source), "work", outside, "after refusing the source daemon")
	}

	api.ServerDepsForTest(source.Served).AllowOmittedArchitectSession = true
	ordinaryPath := "/tasks/" + url.PathEscape(key) + "/take"
	var status string
	if err := source.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, source.Issue.Key).Scan(&status); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, source.Database, "park the source while keeping custody", `update issues set status = 'backlog' where key = $1`, source.Issue.Key)
	parked := apitest.OutsideTaskTakeBody(taker.Issue.Key, outsideTeam, take.ReadinessRevision, "acme/source", "implementer")
	apitest.RequireRefused(t, previousTaskDaemonRequest(t, source, "50.0.3", "", http.MethodPost, ordinaryPath, taker.Daemon, parked),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireTaskHeld(t, daemonTaskWorkflow(t, source), "work", outside, "while the source was parked")
	apitest.SeedExec(t, source.Database, "resume the source for its holder's Return", `update issues set status = $2 where key = $1`, source.Issue.Key, status)

	withoutArchitect := apitest.OutsideTaskTakeBody(taker.Issue.Key, outsideTeam, take.ReadinessRevision, "acme/source", "implementer")
	delete(withoutArchitect, "architect_session")
	apitest.RequireRefused(t, previousTaskDaemonRequest(t, source, "50.0.3", "", http.MethodPost, ordinaryPath, taker.Daemon, withoutArchitect),
		http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	requireTaskHeld(t, daemonTaskWorkflow(t, source), "work", outside, "after the previous daemon omitted its architect")

	path := "/tasks/" + url.PathEscape(key) + "/take?return=true"
	granted := apitest.WantStatus(t, "the outside holder's daemon returns its work", source.Call(t, http.MethodPost, path, taker.Daemon, take), http.StatusOK)
	grant := apitest.DecodeBody[report.TaskGrant](t, granted)
	after := daemonTaskWorkflow(t, source)
	returned := apitest.TaskAttemptIn(t, after, grant.Attempt)
	if grant.TeamRun != outsideTeam || grant.Attempt == outside || apitest.TaskSlotIn(t, after, "work").Attempt != grant.Attempt ||
		returned.Previous != outside || returned.TeamIssue != taker.Issue.Key ||
		!slices.Equal(returned.Findings, []string{failure.ID}) || taskAttemptCount(after, "work") != 2 {
		t.Fatalf("the outside holder did not return its work once with the finding: grant %+v, attempt %+v", grant, returned)
	}
	if replay := source.Call(t, http.MethodPost, path, taker.Daemon, take); replay.Code != granted.Code || replay.Body.String() != granted.Body.String() {
		t.Fatalf("the holder's return did not replay its saved answer: %d %s", replay.Code, replay.Body)
	}
}

func TestOnlyTheOutsideHolderReturnsItsFailedSourceTaskCI(t *testing.T) {
	t.Parallel()
	const (
		repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
		check, job         = "build", apitest.CiCheckRun
		runID              = int64(901)
	)
	source := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	sourceProject, takerProject := core.LegionProjectOfForTest(source.Issue.Key), core.LegionProjectOfForTest(taker.Issue.Key)
	if sourceProject == takerProject {
		t.Fatal("the source and taking team must be in different projects")
	}
	apitest.SeedExec(t, source.Database, "complete the source pull's attribution", `
		update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, repo, number, source.Issue.Key)
	verification := testserver.CreateIssueDocument(t, source.Handler, source.Issue.Key, "verification.md",
		apitest.CheckStatesBlock(check, apitest.CiCheckKept, "Build the source change."))
	testserver.AwaitSettled(t, source.Database, verification.ID)
	apitest.ApproveVersion(t, source.Handler, verification.ID, "alice", 1)

	takeBody := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), repo, "implementer")
	original := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the source task with the outside daemon",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, takeBody), http.StatusOK))
	if original.Attempt == "" || original.Task == "" || original.TeamRun != team {
		t.Fatalf("the outside daemon received the wrong source task grant: %+v", original)
	}
	worker := taker.Worker(t, "session-outside-ci-worker")
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind the outside launch to the source pull", source.Call(t, http.MethodPut,
		"/runs/"+original.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, report.Binding{
			TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			Repository: repo, PullRequest: number, Revision: head, ReadinessRevision: source.LaunchRevision(t, original.Attempt),
		}), http.StatusOK)
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	produced := source.ReportFor(t, original.Attempt, binding, worker, report.Facts{
		Summary: "Implemented the source task", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
	})

	requireCounts := func(stage string, wantPending, wantAssigned, wantAttempts int) {
		t.Helper()
		var pending, assigned, attempts int
		err := source.Database.Pool.QueryRow(t.Context(), `select
			(select count(*) from workflow_task_pending_ci_failures where issue_key in ($1, $2)),
			(select count(*) from workflow_task_ci_failures where issue_key in ($1, $2)),
			(select count(*) from workflow_task_attempts where issue_key in ($1, $2) and task_key = $3)`,
			source.Issue.Key, taker.Issue.Key, original.Task).Scan(&pending, &assigned, &attempts)
		if err != nil || pending != wantPending || assigned != wantAssigned || attempts != wantAttempts {
			t.Fatalf("%s across %s and %s: pending=%d assigned=%d attempts=%d (%v), want %d/%d/%d",
				stage, source.Issue.Key, taker.Issue.Key, pending, assigned, attempts, err, wantPending, wantAssigned, wantAttempts)
		}
	}
	requireCounts("before CI publishes", 0, 0, 1)
	after := apitest.LastEventID(t, source.Database)
	deliverOutsideTaskCIFailure(t, source.TaskWorkflowRig, repo, number, head, job, runID)
	settleRounds(t, source.Settler, source.Issue.Key)
	events := apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, source.Database, after), check, head)
	resultID := core.CiResultIDPrefix + strconv.FormatInt(runID, 10)
	if len(events) != 1 || events[0].Issue != source.Issue.Key || events[0].Actor.ID != model.CheckStatesActor.ID ||
		events[0].Payload.Repo != repo || !slices.Equal(events[0].Payload.PullRequests, []int{number}) ||
		events[0].State() != "no" || events[0].Payload.Reason != "fail" || events[0].Payload.CICase != "failure" ||
		!slices.Contains(events[0].Payload.Results, resultID) {
		t.Fatalf("the background settler published %v, want one failure of %s at %s#%d on %s from %s",
			events, check, repo, number, head, resultID)
	}
	requireCounts("after the background publication and before the workflow read", 1, 0, 1)
	wantCI := report.TaskCIResult{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID, Head: head, Check: check}
	var round string
	if err := source.Database.Pool.QueryRow(t.Context(), `select round::text, serial, event_cursor, coalesce(ci_result_id, '')
		from workflow_task_pending_ci_failures where issue_key = $1 and source = $2 and repo = $3 and head = $4 and check_id = $5`,
		source.Issue.Key, original.Attempt, repo, head, check).Scan(&round, &wantCI.Serial, &wantCI.Cursor, &wantCI.Result); err != nil ||
		round == "" || wantCI.Serial <= 0 || wantCI.Cursor != events[0].Seq || wantCI.Result != resultID {
		t.Fatalf("the source did not store the published pending failure: round=%s evidence=%+v (%v)", round, wantCI, err)
	}

	const restricted = "outside-ci-reader@example.com"
	testserver.SeedMember(t, source.Database, *api.ServerDepsForTest(source.Served), restricted, "restricted", takerProject)
	reader := testserver.TourPerson(restricted)
	apitest.WantStatus(t, "the restricted person can read the executing team's issue",
		taker.Call(t, http.MethodGet, "/workflow", reader, nil), http.StatusOK)
	apitest.WantStatus(t, "the restricted person cannot read the source issue",
		source.Call(t, http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)

	asHolder := source.TaskWorkflowRig
	asHolder.Daemon = taker.Daemon
	architect, _ := takeBody["architect_session"].(string)
	key, take := asHolder.ReadTaskRetry(t, "work", architect, produced, nil, check)
	if key != original.Task || take.TeamIssue != taker.Issue.Key || take.TeamRun != team ||
		take.Retry.Round.ID != round || !slices.Equal(take.Retry.CI, []report.TaskCIResult{wantCI}) {
		t.Fatalf("the outside holder did not read the exact pending failure and custody: key=%s take=%+v retry=%+v", key, take, take.Retry)
	}
	path := "/tasks/" + url.PathEscape(key) + "/take?return=true"
	foreign := take
	foreign.RequestID = uuid.NewString()
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, path, source.Daemon, foreign), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	wrongCI := *take.Retry
	wrongCI.CI = slices.Clone(wrongCI.CI)
	wrongCI.CI[0].Cursor++
	wrong := take
	wrong.RequestID, wrong.Retry = uuid.NewString(), &wrongCI
	refused := source.Call(t, http.MethodPost, path, taker.Daemon, wrong)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, "the applicable CI result changed") {
		t.Fatalf("the wrong CI cursor was refused for a different reason: %s", refused.Body)
	}
	requireCounts("after the two refused Returns", 1, 0, 1)

	granted := apitest.WantStatus(t, "return the exact pending failure as the outside holder",
		source.Call(t, http.MethodPost, path, taker.Daemon, take), http.StatusOK)
	grant := apitest.DecodeBody[report.TaskGrant](t, granted)
	if grant.Task != key || grant.TeamRun != team || grant.Attempt == "" || grant.Attempt == original.Attempt {
		t.Fatalf("the holder did not receive a new attempt for the failed source task: %+v", grant)
	}
	if replay := source.Call(t, http.MethodPost, path, taker.Daemon, take); replay.Code != granted.Code || replay.Body.String() != granted.Body.String() {
		t.Fatalf("the holder did not get the saved CI fix on replay: %d %s", replay.Code, replay.Body)
	}
	requireCounts("after the valid Return and its replay", 0, 1, 2)
	if count := apitest.CountRows(t, source.Database, `select count(*) from workflow_task_ci_failures
		where issue_key = $1 and source = $2 and fix = $3 and round = $4 and repo = $5 and head = $6 and check_id = $7
		and serial = $8 and event_cursor = $9 and ci_result_id = $10`,
		source.Issue.Key, original.Attempt, grant.Attempt, round, repo, head, check, wantCI.Serial, wantCI.Cursor, wantCI.Result); count != 1 {
		t.Fatalf("found %d stored associations of the original CI failure to fix %s on %s, want one", count, grant.Attempt, source.Issue.Key)
	}
	view := daemonTaskWorkflow(t, asHolder)
	fix := apitest.TaskAttemptIn(t, view, grant.Attempt)
	if slot := apitest.TaskSlotIn(t, view, "work"); slot.Attempt != fix.ID || slot.TeamRun != team ||
		!fix.Current || fix.Previous != original.Attempt || fix.FailureRound != round || fix.FixCheck != check ||
		fix.TeamProject != takerProject || fix.TeamIssue != taker.Issue.Key || fix.TeamRun != team ||
		len(view.CIFailures) != 1 || view.CIFailures[0].Source != original.Attempt || view.CIFailures[0].Fix != fix.ID ||
		view.CIFailures[0].Current != nil {
		t.Fatalf("the outside holder's workflow did not show the assigned CI fix: slot=%+v fix=%+v failures=%+v", slot, fix, view.CIFailures)
	}
}

type outsideTaskCICopies struct {
	testserver.CapturedEnvelopes
}

func (p *outsideTaskCICopies) PublishStoredEachWithin(_ context.Context, item contracts.Envelope, _, _ string, published func(string, bool, bool, int)) (uint64, error) {
	p.Published = append(p.Published, item)
	if published != nil {
		published(item.Topic, false, false, 0)
	}
	return uint64(len(p.Published)), nil
}

func deliverOutsideTaskCIFailure(t *testing.T, source testserver.TaskWorkflowRig, repo string, number int, head, job string, runID int64) {
	t.Helper()
	const secret, epoch, suiteID = "outside-task-ci-webhook-fixture", int64(1), int64(9001)
	owner, name, _ := strings.Cut(repo, "/")
	repository := map[string]any{"id": apitest.TestRepositoryIDOf(repo), "full_name": repo, "name": name,
		"owner": map[string]any{"login": owner}, "default_branch": "main"}
	pulls := []any{map[string]any{"number": number, "head": map[string]any{"ref": "legion/work", "sha": head},
		"base": map[string]any{"ref": "main"}}}
	run := apitest.CompletedRun(runID, job, "failure")
	run["head_sha"], run["started_at"], run["pull_requests"] = head, apitest.CiRunStartedAt, pulls
	run["check_suite"] = map[string]any{"id": suiteID, "head_branch": "legion/work", "created_at": apitest.CiAttemptStartedAt}
	workflow := map[string]any{"id": suiteID + 1, "run_attempt": 1, "check_suite_id": suiteID, "head_sha": head, "head_branch": "legion/work",
		"path": apitest.CiWorkflowPath, "event": "pull_request", "status": "completed", "conclusion": "failure",
		"run_started_at": apitest.CiAttemptStartedAt, "updated_at": apitest.CiRunCompletedAt, "pull_requests": pulls}
	suite := map[string]any{"id": suiteID, "head_sha": head, "head_branch": "legion/work", "status": "completed", "conclusion": "failure",
		"latest_check_runs_count": 1, "app": run["app"], "created_at": apitest.CiAttemptStartedAt,
		"updated_at": apitest.CiRunCompletedAt, "pull_requests": pulls}
	publisher := &outsideTaskCICopies{}
	listener := apitest.NewListenerCIRig(t)
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, listener.Store,
		webhooktest.WithCICopies(true, func() int64 { return epoch }, func(context.Context) (int64, error) { return epoch, nil }))
	var copies []contracts.Envelope
	for _, delivery := range []struct {
		event string
		body  map[string]any
	}{{"check_run", run}, {"workflow_run", workflow}, {"check_suite", suite}} {
		raw, err := json.Marshal(map[string]any{"action": "completed", "repository": repository, delivery.event: delivery.body})
		if err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		apitest.PostSignedDelivery(t, route, secret, delivery.event, id, raw, nil)
		var matched []contracts.Envelope
		for _, envelope := range publisher.Published {
			if envelope.DedupeKey == contracts.GithubCICopyDedupeKey(id) {
				matched = append(matched, envelope)
			}
		}
		if len(matched) != 1 {
			t.Fatalf("signed %s produced %d CI copies, want one", delivery.event, len(matched))
		}
		copies = append(copies, matched[0])
	}
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, source.Database.Pool, epoch, &seq, copies...)
}

func previousTaskDaemonRequest(t *testing.T, rig testserver.TaskWorkflowRig, release, mode, method, path string, caller testserver.TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.RequestFor(t, method, path, caller, body)
	request.Header.Set("User-Agent", "legion-daemon/"+release)
	request.Header.Set("Legion-Daemon-Contract", "481")
	request.Header.Del(report.TaskReturnModeHeader)
	if mode != "" {
		request.Header.Set(report.TaskReturnModeHeader, mode)
	}
	return rig.Serve(request)
}

// requireInternalWorkflow reads the rig's workflow at its address for programs as caller, who returns
// tasks as mode says, and requires public, the answer that caller got at the public address.
func requireInternalWorkflow(t *testing.T, rig testserver.TaskWorkflowRig, mode string, caller testserver.TourCaller, public *httptest.ResponseRecorder) {
	t.Helper()
	request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/api/internal/issues/" + rig.Issue.Key + "/workflow"}}), testserver.TourRequest{As: caller}, "")
	if mode != "" {
		request.Header.Set(report.TaskReturnModeHeader, mode)
	}
	internal := rig.Serve(request)
	if internal.Code != public.Code || internal.Body.String() != public.Body.String() {
		t.Errorf("the workflow in the return mode %q is %d %s at /api/internal, want the public address's %d %s",
			mode, internal.Code, internal.Body.String(), public.Code, public.Body.String())
	}
	if varies := internal.Header().Values("Vary"); !slices.Contains(varies, report.TaskReturnModeHeader) {
		t.Errorf("the workflow at /api/internal varies on %q, want %s among them", varies, report.TaskReturnModeHeader)
	}
}

func daemonTaskWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the daemon's workflow facts",
		rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil), http.StatusOK))
}

func postTaskRetry(t *testing.T, rig testserver.TaskWorkflowRig, key string, take report.TaskTake) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take?return=true", rig.Daemon, take)
}

func taskAttemptCount(view workflowstore.TaskWorkflow, task string) int {
	count := 0
	for _, attempt := range view.Attempts {
		if attempt.Task == task {
			count++
		}
	}
	return count
}

func requireTaskHeld(t *testing.T, view workflowstore.TaskWorkflow, task, attempt, when string) {
	t.Helper()
	if slot := apitest.TaskSlotIn(t, view, task); slot.Attempt != attempt || taskAttemptCount(view, task) != 1 {
		t.Fatalf("%s was returned %s: slot %+v, attempts %d, want only %s", task, when, slot, taskAttemptCount(view, task), attempt)
	}
}

func TestTransitiveRejectedInputBlocksNewWork(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "needs": []string{"a"}, "merges": false},
		map[string]any{"id": "c", "role": "reviewer", "needs": []string{"b"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"a"}})
	for _, task := range []string{"a", "b"} {
		attempt := f.Take(t, task, f.Team)
		worker := f.Worker(t, "session-transitive-"+task)
		f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker,
			report.Facts{Summary: "Completed " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
	}
	c := f.Take(t, "c", f.Team)
	f.RequireLaunchReady(t, c, true)
	review := f.Take(t, "review", f.Team)
	worker := f.Worker(t, "session-transitive-review")
	f.ReportFor(t, review, f.Confirm(t, review, f.Team, worker), worker,
		report.Facts{Summary: "A needs a correction", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireLaunchReady(t, c, false)
}

func TestQualifiedTransitiveRejectedInputBlocksNewWork(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.NewDependencyPlanIssue(t, tour, "a", "b", "review")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "c", "control")
	if core.LegionProjectOfForTest(source.Issue.Key) == core.LegionProjectOfForTest(consumer.Issue.Key) {
		t.Fatal("the source and consumer must be in different projects")
	}
	apitest.WantStatus(t, "select B to use A and the review to attest A", tour.Serve(source.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("a"), apitest.GraphTask("b", "a"),
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"a"}})), http.StatusOK)
	need := source.Need("b")
	consumerPlan := uuid.NewString()
	apitest.WantStatus(t, "select the qualified need on the consumer issue", tour.Serve(consumer.Selection(t, consumerPlan, 2,
		apitest.GraphTask("c", need), apitest.GraphTask("control", need))), http.StatusOK)

	f := testserver.TaskSettlementFixture{TaskWorkflowRig: source.TaskWorkflowRig, Team: uuid.NewString()}
	start := func(task string) (string, string, testserver.TourCaller) {
		t.Helper()
		path := "/tasks/" + testserver.SelectedDependencyTaskPath(t, source, task) + "/take"
		grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take source task "+task,
			source.Call(t, http.MethodPost, path, source.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), source.Revision(t, task))), http.StatusOK))
		worker := source.Worker(t, "session-qualified-transitive-"+task)
		return grant.Attempt, source.Confirm(t, grant.Attempt, f.Team, worker), worker
	}
	const head = apitest.TaskWorkflowHead
	a, binding, worker := start("a")
	f.ReportFor(t, a, binding, worker, report.Facts{Summary: "Completed A", Commit: head, Body: "{}"})
	b, binding, worker := start("b")
	f.ReportFor(t, b, binding, worker, report.Facts{Summary: "Completed B", Commit: head, Body: "{}"})
	review, binding, worker := start("review")
	produced := daemonTaskWorkflow(t, source.TaskWorkflowRig)
	aResult, bResult := apitest.TaskAttemptIn(t, produced, a), apitest.TaskAttemptIn(t, produced, b)
	if !aResult.PassStands || !bResult.PassStands || !slices.Equal(bResult.Inputs, []workflowstore.AttemptInput{{Attempt: a}}) {
		t.Fatalf("A and B must have standing passes and B must have used A: A %+v, B %+v", aResult, bResult)
	}
	reviewAttempt := apitest.TaskAttemptIn(t, produced, review)
	if !slices.Equal(reviewAttempt.Inputs, []workflowstore.AttemptInput{{Attempt: a, Attests: true}}) {
		t.Fatalf("the review must attest only A: %+v", reviewAttempt.Inputs)
	}

	readConsumer := func() workflowstore.TaskWorkflow {
		t.Helper()
		view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read readiness as the consumer daemon",
			consumer.Call(t, http.MethodGet, "/workflow", consumer.Daemon, nil), http.StatusOK))
		if view.TaskWorkflow == nil || view.Plan == nil || view.Plan.ID != consumerPlan {
			t.Fatalf("the consumer daemon must see its selected plan %s: %+v", consumerPlan, view.Plan)
		}
		want := []model.TaskNeed{{Reference: need, Issue: source.Issue.Key, TaskKey: bResult.TaskKey}}
		for _, task := range view.Plan.Tasks {
			if task.ID == "c" && slices.Equal(task.QualifiedNeeds, want) {
				return *view.TaskWorkflow
			}
		}
		t.Fatalf("the consumer daemon must see C's qualified need %+v in %+v", want, view.Plan.Tasks)
		return workflowstore.TaskWorkflow{}
	}
	consumerTeam := uuid.NewString()
	take := func(slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
		t.Helper()
		return consumer.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", consumer.Daemon, report.TaskTake{
			TeamRun: consumerTeam, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
			DependencyInputs: slot.DependencyInputs,
		})
	}
	before := readConsumer()
	old := apitest.TaskSlotIn(t, before, "c")
	if !old.Ready || old.ReadinessRevision <= 0 || old.Attempt != "" || len(old.DependencyInputs) != 1 {
		t.Fatalf("C must be ready for its first take with one qualified result: %+v", old)
	}
	if input := old.DependencyInputs[0]; input.Issue != source.Issue.Key || input.TaskKey != bResult.TaskKey || input.Attempt != b || input.Revision != head {
		t.Fatalf("C must consume B's exact result: %+v", input)
	}
	control := apitest.TaskSlotIn(t, before, "control")
	if !slices.Equal(control.DependencyInputs, old.DependencyInputs) {
		t.Fatalf("the control task must have the same qualified evidence as C: %+v", control)
	}
	apitest.WantStatus(t, "the consumer daemon takes the control task using B's result", take(control), http.StatusOK)

	f.ReportFor(t, review, binding, worker, report.Facts{Summary: "A needs a correction", Verdict: "fail", Commit: head, Body: "{}"})
	rejected := apitest.TaskAttemptIn(t, daemonTaskWorkflow(t, source.TaskWorkflowRig), review)
	if rejected.Decision != report.TaskFail {
		t.Fatalf("the signed review must have failed A: %+v", rejected)
	}
	fresh := apitest.TaskSlotIn(t, readConsumer(), "c")
	if fresh.Key != old.Key || fresh.ReadinessRevision <= 0 || fresh.Attempt != "" || fresh.Cancelled || fresh.ClosedAt != nil {
		t.Fatalf("the fresh snapshot must describe the same untouched C slot: before %+v, after %+v", old, fresh)
	}
	requireRefusal := func(basis string, slot workflowstore.TaskSlot) {
		t.Helper()
		refused := apitest.WantStatus(t, "refuse C's signed take with "+basis+" readiness after A failed", take(slot), http.StatusConflict)
		if code, reason := testserver.RefusalOf(t, refused); code != "RUN_REPORT_CONFLICT" || reason != workflowstore.ErrTaskStale.Error() {
			t.Fatalf("C's take with %s readiness was refused for the wrong reason: %s", basis, refused.Body)
		}
	}
	requireRefusal("fresh", fresh)
	requireRefusal("old", old)
	if fresh.Ready || len(fresh.DependencyInputs) != 0 {
		t.Fatalf("C still advertises B's result after A failed: %+v", fresh)
	}
	if after := readConsumer(); taskAttemptCount(after, "c") != 0 {
		t.Fatalf("the refused takes created an attempt for C: %+v", apitest.TaskSlotIn(t, after, "c"))
	}
}
