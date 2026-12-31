//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
)

// Two independent checks pinned to one implementation attempt at one head each fail it without
// naming it. In either report order the first failure leaves the work held and the daemon's return
// refused; the second report settles the round, and one return carries both reports.
func TestTwoUnnamedCheckFailuresReturnTheSoleAttestedAttemptOnceInEitherOrder(t *testing.T) {
	const head = apitest.TaskWorkflowHead
	for _, testerFirst := range []bool{true, false} {
		name := "reviewer_first"
		if testerFirst {
			name = "tester_first"
		}
		t.Run(name, func(t *testing.T) {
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

			ciPending := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
			proof := *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
			f.PublishAt(t, head, nil, ciPending, proof)
			var testReceipt, reviewReceipt report.Receipt
			reportTest := func() report.Receipt {
				testReceipt = f.ReportFor(t, test, testBinding, tester,
					report.Facts{Summary: "The test fails the pinned work", Commit: head, Body: `{"finding":"test"}`})
				(*api.CheckStateAtReasonForTest(&proof)) = "fail"
				f.PublishAt(t, head, nil, ciPending, proof)
				f.RequireStoredDecision(t, testReceipt.ID, "fail")
				return testReceipt
			}
			reportReview := func() report.Receipt {
				reviewReceipt = f.ReportFor(t, review, reviewBinding, reviewer,
					report.Facts{Summary: "The review fails the pinned work", Verdict: "fail", Commit: head, Body: `{"finding":"review"}`})
				return reviewReceipt
			}
			first, second := reportReview, reportTest
			if testerFirst {
				first, second = reportTest, reportReview
			}

			early := first()
			held := f.Workflow(t)
			if len(held.FailureRounds) != 1 || !slices.Equal(held.FailureRounds[0].Failed, []string{work}) ||
				len(held.FailureRounds[0].Members) != 2 || !slices.Contains(held.FailureRounds[0].Members, test) ||
				!slices.Contains(held.FailureRounds[0].Members, review) {
				t.Fatalf("the first unnamed failure did not hold one round of both confirmed checks failing %s: %+v", work, held.FailureRounds)
			}
			requireTaskHeld(t, held, "work", work, "after the first report")
			key, premature := readTaskRetry(t, f.TaskWorkflowRig, "work", "", produced, []string{early.ID})
			refused := postTaskRetry(t, f.TaskWorkflowRig, key, premature)
			apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
			if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, "confirmed checks have not settled") {
				t.Fatalf("the return before the peer report was refused for the wrong reason: %s", refused.Body)
			}
			requireTaskHeld(t, f.Workflow(t), "work", work, "after the refused early return")

			second()
			settled := daemonTaskWorkflow(t, f.TaskWorkflowRig)
			if len(settled.FailureRounds) != 1 || settled.FailureRounds[0].ID != held.FailureRounds[0].ID ||
				!slices.Equal(settled.FailureRounds[0].Failed, []string{work}) ||
				!slices.Contains(settled.FailureRounds[0].Reports, testReceipt.ID) || !slices.Contains(settled.FailureRounds[0].Reports, reviewReceipt.ID) {
				t.Fatalf("the second report did not join the same round with both reports: %+v", settled.FailureRounds)
			}
			for _, check := range []string{test, review} {
				if state := apitest.TaskAttemptIn(t, settled, check).RoundState; state == nil || !slices.Equal(state.Failed, []string{work}) {
					t.Fatalf("the unnamed failure of %s does not target the sole attested attempt %s: %+v", check, work, state)
				}
			}
			requireTaskHeld(t, settled, "work", work, "before the daemon's return")

			findings := []string{testReceipt.ID, reviewReceipt.ID}
			slices.Sort(findings)
			replacement := takeReturnedTask(t, f.TaskWorkflowRig, "work", "", produced, findings)
			after := f.Workflow(t)
			returned := apitest.TaskAttemptIn(t, after, replacement)
			if apitest.TaskSlotIn(t, after, "work").Attempt != replacement || returned.Previous != work ||
				!slices.Equal(returned.Findings, findings) || taskAttemptCount(after, "work") != 2 || len(after.FailureRounds) != 0 {
				t.Fatalf("the settled round did not return %s once with both reports %v: slot %+v, replacement %+v, rounds %+v",
					work, findings, apitest.TaskSlotIn(t, after, "work"), returned, after.FailureRounds)
			}
			if replay := postTaskRetry(t, f.TaskWorkflowRig, key, premature); replay.Code != refused.Code || replay.Body.String() != refused.Body.String() {
				t.Fatalf("the early request did not replay its saved refusal: %d %s, want %d %s", replay.Code, replay.Body, refused.Code, refused.Body)
			}
		})
	}
}

