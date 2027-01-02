//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	pulldelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const mergerReturnDefect = "forward-stage-health.txt"

type boundMergerFixture struct {
	testserver.TaskSettlementFixture
	work, review, merger, binding string
	workBinding                   string
	mergerWorker                  testserver.TourCaller
	checks                        []string
	publish                       func(state, reason, conclusion string)
	publishHead                   func(head, state, reason, conclusion string)
	publishStates                 func(head string, states map[string]ciState)
}

type ciState struct{ state, reason, conclusion string }

// newBoundMergerFixture launches a generated merger on the pull request of passing, reviewed work
// whose required check "CI / Startup" passed at the merged head, as CheckDelivery's live witness
// did.
func newBoundMergerFixture(t *testing.T) boundMergerFixture {
	t.Helper()
	return newBoundMergerFixtureAt(t, apitest.TaskWorkflowHead, "")
}

func newBoundMergerFixtureAt(t *testing.T, launchHead, base string) boundMergerFixture {
	t.Helper()
	m := takeUnconfirmedMergerAt(t, launchHead, base)
	m.binding = m.ConfirmAt(t, m.merger, m.mergerWorker, launchHead)
	return m
}

func takeUnconfirmedMergerAt(t *testing.T, launchHead, base string, tasks ...map[string]any) boundMergerFixture {
	t.Helper()
	return takeUnconfirmedMergerForPlanAt(t, launchHead, base, false, tasks...)
}

