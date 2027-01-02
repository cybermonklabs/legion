//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The implementer's two reported commits. The implementer works off the pull request, and the tester
// tests the pull request's head (apitest.TaskWorkflowHead) in both of its attempts, so only the
// tester's reports name that commit.
const (
	testingSerialWorkCommit   = "5e71a1c0ffee5e71a1c0ffee5e71a1c0ffee5e71"
	testingSerialRepairCommit = "5e71a1defec75e71a1defec75e71a1defec75e71"
)

// An unmerged implementation, the tester that attests it, and a reviewer that needs the test.
var testingSerialPlan = []map[string]any{
	{"id": "work", "role": "implementer", "merges": false},
	{"id": "test", "role": "tester", "attests": []string{"work"}},
	{"id": "next", "role": "reviewer", "needs": []string{"test"}},
}

// testingSerialDecision is what Dispatch stores with a tester report: the commit whose check
// states decide it, the decision, and the serial of the check states that decided it.
type testingSerialDecision struct {
	TestedCommit string
	Decision     string
	CheckSerial  int64
}

// testingSerialNotice is one message Dispatch holds for delivery to a session: the key of the
// delivery, the message and its text.
type testingSerialNotice struct {
	Key     string
	Message string
	Body    string
}

// testingSerialCounts counts what a replay or a restart must not add: receipts, failure rounds,
// attempts, the launches Dispatch recorded and the tester wait notices.
type testingSerialCounts struct {
	Receipts, Rounds, Attempts, Launches, WaitNotices int
}