// T attests A, W attests A and B, R attests B and C, and S attests C. T's failure of A and R's failure
// of B combine through W into one round, so neither A nor B returns while S is still open. After S
// settles, A and B each return once with their own findings, and unnamed C cannot be returned.
func TestOverlappingFailureGroupsCombineThroughTheSharedCheck(t *testing.T) {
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
	requireHold := func(when string, findings map[string][]string) {
		t.Helper()
		view := f.Workflow(t)
		for _, task := range []string{"a", "b", "c"} {
			requireTaskHeld(t, view, task, attempts[task], when)
		}
		for _, task := range []string{"a", "b"} {
			key, early := readTaskRetry(t, f.TaskWorkflowRig, task, "", produced[task], sorted(findings[task]))
			refused := postTaskRetry(t, f.TaskWorkflowRig, key, early)
			apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
			if _, reason := testserver.RefusalOf(t, refused); !strings.Contains(reason, "confirmed checks have not settled") {
				t.Fatalf("the return of %s %s was refused for the wrong reason: %s", task, when, refused.Body)
			}
		}
		for _, task := range []string{"a", "b", "c"} {
			requireTaskHeld(t, f.Workflow(t), task, attempts[task], when+" and the refused returns")
		}
	}
	requireHold("before W reports", map[string][]string{"a": {failedT.ID}, "b": {failedR.ID}})
	failedW := checkReport("w", "fail", "W finds A and B broken together", "a", "b")
	requireHold("while S is still open", map[string][]string{"a": {failedT.ID, failedW.ID}, "b": {failedR.ID, failedW.ID}})
	checkReport("s", "pass", "S finds C sound")

	view := daemonTaskWorkflow(t, f.TaskWorkflowRig)
	if len(view.FailureRounds) != 1 || slices.Contains(view.FailureRounds[0].Failed, attempts["c"]) {
		t.Fatalf("the settled combined round does not hold only A and B as failed: %+v", view.FailureRounds)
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
		t.Fatalf("a return of the unnamed C was refused for the wrong reason: %s", refused.Body)
	}

	findings := map[string][]string{"a": sorted([]string{failedT.ID, failedW.ID}), "b": sorted([]string{failedR.ID, failedW.ID})}
	next := map[string]string{
		"a": takeReturnedTask(t, f.TaskWorkflowRig, "a", "", produced["a"], findings["a"]),
		"b": takeReturnedTask(t, f.TaskWorkflowRig, "b", "", produced["b"], findings["b"]),
	}
	after := f.Workflow(t)
	for _, task := range []string{"a", "b"} {
		returned := apitest.TaskAttemptIn(t, after, next[task])
		if apitest.TaskSlotIn(t, after, task).Attempt != next[task] || returned.Previous != attempts[task] ||
			!slices.Equal(returned.Findings, findings[task]) || taskAttemptCount(after, task) != 2 {
			t.Fatalf("%s did not return once with its findings %v: %+v", task, findings[task], returned)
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
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-repair-implementer")
	workReceipt := f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
		report.Facts{Summary: "Implemented work", Commit: head, Body: "{}"})
	test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
	tester, reviewer := f.Worker(t, "session-repair-tester"), f.Worker(t, "session-repair-reviewer")
	testBinding := f.ConfirmAt(t, test, tester, head)
	reviewBinding := f.ConfirmAt(t, review, reviewer, head)
	f.PublishAt(t, head, nil, testserver.FailedBuild())
	fix := takeReturnedTask(t, f.TaskWorkflowRig, "work", "", workReceipt, nil, "build")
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
	publisher := api.NewAgentPublishRecorder()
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
		if err != nil || len(intents) != 1 || !strings.HasPrefix(intents[0].DedupeID, core.TaskFixFindingIntentPrefix) {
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
		delivery, err := core.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, sent.intent.PostID, 1)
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

// The daemon reads a settled failure and sends its return, but the state changes before Dispatch
// commits it. Dispatch refuses the stale request and changes neither custody nor attempts. After a
// later change, the same request replays the saved refusal and reason, while a new request gets an
// answer from the current facts.
func TestAStaleReturnRequestKeepsItsRefusalAndChangesNothing(t *testing.T) {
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
		if _, got := testserver.RefusalOf(t, refused); got != reason {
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
		key, request := readTaskRetry(t, f.TaskWorkflowRig, "work", "", produced, []string{failure.ID})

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
		refused := refuse(t, f, key, request, "the task's saved authority or readiness is no longer current: the failed attempt's holder changed")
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
		if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_return_answers where issue_key = $1 and request_id = $2`,
			f.Issue.Key, request.RequestID); count != 1 {
			t.Fatalf("want one saved answer for the stale request, got %d", count)
		}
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
		key, request := readTaskRetry(t, f.TaskWorkflowRig, "work", "", produced, []string{failure.ID})

		checkBase := f.Take(t, "check-base", f.Team)
		baseReviewer := f.Worker(t, "session-stale-input-base-reviewer")
		baseFailure := f.ReportReview(t, checkBase, f.ConfirmAt(t, checkBase, baseReviewer, head), baseReviewer, "fail")
		nextBase := takeReturnedTask(t, f.TaskWorkflowRig, "base", "", baseReceipt, []string{baseFailure.ID})
		before := read(t, f, "work")
		if before.Attempt != work || before.TeamRun != f.Team {
			t.Fatalf("UNKNOWN: superseding the input changed the work's holder: %+v", before)
		}
		const inputsChanged = "the task's saved authority or readiness is no longer current: the failed attempt or its inputs changed"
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
		answered := refuse(t, f, key, fresh, "the task's saved authority or readiness is no longer current: the failed attempt's holder changed")
		if answered.Body.String() == refused.Body.String() {
			t.Fatalf("a new request on the current facts got the saved answer: %s", answered.Body)
		}
		requireSame(t, changed, read(t, f, "work"), "the fresh refused return")
	})
}

// A team in another project holds the failed work. The source issue's own daemon cannot return it,
// not even with the holder's exact evidence; only the holder's daemon commits the one return.
func TestOnlyTheOutsideHolderReturnsItsFailedSourceTask(t *testing.T) {
	const head = apitest.TaskWorkflowHead
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"),
		map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	taker, outsideTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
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
	key, take := readTaskRetry(t, source, "work", architect, produced, []string{failure.ID})
	if take.TeamIssue != taker.Issue.Key || take.TeamRun != outsideTeam {
		t.Fatalf("UNKNOWN: the failed work is not held by the outside team: %+v", take)
	}
	count := func() int { return taskAttemptCount(daemonTaskWorkflow(t, source), "work") }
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
			"the task's saved authority or readiness is no longer current: the failed attempt's holder changed"},
		{"the holder's evidence", foreign, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "the executing daemon must name its own team's issue"},
	} {
		refused := postTaskRetry(t, source, key, refusal.request)
		apitest.RequireRefused(t, refused, refusal.status, refusal.code)
		if _, reason := testserver.RefusalOf(t, refused); reason != refusal.reason || count() != 1 {
			t.Fatalf("the source issue's daemon sent %s for the outside team's work and got %d %s, want %q and no return",
				refusal.name, refused.Code, refused.Body, refusal.reason)
		}
	}

	path := "/tasks/" + url.PathEscape(key) + "/take"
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

func daemonTaskWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the daemon's workflow facts",
		rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil), http.StatusOK))
}

func postTaskRetry(t *testing.T, rig testserver.TaskWorkflowRig, key string, take report.TaskTake) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take", rig.Daemon, take)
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
