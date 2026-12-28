package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const settlementRepo = "acme/widgets"
const settlementPull = 70

type taskSettlementFixture struct {
	taskWorkflowRig
	settler *checkStatesSettler
	team    string
}

func newTaskSettlementFixture(t *testing.T, tasks ...map[string]any) taskSettlementFixture {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	rig.serveTaskPullIdentity(settlementRepo, settlementPull)
	rig.setPlan(t, tasks...)
	writeHead(t, rig.database, settlementRepo, settlementPull, taskWorkflowHead, "open", rig.issue.Key)
	return taskSettlementFixture{rig, newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{}), uuid.NewString()}
}

func (f taskSettlementFixture) confirmAt(t *testing.T, attempt string, worker tourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm the task's exact pull request and revision", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "revision": head, "readiness_revision": f.launchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

func (f taskSettlementFixture) publishAt(t *testing.T, head string, basis *string, states ...checkStateAt) []model.Event {
	t.Helper()
	set := headStates{repo: settlementRepo, head: head, pullRequests: []int{settlementPull}, states: states}
	for _, state := range states {
		set.checks = append(set.checks, state.check)
	}
	events, err := f.settler.publish(t.Context(), f.issue.Key, nil, 0, checkStatesComputed{
		artifact: &f.issue.Document, basisOwed: basis, heads: []headStates{set},
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (f taskSettlementFixture) workflow(t *testing.T) workflowstore.TaskWorkflow {
	t.Helper()
	return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the task workflow after settlement", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func (f taskSettlementFixture) workflowWithPlan(t *testing.T) (workflowstore.TaskWorkflow, string) {
	t.Helper()
	response := wantStatus(t, "read the selected plan and task workflow", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK)
	wire := decodeBody[report.IssueWorkflowSnapshot](t, response)
	if wire.Plan == nil || wire.Plan.ID == "" {
		t.Fatalf("the workflow response names no selected plan: %s", response.Body)
	}
	return decodeBody[workflowstore.TaskWorkflow](t, response), wire.Plan.ID
}

func (f taskSettlementFixture) reportFor(t *testing.T, attempt, binding string, worker tourCaller, facts report.Facts) report.Receipt {
	t.Helper()
	result := decodeBody[report.Receipt](t, wantStatus(t, "record the bound attempt's report", f.submit(t, attempt, binding, worker, facts), http.StatusOK))
	if result.ID == "" || result.Run != attempt || result.Status != report.Accepted {
		t.Fatalf("report receipt %+v, want an accepted receipt for %s", result, attempt)
	}
	return result
}

func (f taskSettlementFixture) requireStoredDecision(t *testing.T, receipt, want string) {
	t.Helper()
	var decision string
	var serial int64
	if err := f.database.Pool.QueryRow(t.Context(), `select task_decision, check_serial from workflow_run_reports where issue_key = $1 and id = $2`,
		f.issue.Key, receipt).Scan(&decision, &serial); err != nil || decision != want || serial <= 0 {
		t.Fatalf("receipt %s has stored decision %q at cursor %d, want %q at a positive cursor: %v", receipt, decision, serial, want, err)
	}
}

func TestTaskTesterFailureAfterReportOpensOneFailureRound(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	test := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	testBinding := f.confirmAt(t, test, tester, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)

	ciPending := checkStateAt{check: "build", state: "no", reason: "no_result", ciCase: "not_completed", version: 1}
	proof := checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	receipt := f.reportFor(t, test, testBinding, tester, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	if before := f.workflow(t); len(before.FailureRounds) != 0 {
		t.Fatalf("a pending test opened failure rounds: %+v", before.FailureRounds)
	}

	proof.reason = "fail"
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	f.requireStoredDecision(t, receipt.ID, "fail")
	f.publishAt(t, taskWorkflowHead, nil, ciPending, proof)
	opened := f.workflow(t).FailureRounds
	if len(opened) != 1 || len(opened[0].Members) != 2 || !slices.Contains(opened[0].Members, test) ||
		!slices.Contains(opened[0].Members, review) || !slices.Equal(opened[0].Failed, []string{producer}) {
		t.Fatalf("publishing and replaying the failure opened %+v, want one round holding the tester and reviewer", opened)
	}
	f.reportFor(t, review, reviewBinding, reviewer, report.Facts{Summary: "Review complete", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	finished := f.workflow(t)
	if len(finished.FailureRounds) != 0 || len(finished.Attempts) != 4 {
		t.Fatalf("the owed review did not reopen the producer once: %+v", finished)
	}
}

func TestTaskTesterSettlesWhenOnlyVerificationBasisClears(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pass := checkStateAt{check: "functional-proof", state: "yes", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pass)
	var basis string
	if err := f.database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.issue.Key).Scan(&basis); err != nil || basis == "" {
		t.Fatalf("mark the existing verification basis owed: %q %v", basis, err)
	}
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Test recorded", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	events := f.publishAt(t, taskWorkflowHead, &basis, pass)
	if slices.ContainsFunc(events, func(e model.Event) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the fixture changed a check state instead of clearing only the basis: %+v", events)
	}
	var owed bool
	if err := f.database.Pool.QueryRow(t.Context(), `select basis_owed is not null from check_state_serials where issue_key = $1`, f.issue.Key).
		Scan(&owed); err != nil || owed {
		t.Fatalf("the verification basis was not cleared: owed=%t err=%v", owed, err)
	}
	f.requireStoredDecision(t, receipt.ID, "pass")
	if len(events) != 1 || events[0].Type != report.TaskChangedEvent || events[0].IssueKey == nil || *events[0].IssueKey != f.issue.Key {
		t.Fatalf("settling the stored decision emitted %+v, want one task wake for %s", events, f.issue.Key)
	}
	workflow := f.workflow(t)
	if len(workflow.Attempts) != 1 || !workflow.Attempts[0].PassStands || len(workflow.FailureRounds) != 0 {
		t.Fatalf("the current test did not settle after a basis-only publication: %+v", workflow)
	}
}

func TestTaskTesterSettlesAsStaleAfterReleaseOfItsExactInput(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
	joined := f.take(t, "join", f.team)
	f.reportJoin(t, joined, taskWorkflowHead, taskWorkflowHead)
	attempt := f.take(t, "test", f.team)
	tester := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, tester, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "functional-proof", state: "no", reason: "no_result", version: 1})
	receipt := f.reportFor(t, attempt, binding, tester, report.Facts{Summary: "Tested the original input", Commit: taskWorkflowHead, Body: "{}"})
	f.requireStoredDecision(t, receipt.ID, "waiting")
	release := closeReportedTask(t, f, "join", joined)
	wantStatus(t, "release the exact input before the test checks settle", f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon,
		report.TaskOpenInput{TeamRun: f.team, ReleaseID: release.ReleaseID, Ended: release.Launches}), http.StatusOK)
	f.publishAt(t, taskWorkflowHead, nil, checkStateAt{check: "functional-proof", state: "yes", version: 1})
	f.requireStoredDecision(t, receipt.ID, "stale")
	got := taskAttemptIn(t, f.workflow(t), attempt)
	if got.PassStands || got.Report == nil || got.Report.ID != receipt.ID {
		t.Fatalf("the newly passing check replaced or revived the report at obsolete inputs: %+v", got)
	}
}

func TestTaskCIFailureOnFixHeadOpensNewRoundAfterPriorRoundCloses(t *testing.T) {
	const fixedHead = "abcdef0123456789abcdef0123456789abcdef01"
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	first := f.workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || first.CIFailures[0].Source != producer {
		t.Fatalf("the first CI failure did not open a fix: %+v", first)
	}
	prior := first.CIFailures[0]
	f.reportFor(t, prior.Fix, f.confirmAt(t, prior.Fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Applied the first CI fix", Verdict: "pass", Commit: fixedHead})
	if closed := f.workflow(t); len(closed.FailureRounds) != 0 {
		t.Fatalf("the first fix left a round open: %+v", closed.FailureRounds)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, fixedHead, "open", f.issue.Key)
	f.publishAt(t, fixedHead, nil, failedCI)
	f.publishAt(t, fixedHead, nil, failedCI)
	after := f.workflow(t)
	if len(after.CIFailures) != 2 || len(after.FailureRounds) != 1 || len(after.Attempts) != 3 {
		t.Fatalf("the new CI failure and its replay did not open exactly one new fix: %+v", after)
	}
	next := after.CIFailures[1]
	if next.Source != prior.Fix || next.Fix == prior.Fix || next.Head != fixedHead || next.Round == prior.Round {
		t.Fatalf("new failure %+v did not start a different round and fix on %s after %+v", next, fixedHead, prior)
	}
}

func TestTaskProducerConsumesCIRecordedBeforeItsReport(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "join", "role": "joiner", "merges": true})
	producer := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, producer, worker, taskWorkflowHead)
	failedCI := checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
	events := f.publishAt(t, taskWorkflowHead, nil, failedCI)
	if len(events) == 0 {
		t.Fatal("the fixture did not publish the CI failure")
	}
	if pending := f.workflow(t); len(pending.CIFailures) != 0 || len(pending.FailureRounds) != 0 {
		t.Fatalf("CI opened a fix before the producer reported its matching revision: %+v", pending)
	}
	facts := report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}
	first := f.reportFor(t, producer, binding, worker, facts)
	wantRepositoryID, wantPullID := testPullIDs(settlementRepo, settlementPull)
	var repositoryID, pullID int64
	if err := f.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id from workflow_run_reports where id = $1`,
		first.ID).Scan(&repositoryID, &pullID); err != nil || repositoryID != wantRepositoryID || pullID != wantPullID {
		t.Fatalf("report placement identity = (%d, %d), want (%d, %d): %v", repositoryID, pullID, wantRepositoryID, wantPullID, err)
	}
	if replay := f.reportFor(t, producer, binding, worker, facts); replay.ID != first.ID {
		t.Fatalf("report replay returned %s, want %s", replay.ID, first.ID)
	}
	after := f.workflow(t)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || len(after.Attempts) != 2 ||
		after.CIFailures[0].Source != producer || after.CIFailures[0].Head != taskWorkflowHead {
		t.Fatalf("the producer's report did not consume exactly one recorded CI failure: %+v", after)
	}
	var published int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
		f.issue.Key, model.CheckStateChangedEventType).Scan(&published); err != nil || published != len(events) {
		t.Fatalf("reporting published %d check events, want the same %d events from the earlier publication: %v", published, len(events), err)
	}

	fix := after.CIFailures[0].Fix
	f.reportFor(t, fix, f.confirmAt(t, fix, worker, taskWorkflowHead), worker,
		report.Facts{Summary: "Fix kept the same revision", Verdict: "pass", Commit: taskWorkflowHead})
	f.publishAt(t, taskWorkflowHead, nil, failedCI)
	unchanged := f.workflow(t)
	if len(unchanged.CIFailures) != 1 || len(unchanged.FailureRounds) != 0 || len(unchanged.Attempts) != 2 {
		t.Fatalf("the same reported revision and check started a second fix: %+v", unchanged)
	}
}