// v-testing-completion-serial, one tester session on one issue from a held check-state
// settlement to a fresh attempt at the same commit. Its first report gets its receipt at once while
// the settlement is held; once released, one applicable check stays undecided. The architect gets
// nothing a second before ten minutes, one notice at ten minutes from two processes, and nothing
// more from a restarted process, from retries of the report or after the decision; the task stays
// in testing until the checks decide it. The late failure is stored with the serial of the check
// states that decided it and returns the work once; replays of the report under the same and a new
// request key before and after that return answer the original receipt and add nothing. A fresh
// attempt at the same commit gets its own receipt, is decided early (no notice), holds an open pass
// at serial S, takes the newer failure once, keeps it when S is replayed and when S's evidence is
// published again, and fails on its own. The notice pass reads its time from its caller, so no test
// waits ten minutes; a restart is a pass of another process over the same database.
func TestTestingSerialOneTesterFromAHeldSettlementToAFreshAttemptAtTheSameCommit(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, testingSerialPlan...)
	architect := f.Worker(t, "session-testing-serial-architect")
	apitest.WantStatus(t, "record the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
	implementer := f.Worker(t, "session-testing-serial-implementer")
	work := f.Take(t, "work", f.Team)
	original := f.ReportFor(t, work, testingSerialLaunchOffPull(t, f, work, implementer), implementer,
		report.Facts{Summary: "Implemented the change", Commit: testingSerialWorkCommit, Body: "{}"})

	tester := f.Worker(t, "session-testing-serial-tester")
	first := f.Take(t, "test", f.Team)
	firstBinding := f.ConfirmAt(t, first, tester, apitest.TaskWorkflowHead)
	proof := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	undecidedSerial := issueCheckSerial(t, f)

	// Hold the settlement: the verification basis of the issue's check states is owed and no
	// settle has cleared it.
	var basis string
	if err := f.Database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.Issue.Key).Scan(&basis); err != nil || basis == "" {
		t.Fatalf("hold the check-state settlement of %s: %q %v", f.Issue.Key, basis, err)
	}
	facts := report.Facts{Summary: "Tested the change", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	firstKey := uuid.NewString()
	receipt := testingSerialSubmit(t, f, "record the bound attempt's report", first, firstBinding, tester, facts, firstKey)
	if receipt.ID == "" || receipt.Run != first || receipt.Status != report.Accepted || receipt.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("the tester's report under the held settlement answered %+v, want an accepted receipt of %s at %s",
			receipt, first, apitest.TaskWorkflowHead)
	}
	if owed := testingSerialBasisOwed(t, f); owed != basis {
		t.Fatalf("the settlement was released (basis owed %q) before the receipt came back, want it held at %s", owed, basis)
	}
	if receipt.HandoffID == "" {
		t.Fatalf("the tester's report under the held settlement answered %+v, want the handoff it recorded", receipt)
	}
	apitest.WantNoStoredSerial(t, f.Database, receipt.HandoffID)
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the tester reads its receipt while the settlement is held",
		f.Call(t, http.MethodGet, "/runs/"+first+"/reports/"+receipt.ID, tester, nil), http.StatusOK))
	if !reflect.DeepEqual(read, receipt) {
		t.Fatalf("the tester read %+v while the settlement was held, want its exact receipt %+v", read, receipt)
	}
	if got := testingSerialDecisionOf(t, f, receipt.ID); got.Decision != "waiting" {
		t.Fatalf("receipt %s under the held settlement holds %+v, want a waiting decision", receipt.ID, got)
	}

	// Release the settlement. The applicable check still has no result.
	f.PublishAt(t, apitest.TaskWorkflowHead, &basis, proof)
	if owed := testingSerialBasisOwed(t, f); owed != "" {
		t.Fatalf("the released settlement still owes basis %q", owed)
	}
	var received time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select received_at from workflow_run_reports where issue_key = $1 and id = $2`,
		f.Issue.Key, receipt.ID).Scan(&received); err != nil {
		t.Fatal(err)
	}
	if receipt.ReceivedAt != nil && !receipt.ReceivedAt.Equal(received) {
		t.Fatalf("the receipt names the time %s, Dispatch stored %s", receipt.ReceivedAt, received)
	}
	testingSerialRequireInTesting(t, f, "the released settlement", first, receipt.ID)

	if sent := testingSerialPass(t, f, received.Add(testerWaitTenMinutes-time.Second)); sent != 0 || len(testingSerialInbox(t, f, architect)) != 0 {
		t.Fatalf("a second before ten minutes the pass sent %d and the architect holds %q, want nothing", sent, testingSerialInbox(t, f, architect))
	}
	testingSerialRequireInTesting(t, f, "a second before ten minutes", first, receipt.ID)

	deadline := received.Add(testerWaitTenMinutes)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, f.Database), f.Issue.Key)
	sent := make(chan int, 2)
	for _, deps := range []core.Deps{testingSerialProcess(t, f), testingSerialProcess(t, f)} {
		go func() {
			told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), deps, deadline, time.Minute)
			if err != nil {
				t.Errorf("a notice pass at ten minutes: %v", err)
			}
			sent <- told
		}()
	}
	apitest.AwaitWaitersBehind(t, hold.Tx, 2, "both processes' passes wait for the issue's owner lock", "the held owner lock", func() {
		select {
		case told := <-sent:
			t.Fatalf("a pass returned with %d notices while another process held the issue's owner lock", told)
		default:
		}
	})
	hold.Release()
	if total := testwait.Receive(t, "the first of two processes' passes", sent) + testwait.Receive(t, "the second of two processes' passes", sent); total != 1 {
		t.Fatalf("two processes' passes at ten minutes sent %d notices, want one", total)
	}
	inbox := testingSerialInbox(t, f, architect)
	if len(inbox) != 1 || inbox[0].Key != "task-tester-wait:"+receipt.ID {
		t.Fatalf("at ten minutes the architect holds %+v, want one notice keyed to receipt %s", inbox, receipt.ID)
	}
	for _, part := range []string{"`test`", first, receipt.ID, apitest.TaskWorkflowHead, "`functional-proof`"} {
		if !strings.Contains(inbox[0].Body, part) {
			t.Errorf("the notice %q does not name %s", inbox[0].Body, part)
		}
	}
	if message := testingSerialReadMessage(t, f, architect, inbox[0].Message); message.Target != "session:"+architect.Token || message.Body != inbox[0].Body {
		t.Fatalf("the architect reads the notice %s as %+v, want its own message %q", inbox[0].Message, message, inbox[0].Body)
	}
	testingSerialRequireWaiting(t, f, receipt.ID)
	testingSerialRequireInTesting(t, f, "the notice at ten minutes", first, receipt.ID)

	if told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), testingSerialProcess(t, f), deadline.Add(time.Hour), time.Minute); err != nil || told != 0 {
		t.Errorf("a restarted process's pass sent %d notices (%v), want none", told, err)
	}
	testingSerialRequireInTesting(t, f, "a restarted process's pass", first, receipt.ID)
	for _, key := range []string{firstKey, uuid.NewString()} {
		if retried := testingSerialSubmit(t, f, "record the bound attempt's report", first, firstBinding, tester, facts, key); !reflect.DeepEqual(retried, receipt) {
			t.Fatalf("a retry of the waiting report answered %+v, want the original receipt %+v", retried, receipt)
		}
	}
	if sent := testingSerialPass(t, f, deadline.Add(time.Hour)); sent != 0 {
		t.Errorf("a pass after the retried report sent %d notices, want none", sent)
	}
	testingSerialRequireInTesting(t, f, "the retried report", first, receipt.ID)
	if inbox := testingSerialInbox(t, f, architect); len(inbox) != 1 {
		t.Fatalf("after the restart and the retries the architect holds %+v, want the one notice", inbox)
	}

	// Late resolution: the applicable check fails, after the notice.
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	firstFailSerial := issueCheckSerial(t, f)
	if firstFailSerial <= undecidedSerial {
		t.Fatalf("the failure was published at serial %d, want one after the undecided state's serial %d", firstFailSerial, undecidedSerial)
	}
	if got := testingSerialDecisionOf(t, f, receipt.ID); got != (testingSerialDecision{apitest.TaskWorkflowHead, "fail", firstFailSerial}) {
		t.Fatalf("receipt %s of the first attempt holds %+v, want the failure at its tested head through serial %d", receipt.ID, got, firstFailSerial)
	}
	failed := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, failed, first); a.Decision != report.TaskFail || a.CheckSerial != firstFailSerial || a.PassStands ||
		apitest.TaskSlotIn(t, failed, "next").Ready || len(failed.FailureRounds) != 1 || apitest.TaskSlotIn(t, failed, "work").Attempt != work {
		t.Fatalf("the late failure left the test %+v and rounds %+v, want one failure round holding the work before its return", a, failed.FailureRounds)
	}
	if sent := testingSerialPass(t, f, deadline.Add(2*time.Hour)); sent != 0 {
		t.Errorf("a pass after the decision sent %d notices, want none", sent)
	}
	beforeReturn := testingSerialCount(t, f)
	for _, key := range []string{firstKey, uuid.NewString()} {
		if retried := testingSerialSubmit(t, f, "record the bound attempt's report", first, firstBinding, tester, facts, key); !reflect.DeepEqual(retried, receipt) {
			t.Fatalf("a replay of the failed report before the return answered %+v, want the original receipt %+v", retried, receipt)
		}
	}
	testingSerialRequireCounts(t, f, "the replays before the return", beforeReturn)

	returned := f.TaskWorkflowRig.TakeReturned(t, "work", architect.Token, original, []string{receipt.ID})
	repairBinding := testingSerialLaunchOffPull(t, f, returned, implementer)
	afterReturn := testingSerialCount(t, f)
	if afterReturn.Attempts != beforeReturn.Attempts+1 || afterReturn.Launches != beforeReturn.Launches+1 || afterReturn.WaitNotices != 1 {
		t.Fatalf("the return changed the counts from %+v to %+v, want one successor attempt with one launch", beforeReturn, afterReturn)
	}
	for _, key := range []string{firstKey, uuid.NewString()} {
		if replay := testingSerialSubmit(t, f, "submit the tester's report", first, firstBinding, tester, facts, key); !reflect.DeepEqual(replay, receipt) {
			t.Fatalf("a replay of the original submission after the return answered %+v, want %+v", replay, receipt)
		}
	}
	if told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), testingSerialProcess(t, f), deadline.Add(3*time.Hour), time.Minute); err != nil || told != 0 {
		t.Errorf("a restarted process's pass after the return sent %d notices (%v), want none", told, err)
	}
	testingSerialRequireCounts(t, f, "the replays and the restarted pass after the return", afterReturn)
	if got := testingSerialDecisionOf(t, f, receipt.ID); got != (testingSerialDecision{apitest.TaskWorkflowHead, "fail", firstFailSerial}) {
		t.Fatalf("after the return and the replays receipt %s holds %+v, want the failure through serial %d", receipt.ID, got, firstFailSerial)
	}
	if view := f.Workflow(t); apitest.TaskSlotIn(t, view, "work").Attempt != returned || apitest.TaskAttemptIn(t, view, returned).Previous != work ||
		apitest.TaskSlotIn(t, view, "next").Ready {
		t.Fatalf("after the return the work slot holds %s, want the one successor %s of %s", apitest.TaskSlotIn(t, view, "work").Attempt, returned, work)
	}

	// A fresh attempt at the same commit, by the same tester session.
	repaired := f.ReportFor(t, returned, repairBinding, implementer,
		report.Facts{Summary: "Repaired the change", Commit: testingSerialRepairCommit, Body: "{}"})
	second := f.Take(t, "test", f.Team)
	if second == first {
		t.Fatalf("the fresh test took the first attempt %s again", first)
	}
	secondBinding := f.ConfirmAt(t, second, tester, apitest.TaskWorkflowHead)
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "no", "no_result"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	secondKey := uuid.NewString()
	fresh := testingSerialSubmit(t, f, "submit the fresh attempt's report", second, secondBinding, tester, facts, secondKey)
	if fresh.ID == "" || fresh.ID == receipt.ID || fresh.Run != second || fresh.Status != report.Accepted {
		t.Fatalf("the fresh attempt's report at the same commit answered %+v, want a separate historical receipt beside %s: its own receipt, with the first attempt's kept as history",
			fresh, receipt.ID)
	}
	var freshReceived time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select received_at from workflow_run_reports where issue_key = $1 and id = $2`,
		f.Issue.Key, fresh.ID).Scan(&freshReceived); err != nil {
		t.Fatal(err)
	}
	testingSerialRequireWaiting(t, f, fresh.ID)

	// Early resolution: the check passes before ten minutes. This pass is serial S.
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "yes", ""
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	passSerial := issueCheckSerial(t, f)
	testingSerialRequireDecision(t, f, fresh.ID, "pass", passSerial)
	if sent := testingSerialPass(t, f, freshReceived.Add(testerWaitTenMinutes)); sent != 0 {
		t.Fatalf("the pass %s after the receipt sent %d notices, want none", testerWaitTenMinutes, sent)
	}
	if inbox := testingSerialInbox(t, f, architect); len(inbox) != 1 || inbox[0].Key != "task-tester-wait:"+receipt.ID {
		t.Fatalf("after the early resolution the architect holds %+v, want only the first attempt's notice", inbox)
	}
	open := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, open, second); !a.PassStands || !apitest.TaskSlotIn(t, open, "next").Ready ||
		apitest.TaskAttemptIn(t, open, returned).Delivered || len(open.Defects) != 0 {
		t.Fatalf("the early pass %+v did not stay open on the unmerged work for its dependent", a)
	}
	passEvent := testingSerialStateEvent(t, f, passSerial)

	// The newer failure, at the same pull and revision.
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "no", "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	freshFailSerial := issueCheckSerial(t, f)
	if freshFailSerial <= passSerial {
		t.Fatalf("the newer failure was published at serial %d, want one after the pass's serial %d", freshFailSerial, passSerial)
	}
	testingSerialRequireDecision(t, f, fresh.ID, "fail", freshFailSerial)
	flipped := testingSerialCount(t, f)
	if flipped.Rounds != afterReturn.Rounds+1 {
		t.Fatalf("the newer failure changed the rounds from %d to %d, want one more", afterReturn.Rounds, flipped.Rounds)
	}
	testingSerialRequireBlocked(t, f, "the newer failure", tester, second, fresh, returned)

	// Replay S: the stored event of serial S again, and then S's evidence published again.
	api.ServerDepsForTest(f.Served).Events.Publish(passEvent)
	testingSerialRequireDecision(t, f, fresh.ID, "fail", freshFailSerial)
	testingSerialRequireCounts(t, f, "the replayed event of serial S", flipped)
	testingSerialRequireBlocked(t, f, "the replayed event of serial S", tester, second, fresh, returned)
	(*delivery.CheckStateAtStateForTest(&proof)), (*delivery.CheckStateAtReasonForTest(&proof)) = "yes", ""
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	if again := issueCheckSerial(t, f); again <= freshFailSerial {
		t.Fatalf("S's evidence was published again at serial %d, want one after the failure's serial %d", again, freshFailSerial)
	}
	testingSerialRequireDecision(t, f, fresh.ID, "fail", freshFailSerial)
	testingSerialRequireCounts(t, f, "S's evidence published again", flipped)
	testingSerialRequireBlocked(t, f, "S's evidence published again", tester, second, fresh, returned)

	for _, key := range []string{secondKey, uuid.NewString()} {
		if retried := testingSerialSubmit(t, f, "record the bound attempt's report", second, secondBinding, tester, facts, key); !reflect.DeepEqual(retried, fresh) {
			t.Fatalf("a replay of the fresh report before its return answered %+v, want %+v", retried, fresh)
		}
	}
	testingSerialRequireCounts(t, f, "the fresh report's replays before its return", flipped)
	replacement := f.TaskWorkflowRig.TakeReturned(t, "work", architect.Token, repaired, []string{fresh.ID})
	testingSerialLaunchOffPull(t, f, replacement, implementer)
	final := testingSerialCount(t, f)
	if final.Attempts != flipped.Attempts+1 || final.Launches != flipped.Launches+1 {
		t.Fatalf("the fresh failure's return changed the counts from %+v to %+v, want one successor attempt with one launch", flipped, final)
	}
	for _, key := range []string{secondKey, uuid.NewString()} {
		if replay := testingSerialSubmit(t, f, "submit the tester's report", second, secondBinding, tester, facts, key); !reflect.DeepEqual(replay, fresh) {
			t.Fatalf("a replay of the fresh report after its return answered %+v, want %+v", replay, fresh)
		}
	}
	if told, err := api.NoticeTesterWaitsForTest(testwait.Context(t), testingSerialProcess(t, f), freshReceived.Add(time.Hour), time.Minute); err != nil || told != 0 {
		t.Errorf("a restarted process's pass at the end sent %d notices (%v), want none", told, err)
	}
	testingSerialRequireCounts(t, f, "the fresh report's replays and the restarted pass after its return", final)
	testingSerialRequireDecision(t, f, fresh.ID, "fail", freshFailSerial)
	if got := testingSerialDecisionOf(t, f, receipt.ID); got != (testingSerialDecision{apitest.TaskWorkflowHead, "fail", firstFailSerial}) {
		t.Fatalf("the fresh attempt's failure changed the first attempt's receipt %s to %+v, want its own failure through serial %d", receipt.ID, got, firstFailSerial)
	}
	for _, kept := range []report.Receipt{receipt, fresh} {
		read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload a tester receipt",
			f.Call(t, http.MethodGet, "/runs/"+kept.Run+"/reports/"+kept.ID, tester, nil), http.StatusOK))
		if !reflect.DeepEqual(read, kept) {
			t.Fatalf("the story changed the receipt %s to %+v, want %+v", kept.ID, read, kept)
		}
	}
	if view := f.Workflow(t); apitest.TaskSlotIn(t, view, "work").Attempt != replacement || apitest.TaskAttemptIn(t, view, replacement).Previous != returned ||
		apitest.TaskSlotIn(t, view, "next").Ready || final.Rounds != 2 || final.WaitNotices != 1 {
		t.Fatalf("at the end the work slot holds %s with counts %+v, want the second return %s after %s, two rounds and one notice",
			apitest.TaskSlotIn(t, view, "work").Attempt, final, replacement, returned)
	}
}

