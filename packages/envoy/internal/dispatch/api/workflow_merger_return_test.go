package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const mergerReturnDefect = "forward-stage-health.txt"

type boundMergerFixture struct {
	taskSettlementFixture
	work, review, merger, binding string
	mergerWorker                  tourCaller
	publish                       func(state, reason, conclusion string)
}

// newBoundMergerFixture launches a generated merger on the pull request of passing, reviewed work
// whose required check "CI / Startup" passed at the merged head, as CheckDelivery's live witness
// did.
func newBoundMergerFixture(t *testing.T) boundMergerFixture {
	t.Helper()
	f := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	seedExec(t, f.database, "record the fixture pull's applicability and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = 'checked'
		where repo = $1 and number = $2 and issue_key = $3`, settlementRepo, settlementPull, f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	verification := createIssueDocument(t, f.handler, f.issue.Key, "verification.md",
		checkStatesBlock("startup", ciCheckOrdinary+` ci_check="CI / Startup" branches="checked"`, "Check the startup banner."))
	m := boundMergerFixture{taskSettlementFixture: f}
	m.publish = func(state, reason, conclusion string) {
		t.Helper()
		set := headStates{
			repo: settlementRepo, head: taskWorkflowHead, verificationVersion: 1,
			pullRequests: []int{settlementPull}, checks: []string{"startup"},
			states: []checkStateAt{{check: "startup", version: 1, state: state, reason: reason, ciCase: conclusion}},
			pullChecks: []workflowstore.PullCheckScope{{
				Repository: settlementRepo, Number: settlementPull, Branch: "checked", Checks: []string{"startup"},
			}},
		}
		if _, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0,
			checkStatesComputed{artifact: &verification.ID, pullScopeOwed: f.scopeMarks(t), heads: []headStates{set}}); err != nil {
			t.Fatal(err)
		}
	}
	m.work = f.take(t, "work", f.team)
	implementer := f.worker(t, "session-return-implementer")
	f.reportFor(t, m.work, f.confirmAt(t, m.work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Print the service name at startup", Commit: taskWorkflowHead, Body: "{}"})
	m.review = f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-return-reviewer")
	f.reportReview(t, m.review, f.confirmAt(t, m.review, reviewer, taskWorkflowHead), reviewer, "pass")
	m.publish("yes", "", "success")
	ready := generatedRoleSlots(f.workflow(t), "work", "review")
	at := slices.IndexFunc(ready, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
	if at < 0 {
		t.Fatalf("the passing, reviewed head produced no ready merger: %+v", ready)
	}
	m.merger = takeGeneratedRolesTask(t, f, ready[at])
	m.mergerWorker = f.worker(t, "session-return-merger")
	m.binding = f.confirmAt(t, m.merger, m.mergerWorker, taskWorkflowHead)
	return m
}

func (m boundMergerFixture) returnFacts(t *testing.T) report.Facts {
	t.Helper()
	return report.Facts{
		Summary: "Required check CI / Startup failed at this head on the change alone; the distinct defect in " +
			mergerReturnDefect + " also needs repair.",
		Commit: taskWorkflowHead, Verdict: "fail", FailedTasks: []string{taskSlotIn(t, m.workflow(t), "work").Key},
	}
}

// requireHeldFailure proves the failure stands at the merged head while the CI result alone
// started no separate fix of the work the launched merger holds.
func (m boundMergerFixture) requireHeldFailure(t *testing.T) {
	t.Helper()
	held := m.workflow(t)
	if !slices.ContainsFunc(held.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Current && set.Repository == settlementRepo && set.Head == taskWorkflowHead &&
			slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
				return check.ID == "startup" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
			})
	}) {
		t.Fatalf("UNKNOWN: the required failure is not recorded at the merged head: %+v", held.Checks)
	}
	if len(held.CIFailures) != 0 || len(held.FailureRounds) != 0 || taskSlotIn(t, held, "work").Attempt != m.work ||
		slices.ContainsFunc(held.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) {
		t.Fatalf("the CI result started a separate fix while the launched merger held the work: failures=%+v rounds=%+v",
			held.CIFailures, held.FailureRounds)
	}
}

// requireOneReturn proves the work came back exactly once, as the one CI fix of the failed check,
// in a round that carries the merger's receipt, with no defect for a next change.
func (m boundMergerFixture) requireOneReturn(t *testing.T, receipt string) workflowstore.TaskAttempt {
	t.Helper()
	w := m.workflow(t)
	var fixes []workflowstore.TaskAttempt
	for _, a := range w.Attempts {
		if a.Previous == m.work {
			fixes = append(fixes, a)
		}
	}
	if len(fixes) != 1 {
		t.Fatalf("the work came back %d times, want once: %+v", len(fixes), fixes)
	}
	fix := fixes[0]
	if taskSlotIn(t, w, "work").Attempt != fix.ID || !fix.Current || fix.FixCheck != "startup" || !slices.Contains(fix.Findings, receipt) {
		t.Fatalf("the returned work is not the current fix of the failed check carrying receipt %s: %+v", receipt, fix)
	}
	if len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Fix != fix.ID ||
		w.CIFailures[0].Head != taskWorkflowHead || w.CIFailures[0].Check != "startup" {
		t.Fatalf("CI failures %+v, want one failure of startup at %s fixed by %s", w.CIFailures, taskWorkflowHead, fix.ID)
	}
	if len(w.FailureRounds) != 1 {
		t.Fatalf("failure rounds %+v, want one", w.FailureRounds)
	}
	round := w.FailureRounds[0]
	if !slices.Equal(round.Failed, []string{m.work}) || !slices.Contains(round.Reports, receipt) ||
		!slices.Contains(round.Members, m.merger) || !slices.Contains(round.Members, fix.ID) || w.CIFailures[0].Round != round.ID {
		t.Fatalf("round %+v does not return %s from merger receipt %s through fix %s", round, m.work, receipt, fix.ID)
	}
	merger := taskAttemptIn(t, w, m.merger)
	if merger.Report == nil || merger.Report.ID != receipt || merger.Decision != report.TaskFail {
		t.Fatalf("the merger's attempt does not hold its failing receipt %s: %+v", receipt, merger)
	}
	if work := taskAttemptIn(t, w, m.work); work.Current || work.Delivered {
		t.Fatalf("the returned work still stands as current or delivered: %+v", work)
	}
	if len(w.Defects) != 0 {
		t.Fatalf("the distinct defect also opened a next change: %+v", w.Defects)
	}
	var returned, defects, failures int
	if err := m.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_attempts where issue_key = $1 and previous_attempt = $2::uuid),
		(select count(*) from workflow_task_defects where issue_key = $1),
		(select count(*) from workflow_task_ci_failures where issue_key = $1)`, m.issue.Key, m.work).Scan(&returned, &defects, &failures); err != nil ||
		returned != 1 || defects != 0 || failures != 1 {
		t.Fatalf("stored rows: %d returned attempts, %d defects, %d CI failures; want 1, 0, 1: %v", returned, defects, failures, err)
	}
	return fix
}

