package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const mergerReturnDefect = "forward-stage-health.txt"

type boundMergerFixture struct {
	taskSettlementFixture
	work, review, merger, binding string
	mergerWorker                  tourCaller
	publish                       func(state, reason, conclusion string)
	publishHead                   func(head, state, reason, conclusion string)
}

// newBoundMergerFixture launches a generated merger on the pull request of passing, reviewed work
// whose required check "CI / Startup" passed at the merged head, as CheckDelivery's live witness
// did.
func newBoundMergerFixture(t *testing.T) boundMergerFixture {
	t.Helper()
	return newBoundMergerFixtureAt(t, taskWorkflowHead, "")
}

func newBoundMergerFixtureAt(t *testing.T, launchHead, base string) boundMergerFixture {
	t.Helper()
	m := takeUnconfirmedMergerAt(t, launchHead, base)
	m.binding = m.confirmAt(t, m.merger, m.mergerWorker, launchHead)
	return m
}

func takeUnconfirmedMergerAt(t *testing.T, launchHead, base string) boundMergerFixture {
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
	m.publish = func(state, reason, conclusion string) { m.publishHead(taskWorkflowHead, state, reason, conclusion) }
	m.publishHead = func(head, state, reason, conclusion string) {
		t.Helper()
		set := headStates{
			repo: settlementRepo, head: head, verificationVersion: 1,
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
	work := f.reportFor(t, m.work, f.confirmAt(t, m.work, implementer, taskWorkflowHead), implementer,
		report.Facts{Summary: "Print the service name at startup", Commit: taskWorkflowHead, Body: "{}"})
	m.review = f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-return-reviewer")
	review := f.reportReview(t, m.review, f.confirmAt(t, m.review, reviewer, taskWorkflowHead), reviewer, "pass")
	m.publish("yes", "", "success")
	if launchHead != taskWorkflowHead {
		seedExec(t, f.database, "record the base whose merge carried the work and review", `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', clock_timestamp())`, settlementRepo, base)
		for _, receipt := range []string{work.ID, review.ID} {
			seedExec(t, f.database, "keep the receipt on the carried head", `
				insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
				values ($1, $2::uuid, $3, $4, 'main', $5, $6)`, f.issue.Key, receipt, settlementRepo, settlementPull, base, launchHead)
		}
		m.observeHead(t, launchHead)
		m.publishHead(launchHead, "yes", "", "success")
	}
	ready := generatedRoleSlots(f.workflow(t), "work", "review")
	at := slices.IndexFunc(ready, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
	if at < 0 {
		t.Fatalf("the passing, reviewed head produced no ready merger: %+v", ready)
	}
	m.merger = takeGeneratedRolesTask(t, f, ready[at])
	m.mergerWorker = f.worker(t, "session-return-merger")
	return m
}

func TestGeneratedMergerConfirmationRequiresTheOriginalPullIdentity(t *testing.T) {
	for _, changed := range []string{"missing original observation identity", "replacement at the same name"} {
		t.Run(changed, func(t *testing.T) {
			m := takeUnconfirmedMergerAt(t, taskWorkflowHead, "")
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			setIdentity := func(repoID, prID any) {
				t.Helper()
				seedExec(t, m.database, "change the immutable identity of the named pull observation", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					settlementRepo, settlementPull, repoID, prID)
			}
			binding := uuid.NewString()
			path := "/runs/" + m.merger + "/launches/1" + durableReportBind
			request := func() *httptest.ResponseRecorder {
				return m.call(t, http.MethodPut, path, m.daemon, report.Binding{
					TeamRun: m.team, Session: m.mergerWorker.Token, BindingID: binding, Repository: settlementRepo,
					Revision: taskWorkflowHead, PullRequest: settlementPull, ReadinessRevision: m.launchRevision(t, m.merger),
				})
			}
			if changed == "missing original observation identity" {
				setIdentity(nil, nil)
			} else {
				setIdentity(repositoryID+1, testPullID(repositoryID+1, settlementPull))
			}
			wantStatus(t, "refuse a fresh merger without the original provider identity", request(), http.StatusConflict)
			if launches := taskAttemptIn(t, m.workflow(t), m.merger).Launches; len(launches) != 0 {
				t.Fatalf("unproved identity left a merger launch: %+v", launches)
			}
			setIdentity(repositoryID, pullID)
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the original pull", request(), http.StatusOK))
			if p := confirmed.Placement; p == nil || p.RepositoryID != repositoryID || p.PullID != pullID || p.Revision != taskWorkflowHead {
				t.Fatalf("the bound merger lost the original pull identity: %+v", p)
			}
			setIdentity(repositoryID+1, testPullID(repositoryID+1, settlementPull))
			replay := decodeBody[report.Confirmation](t, wantStatus(t, "replay the held original placement", request(), http.StatusOK))
			if replay.Placement == nil || *replay.Placement != *confirmed.Placement {
				t.Fatalf("held merger replay placed it on %+v, originally %+v", replay.Placement, confirmed.Placement)
			}
		})
	}
}

func (m boundMergerFixture) observeHead(t *testing.T, head string) {
	t.Helper()
	seedExec(t, m.database, "observe the new head of the same pull", `
		update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
		settlementRepo, settlementPull, head)
	verifyFixturePullRepository(t, m.database, settlementRepo, settlementPull)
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

func TestABoundMergerReturnRefusesAnyOtherCallerOrCause(t *testing.T) {
	m := newBoundMergerFixture(t)
	hide := false
	m.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		if hide {
			return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: settlementRepo, Number: settlementPull}}}, nil
		}
		return workflowPullSight{}, nil
	}
	t.Cleanup(func() { m.served.workflowPullVisibility = nil })
	submitLimited := func(facts report.Facts) *httptest.ResponseRecorder {
		t.Helper()
		hide = true
		response := m.submit(t, m.merger, m.binding, m.mergerWorker, facts)
		hide = false
		return response
	}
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
	refuse("refuse the limited merger's defect alone while every required check passes",
		submitLimited(facts), http.StatusConflict, refusal{"RUN_REPORT_CONFLICT",
			"Dispatch has recorded no required check that failed; a merger reports an incidental defect without returning work"})
	m.observeHead(t, lifecycleNextHead)
	movedHead := facts
	movedHead.Commit = lifecycleNextHead
	refuse("refuse a return after its base merge changed the head",
		m.submit(t, m.merger, m.binding, m.mergerWorker, movedHead), http.StatusConflict, refusal{"RUN_REPORT_CONFLICT",
			"the assigned head " + lifecycleNextHead + " is not the merged work's head " + taskWorkflowHead + ", so the merger repairs what its base merge changed"})
	refuse("refuse a limited return after its base merge changed the head",
		submitLimited(movedHead), http.StatusConflict, refusal{"RUN_REPORT_CONFLICT",
			"the assigned head is not the merged work's head, so the merger repairs what its base merge changed"})
	m.observeHead(t, taskWorkflowHead)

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
	refuse("refuse a limited return of another head",
		submitLimited(otherHead), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names the assigned pull request's head"})
	otherTask := facts
	otherTask.FailedTasks = []string{"review"}
	refuse("refuse a return of a task the merger does not merge",
		m.submit(t, m.merger, m.binding, m.mergerWorker, otherTask), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names no task other than the one it merges, " + taskSlotIn(t, m.workflow(t), "work").Key})
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the limited merger's valid return", submitLimited(facts), http.StatusOK))
	m.requireOneReturn(t, receipt.ID)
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

func TestCustody81BoundMergerReturnsAConflictAtTheCurrentBaseOnce(t *testing.T) {
	const currentBase = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const staleBase = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		name, observedBase, readiness string
		conflict, review              string
		observation                   string
		returns                       bool
	}{
		{name: "stale conflict", observedBase: staleBase, readiness: report.GitHubReadinessUnknown, conflict: "CONFLICTING"},
		{name: "current conflict", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", returns: true},
		{name: "current conflict and missing review", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", review: "REVIEW_REQUIRED", returns: true},
		{name: "current base with missing review", readiness: report.GitHubReadinessNo, conflict: "MERGEABLE", review: "REVIEW_REQUIRED"},
		{name: "invalidated conflict at current base", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "invalidated"},
		{name: "two complete observations", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "ambiguous"},
		{name: "one complete replacement pull with same name and head", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "replacement"},
		{name: "newer partial observation", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "partial"},
		{name: "merger launched at carried head before original head returned", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "carried"},
		{name: "provider conflict belongs to another pull", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "provider replacement"},
		{name: "provider conflict lacks immutable IDs", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "unidentified provider"},
		{name: "renamed original was observed closed later", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "renamed"},
		{name: "renamed original disagrees on state at the same time", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "renamed tied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launchHead := taskWorkflowHead
			if tc.observation == "carried" {
				launchHead = lifecycleNextHead
			}
			m := newBoundMergerFixtureAt(t, launchHead, currentBase)
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			var originalRepositoryID, originalPullID int64
			if err := m.database.Pool.QueryRow(t.Context(), `
				select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from workflow_run_reports where issue_key = $1 and run_id = $2::uuid and state = 'accepted'`,
				m.issue.Key, m.work).Scan(&originalRepositoryID, &originalPullID); err != nil ||
				originalRepositoryID != repositoryID || originalPullID != pullID {
				t.Fatalf("UNKNOWN: accepted producer receipt holds IDs %d/%d, want %d/%d: %v",
					originalRepositoryID, originalPullID, repositoryID, pullID, err)
			}
			windowRepositoryID, windowPullID := repositoryID, pullID
			latestRepo, latestRepositoryID, latestPullID := settlementRepo, repositoryID, pullID
			switch tc.observation {
			case "carried":
				m.observeHead(t, taskWorkflowHead)
				m.publish("yes", "", "success")
			case "replacement":
				latestPullID++
				windowPullID = latestPullID
				seedExec(t, m.database, "replace the pull at the exact spelling and head", `
					update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
					settlementRepo, settlementPull, latestPullID)
			case "ambiguous", "partial":
				latestRepo = strings.ToUpper(settlementRepo)
				latestPullID++
				var observedPullID *int64 = &latestPullID
				if tc.observation == "partial" {
					latestPullID, observedPullID = 0, nil
				}
				seedExec(t, m.database, "store the newer pull observation", `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref,
						state, issue_key, event_at, checked_at, attribution_complete, pull_repository_id, pull_request_id)
					values ($1, $2, $3, 'checked', 'main', 'open', $4, clock_timestamp(), clock_timestamp(), true, $5, $6)`,
					latestRepo, settlementPull, taskWorkflowHead, m.issue.Key, latestRepositoryID, observedPullID)
				verifyFixturePullRepository(t, m.database, latestRepo, settlementPull)
			case "provider replacement":
				windowPullID++
			case "unidentified provider":
				windowRepositoryID, windowPullID = 0, 0
			case "renamed", "renamed tied":
				const renamed = "acme/widgets-renamed"
				seedExec(t, m.database, "observe the original pull closed under the new repository name", `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref,
						state, issue_key, event_at, checked_at, attribution_complete, pull_repository_id, pull_request_id)
					select $1, number, head_sha, head_ref, base_ref, 'closed', issue_key,
						case when $2 then event_at else clock_timestamp() end,
						case when $2 then checked_at else clock_timestamp() end,
						true, pull_repository_id, pull_request_id
					from pull_request_heads where repo = $3 and number = $4`,
					renamed, tc.observation == "renamed tied", settlementRepo, settlementPull)
				closed, err := workflowstore.ReadTaskPullHead(t.Context(), m.database.Pool, renamed, settlementPull)
				if err != nil || closed.State != "closed" || closed.RepositoryID != repositoryID || closed.PullRequestID != pullID {
					t.Fatalf("UNKNOWN: the observation under the new repository name did not record the original pull closed: %+v, %v",
						closed, err)
				}
			}
			latest, err := workflowstore.ReadTaskPullHead(t.Context(), m.database.Pool, settlementRepo, settlementPull)
			if err != nil || latest.Repository != latestRepo || latest.RepositoryID != latestRepositoryID ||
				latest.PullRequestID != latestPullID || latest.Head != taskWorkflowHead || latest.State != "open" {
				t.Fatalf("UNKNOWN: latest open pull observation is %+v, want %s at %s with IDs %d/%d: %v",
					latest, latestRepo, taskWorkflowHead, latestRepositoryID, latestPullID, err)
			}
			seedExec(t, m.database, "watch the bound pull's repository", `
				insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, settlementRepo)
			seedExec(t, m.database, "record the current target branch tip", `
				insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
				values ($1, 'main', $2, now()) on conflict (repo, base_ref) do update
				set sha = excluded.sha, observed_at = excluded.observed_at`, settlementRepo, currentBase)
			observedBase, review := tc.observedBase, tc.review
			if observedBase == "" {
				observedBase = currentBase
			}
			if review == "" {
				review = "NONE"
			}
			seedExec(t, m.database, "record a conflict from the merge window", `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main',
				    'base', $4::text, 'conflict', $5::text, 'review', $6::text, 'open_review_requests', 0,
				    'read_at', clock_timestamp(), 'repository_id', $7::bigint, 'pull_id', $8::bigint))
				on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
				settlementRepo, settlementPull, taskWorkflowHead, observedBase, tc.conflict, review, windowRepositoryID, windowPullID)

			if tc.observation == "invalidated" {
				seedExec(t, m.database, "invalidate the stored review without changing the head or base", `
                    update pull_request_window_facts set github_readiness = github_readiness - 'review',
                        github_readiness_invalidated_at = clock_timestamp()
                    where repo = $1 and number = $2`, settlementRepo, settlementPull)
			}

			before := m.workflow(t)
			mergerBefore := taskAttemptIn(t, before, m.merger)
			if launch := mergerBefore.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Revision != launchHead {
				t.Fatalf("UNKNOWN: merger launch %+v did not bind at %s", launch, launchHead)
			}
			var held *workflowstore.TaskPull
			for i := range before.PullRequests {
				pull := &before.PullRequests[i]
				if pull.Repository == settlementRepo && pull.Number == settlementPull {
					held = pull
				}
			}
			if held == nil || held.Head != taskWorkflowHead || held.Base != "main" || held.State != "open" || held.Protected ||
				held.GitHubReadiness == nil || held.GitHubReadiness.State != tc.readiness || held.GitHubReadiness.Head != taskWorkflowHead {
				t.Fatalf("UNKNOWN: the open pull at the bound head must show readiness %s: %+v", tc.readiness, held)
			}
			if !slices.ContainsFunc(before.Checks, func(set workflowstore.TaskCheckSet) bool {
				return set.Current && set.Repository == settlementRepo && set.Head == taskWorkflowHead &&
					slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
						return check.ID == "startup" && check.State == "yes" && check.CI == "success" && check.Cursor > 0
					})
			}) || len(before.CIFailures) != 0 {
				t.Fatalf("UNKNOWN: conflict-only control requires the applicable check to pass: %+v", before.Checks)
			}
			facts := report.Facts{Summary: "The index collides with the target branch and the merger cannot resolve it.",
				Commit: taskWorkflowHead, Verdict: "fail", FailedTasks: []string{"work"}}
			if tc.name == "current conflict" {
				wantStatus(t, "refuse a session that does not hold the launch",
					m.submit(t, m.merger, m.binding, m.worker(t, "session-conflict-return-outsider"), facts), http.StatusForbidden)
			}
			response := m.submit(t, m.merger, m.binding, m.mergerWorker, facts)
			if !tc.returns {
				wantStatus(t, "refuse the return without a current conflict of the original pull", response, http.StatusConflict)
				after := m.workflow(t)
				if taskSlotIn(t, after, "work").Attempt != m.work || taskAttemptIn(t, after, m.merger).Report != nil ||
					len(after.FailureRounds) != 0 || len(after.CIFailures) != 0 || len(after.Defects) != 0 {
					t.Fatalf("the refused conflict changed the workflow: %+v", after)
				}
				return
			}
			receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the bound merger's conflict-only return", response, http.StatusOK))
			if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(m.issue.Key, m.merger, 1, m.mergerWorker.Token) {
				t.Fatalf("expected the receipt of the bound merger's return: %+v", receipt)
			}
			replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the accepted return",
				m.submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
			if replay.ID != receipt.ID {
				t.Fatalf("replay returned %s, want the first receipt %s", replay.ID, receipt.ID)
			}
			after := m.workflow(t)
			var replacements []string
			for _, attempt := range after.Attempts {
				if attempt.Previous == m.work {
					replacements = append(replacements, attempt.ID)
				}
			}
			merger := taskAttemptIn(t, after, m.merger)
			if len(replacements) != 1 || taskSlotIn(t, after, "work").Attempt != replacements[0] ||
				len(after.CIFailures) != 0 || len(after.Defects) != 0 || merger.Report == nil ||
				merger.Report.ID != receipt.ID || merger.Decision != report.TaskFail {
				t.Fatalf("expected one return of %s from receipt %s, no CI failures and no next-change defect: %+v", m.work, receipt.ID, after)
			}
		})
	}
}