// testingSerialLaunchOffPull confirms the first launch of an implementation attempt in the issue's
// repository with no pull request or revision, and gives its binding.
func testingSerialLaunchOffPull(t *testing.T, f testserver.TaskSettlementFixture, attempt string, worker testserver.TourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the implementation launch in the repository", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
	return binding
}

func testingSerialSubmit(t *testing.T, f testserver.TaskSettlementFixture, label, attempt, binding string, tester testserver.TourCaller, facts report.Facts, key string) report.Receipt {
	t.Helper()
	return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, label,
		f.Serve(f.ReportRequest(t, attempt, tester, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, key)), http.StatusOK))
}

func testingSerialBasisOwed(t *testing.T, f testserver.TaskSettlementFixture) string {
	t.Helper()
	var owed string
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(basis_owed::text, '') from check_state_serials where issue_key = $1`,
		f.Issue.Key).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

func testingSerialDecisionOf(t *testing.T, f testserver.TaskSettlementFixture, receipt string) testingSerialDecision {
	t.Helper()
	var got testingSerialDecision
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(tested_commit, ''), task_decision, coalesce(check_serial, 0)
		from workflow_run_reports where issue_key = $1 and id = $2`, f.Issue.Key, receipt).Scan(&got.TestedCommit, &got.Decision, &got.CheckSerial); err != nil {
		t.Fatal(err)
	}
	return got
}