// R7a, R13, R23, R52 and v-forward-judge: during merge a required check that fails on the change
// starts no separate fix. The launched merger's own report names the failed check and the
// distinct defect, and the engine returns the task once from that report. A replay returns the
// same answer with no other effect, and the defect opens no next change.
func TestABoundMergerReturnsAFailedRequiredCheckOnce(t *testing.T) {
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)

	facts := m.returnFacts(t)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the merger's own return",
		m.submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
	if receipt.ID == "" || !receipt.ForLaunch(m.issue.Key, m.merger, 1, m.mergerWorker.Token) || receipt.Status != report.Accepted ||
		!receipt.Facts.SameAs(facts) || !strings.Contains(receipt.Summary, "CI / Startup") || !strings.Contains(receipt.Summary, mergerReturnDefect) {
		t.Fatalf("the merger's answer does not name its failed check and distinct defect: %+v", receipt)
	}
	fix := m.requireOneReturn(t, receipt.ID)

	replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the merger's return after a lost reply",
		m.submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
	if replay.ID != receipt.ID || !replay.Facts.SameAs(receipt.Facts) {
		t.Fatalf("replayed return %+v, want the original answer %+v", replay, receipt)
	}
	changed := facts
	changed.Summary = "Required check CI / Startup failed at this head on the change alone."
	wantStatus(t, "refuse changed facts for the same return", m.submit(t, m.merger, m.binding, m.mergerWorker, changed), http.StatusConflict)
	m.publish("no", "fail", "failure")
	if again := m.requireOneReturn(t, receipt.ID); again.ID != fix.ID {
		t.Fatalf("the replay or the repeated failure replaced fix %s with %s", fix.ID, again.ID)
	}
	var reports, events int
	if err := m.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1 and run_id::text = $2 and launch = 1),
		(select count(*) from events where issue_key = $1 and type = $3 and payload->>'run' = $2)`,
		m.issue.Key, m.merger, report.Event).Scan(&reports, &events); err != nil || reports != 1 || events != 1 {
		t.Fatalf("the merger's return left %d reports and %d report events, want 1 and 1: %v", reports, events, err)
	}
}

// R13, R23, R52: Dispatch takes a merger's return only from the bound launch's own session, at its
// current binding, naming the merged head and task, for a required check that failed at the
// merged work's unchanged head. It refuses every other caller or cause with its code and reason,
// and returns nothing.
func TestABoundMergerReturnRefusesAnyOtherCallerOrCause(t *testing.T) {
	m := newBoundMergerFixture(t)
	type refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	refuse := func(label string, response *httptest.ResponseRecorder, status int, want refusal) {
		t.Helper()
		if got := decodeBody[refusal](t, wantStatus(t, label, response, status)); got != want {
			t.Fatalf("%s: refusal %+v, want %+v", label, got, want)
		}
		w := m.workflow(t)
		if len(w.CIFailures) != 0 || len(w.FailureRounds) != 0 || len(w.Defects) != 0 ||
			taskSlotIn(t, w, "work").Attempt != m.work || taskAttemptIn(t, w, m.merger).Report != nil {
			t.Fatalf("%s returned work or kept a report: failures=%+v rounds=%+v defects=%+v", label, w.CIFailures, w.FailureRounds, w.Defects)
		}
	}
	facts := m.returnFacts(t)
	refuse("refuse the merger's defect alone while every required check passes",
		m.submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusConflict, refusal{"RUN_REPORT_CONFLICT",
			"Dispatch has recorded no required check that failed at " + taskWorkflowHead + "; a merger reports an incidental defect without returning work"})

	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	refuse("refuse a session that holds no launch of the merger",
		m.submit(t, m.merger, m.binding, m.worker(t, "session-return-outsider"), facts), http.StatusForbidden,
		refusal{"RUN_REPORT_FORBIDDEN", reportSessionRefusal})
	refuse("refuse a binding that is not the current launch's",
		m.submit(t, m.merger, uuid.NewString(), m.mergerWorker, facts), http.StatusConflict,
		refusal{"RUN_REPORT_CONFLICT", "the run or launch is not current"})
	otherHead := facts
	otherHead.Commit = lifecycleNextHead
	refuse("refuse a return of another head",
		m.submit(t, m.merger, m.binding, m.mergerWorker, otherHead), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names the assigned pull request's head " + taskWorkflowHead})
	otherTask := facts
	otherTask.FailedTasks = []string{"review"}
	refuse("refuse a return of a task the merger does not merge",
		m.submit(t, m.merger, m.binding, m.mergerWorker, otherTask), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names no task other than the one it merges, " + taskSlotIn(t, m.workflow(t), "work").Key})
}

// R7a, R52: a merger launch retired without a report no longer holds the failure, so the failure
// starts its one fix, and a late return from that launch returns nothing more.
func TestARetiredMergerReleasesTheHeldCIFailure(t *testing.T) {
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	wantStatus(t, "retire the merger's launch without a report",
		m.call(t, http.MethodDelete, "/runs/"+m.merger+"/launches/1", m.daemon, nil), http.StatusOK)
	released := m.workflow(t)
	if len(released.CIFailures) != 1 || released.CIFailures[0].Source != m.work || released.CIFailures[0].Check != "startup" ||
		taskSlotIn(t, released, "work").Attempt != released.CIFailures[0].Fix {
		t.Fatalf("the retired merger's held failure started no fix: %+v", released.CIFailures)
	}
	late := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, wantStatus(t, "refuse the retired launch's late return", m.submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusConflict))
	if late.Code != "RUN_REPORT_CONFLICT" || late.Error != "the work this merger merges is no longer current and passing, so it has no unmerged work to return" {
		t.Fatalf("late return refusal %+v", late)
	}
	after := m.workflow(t)
	if len(after.CIFailures) != 1 || after.CIFailures[0].Fix != released.CIFailures[0].Fix || len(after.Defects) != 0 ||
		slices.ContainsFunc(after.Attempts, func(a workflowstore.TaskAttempt) bool {
			return a.Previous == m.work && a.ID != released.CIFailures[0].Fix
		}) {
		t.Fatalf("the late return changed the one fix: %+v", after.CIFailures)
	}
}