func takeUnconfirmedMergerForPlanAt(t *testing.T, launchHead, base string, named bool, tasks ...map[string]any) boundMergerFixture {
	t.Helper()
	m := reviewedWorkForPlanAt(t, nil, launchHead, base, named, tasks...)
	ready := generatedRoleSlots(m.Workflow(t), "work", "review")
	at := slices.IndexFunc(ready, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
	if at < 0 {
		t.Fatalf("the passing, reviewed head produced no ready merger: %+v", ready)
	}
	f := m.TaskSettlementFixture
	if named {
		if slot := ready[at]; slot.ID != "merge" || slot.Key != "default/merge" {
			t.Fatalf("the selected merge was replaced by a different ready task: %+v", slot)
		}
		m.merger = takeAuthoredCheckFixtureTask(t, f, "merge")
	} else {
		m.merger = testserver.TakeGeneratedRolesTask(t, f, ready[at])
	}
	m.mergerWorker = f.Worker(t, "session-return-merger")
	return m
}

func reviewedWorkAt(t *testing.T, launchHead, base string, tasks ...map[string]any) boundMergerFixture {
	t.Helper()
	return reviewedWorkOn(t, nil, launchHead, base, tasks...)
}

func reviewedWorkOn(t *testing.T, more []string, launchHead, base string, tasks ...map[string]any) boundMergerFixture {
	t.Helper()
	return reviewedWorkForPlanAt(t, more, launchHead, base, false, tasks...)
}

func reviewedWorkForPlanAt(t *testing.T, more []string, launchHead, base string, named bool, tasks ...map[string]any) boundMergerFixture {
	t.Helper()
	workTask := map[string]any{"id": "work", "role": "implementer", "merges": true}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	var f testserver.TaskSettlementFixture
	if named {
		f = testserver.NewTaskSettlementFixture(t)
		storetest.ActivateNamedMergeFixture(t, f.Database)
		delete(workTask, "merges")
		mergeTask := map[string]any{"id": "merge", "role": "merger", "merge_of": "work", "needs": []string{"review"}}
		apitest.WantStatus(t, "select a default plan with a named merge task",
			f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
				"source": "default", "generation": 1, "merge_mode": "explicit",
				"tasks": append([]map[string]any{workTask, reviewTask, mergeTask}, tasks...),
			}), http.StatusOK)
	} else {
		f = testserver.NewTaskSettlementFixture(t, append([]map[string]any{workTask, reviewTask}, tasks...)...)
	}
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	m := checkedSettlement(t, f, more...)
	m.work = f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-return-implementer")
	m.workBinding = f.ConfirmAt(t, m.work, implementer, apitest.TaskWorkflowHead)
	work := f.ReportFor(t, m.work, m.workBinding, implementer,
		report.Facts{Summary: "Print the service name at startup", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	m.review = f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-return-reviewer")
	review := f.ReportReview(t, m.review, f.ConfirmAt(t, m.review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	m.publish("yes", "", "success")
	if launchHead != apitest.TaskWorkflowHead {
		apitest.SeedExec(t, f.Database, "record the base whose merge carried the work and review", `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', clock_timestamp())`, apitest.SettlementRepo, base)
		for _, receipt := range []string{work.ID, review.ID} {
			apitest.SeedExec(t, f.Database, "keep the receipt on the carried head", `
				insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
				values ($1, $2::uuid, $3, $4, 'main', $5, $6)`, f.Issue.Key, receipt, apitest.SettlementRepo, apitest.SettlementPull, base, launchHead)
		}
		m.observeHead(t, launchHead)
		m.publishHead(launchHead, "yes", "", "success")
	}
	return m
}

func checkedSettlement(t *testing.T, f testserver.TaskSettlementFixture, more ...string) boundMergerFixture {
	t.Helper()
	apitest.SeedExec(t, f.Database, "record the fixture pull's applicability and attribution", `
		update pull_request_heads set attribution_complete = true, head_ref = 'checked'
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	blocks := apitest.CheckStatesBlock("startup", apitest.CiCheckOrdinary+` ci_check="CI / Startup" branches="checked"`, "Check the startup banner.")
	for _, check := range more {
		blocks += "\n" + apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` ci_check="CI / `+check+`" branches="checked"`, "Check "+check+".")
	}
	verification := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "verification.md", blocks)
	m := boundMergerFixture{TaskSettlementFixture: f, checks: append([]string{"startup"}, more...)}
	m.publish = func(state, reason, conclusion string) {
		m.publishHead(apitest.TaskWorkflowHead, state, reason, conclusion)
	}
	m.publishHead = func(head, state, reason, conclusion string) {
		t.Helper()
		states := make(map[string]ciState, len(m.checks))
		for _, check := range m.checks {
			states[check] = ciState{state, reason, conclusion}
		}
		m.publishStates(head, states)
	}
	m.publishStates = func(head string, states map[string]ciState) {
		t.Helper()
		var checks []string
		var at []delivery.CheckStateAtForTest
		for _, check := range m.checks {
			if s, ok := states[check]; ok {
				checks = append(checks, check)
				at = append(at, *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: check, Version: 1, State: s.state, Reason: s.reason, CiCase: s.conclusion}))
			}
		}
		set := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{
			Repo: apitest.SettlementRepo, Head: head, VerificationVersion: 1,
			PullRequests: []int{apitest.SettlementPull}, Checks: checks, States: at,
			PullChecks: []workflowstore.PullCheckScope{{
				Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, Branch: "checked", Checks: checks,
			}},
		})
		if _, err := delivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
			*delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &verification.ID, PullScopeOwed: f.ScopeMarks(t), Heads: []delivery.HeadStatesForTest{set}})); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestGeneratedMergerConfirmationRequiresTheOriginalPullIdentity(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"missing original observation identity", "replacement at the same name"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			m := takeUnconfirmedMergerAt(t, apitest.TaskWorkflowHead, "")
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			setIdentity := func(repoID, prID any) {
				t.Helper()
				apitest.SeedExec(t, m.Database, "change the immutable identity of the named pull observation", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, repoID, prID)
			}
			binding := uuid.NewString()
			path := "/runs/" + m.merger + "/launches/1" + apitest.DurableReportBind
			request := func() *httptest.ResponseRecorder {
				return m.Call(t, http.MethodPut, path, m.Daemon, report.Binding{
					TeamRun: m.Team, Session: m.mergerWorker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
					Revision: apitest.TaskWorkflowHead, PullRequest: apitest.SettlementPull, ReadinessRevision: m.LaunchRevision(t, m.merger),
				})
			}
			if changed == "missing original observation identity" {
				setIdentity(nil, nil)
			} else {
				setIdentity(repositoryID+1, apitest.TestPullID(repositoryID+1, apitest.SettlementPull))
			}
			apitest.WantStatus(t, "refuse a fresh merger without the original provider identity", request(), http.StatusConflict)
			if launches := apitest.TaskAttemptIn(t, m.Workflow(t), m.merger).Launches; len(launches) != 0 {
				t.Fatalf("unproved identity left a merger launch: %+v", launches)
			}
			setIdentity(repositoryID, pullID)
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the original pull", request(), http.StatusOK))
			if p := confirmed.Placement; p == nil || p.RepositoryID != repositoryID || p.PullID != pullID || p.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the bound merger lost the original pull identity: %+v", p)
			}
			setIdentity(repositoryID+1, apitest.TestPullID(repositoryID+1, apitest.SettlementPull))
			savedBinding := binding
			binding = uuid.NewString()
			apitest.WantStatus(t, "refuse a different binding for the held merger", request(), http.StatusConflict)
			binding = savedBinding
			replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the held original placement", request(), http.StatusOK))
			if replay.Placement == nil || *replay.Placement != *confirmed.Placement {
				t.Fatalf("held merger replay placed it on %+v, originally %+v", replay.Placement, confirmed.Placement)
			}
			if launches := apitest.TaskAttemptIn(t, m.Workflow(t), m.merger).Launches; len(launches) != 1 {
				t.Fatalf("the replay changed the number of held merger launches: %+v", launches)
			}
		})
	}
}

func (m boundMergerFixture) observeHead(t *testing.T, head string) {
	t.Helper()
	apitest.SeedExec(t, m.Database, "observe the new head of the same pull", `
		update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull, head)
	apitest.VerifyFixturePullRepository(t, m.Database, apitest.SettlementRepo, apitest.SettlementPull)
}

func (m boundMergerFixture) returnFacts(t *testing.T) report.Facts {
	t.Helper()
	return report.Facts{
		Summary: "Required check CI / Startup failed at this head on the change alone; the distinct defect in " +
			mergerReturnDefect + " also needs repair.",
		Commit: apitest.TaskWorkflowHead, Verdict: "fail", FailedTasks: []string{apitest.TaskSlotIn(t, m.Workflow(t), "work").Key},
	}
}

// requireHeldFailure proves the failure stands at the merged head while the CI result alone
// started no separate fix of the work the launched merger holds.
func (m boundMergerFixture) requireHeldFailure(t *testing.T) {
	t.Helper()
	held := m.Workflow(t)
	if !slices.ContainsFunc(held.Checks, func(set workflowstore.TaskCheckSet) bool {
		return set.Current && set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead &&
			slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
				return check.ID == "startup" && check.State == "no" && check.Reason == "fail" && check.Cursor > 0
			})
	}) {
		t.Fatalf("UNKNOWN: the required failure is not recorded at the merged head: %+v", held.Checks)
	}
	if len(held.CIFailures) != 0 || len(held.FailureRounds) != 0 || apitest.TaskSlotIn(t, held, "work").Attempt != m.work ||
		slices.ContainsFunc(held.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) {
		t.Fatalf("the CI result started a separate fix while the launched merger held the work: failures=%+v rounds=%+v",
			held.CIFailures, held.FailureRounds)
	}
}

func (m boundMergerFixture) requireLiveMergerHoldingWork(t *testing.T, workflow workflowstore.TaskWorkflow) {
	t.Helper()
	merger := apitest.TaskAttemptIn(t, workflow, m.merger)
	launch := merger.LatestLaunch()
	if launch == nil || launch.Number != 1 || launch.Session != m.mergerWorker.Token ||
		launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil || merger.HeldWork == nil || *merger.HeldWork != m.work {
		t.Fatalf("merger %s does not have a live launch 1 holding work %s: %+v", m.merger, m.work, merger)
	}
}

func (m boundMergerFixture) returnHeldWork(t *testing.T, findings []string, checks ...string) {
	t.Helper()
	work := apitest.TaskAttemptIn(t, m.Workflow(t), m.work)
	if work.Report == nil {
		t.Fatalf("work %s has no report to return", m.work)
	}
	m.TaskWorkflowRig.TakeReturned(t, "work", "", *work.Report, findings, checks...)
}

// requireOneReturn proves the work came back exactly once, as the one CI fix of the failed check,
// in a round that carries the merger's receipt, with no defect for a next change.
func (m boundMergerFixture) requireOneReturn(t *testing.T, receipt string) workflowstore.TaskAttempt {
	t.Helper()
	w := m.Workflow(t)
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
	if apitest.TaskSlotIn(t, w, "work").Attempt != fix.ID || !fix.Current || fix.FixCheck != "startup" || !slices.Contains(fix.Findings, receipt) {
		t.Fatalf("the returned work is not the current fix of the failed check carrying receipt %s: %+v", receipt, fix)
	}
	if len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Fix != fix.ID ||
		w.CIFailures[0].Head != apitest.TaskWorkflowHead || w.CIFailures[0].Check != "startup" {
		t.Fatalf("CI failures %+v, want one failure of startup at %s fixed by %s", w.CIFailures, apitest.TaskWorkflowHead, fix.ID)
	}
	if len(w.FailureRounds) != 1 {
		t.Fatalf("failure rounds %+v, want one", w.FailureRounds)
	}
	round := w.FailureRounds[0]
	if !slices.Equal(round.Failed, []string{m.work}) || !slices.Contains(round.Reports, receipt) ||
		!slices.Contains(round.Members, m.merger) || !slices.Contains(round.Members, fix.ID) || w.CIFailures[0].Round != round.ID {
		t.Fatalf("round %+v does not return %s from merger receipt %s through fix %s", round, m.work, receipt, fix.ID)
	}
	merger := apitest.TaskAttemptIn(t, w, m.merger)
	if merger.Report == nil || merger.Report.ID != receipt || merger.Decision != report.TaskFail {
		t.Fatalf("the merger's attempt does not hold its failing receipt %s: %+v", receipt, merger)
	}
	if work := apitest.TaskAttemptIn(t, w, m.work); work.Current || work.Delivered {
		t.Fatalf("the returned work still stands as current or delivered: %+v", work)
	}
	if len(w.Defects) != 0 {
		t.Fatalf("the distinct defect also opened a next change: %+v", w.Defects)
	}
	var returned, defects, failures int
	if err := m.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_task_attempts where issue_key = $1 and previous_attempt = $2::uuid),
		(select count(*) from workflow_task_defects where issue_key = $1),
		(select count(*) from workflow_task_ci_failures where issue_key = $1)`, m.Issue.Key, m.work).Scan(&returned, &defects, &failures); err != nil ||
		returned != 1 || defects != 0 || failures != 1 {
		t.Fatalf("stored rows: %d returned attempts, %d defects, %d CI failures; want 1, 0, 1: %v", returned, defects, failures, err)
	}
	return fix
}

// R7a, R13, R23, R52 and v-forward-judge: during merge a required check that fails on the change
// starts no separate fix. The merger's accepted failing report names the failed check and the
// distinct defect, but the original attempt stays held until launch 1 ends. A grouped Return
// then grants exactly one fix. The report and Return can each be replayed, and the defect opens
// no next change.
func TestABoundMergerReturnsAFailedRequiredCheckOnce(t *testing.T) {
	t.Parallel()
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)

	facts := m.returnFacts(t)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the merger's own return",
		m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
	if receipt.ID == "" || !receipt.ForLaunch(m.Issue.Key, m.merger, 1, m.mergerWorker.Token) || receipt.Status != report.Accepted ||
		!receipt.Facts.SameAs(facts) || !strings.Contains(receipt.Summary, "CI / Startup") || !strings.Contains(receipt.Summary, mergerReturnDefect) {
		t.Fatalf("the merger's answer does not name its failed check and distinct defect: %+v", receipt)
	}
	held := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the daemon's Return evidence while the merger is live",
		m.Call(t, http.MethodGet, "/workflow", m.Daemon, nil), http.StatusOK))
	work := apitest.TaskAttemptIn(t, held, m.work)
	if work.Report == nil || len(held.CIFailures) != 1 {
		t.Fatalf("want the original work receipt and one pending check after the merger's report: work=%+v failures=%+v", work, held.CIFailures)
	}
	pending := held.CIFailures[0]
	if pending.Source != m.work || pending.Check != "startup" || pending.Head != apitest.TaskWorkflowHead || pending.Fix != "" {
		t.Fatalf("the merger's report changed the held work or its check: %+v", pending)
	}
	var earlyChecks []string
	if pending.Current != nil {
		earlyChecks = []string{"startup"}
	}
	slot, early := m.TaskWorkflowRig.ReadTaskRetry(t, "work", "", *work.Report, []string{receipt.ID}, earlyChecks...)
	path := "/tasks/" + url.PathEscape(slot) + "/take?return=true"
	before := m.lastSeq(t)
	refused := m.Call(t, http.MethodPost, path, m.Daemon, early)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if pending.Current != nil {
		t.Errorf("the still-live merger offered its held check for Return: %+v", pending.Current)
	}
	stillHeld := m.Workflow(t)
	m.requireLiveMergerHoldingWork(t, stillHeld)
	if slot := apitest.TaskSlotIn(t, stillHeld, "work"); slot.Attempt != m.work ||
		slices.ContainsFunc(stillHeld.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) ||
		len(stillHeld.CIFailures) != 1 || stillHeld.CIFailures[0].Fix != "" {
		t.Fatalf("the refused Return changed the held work: slot=%+v failures=%+v", slot, stillHeld.CIFailures)
	}
	if now := m.lastSeq(t); now != before {
		t.Fatalf("the early Return wrote issue events: sequence changed from %d to %d", before, now)
	}
	if rows := apitest.CountRows(t, m.Database, `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id = $2 and attempt = $3 and readiness_revision = 0
		  and refusal is not null and event_id is null`,
		m.Issue.Key, early.RequestID, m.work); rows != 1 {
		t.Fatalf("the early Return request %s has %d stored refusals without a grant, want one", early.RequestID, rows)
	}

	endedAt := time.Now().UTC().Truncate(time.Microsecond)
	m.recordMergerEnd(t, endedAt)
	_, fresh := m.TaskWorkflowRig.ReadTaskRetry(t, "work", "", *work.Report, []string{receipt.ID}, "startup")
	if !reflect.DeepEqual(early.Retry.Round, fresh.Retry.Round) {
		t.Fatalf("the merger's end changed the failure round: before=%+v after=%+v", early.Retry.Round, fresh.Retry.Round)
	}
	if ci := fresh.Retry.CI[0]; ci.Serial != pending.Serial || ci.Repository != pending.Repository ||
		!slices.ContainsFunc(held.Checks, func(set workflowstore.TaskCheckSet) bool {
			return set.Current && set.Repository == ci.Repository && set.Head == ci.Head &&
				slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
					return check.ID == ci.Check && check.Cursor == ci.Cursor
				})
		}) {
		t.Fatalf("the merger's end changed the failed check evidence: before=%+v after=%+v", pending, ci)
	}
	if fresh.ReadinessRevision != early.ReadinessRevision+1 {
		t.Fatalf("recording the merger's end changed the work's readiness from %d to %d, want one advance",
			early.ReadinessRevision, fresh.ReadinessRevision)
	}
	m.recordMergerEnd(t, endedAt)
	if revision := m.Revision(t, "work"); revision != fresh.ReadinessRevision {
		t.Fatalf("replaying the merger's recorded end changed the work's readiness from %d to %d", fresh.ReadinessRevision, revision)
	}
	if replay := m.Call(t, http.MethodPost, path, m.Daemon, early); replay.Code != refused.Code || replay.Body.String() != refused.Body.String() {
		t.Fatalf("the same early Return request replayed as %d %s, want %d %s", replay.Code, replay.Body, refused.Code, refused.Body)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "return the work after the merger's launch ends",
		m.Call(t, http.MethodPost, path, m.Daemon, fresh), http.StatusOK))
	repeated := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "replay the exact granted Return request",
		m.Call(t, http.MethodPost, path, m.Daemon, fresh), http.StatusOK))
	fix := m.requireOneReturn(t, receipt.ID)
	if grant.Attempt != fix.ID || repeated.Attempt != fix.ID || grant.Task != slot || repeated.Task != slot ||
		grant.TeamRun != fresh.TeamRun || repeated.TeamRun != fresh.TeamRun {
		t.Fatalf("Return granted %+v and replayed %+v, want the same fix %s of task %s for team %s", grant, repeated, fix.ID, slot, fresh.TeamRun)
	}

	replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the merger's return after a lost reply",
		m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
	if replay.ID != receipt.ID || !replay.Facts.SameAs(receipt.Facts) {
		t.Fatalf("replayed return %+v, want the original answer %+v", replay, receipt)
	}
	changed := facts
	changed.Summary = "Required check CI / Startup failed at this head on the change alone."
	apitest.WantStatus(t, "refuse changed facts for the same return", m.Submit(t, m.merger, m.binding, m.mergerWorker, changed), http.StatusConflict)
	m.publish("no", "fail", "failure")
	if again := m.requireOneReturn(t, receipt.ID); again.ID != fix.ID {
		t.Fatalf("the replay or the repeated failure replaced fix %s with %s", fix.ID, again.ID)
	}
	var reports, events int
	if err := m.Database.Pool.QueryRow(t.Context(), `select
		(select count(*) from workflow_run_reports where issue_key = $1 and run_id::text = $2 and launch = 1),
		(select count(*) from events where issue_key = $1 and type = $3 and payload->>'run' = $2)`,
		m.Issue.Key, m.merger, report.Event).Scan(&reports, &events); err != nil || reports != 1 || events != 1 {
		t.Fatalf("the merger's return left %d reports and %d report events, want 1 and 1: %v", reports, events, err)
	}
}

// R13, R23, R52: Dispatch takes a merger's return only from the bound launch's own session, at its
// current binding, naming the merged head and task, for a required check that failed at the
// merged work's unchanged head. It refuses every other caller or cause with its code and reason,
// and returns nothing.
func TestABoundMergerReturnRefusesAnyOtherCallerOrCause(t *testing.T) {
	t.Parallel()
	m := newBoundMergerFixture(t)
	type refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	refuse := func(label string, response *httptest.ResponseRecorder, status int, want refusal) {
		t.Helper()
		if got := apitest.DecodeBody[refusal](t, apitest.WantStatus(t, label, response, status)); got != want {
			t.Fatalf("%s: refusal %+v, want %+v", label, got, want)
		}
		w := m.Workflow(t)
		if len(w.CIFailures) != 0 || len(w.FailureRounds) != 0 || len(w.Defects) != 0 ||
			apitest.TaskSlotIn(t, w, "work").Attempt != m.work || apitest.TaskAttemptIn(t, w, m.merger).Report != nil {
			t.Fatalf("%s returned work or kept a report: failures=%+v rounds=%+v defects=%+v", label, w.CIFailures, w.FailureRounds, w.Defects)
		}
	}
	facts := m.returnFacts(t)
	refuse("refuse the merger's defect alone while every required check passes",
		m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusConflict, refusal{"RUN_REPORT_CONFLICT",
			"Dispatch has recorded no required check that failed at " + apitest.TaskWorkflowHead + "; a merger reports an incidental defect without returning work"})

	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	refuse("refuse a session that holds no launch of the merger",
		m.Submit(t, m.merger, m.binding, m.Worker(t, "session-return-outsider"), facts), http.StatusForbidden,
		refusal{"RUN_REPORT_FORBIDDEN", core.ReportSessionRefusalForTest})
	refuse("refuse a binding that is not the current launch's",
		m.Submit(t, m.merger, uuid.NewString(), m.mergerWorker, facts), http.StatusConflict,
		refusal{"RUN_REPORT_CONFLICT", "the run or launch is not current"})
	otherHead := facts
	otherHead.Commit = apitest.LifecycleNextHead
	refuse("refuse a return of another head",
		m.Submit(t, m.merger, m.binding, m.mergerWorker, otherHead), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names the assigned pull request's head " + apitest.TaskWorkflowHead})
	otherTask := facts
	otherTask.FailedTasks = []string{"review"}
	refuse("refuse a return of a task the merger does not merge",
		m.Submit(t, m.merger, m.binding, m.mergerWorker, otherTask), http.StatusBadRequest,
		refusal{"RUN_REPORT_INPUT", "a merger's return names no task other than the one it merges, " + apitest.TaskSlotIn(t, m.Workflow(t), "work").Key})
}

// R7a, R52: a merger launch retired without a report no longer holds the failure, so the failure
// starts its one fix, and a late return from that launch returns nothing more.
func TestARetiredMergerReleasesTheHeldCIFailure(t *testing.T) {
	t.Parallel()
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	apitest.WantStatus(t, "retire the merger's launch without a report",
		m.Call(t, http.MethodDelete, "/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
	m.returnHeldWork(t, nil, "startup")
	released := m.Workflow(t)
	if len(released.CIFailures) != 1 || released.CIFailures[0].Source != m.work || released.CIFailures[0].Check != "startup" ||
		apitest.TaskSlotIn(t, released, "work").Attempt != released.CIFailures[0].Fix {
		t.Fatalf("the retired merger's held failure started no fix: %+v", released.CIFailures)
	}
	late := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, apitest.WantStatus(t, "refuse the retired launch's late return", m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusConflict))
	if late.Code != "RUN_REPORT_CONFLICT" || late.Error != "the work this merger merges is no longer current and passing, so it has no unmerged work to return" {
		t.Fatalf("late return refusal %+v", late)
	}
	after := m.Workflow(t)
	if len(after.CIFailures) != 1 || after.CIFailures[0].Fix != released.CIFailures[0].Fix || len(after.Defects) != 0 ||
		slices.ContainsFunc(after.Attempts, func(a workflowstore.TaskAttempt) bool {
			return a.Previous == m.work && a.ID != released.CIFailures[0].Fix
		}) {
		t.Fatalf("the late return changed the one fix: %+v", after.CIFailures)
	}
}

func TestAnEndedRetrospectiveReleasesOnlyACurrentCIFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, end string
		passes    bool
	}{
		{name: "report with a standing failure", end: "report"},
		{name: "retire with a standing failure", end: "retire"},
		{name: "release with a standing failure", end: "release"},
		{name: "report after a passing rerun", end: "report", passes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			slots := generatedRoleSlots(m.Workflow(t), "work", "review")
			at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool {
				return slot.Role == "retro" && slot.Ready
			})
			if at < 0 {
				t.Fatalf("the reviewed work has no ready retrospective: %+v", slots)
			}
			retro := testserver.TakeGeneratedRolesTask(t, m.TaskSettlementFixture, slots[at])
			worker := m.Worker(t, "session-retrospective")
			binding := m.ConfirmAt(t, retro, worker, apitest.TaskWorkflowHead)
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			if slots := generatedRoleSlots(m.Workflow(t), "work", "review"); slices.ContainsFunc(slots, func(slot workflowstore.TaskSlot) bool {
				return slot.Role == "merger" && (slot.Attempt != "" || slot.Ready)
			}) {
				t.Fatalf("the merger can hold the work while the check fails: %+v", slots)
			}
			if tc.passes {
				m.publish("yes", "", "success")
				if !slices.ContainsFunc(m.Workflow(t).Checks, func(set workflowstore.TaskCheckSet) bool {
					return set.Current && set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead &&
						slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
							return check.ID == "startup" && check.State == "yes" && check.CI == "success" && check.Cursor > 0
						})
				}) {
					t.Fatal("the rerun did not replace the current failure before the retrospective ended")
				}
			}
			switch tc.end {
			case "report":
				m.ReportFor(t, retro, binding, worker, report.Facts{Summary: "Reviewed the workflow of the change."})
				if attempt := apitest.TaskAttemptIn(t, m.Workflow(t), retro); attempt.Report == nil || attempt.Decision != report.TaskPass {
					t.Fatalf("the retrospective did not record a pass: %+v", attempt)
				}
			case "retire":
				apitest.WantStatus(t, "retire the retrospective launch without a report",
					m.Call(t, http.MethodDelete, "/runs/"+retro+"/launches/1", m.Daemon, nil), http.StatusOK)
				if attempt := apitest.TaskAttemptIn(t, m.Workflow(t), retro); attempt.Report != nil || !attempt.Launches[0].Retired {
					t.Fatalf("the retrospective did not retire without a report: %+v", attempt)
				}
			case "release":
				closed := m.closeTask(t, retro)
				m.requireHeldFailure(t)
				apitest.WantStatus(t, "open the retrospective task with its launch's end proof", m.Call(t, http.MethodPost,
					"/tasks/"+url.PathEscape(closed.Task)+"/release/open", m.Daemon, report.TaskOpenInput{
						TeamRun: m.Team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: retro, Number: 1, BindingID: binding}},
					}), http.StatusOK)
			}
			if tc.passes {
				m.requireNoFix(t, "after the retrospective reported on a passing head")
				return
			}
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
			fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			m.publish("no", "fail", "failure")
			m.requireOneFixStarted(t)
			if current := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; current != fix {
				t.Fatalf("the repeated failure replaced the fix %s with %s", fix, current)
			}
		})
	}
}

func TestALateRetrospectiveHoldsThePendingCIReturn(t *testing.T) {
	t.Parallel()
	m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
	slots := generatedRoleSlots(m.Workflow(t), "work", "review")
	at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
	if at < 0 {
		t.Fatalf("the reviewed work has no ready retrospective: %+v", slots)
	}
	retro := testserver.TakeGeneratedRolesTask(t, m.TaskSettlementFixture, slots[at])
	m.publish("no", "fail", "failure")
	work := apitest.TaskAttemptIn(t, m.Workflow(t), m.work)
	slot, input := m.TaskWorkflowRig.ReadTaskRetry(t, "work", "", *work.Report, nil, "startup")
	worker := m.Worker(t, "session-retrospective")
	binding := m.ConfirmAt(t, retro, worker, apitest.TaskWorkflowHead)
	live := apitest.TaskAttemptIn(t, m.Workflow(t), retro)
	if launch := live.LatestLaunch(); launch == nil || launch.Session == "" || launch.Retired || live.Report != nil {
		t.Fatalf("the retrospective did not start on the failed work: %+v", live)
	}

	held := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read Return evidence during the retrospective",
		m.Call(t, http.MethodGet, "/workflow", m.Daemon, nil), http.StatusOK))
	if len(held.CIFailures) != 1 || held.CIFailures[0].Source != work.ID || held.CIFailures[0].Check != "startup" ||
		held.CIFailures[0].Fix != "" || held.CIFailures[0].Current != nil {
		t.Errorf("the live retrospective must keep the failed check recorded without offering it for Return: %+v", held.CIFailures)
	}
	path := "/tasks/" + url.PathEscape(slot) + "/take?return=true"
	refused := m.Call(t, http.MethodPost, path, m.Daemon, input)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if current := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; current != work.ID {
		t.Fatalf("the refused return replaced attempt %s with %s", work.ID, current)
	}
	if count := apitest.CountRows(t, m.Database, `select count(*) from workflow_task_take_requests
		where issue_key = $1 and request_id = $2 and attempt = $3 and readiness_revision = 0
		  and refusal is not null and event_id is null`,
		m.Issue.Key, input.RequestID, work.ID); count != 1 {
		t.Fatalf("the in-flight request %s has %d stored refusals, want one", input.RequestID, count)
	}

	m.ReportFor(t, retro, binding, worker, report.Facts{Summary: "Reviewed the workflow of the change."})
	_, fresh := m.TaskWorkflowRig.ReadTaskRetry(t, "work", "", *work.Report, nil, "startup")
	if !slices.Equal(fresh.Retry.CI, input.Retry.CI) || fresh.ReadinessRevision <= input.ReadinessRevision {
		t.Errorf("ending the retrospective must renew readiness for the same failure: before %+v at %d, after %+v at %d",
			input.Retry.CI, input.ReadinessRevision, fresh.Retry.CI, fresh.ReadinessRevision)
	}
	replay := m.Call(t, http.MethodPost, path, m.Daemon, input)
	if replay.Code != refused.Code || replay.Body.String() != refused.Body.String() {
		t.Fatalf("the original refusal replayed as HTTP %d %s, want HTTP %d %s", replay.Code, replay.Body, refused.Code, refused.Body)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "return with a fresh request after the retrospective",
		m.Call(t, http.MethodPost, path, m.Daemon, fresh), http.StatusOK))
	repeated := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "replay the fresh Return request",
		m.Call(t, http.MethodPost, path, m.Daemon, fresh), http.StatusOK))
	if repeated.Attempt != grant.Attempt {
		t.Fatalf("replaying the fresh request gave attempt %s, want %s", repeated.Attempt, grant.Attempt)
	}
	m.requireOneFixStarted(t)
	if current := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; current != grant.Attempt {
		t.Fatalf("the fresh request granted %s but the task holds %s", grant.Attempt, current)
	}
}

// TestAMergersTaskClosedAndOpenedReleasesTheHeldCIFailure publishes a failed required check while a
// generated merger's launch is live, so the merger holds the work it merges (R7a). The daemon then
// closes the merger's task, and no fix starts before the open. The daemon opens the task with the
// exact end proof of its launch. The open retires the launch, so the held failure starts its one
// fix, as at the launch's own retirement.
func TestAMergersTaskClosedAndOpenedReleasesTheHeldCIFailure(t *testing.T) {
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	closed := m.closeTask(t, m.merger)
	m.requireHeldFailure(t)
	m.openTask(t, closed)
	m.returnHeldWork(t, nil, "startup")
	m.requireOneFixStarted(t)
}

// TestAReleasedTasksFailedCheckMakesItReadyForItsFix publishes a failed required check at the head
// of passing work on the settlement pull request, and the daemon releases the work's task: it
// closes the task and opens it with the end proof of each launch, as at an ordinary stop of the
// issue. The released task keeps the pass as its result, and its team holds no attempt. The failed
// check still starts the work's one fix, which the release leaves to the next take: the task is
// ready, and the pass no longer stands. While the work owes that fix, its merger does not launch:
// two writers must not work on one branch. The team then takes the work's task, and the new
// attempt is the fix: it has the failed check and the findings of the released fix, the failure
// names it, and it is the round's member. When it passes at a new head where the check passes, the
// round ends.
//
// A generated or a converted merger holds the failure while its launch is live (R7a). The daemon
// releases the work's task and the merger's task in either order, or it releases the work's task
// alone and then ends the merger's launch. With no merger, the check fails after the release, or
// while the task is closed, or the team holds the fix that the failure started and the daemon
// releases the task with that fix. The control is work whose team holds its task: the failure
// starts the fix at once, and the fix's pass ends the round.
func TestAReleasedTasksFailedCheckMakesItReadyForItsFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ merger, order string }{
		{merger: "converted", order: "the work's task first"},
		{merger: "converted", order: "the merger's task first"},
		{merger: "converted", order: "the work's task alone, then the merger's launch ends"},
		{merger: "generated", order: "the work's task first"},
		{merger: "generated", order: "the merger's task first"},
		{merger: "generated", order: "the work's task alone, then the merger's launch ends"},
		{merger: "none", order: "a legacy result released before the failure"},
		{merger: "none", order: "released before the failure"},
		{merger: "none", order: "closed at the failure"},
		{merger: "none", order: "its fix held, then closed and opened"},
		{merger: "none", order: "held by its team"},
	} {
		t.Run(tc.merger+"/"+tc.order, func(t *testing.T) {
			t.Parallel()
			var m boundMergerFixture
			var mergerTask string
			switch tc.merger {
			case "converted":
				m, mergerTask = heldConvertedMerger(t, nil)
			case "generated":
				m = newBoundMergerFixture(t)
			default:
				m = reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			}
			if tc.merger != "none" {
				m.publish("no", "fail", "failure")
				m.requireHeldFailure(t)
			}
			switch tc.order {
			case "the work's task first":
				work := m.closeTask(t, m.work)
				merger := m.closeTask(t, m.merger)
				m.openTask(t, work)
				m.openTask(t, merger)
			case "the merger's task first":
				merger := m.closeTask(t, m.merger)
				work := m.closeTask(t, m.work)
				m.openTask(t, merger)
				m.openTask(t, work)
			case "the work's task alone, then the merger's launch ends":
				m.openTask(t, m.closeTask(t, m.work))
				m.requireNoFix(t, "while the merger's launch is live")
				apitest.WantStatus(t, "the daemon ends the merger's launch 1", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
			case "released before the failure":
				m.openTask(t, m.closeTask(t, m.work))
				m.publish("no", "fail", "failure")
			case "a legacy result released before the failure":
				apitest.SeedExec(t, m.Database, "restore the producer report recorded before GitHub IDs",
					`update workflow_run_reports set pull_repository_id = null, pull_request_id = null,
						pull_identity_checked = false, result_pull_request = result_pull_request - 'repository_id' - 'pull_id'
					where issue_key = $1 and run_id = $2`, m.Issue.Key, m.work)
				apitest.SeedExec(t, m.Database, "restore the producer launch recorded before GitHub IDs",
					`update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
					where issue_key = $1 and run_id = $2 and launch = 1`, m.Issue.Key, m.work)
				m.openTask(t, m.closeTask(t, m.work))
				w, err := workflowstore.ReadTaskWorkflow(t.Context(), m.Database.Pool, m.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				source := w.Attempt(m.work)
				result := w.TaskResultAttempt(w.Slot(source.TaskKey))
				if result == nil || result.ID != source.ID || source.Current || w.DeliveryPull(source) != nil {
					t.Fatalf("the released slot does not keep the legacy result without a delivery pull: %+v", result)
				}
				pull := w.ReportedPull(source)
				if pull == nil || pull.State != "open" || pull.Head != apitest.TaskWorkflowHead || pull.RepositoryID <= 0 || pull.PullID <= 0 {
					t.Fatalf("the legacy result's open head has no attributed pull observation: %+v", pull)
				}
				m.publish("no", "fail", "failure")
			case "closed at the failure":
				closed := m.closeTask(t, m.work)
				m.publish("no", "fail", "failure")
				m.requireNoFix(t, "while the work's task is closed")
				before := m.lastSeq(t)
				m.openTask(t, closed)
				if changed := m.taskChangedSince(t, before, "work"); changed != 1 {
					t.Fatalf("the open of the work's task appended %d task changed events for it, want one", changed)
				}
			case "its fix held, then closed and opened":
				m.publish("no", "fail", "failure")
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
				m.openTask(t, m.closeTask(t, apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt))
			case "held by its team":
				m.publish("no", "fail", "failure")
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
				m.requireFixPassEndsItsRound(t, apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt)
				return
			}
			released := m.requireReadyForOneFix(t)
			var merger, number string
			if tc.merger != "none" {
				merger, number = m.requireMergerWaits(t, mergerTask)
			}
			taken := m.Take(t, "work", m.Team)
			m.requireTakeHoldsTheFix(t, released, taken)
			m.requireFixPassEndsItsRound(t, taken)
			if tc.merger == "converted" {
				m.RequireLaunchReady(t, merger, true)
				apitest.WantStatus(t, "launch "+number+" of the converted merger after its producer's fix passed",
					m.launchMergerAt(t, merger, number, apitest.LifecycleNextHead), http.StatusOK)
			}
		})
	}
}

func (m boundMergerFixture) lastSeq(t *testing.T) int64 {
	t.Helper()
	var seq int64
	if err := m.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, m.Issue.Key).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func (m boundMergerFixture) taskChangedSince(t *testing.T, seq int64, task string) int {
	t.Helper()
	var changed int
	if err := m.Database.Pool.QueryRow(t.Context(), `select count(*) from events
		where issue_key = $1 and seq > $2 and type = $3 and payload->>'task' = $4`,
		m.Issue.Key, seq, report.TaskChangedEvent, task).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	return changed
}

func (m boundMergerFixture) requireNoFix(t *testing.T, when string) {
	t.Helper()
	w := m.Workflow(t)
	if len(w.CIFailures) != 0 || slices.ContainsFunc(w.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) {
		t.Fatalf("a fix of the work started %s: failures=%+v", when, w.CIFailures)
	}
}

func (m boundMergerFixture) requireReadyForOneFix(t *testing.T) workflowstore.TaskAttempt {
	t.Helper()
	w := m.Workflow(t)
	var fixes []workflowstore.TaskAttempt
	for _, a := range w.Attempts {
		if a.Previous == m.work {
			fixes = append(fixes, a)
		}
	}
	if len(fixes) != 1 || len(w.CIFailures) != 1 {
		t.Fatalf("the failed check of the released work started %d fixes and %d CI failures, want one each: fixes=%+v failures=%+v",
			len(fixes), len(w.CIFailures), fixes, w.CIFailures)
	}
	fix, failure := fixes[0], w.CIFailures[0]
	if fix.FixCheck != "startup" || fix.Current || failure.Source != m.work || failure.Fix != fix.ID ||
		failure.Check != "startup" || failure.Head != apitest.TaskWorkflowHead {
		t.Fatalf("the fix %+v and failure %+v are not the released fix of startup at %s from %s", fix, failure, apitest.TaskWorkflowHead, m.work)
	}
	if slot := apitest.TaskSlotIn(t, w, "work"); slot.Attempt != "" || slot.ClosedAt != nil || !slot.Ready {
		t.Fatalf("the released work's task is not ready for its fix: %+v", slot)
	}
	if apitest.TaskAttemptIn(t, w, m.work).PassStands {
		t.Fatalf("the released work's pass still stands after its required check failed")
	}
	return fix
}

func (m boundMergerFixture) requireMergerWaits(t *testing.T, convertedTask string) (string, string) {
	t.Helper()
	w := m.Workflow(t)
	key := apitest.TaskAttemptIn(t, w, m.merger).TaskKey
	at := slices.IndexFunc(w.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.Key == key })
	if at < 0 && convertedTask == "" {
		return "", ""
	}
	if at < 0 {
		t.Fatalf("no slot holds the converted merger's task %s", key)
	}
	slot := w.Tasks[at]
	attempt, number := slot.Attempt, "1"
	switch {
	case attempt == m.merger:
		number = "2"
	case attempt != "":
		t.Fatalf("the merger's task %s holds another attempt %s", key, attempt)
	case convertedTask == "":
		if slot.Ready {
			t.Fatalf("the generated merger's task %s is ready while the work owes its fix: %+v", key, slot)
		}
		return "", ""
	case !slot.Ready:
		t.Fatalf("the converted merger's released task %s is not ready: %+v", key, slot)
	default:
		attempt = m.Take(t, convertedTask, m.Team)
	}
	m.RequireLaunchReady(t, attempt, false)
	apitest.WantStatus(t, "launch "+number+" of the merger while the work owes its fix",
		m.launchMergerAt(t, attempt, number, apitest.TaskWorkflowHead), http.StatusConflict)
	return attempt, number
}

func (m boundMergerFixture) launchMergerAt(t *testing.T, attempt, number, head string) *httptest.ResponseRecorder {
	t.Helper()
	worker := m.Worker(t, "session-merger-"+number+"-"+head[:8])
	return m.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, m.Daemon, report.Binding{
		TeamRun: m.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
		Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: head,
		ReadinessRevision: m.LaunchRevision(t, attempt),
	})
}

func (m boundMergerFixture) requireTakeHoldsTheFix(t *testing.T, released workflowstore.TaskAttempt, taken string) {
	t.Helper()
	w := m.Workflow(t)
	fix := apitest.TaskAttemptIn(t, w, taken)
	if len(w.CIFailures) != 1 {
		t.Fatalf("the take of the released fix left CI failures %+v, want one", w.CIFailures)
	}
	failure := w.CIFailures[0]
	member := slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool {
		return round.ID == failure.Round && slices.Contains(round.Members, taken) && !slices.Contains(round.Released, taken) &&
			!slices.Contains(round.Members, released.ID)
	})
	if fix.FixCheck != released.FixCheck || len(fix.Findings) == 0 || !slices.Equal(fix.Findings, released.Findings) ||
		failure.Fix != taken || !member {
		t.Fatalf("the take %+v did not take over the released fix %+v: failure=%+v rounds=%+v", fix, released, failure, w.FailureRounds)
	}
}

func (m boundMergerFixture) requireFixPassEndsItsRound(t *testing.T, fix string) {
	t.Helper()
	head := apitest.LifecycleNextHead
	m.observeHead(t, head)
	implementer := m.Worker(t, "session-released-fix")
	binding := m.ConfirmAt(t, fix, implementer, head)
	m.ReportFor(t, fix, binding, implementer, report.Facts{Summary: "Repaired the startup banner", Commit: head, Body: "{}"})
	m.publishHead(head, "yes", "", "success")
	w := m.Workflow(t)
	if slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool {
		return slices.Contains(round.Members, fix) || slices.Contains(round.Failed, m.work)
	}) {
		t.Fatalf("the fix %s passed and its failure round is still open: %+v", fix, w.FailureRounds)
	}
}

func TestCustody81BoundMergerReturnsAConflictAtTheCurrentBaseOnce(t *testing.T) {
	t.Parallel()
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
		{name: "one complete replacement pull with same name and head", conflict: "CONFLICTING", observation: "replacement"},
		{name: "newer partial observation", conflict: "CONFLICTING", observation: "partial"},
		{name: "merger launched at carried head before original head returned", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "carried"},
		{name: "provider conflict belongs to another pull", readiness: report.GitHubReadinessUnknown, conflict: "CONFLICTING", observation: "provider replacement"},
		{name: "provider conflict lacks immutable IDs", readiness: report.GitHubReadinessUnknown, conflict: "CONFLICTING", observation: "unidentified provider"},
		{name: "renamed original was observed closed later", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "renamed"},
		{name: "renamed original disagrees on state at the same time", readiness: report.GitHubReadinessNo, conflict: "CONFLICTING", observation: "renamed tied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launchHead := apitest.TaskWorkflowHead
			if tc.observation == "carried" {
				launchHead = apitest.LifecycleNextHead
			}
			m := newBoundMergerFixtureAt(t, launchHead, currentBase)
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			var originalRepositoryID, originalPullID int64
			if err := m.Database.Pool.QueryRow(t.Context(), `
				select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from workflow_run_reports where issue_key = $1 and run_id = $2::uuid and state = 'accepted'`,
				m.Issue.Key, m.work).Scan(&originalRepositoryID, &originalPullID); err != nil ||
				originalRepositoryID != repositoryID || originalPullID != pullID {
				t.Fatalf("UNKNOWN: accepted producer receipt holds IDs %d/%d, want %d/%d: %v",
					originalRepositoryID, originalPullID, repositoryID, pullID, err)
			}
			windowRepositoryID, windowPullID := repositoryID, pullID
			latestPullID := pullID
			switch tc.observation {
			case "carried":
				m.observeHead(t, apitest.TaskWorkflowHead)
				m.publish("yes", "", "success")
			case "replacement":
				latestPullID++
				windowPullID = latestPullID
				apitest.SeedExec(t, m.Database, "replace the pull at the exact spelling and head", `
					update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, latestPullID)
			case "partial":
				latestPullID = 0
				apitest.SeedExec(t, m.Database, "a newer observation holds no pull ID", `
					update pull_request_heads set pull_request_id = null, event_at = clock_timestamp(), checked_at = clock_timestamp()
					where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			case "provider replacement":
				windowPullID++
			case "unidentified provider":
				windowRepositoryID, windowPullID = 0, 0
			case "renamed", "renamed tied":
				const renamed = "acme/widgets-renamed"
				apitest.SeedExec(t, m.Database, "observe the original pull closed under the new repository name", `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref,
						state, issue_key, event_at, checked_at, attribution_complete, pull_repository_id, pull_request_id)
					select $1, number, head_sha, head_ref, base_ref, 'closed', issue_key,
						case when $2 then event_at else clock_timestamp() end,
						case when $2 then checked_at else clock_timestamp() end,
						true, pull_repository_id, pull_request_id
					from pull_request_heads where repo = $3 and number = $4`,
					renamed, tc.observation == "renamed tied", apitest.SettlementRepo, apitest.SettlementPull)
				closed, err := workflowstore.ReadTaskPullHead(t.Context(), m.Database.Pool, renamed, apitest.SettlementPull)
				if err != nil || closed.State != "closed" || closed.RepositoryID != repositoryID || closed.PullRequestID != pullID {
					t.Fatalf("UNKNOWN: the observation under the new repository name did not record the original pull closed: %+v, %v",
						closed, err)
				}
			}
			latest, err := workflowstore.ReadTaskPullHead(t.Context(), m.Database.Pool, apitest.SettlementRepo, apitest.SettlementPull)
			if err != nil || latest.Repository != apitest.SettlementRepo || latest.RepositoryID != repositoryID ||
				latest.PullRequestID != latestPullID || latest.Head != apitest.TaskWorkflowHead || latest.State != "open" {
				t.Fatalf("UNKNOWN: latest open pull observation is %+v, want %s at %s with IDs %d/%d: %v",
					latest, apitest.SettlementRepo, apitest.TaskWorkflowHead, repositoryID, latestPullID, err)
			}
			apitest.SeedExec(t, m.Database, "watch the bound pull's repository", `
				insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, apitest.SettlementRepo)
			apitest.SeedExec(t, m.Database, "record the current target branch tip", `
				insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
				values ($1, 'main', $2, now()) on conflict (repo, base_ref) do update
				set sha = excluded.sha, observed_at = excluded.observed_at`, apitest.SettlementRepo, currentBase)
			observedBase, review := tc.observedBase, tc.review
			if observedBase == "" {
				observedBase = currentBase
			}
			if review == "" {
				review = "NONE"
			}
			apitest.SeedExec(t, m.Database, "record a conflict from the merge window", `
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main',
				    'base', $4::text, 'conflict', $5::text, 'review', $6::text, 'open_review_requests', 0,
				    'read_at', clock_timestamp(), 'repository_id', $7::bigint, 'pull_id', $8::bigint))
				on conflict (repo, number) do update set github_readiness = excluded.github_readiness`,
				apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, observedBase, tc.conflict, review, windowRepositoryID, windowPullID)

			if tc.observation == "invalidated" {
				apitest.SeedExec(t, m.Database, "invalidate the stored review without changing the head or base", `
                    update pull_request_window_facts set github_readiness = github_readiness - 'review',
                        github_readiness_invalidated_at = clock_timestamp()
                    where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}

			before := m.Workflow(t)
			mergerBefore := apitest.TaskAttemptIn(t, before, m.merger)
			if launch := mergerBefore.LatestLaunch(); launch == nil || launch.Placement == nil || launch.Placement.Revision != launchHead {
				t.Fatalf("UNKNOWN: merger launch %+v did not bind at %s", launch, launchHead)
			}
			var held *workflowstore.TaskPull
			for i := range before.PullRequests {
				pull := &before.PullRequests[i]
				if pull.Repository == apitest.SettlementRepo && pull.Number == apitest.SettlementPull {
					held = pull
				}
			}
			if tc.observation == "replacement" || tc.observation == "partial" {
				if held != nil {
					t.Fatalf("the workflow presented a pull without the bound identity: %+v", held)
				}
			} else if held == nil || held.Head != apitest.TaskWorkflowHead || held.Base != "main" || held.State != "open" || held.Protected ||
				held.GitHubReadiness == nil || held.GitHubReadiness.State != tc.readiness || held.GitHubReadiness.Head != apitest.TaskWorkflowHead {
				t.Fatalf("UNKNOWN: the open pull at the bound head must show readiness %s: %+v", tc.readiness, held)
			}
			if !slices.ContainsFunc(before.Checks, func(set workflowstore.TaskCheckSet) bool {
				return set.Current && set.Repository == apitest.SettlementRepo && set.Head == apitest.TaskWorkflowHead &&
					slices.ContainsFunc(set.Checks, func(check workflowstore.TaskCheck) bool {
						return check.ID == "startup" && check.State == "yes" && check.CI == "success" && check.Cursor > 0
					})
			}) || len(before.CIFailures) != 0 {
				t.Fatalf("UNKNOWN: conflict-only control requires the applicable check to pass: %+v", before.Checks)
			}
			facts := report.Facts{Summary: "The index collides with the target branch and the merger cannot resolve it.",
				Commit: apitest.TaskWorkflowHead, Verdict: "fail", FailedTasks: []string{"work"}}
			if tc.name == "current conflict" {
				apitest.WantStatus(t, "refuse a session that does not hold the launch",
					m.Submit(t, m.merger, m.binding, m.Worker(t, "session-conflict-return-outsider"), facts), http.StatusForbidden)
			}
			response := m.Submit(t, m.merger, m.binding, m.mergerWorker, facts)
			if !tc.returns {
				apitest.WantStatus(t, "refuse the return without a current conflict of the original pull", response, http.StatusConflict)
				after := m.Workflow(t)
				if apitest.TaskSlotIn(t, after, "work").Attempt != m.work || apitest.TaskAttemptIn(t, after, m.merger).Report != nil ||
					len(after.FailureRounds) != 0 || len(after.CIFailures) != 0 || len(after.Defects) != 0 {
					t.Fatalf("the refused conflict changed the workflow: %+v", after)
				}
				return
			}
			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the bound merger's conflict-only return", response, http.StatusOK))
			if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(m.Issue.Key, m.merger, 1, m.mergerWorker.Token) {
				t.Fatalf("expected the receipt of the bound merger's return: %+v", receipt)
			}
			m.requireLiveMergerHoldingWork(t, m.Workflow(t))
			m.recordMergerEnd(t, time.Now().UTC())
			m.returnHeldWork(t, []string{receipt.ID})
			replay := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay the accepted return",
				m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusOK))
			if replay.ID != receipt.ID {
				t.Fatalf("replay returned %s, want the first receipt %s", replay.ID, receipt.ID)
			}
			after := m.Workflow(t)
			var replacements []string
			for _, attempt := range after.Attempts {
				if attempt.Previous == m.work {
					replacements = append(replacements, attempt.ID)
				}
			}
			merger := apitest.TaskAttemptIn(t, after, m.merger)
			if len(replacements) != 1 || apitest.TaskSlotIn(t, after, "work").Attempt != replacements[0] ||
				len(after.CIFailures) != 0 || len(after.Defects) != 0 || merger.Report == nil ||
				merger.Report.ID != receipt.ID || merger.Decision != report.TaskFail {
				t.Fatalf("expected one return of %s from receipt %s, no CI failures and no next-change defect: %+v", m.work, receipt.ID, after)
			}
		})
	}
}

// v-merge: a merge has one retro, and the merge does not wait for it. After the merger returns the
// candidate for a failed required check and the fix passes review again, only a new merger starts,
// while the one retro keeps its attempt, running or reported. The retry merges the fix with the
// retro still unreported, and the delivery starts no second retro.
func TestARetryAfterAReturnedMergeStartsOnlyTheMerger(t *testing.T) {
	t.Parallel()
	for _, retroReports := range []bool{false, true} {
		name := "retro running"
		if retroReports {
			name = "retro reported"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newBoundMergerFixture(t)
			apitest.SeedExec(t, m.Database, "record the protected default branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			generated := generatedRoleSlots(m.Workflow(t), "work", "review")
			at := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" && slot.Ready })
			if at < 0 {
				t.Fatalf("the reviewed head started no retro beside its merger: %+v", generated)
			}
			retroID, retroKey := generated[at].ID, generated[at].Key
			retro := testserver.TakeGeneratedRolesTask(t, m.TaskSettlementFixture, generated[at])
			retroWorker := m.Worker(t, "session-return-retro")
			retroBinding := m.ConfirmAt(t, retro, retroWorker, apitest.TaskWorkflowHead)
			if retroReports {
				m.ReportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the workflow of the merge"})
			}
			requireOneRetro := func(label string, w workflowstore.TaskWorkflow) {
				t.Helper()
				slot := apitest.TaskSlotIn(t, w, retroID)
				if slot.Ready || slot.Attempt != retro {
					t.Fatalf("%s: the retro became ready again or lost its attempt %s: %+v", label, retro, slot)
				}
				if n := len(slices.DeleteFunc(slices.Clone(w.Attempts), func(a workflowstore.TaskAttempt) bool { return a.TaskKey != retroKey })); n != 1 {
					t.Fatalf("%s: %d retro attempts, want one", label, n)
				}
				if got := apitest.TaskAttemptIn(t, w, retro); (got.Report != nil) != retroReports || len(got.Launches) != 1 {
					t.Fatalf("%s: the retro's report or launch changed: %+v", label, got)
				}
			}

			m.publish("no", "fail", "failure")
			returned := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the merger's return",
				m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusOK))
			m.requireLiveMergerHoldingWork(t, m.Workflow(t))
			m.recordMergerEnd(t, time.Now().UTC())
			m.returnHeldWork(t, []string{returned.ID}, "startup")
			fix := m.requireOneReturn(t, returned.ID)
			requireOneRetro("after the merger's return", m.Workflow(t))

			m.observeHead(t, apitest.LifecycleNextHead)
			implementer := m.Worker(t, "session-return-fix")
			m.ReportFor(t, fix.ID, m.ConfirmAt(t, fix.ID, implementer, apitest.LifecycleNextHead), implementer,
				report.Facts{Summary: "Repaired the startup banner", Commit: apitest.LifecycleNextHead, Body: "{}"})
			m.publishHead(apitest.LifecycleNextHead, "yes", "", "success")
			review := m.Take(t, "review", m.Team)
			reviewer := m.Worker(t, "session-return-rereview")
			m.ReportFor(t, review, m.ConfirmAt(t, review, reviewer, apitest.LifecycleNextHead), reviewer,
				report.Facts{Summary: "Review pass", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})

			reviewed := m.Workflow(t)
			requireOneRetro("after the fix passed review", reviewed)
			var ready []workflowstore.TaskSlot
			for _, slot := range generatedRoleSlots(reviewed, "work", "review") {
				if slot.Ready {
					ready = append(ready, slot)
				}
			}
			if len(ready) != 1 || ready[0].Role != "merger" || ready[0].Attempt != m.merger {
				t.Fatalf("the reviewed fix made ready %+v, want only the returned merger's slot", ready)
			}
			retry := testserver.TakeGeneratedRolesTask(t, m.TaskSettlementFixture, ready[0])
			if row := apitest.TaskAttemptIn(t, m.Workflow(t), retry); retry == m.merger || !slices.Contains(row.Inputs, workflowstore.AttemptInput{Attempt: fix.ID}) {
				t.Fatalf("the merger retry did not start a new attempt on the fix %s: %+v", fix.ID, row)
			}
			m.ConfirmAt(t, retry, m.Worker(t, "session-return-merger-retry"), apitest.LifecycleNextHead)
			requireOneRetro("after the merger retry started", m.Workflow(t))

			apitest.WriteKnownMergeOnBase(t, m.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, m.Issue.Key, "main", strings.Repeat("d", 40))
			apitest.VerifyFixturePullRepository(t, m.Database, apitest.SettlementRepo, apitest.SettlementPull)
			delivered := m.Workflow(t)
			if !apitest.TaskAttemptIn(t, delivered, fix.ID).Delivered {
				t.Fatalf("the retry's protected merge did not deliver the fix: %+v", apitest.TaskAttemptIn(t, delivered, fix.ID))
			}
			requireOneRetro("after the protected merge", delivered)
			var mergers int
			for _, a := range delivered.Attempts {
				if a.Definition.Role == "merger" {
					mergers++
				}
			}
			if mergers != 2 {
				t.Fatalf("%d merger attempts, want the returned one and its one retry", mergers)
			}
		})
	}
}

// v-merge: the repository requires a GitHub review that a plan with implementation and an
// independent test lacks. The missing review holds the merge without returning the work. A new plan
// version adds a reviewer on the original pull request, and the merge of that pull request delivers
// the work while the work, the test and the launched merger keep their attempts.
func TestAMissingRepositoryReviewHoldsTheMergeForAnAddedReviewer(t *testing.T) {
	const currentBase = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	f := testserver.NewTaskSettlementFixture(t)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	apitest.SeedExec(t, f.Database, "record the protected branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, currentBase)
	apitest.SeedExec(t, f.Database, "attribute the pull to the issue", `
		update pull_request_heads set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

	const workBlock = ":::plan_task{#work}\nImplement the change.\n:::\n\n"
	const testBlock = ":::plan_task{#test}\nTest the change.\n:::\n"
	const reviewBlock = "\n:::plan_task{#review}\nReview the change.\n:::\n"
	plan := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", workBlock+testBlock)
	planID := uuid.NewString()
	workTask := map[string]any{"id": "work", "role": "implementer", "merges": true}
	testTask := map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}}
	selectPlan := func(version int, tasks ...map[string]any) {
		t.Helper()
		testserver.AwaitSettled(t, f.Database, plan.ID)
		selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the plan version",
			f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version, "tasks": tasks,
			}), http.StatusOK))
		if selected.ID != planID || selected.Version == nil || *selected.Version != version || len(selected.Tasks) != len(tasks) {
			t.Fatalf("plan version %d was not selected: %+v", version, selected)
		}
	}
	selectPlan(1, workTask, testTask)

	work := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "work"))
	implementer := f.Worker(t, "session-review-hold-implementer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "test"))
	tester := f.Worker(t, "session-review-hold-tester")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil)
	f.ReportFor(t, test, testBinding, tester,
		report.Facts{Summary: "Observed the expected behavior", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})

	apitest.SeedExec(t, f.Database, "watch the pull's repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, apitest.SettlementRepo)
	apitest.SeedExec(t, f.Database, "record the current target branch tip", `
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ($1, 'main', $2, now())`,
		apitest.SettlementRepo, currentBase)
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "record GitHub's missing required review", `
		insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
		values ($1, $2, $3, jsonb_build_object('head', $3::text, 'base_ref', 'main', 'base', $4::text,
		    'conflict', 'MERGEABLE', 'review', 'REVIEW_REQUIRED', 'open_review_requests', 0,
		    'read_at', clock_timestamp(), 'repository_id', $5::bigint, 'pull_id', $6::bigint))`,
		apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, currentBase, repositoryID, pullID)

	generated := generatedRoleSlots(f.Workflow(t), "work", "test")
	at := slices.IndexFunc(generated, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" && slot.Ready })
	if at < 0 {
		t.Fatalf("the tested work started no merger: %+v", generated)
	}
	mergerSlot := generated[at]
	merger := testserver.TakeGeneratedRolesTask(t, f, mergerSlot)
	mergerWorker := f.Worker(t, "session-review-hold-merger")
	mergerBinding := f.ConfirmAt(t, merger, mergerWorker, apitest.TaskWorkflowHead)
	held := f.Workflow(t).PullRequests
	if at := slices.IndexFunc(held, func(pull workflowstore.TaskPull) bool {
		return pull.Repository == apitest.SettlementRepo && pull.Number == apitest.SettlementPull && pull.GitHubReadiness != nil &&
			pull.GitHubReadiness.State == report.GitHubReadinessNo && pull.GitHubReadiness.Head == apitest.TaskWorkflowHead
	}); at < 0 {
		t.Fatalf("UNKNOWN: GitHub's missing review does not hold the pull at its head: %+v", held)
	}
	unchanged := func(label string) {
		t.Helper()
		w := f.Workflow(t)
		for task, attempt := range map[string]string{"work": work, "test": test} {
			slot := apitest.TaskSlotIn(t, w, task)
			if slot.Ready || slot.Attempt != attempt {
				t.Fatalf("%s: %s runs again or lost its attempt %s: %+v", label, task, attempt, slot)
			}
			if n := len(slices.DeleteFunc(slices.Clone(w.Attempts), func(a workflowstore.TaskAttempt) bool { return a.TaskKey != slot.Key })); n != 1 {
				t.Fatalf("%s: %d attempts of %s, want one", label, n, task)
			}
		}
		if !apitest.TaskAttemptIn(t, w, work).Current || len(w.FailureRounds) != 0 || len(w.CIFailures) != 0 || len(w.Defects) != 0 {
			t.Fatalf("%s: the work was returned: rounds %+v, CI failures %+v, defects %+v", label, w.FailureRounds, w.CIFailures, w.Defects)
		}
		slot := apitest.TaskSlotIn(t, w, mergerSlot.ID)
		row := apitest.TaskAttemptIn(t, w, merger)
		if slot.Ready || slot.Attempt != merger || row.Report != nil || len(row.Launches) != 1 || row.Launches[0].Retired {
			t.Fatalf("%s: the launched merger did not keep its one launch: slot %+v, attempt %+v", label, slot, row)
		}
	}

	refusal := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, apitest.WantStatus(t, "refuse returning the work for the missing review",
		f.Submit(t, merger, mergerBinding, mergerWorker, report.Facts{
			Summary: "GitHub requires an approving review that no task gives.", Commit: apitest.TaskWorkflowHead,
			Verdict: "fail", FailedTasks: []string{"work"},
		}), http.StatusConflict))
	if refusal.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(refusal.Error, "without returning work") {
		t.Fatalf("the missing review's return was refused for another reason: %+v", refusal)
	}
	unchanged("after the refused return")

	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md", workBlock+testBlock+reviewBlock)
	selectPlan(2, workTask, testTask, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	unchanged("after the plan added the reviewer")
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	reviewer := f.Worker(t, "session-review-hold-reviewer")
	reviewBinding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	apitest.SeedExec(t, f.Database, "record the reviewer's GitHub approval that meets the repository's review rule", `
		update pull_request_window_facts set github_readiness = github_readiness || jsonb_build_object(
		    'review', 'APPROVED', 'head_approvals', 1, 'all_approvals_current', true, 'read_at', clock_timestamp(),
		    'rules', jsonb_build_object('ref', 'main', 'required', '[]'::jsonb,
		        'checks', jsonb_build_object('read', true), 'reviews', jsonb_build_object('approvals', 1)))
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	approved := f.Workflow(t).PullRequests
	if at := slices.IndexFunc(approved, func(pull workflowstore.TaskPull) bool {
		return pull.Repository == apitest.SettlementRepo && pull.Number == apitest.SettlementPull && pull.GitHubReadiness != nil &&
			pull.GitHubReadiness.State == report.GitHubReadinessYes && pull.GitHubReadiness.Head == apitest.TaskWorkflowHead
	}); at < 0 {
		t.Fatalf("UNKNOWN: GitHub's approval does not meet the repository's review rule at the head: %+v", approved)
	}
	f.ReportFor(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Approved the change on GitHub", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), review); !got.PassStands {
		t.Fatalf("UNKNOWN: the added reviewer's pass does not stand: %+v", got)
	}
	reviewed := apitest.TaskAttemptIn(t, f.Workflow(t), review)
	if launch := reviewed.LatestLaunch(); launch == nil || launch.Placement == nil ||
		launch.Placement.PullRequest != apitest.SettlementPull || launch.Placement.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("the added reviewer did not review the original pull request at its head: %+v", launch)
	}
	unchanged("after the added reviewer passed")

	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("d", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if delivered := apitest.TaskAttemptIn(t, f.Workflow(t), work); !delivered.Delivered {
		t.Fatalf("the merge of the original pull request did not deliver the work: %+v", delivered)
	}
}

func TestAMergerRelaunchedAtAMovedHeadKeepsItsPullIdentity(t *testing.T) {
	t.Parallel()
	for name, launch := range map[string]int{"the next launch": 2, "the launch after one that Dispatch never got": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testAMergerRelaunchedAtAMovedHead(t, launch)
		})
	}
}

func testAMergerRelaunchedAtAMovedHead(t *testing.T, launch int) {
	t.Helper()
	m := newBoundMergerFixtureAt(t, apitest.LifecycleNextHead, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	checkMergerRelaunchedAtAMovedHead(t, m, launch)
}

func TestOutsideNamedMergerUsesItsSourceRepository(t *testing.T) {
	t.Parallel()
	t.Run("explicit issue repository", func(t *testing.T) {
		testOutsideNamedMergerRepository(t, true)
	})
	t.Run("omitted merger repository", func(t *testing.T) {
		testOutsideNamedMergerRepository(t, false)
	})
}

func testOutsideNamedMergerRepository(t *testing.T, explicitRepository bool) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	storetest.ActivateNamedMergeFixture(t, f.Database)
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const issueRepo = "acme/issue"
	merger := map[string]any{"id": "merge", "role": "merger", "merge_of": "work", "workspace": "worktree"}
	if explicitRepository {
		merger["repository"] = issueRepo
	}
	apitest.WantStatus(t, "select a default plan with a named merger",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "merge_mode": "explicit",
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer", "repository": repo},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
				merger,
			},
		}), http.StatusOK)
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-outside-named-source")
	repoID, pullID := apitest.TestPullIDs(repo, number)
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, head), implementer, report.Facts{
		Summary: "Work is ready.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
	})
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-outside-named-review")
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "pass")
	f.ServeRepositoryRead(issueRepo)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), issueRepo)
	attempt, binding, worker := requireOutsideNamedMergerRepository(t, f, "merge", "default/merge", issueRepo, repo, head, number)

	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	now := time.Now()
	const landed = apitest.MergeCommit
	final := apitest.WithTestPullIDs(pulldelivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
		BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: landed, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: repo,
	})
	if err := pulldelivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, final); err != nil {
		t.Fatal(err)
	}
	finalized := f.Workflow(t)
	if slot := apitest.TaskSlotIn(t, finalized, "merge"); slot.DeliveryReady == nil || !*slot.DeliveryReady ||
		!apitest.TaskAttemptIn(t, finalized, work).Delivered {
		t.Fatalf("the producer's protected merge is missing: slot %+v, pulls %+v", slot, finalized.PullRequests)
	}

	facts := report.Facts{Summary: "The source pull reached its protected branch.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID, MergeCommit: landed}}
	setOutsideNamedMergerCapability(t, f, attempt, repo, issueRepo)
	t.Log("a launch with the mismatched capability cannot report the protected merge")
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Report != nil {
		t.Fatalf("the mismatched capability recorded a live merge result: %+v", got.Report)
	}
	setOutsideNamedMergerCapability(t, f, attempt, issueRepo, repo)
	f.ReportFor(t, attempt, binding, worker, facts)
}

func requireOutsideNamedMergerRepository(t *testing.T, f testserver.TaskSettlementFixture, task, key, issueRepo, repo, head string, number int) (string, string, testserver.TourCaller) {
	t.Helper()
	team, run := testserver.ActiveTaskTeam(t, f.RouteTour)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		workflow := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the named merger as the executing daemon",
			f.Call(t, http.MethodGet, "/workflow", team.Daemon, nil), http.StatusOK))
		if workflow.Repository == nil || *workflow.Repository != issueRepo {
			t.Fatalf("workflow issue repository = %v, want %s", workflow.Repository, issueRepo)
		}
		return workflow
	}
	workflow := read()
	slot := apitest.TaskSlotIn(t, workflow, task)
	if slot.Key != key || !slot.Ready || slot.Attempt != "" {
		t.Fatalf("named merger slot = %+v, want %s ready and unheld", slot, key)
	}
	takePath := "/tasks/" + url.PathEscape(key) + "/take"
	take := func(repository string) *httptest.ResponseRecorder {
		t.Helper()
		body := apitest.OutsideTaskTakeBody(team.Issue.Key, run, slot.ReadinessRevision, repository, "merger")
		if len(slot.DependencyInputs) != 0 {
			body["dependency_inputs"] = slot.DependencyInputs
		}
		return f.Call(t, http.MethodPost, takePath, team.Daemon, body)
	}
	apitest.RequireRefused(t, take(issueRepo), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	if slot.TakeRepository != repo {
		t.Fatalf("the ready merger names Take repository %q, want %q", slot.TakeRepository, repo)
	}
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the named merger with the source repository",
		take(repo), http.StatusOK))
	if grant.Attempt == "" || grant.Task != key || grant.TeamRun != run {
		t.Fatalf("named merger grant = %+v, want an attempt for %s on team run %s", grant, key, run)
	}
	held := apitest.TaskSlotIn(t, read(), task)
	if held.Attempt != grant.Attempt || held.TakeRepository != repo || !held.LaunchReady {
		t.Fatalf("held merger = %+v, want attempt %s launchable on %s", held, grant.Attempt, repo)
	}
	worker := team.Worker(t, "session-outside-named-merger")
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	binding := uuid.NewString()
	bind := func(repository string) *httptest.ResponseRecorder {
		t.Helper()
		return f.Call(t, http.MethodPut, launchPath+apitest.DurableReportBind, team.Daemon, report.Binding{
			TeamRun: run, Session: worker.Token, BindingID: binding, AgentKey: worker.Token,
			ReadinessRevision: held.ReadinessRevision, Repository: repository,
		})
	}
	apitest.WantStatus(t, "refuse a launch requesting the issue repository", bind(issueRepo), http.StatusConflict)
	setOutsideNamedMergerCapability(t, f, grant.Attempt, repo, issueRepo)
	apitest.WantStatus(t, "refuse a matching launch request for a previously granted wrong repository", bind(issueRepo), http.StatusConflict)
	setOutsideNamedMergerCapability(t, f, grant.Attempt, issueRepo, repo)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the launch on the exact source pull",
		bind(repo), http.StatusOK))
	repoID, pullID := apitest.TestPullIDs(repo, number)
	place := confirmed.Placement
	if place == nil || place.Repository != repo || place.Revision != head ||
		place.PullRequest != number || place.RepositoryID != repoID || place.PullID != pullID {
		t.Fatalf("merger placement = %+v, want %s#%d at %s with IDs %d/%d", place, repo, number, head, repoID, pullID)
	}
	stored := apitest.TaskAttemptIn(t, read(), grant.Attempt)
	if len(stored.Launches) != 1 || stored.Launches[0].Placement == nil || *stored.Launches[0].Placement != *place {
		t.Fatalf("the accepted launch did not store its placement: %+v", stored.Launches)
	}
	eligible := func() *httptest.ResponseRecorder {
		t.Helper()
		request := f.RequestFor(t, http.MethodGet, launchPath+"?task="+url.QueryEscape(key), team.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", run)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return f.Serve(request)
	}
	apitest.WantStatus(t, "the launch with the source repository is eligible", eligible(), http.StatusOK)
	setOutsideNamedMergerCapability(t, f, grant.Attempt, repo, issueRepo)
	t.Log("the already bound launch with the issue repository cannot renew eligibility")
	apitest.RequireRefused(t, eligible(), http.StatusConflict, "RUN_REPORT_CONFLICT")
	setOutsideNamedMergerCapability(t, f, grant.Attempt, issueRepo, repo)
	apitest.WantStatus(t, "the launch with the source repository can retry its binding", bind(repo), http.StatusOK)
	return grant.Attempt, binding, worker
}

func setOutsideNamedMergerCapability(t *testing.T, f testserver.TaskSettlementFixture, attempt, prior, next string) {
	t.Helper()
	tag, err := f.Database.Pool.Exec(t.Context(), `update workflow_task_attempts
		set task = jsonb_set(task, '{execution_capability,repository}', to_jsonb($1::text))
		where issue_key = $2 and id = $3 and task->'execution_capability'->>'repository' = $4`,
		next, f.Issue.Key, attempt, prior)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the held attempt's repository from %s to %s: %v, %v", prior, next, tag, err)
	}
}

func TestANamedMergerRelaunchedAtAMovedHeadKeepsItsPullIdentity(t *testing.T) {
	for name, launch := range map[string]int{"the next launch": 2, "the launch after one that Dispatch never got": 3} {
		t.Run(name, func(t *testing.T) {
			m := takeUnconfirmedMergerForPlanAt(t, apitest.LifecycleNextHead, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true)
			m.ConfirmAt(t, m.merger, m.mergerWorker, apitest.LifecycleNextHead)
			initial := apitest.TaskAttemptIn(t, m.Workflow(t), m.merger)
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			if place := initial.LatestLaunch(); initial.TaskKey != "default/merge" || initial.Definition.ID != "merge" ||
				initial.Definition.MergeOf != "work" || initial.Definition.PullRequest != 0 ||
				len(initial.Launches) != 1 || place == nil || place.Placement == nil ||
				place.Placement.Repository != apitest.SettlementRepo || place.Placement.PullRequest != apitest.SettlementPull ||
				place.Placement.RepositoryID != repositoryID || place.Placement.PullID != pullID ||
				place.Placement.Revision != apitest.LifecycleNextHead {
				t.Fatalf("the named merger's first launch lost the source pull identity: %+v, launch %+v", initial, place)
			}
			checkMergerRelaunchedAtAMovedHead(t, m, launch)
		})
	}
}

func checkMergerRelaunchedAtAMovedHead(t *testing.T, m boundMergerFixture, launch int) {
	t.Helper()
	m.observeHead(t, apitest.TaskWorkflowHead)
	m.publish("yes", "", "success")
	apitest.WantStatus(t, "retire the merger's launch 1 at the old head", m.Call(t, http.MethodDelete,
		"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
	for sealed := 2; sealed < launch; sealed++ {
		apitest.WantStatus(t, "seal the launch that Dispatch never got", m.Call(t, http.MethodDelete,
			fmt.Sprintf("/runs/%s/launches/%d?downgrade=true", m.merger, sealed), m.Daemon, nil), http.StatusOK)
	}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	relaunch := func(storedPullID int64) *httptest.ResponseRecorder {
		t.Helper()
		apitest.SeedExec(t, m.Database, "store the pull ID of the named pull request", `
			update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
			apitest.SettlementRepo, apitest.SettlementPull, storedPullID)
		worker := m.Worker(t, "session-relaunched-merger")
		return m.Call(t, http.MethodPut, fmt.Sprintf("/runs/%s/launches/%d", m.merger, launch)+apitest.DurableReportBind, m.Daemon, report.Binding{
			TeamRun: m.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
			Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead,
			ReadinessRevision: m.LaunchRevision(t, m.merger),
		})
	}
	apitest.WantStatus(t, "relaunch on another pull request under the same name", relaunch(pullID+1), http.StatusConflict)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "relaunch on the delivery's own pull request", relaunch(pullID), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.RepositoryID != repositoryID || p.PullID != pullID || p.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("the merger's launch %d is placed at %+v, want IDs %d/%d at %s", launch, p, repositoryID, pullID, apitest.TaskWorkflowHead)
	}
}