func testingSerialRequireDecision(t *testing.T, f testserver.TaskSettlementFixture, receipt, decision string, serial int64) {
	t.Helper()
	got := testingSerialDecisionOf(t, f, receipt)
	if got.Decision != decision || got.CheckSerial != serial {
		t.Fatalf("receipt %s holds decision %q at serial %d, want %q at serial %d", receipt, got.Decision, got.CheckSerial, decision, serial)
	}
	if got.TestedCommit != apitest.TaskWorkflowHead {
		t.Fatalf("receipt %s was decided at commit %q, want the pull request's head %s", receipt, got.TestedCommit, apitest.TaskWorkflowHead)
	}
}

// testingSerialRequireWaiting holds a report's stored decision to waiting, at the positive cursor
// of the check states it read. It goes on after a failure, so a later assertion still runs.
func testingSerialRequireWaiting(t *testing.T, f testserver.TaskSettlementFixture, receipt string) {
	t.Helper()
	if got := testingSerialDecisionOf(t, f, receipt); got.Decision != "waiting" || got.CheckSerial <= 0 {
		t.Errorf("receipt %s has stored decision %q at cursor %d, want \"waiting\" at a positive cursor", receipt, got.Decision, got.CheckSerial)
	}
}

func testingSerialRequireInTesting(t *testing.T, f testserver.TaskSettlementFixture, label, attempt, receipt string) {
	t.Helper()
	view := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, view, attempt)
	if !a.Current || a.Decision != report.TaskWaiting || a.PassStands || a.Report == nil || a.Report.ID != receipt ||
		apitest.TaskSlotIn(t, view, "test").Attempt != attempt || apitest.TaskSlotIn(t, view, "next").Ready || len(view.FailureRounds) != 0 {
		t.Fatalf("after %s the test attempt is %+v with rounds %+v, want the task still in testing with its dependent held", label, a, view.FailureRounds)
	}
}

