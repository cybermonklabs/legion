//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/listenerwire"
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
			f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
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

			ciPending := *apiMoveDelivery.NewCheckStateAtForTest(apiMoveDelivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "no_result", CiCase: "not_completed", Version: 1})
			proof := *apiMoveDelivery.NewCheckStateAtForTest(apiMoveDelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
			f.PublishAt(t, head, nil, ciPending, proof)
			var testReceipt, reviewReceipt report.Receipt
			reportTest := func() {
				testReceipt = f.ReportFor(t, test, testBinding, tester,
					report.Facts{Summary: "The test fails the pinned work", Commit: head, Body: `{"finding":"test"}`})
				(*apiMoveDelivery.CheckStateAtReasonForTest(&proof)) = "fail"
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
			replacement := apitest.TaskSlotIn(t, after, "work").Attempt
			returned := apitest.TaskAttemptIn(t, after, replacement)
			got := slices.Clone(returned.Findings)
			slices.Sort(got)
			if replacement == work || returned.Previous != work || !slices.Equal(got, findings) ||
				taskAttemptCount(after, "work") != 2 || len(after.FailureRounds) != 0 {
				t.Fatalf("the settled round did not return %s once with both reports %v: slot %+v, replacement %+v, rounds %+v",
					work, findings, apitest.TaskSlotIn(t, after, "work"), returned, after.FailureRounds)
			}
		})
	}
}

// T attests A, W attests A and B, R attests B and C, and S attests C. T's failure of A and R's failure
// of B combine through W into one round, so neither A nor B returns while W or S is still open. After
// S settles, A and B each return once with the reports that failed them, and unnamed C does not return.
func TestOverlappingFailureGroupsCombineThroughTheSharedCheck(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	check := func(id string, attests ...string) map[string]any {
		task := map[string]any{"id": id, "role": "reviewer", "attests": attests}
		if len(attests) > 1 {
			task["needs"] = []string{"join"}
		}
		return task
	}
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "c", "role": "implementer"},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"a", "b", "c"}, "merges": false},
		check("t", "a"), check("w", "a", "b"), check("r", "b", "c"), check("s", "c"))
	attempts := make(map[string]string)
	for _, id := range []string{"a", "b", "c"} {
		attempts[id] = f.Take(t, id, f.Team)
		author := f.Worker(t, "session-overlap-implementer-"+id)
		f.ReportFor(t, attempts[id], f.ConfirmAt(t, attempts[id], author, head), author,
			report.Facts{Summary: "Implemented " + id, Commit: head, Body: "{}"})
	}
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-overlap-joiner")
	f.ReportFor(t, join, f.ConfirmAt(t, join, joiner, head), joiner,
		report.Facts{Summary: "Joined A, B and C at the common revision", Commit: head, Body: "{}"})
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

	after := f.Workflow(t)
	own := map[string][]string{"a": {failedT.ID, failedW.ID}, "b": {failedR.ID, failedW.ID}}
	for _, task := range []string{"a", "b"} {
		next := apitest.TaskSlotIn(t, after, task).Attempt
		returned := apitest.TaskAttemptIn(t, after, next)
		if next == attempts[task] || returned.Previous != attempts[task] || taskAttemptCount(after, task) != 2 {
			t.Fatalf("%s did not return once after S settled the combined round: slot attempt %s, %+v", task, next, returned)
		}
		for _, finding := range own[task] {
			if !slices.Contains(returned.Findings, finding) {
				t.Fatalf("%s returned without the report %s that failed it: %+v", task, finding, returned.Findings)
			}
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
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer,
		report.Facts{Summary: "Implemented work", Commit: head, Body: "{}"})
	test, review := f.Take(t, "test", f.Team), f.Take(t, "review", f.Team)
	tester, reviewer := f.Worker(t, "session-repair-tester"), f.Worker(t, "session-repair-reviewer")
	testBinding := f.ConfirmAt(t, test, tester, head)
	reviewBinding := f.ConfirmAt(t, review, reviewer, head)
	f.PublishAt(t, head, nil, testserver.FailedBuild())
	failure := f.Workflow(t)
	if len(failure.CIFailures) != 1 || failure.CIFailures[0].Source != work || failure.CIFailures[0].Fix == "" {
		t.Fatalf("UNKNOWN: the failed job opened no CI repair of %s: %+v", work, failure.CIFailures)
	}
	fix := failure.CIFailures[0].Fix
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
		delivery, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, sent.intent.PostID, 1)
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