// testingSerialRequireBlocked holds the fresh attempt to its failure: not standing, the dependent
// not ready, its receipt as it was, and one open round that fails the repaired work.
func testingSerialRequireBlocked(t *testing.T, f testserver.TaskSettlementFixture, label string, tester testserver.TourCaller, attempt string, fresh report.Receipt, work string) {
	t.Helper()
	view := f.Workflow(t)
	a := apitest.TaskAttemptIn(t, view, attempt)
	open := 0
	for _, round := range view.FailureRounds {
		if !round.Superseded {
			open++
		}
	}
	if a.PassStands || a.Decision != report.TaskFail || apitest.TaskSlotIn(t, view, "next").Ready ||
		apitest.TaskSlotIn(t, view, "work").Attempt != work || open != 1 {
		t.Fatalf("after %s the fresh test is %+v with rounds %+v, want its failure to hold the dependent and one round on %s", label, a, view.FailureRounds, work)
	}
	read := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reload the fresh receipt",
		f.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+fresh.ID, tester, nil), http.StatusOK))
	if !reflect.DeepEqual(read, fresh) {
		t.Fatalf("after %s the fresh receipt is %+v, want %+v", label, read, fresh)
	}
}

// testingSerialProcess answers the server dependencies of another process over the fixture's
// database, as a restarted process has them: a pool of its own.
func testingSerialProcess(t *testing.T, f testserver.TaskSettlementFixture) core.Deps {
	t.Helper()
	deps := *api.ServerDepsForTest(f.Served)
	deps.Store = storetest.SecondProcess(t, f.Database)
	return deps
}

func testingSerialPass(t *testing.T, f testserver.TaskSettlementFixture, now time.Time) int {
	t.Helper()
	sent, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(f.Served), now, time.Minute)
	if err != nil {
		t.Fatalf("the notice pass at %s: %v", now.Format(time.RFC3339Nano), err)
	}
	return sent
}

// testingSerialInbox lists the messages that Dispatch holds for delivery to the architect's
// session, each with the key of its delivery.
func testingSerialInbox(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller) []testingSerialNotice {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `
		select coalesce(i.dedupe_id, ''), c.id::text, c.body
		from delivery_intents i
		join comments c on c.id = i.post_id
		join comment_mentions m on m.comment_id = c.id and m.target = i.target
		where c.issue_key = $1 and i.target = $2 and i.post_kind = 'comment'
		order by c.created_at, c.id`, f.Issue.Key, "session:"+architect.Token)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[testingSerialNotice])
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

type testingSerialMessage struct {
	ID     string `json:"id"`
	Target string `json:"target"`
	Body   string `json:"body"`
}

// testingSerialReadMessage reads a message as the architect's own session reads it.
func testingSerialReadMessage(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller, id string) testingSerialMessage {
	t.Helper()
	request := f.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/messages/" + id}}),
		testserver.TourRequest{As: architect}, "")
	return apitest.DecodeBody[testingSerialMessage](t, apitest.WantStatus(t, "the architect reads the notice", f.Serve(request), http.StatusOK))
}

func testingSerialCount(t *testing.T, f testserver.TaskSettlementFixture) testingSerialCounts {
	t.Helper()
	var got testingSerialCounts
	if err := f.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1),
		(select count(*) from workflow_task_failure_rounds where issue_key = $1),
		(select count(*) from workflow_task_attempts where issue_key = $1),
		(select count(*) from workflow_run_launches where issue_key = $1),
		(select count(*) from delivery_intents i join comments c on c.id = i.post_id
			where c.issue_key = $1 and i.dedupe_id like 'task-tester-wait:%')`, f.Issue.Key).
		Scan(&got.Receipts, &got.Rounds, &got.Attempts, &got.Launches, &got.WaitNotices); err != nil {
		t.Fatal(err)
	}
	return got
}

func testingSerialRequireCounts(t *testing.T, f testserver.TaskSettlementFixture, label string, want testingSerialCounts) {
	t.Helper()
	if got := testingSerialCount(t, f); got != want {
		t.Fatalf("%s changed the receipts, rounds, attempts, launches or notices from %+v to %+v", label, want, got)
	}
}

// testingSerialStateEvent reads the stored check.state_changed event that published serial.
func testingSerialStateEvent(t *testing.T, f testserver.TaskSettlementFixture, serial int64) model.Event {
	t.Helper()
	var event model.Event
	var actor, payload []byte
	var issue string
	if err := f.Database.Pool.QueryRow(t.Context(), `select id, issue_key, seq, type, actor, notify, created_at, payload from events
		where issue_key = $1 and type = $2 and (payload->>'serial')::bigint = $3`, f.Issue.Key, model.CheckStateChangedEventType, serial).
		Scan(&event.ID, &issue, &event.Seq, &event.Type, &actor, &event.Notify, &event.CreatedAt, &payload); err != nil {
		t.Fatalf("read the event of check-state serial %d: %v", serial, err)
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		t.Fatal(err)
	}
	event.IssueKey, event.Payload = &issue, json.RawMessage(payload)
	return event
}
