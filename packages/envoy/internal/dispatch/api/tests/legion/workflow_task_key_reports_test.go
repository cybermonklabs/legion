//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func laterKeyForTaskConversation(t *testing.T, rig testserver.TaskWorkflowRig, session string) testserver.TourCaller {
	t.Helper()
	key := testserver.NewBrokerCaller(t)
	caller := testserver.TourCaller{Token: "later-key-" + uuid.NewString(), Broker: key}
	claims := apitest.LiveNamedToken(key.Jkt)
	claims.Session, claims.Projects = session, []string{core.LegionProjectOfForTest(rig.Issue.Key)}
	rig.BrokerSays(caller.Token, claims)
	return caller
}

func confirmTaskKeyReportLaunch(t *testing.T, rig testserver.TaskWorkflowRig, attempt, team, session string, launch int, worker testserver.TourCaller) (string, string) {
	t.Helper()
	path := fmt.Sprintf("/runs/%s/launches/%d", attempt, launch)
	binding := uuid.NewString()
	fixture := testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: attempt}
	apitest.WantStatus(t, "save the text of the task launch", rig.Call(t, http.MethodPut, path+apitest.DurableReportBind, rig.Daemon, report.Binding{
		Session: session, TeamRun: team, BindingID: binding, ReadinessRevision: rig.LaunchRevision(t, attempt),
		WorkerKey: &worker.Broker.Jkt,
		TaskText:  &report.TaskText{Text: "Build it.", PlanID: fixture.PlanID(t)},
	}), http.StatusOK)
	read := apitest.WantStatus(t, "the original key reads the task text", rig.AgentTask(t, session, worker), http.StatusOK)
	opened := apitest.DecodeBody[report.AgentTask](t, read)
	if opened.Attempt != attempt || opened.Launch != uint64(launch) || opened.BindingID != binding {
		t.Fatalf("worker read %+v, want attempt %s launch %d and binding %s", opened, attempt, launch, binding)
	}
	return binding, path
}

func TestASuccessorKeyCannotCorrectOrReplayAReturnedTaskReport(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"})
	team := uuid.NewString()
	original := rig.Worker(t, "session-task-a-and-b")
	a := rig.Take(t, "a", team)
	bindingA, _ := confirmTaskKeyReportLaunch(t, rig, a, team, original.Token, 1, original)
	initial := report.Submission{Launch: 1, BindingID: bindingA, Facts: report.Facts{Summary: "Task A complete", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	submit := func(caller testserver.TourCaller, input report.Submission, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(rig.ReportRequest(t, a, caller, input, requestKey))
	}
	first := apitest.WantStatus(t, "record A's original report", submit(original, initial, key), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, first)
	if accepted.ID == "" || accepted.Status != report.Accepted {
		t.Fatalf("A has no accepted report: %+v", accepted)
	}
	compactAttempt := strings.ReplaceAll(a, "-", "")
	if parsed, err := uuid.Parse(compactAttempt); err != nil || parsed.String() != a {
		t.Fatalf("the alternative attempt %q does not name %q (%v)", compactAttempt, a, err)
	}
	apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, compactAttempt, original, initial, key)),
		http.StatusUnprocessableEntity, "KEY_REUSED")
	later := laterKeyForTaskConversation(t, rig, original.Token)
	b := rig.Take(t, "b", team)
	bindingB, _ := confirmTaskKeyReportLaunch(t, rig, b, team, original.Token, 1, later)

	// The generic return route refuses native task receipts. Set the returned-receipt
	// precondition explicitly so the mounted correction exercises the caller check.
	returned, err := rig.Database.Pool.Exec(t.Context(), `update workflow_run_reports set state = 'returned', reason = 'the task needs a correction'
		where issue_key = $1 and run_id = $2 and id = $3 and launch = 1 and state = 'accepted'`, rig.Issue.Key, a, accepted.ID)
	if err != nil || returned.RowsAffected() != 1 {
		t.Fatalf("prepare A's returned receipt %s: %v (%d rows)", accepted.ID, err, returned.RowsAffected())
	}
	read := apitest.WantStatus(t, "B's worker can read A's historical receipt", rig.Call(t, http.MethodGet, "/runs/"+a+"/reports/"+accepted.ID, later, nil), http.StatusOK)
	if got := apitest.DecodeBody[report.Receipt](t, read); got.ID != accepted.ID || got.Status != report.Returned {
		t.Fatalf("historical read returned %+v, want returned receipt %s", got, accepted.ID)
	}

	t.Run("replay", func(t *testing.T) {
		apitest.RequireRefused(t, submit(later, initial, key), http.StatusForbidden, apicode.RunReportForbidden.Name())
		repeated := apitest.WantStatus(t, "A's key recovers A's original reply", submit(original, initial, key), http.StatusOK)
		if !apitest.Replayed(repeated) || repeated.Body.String() != first.Body.String() {
			t.Fatalf("A's replay returned %s, want original %s", repeated.Body, first.Body)
		}
	})
	t.Run("correction", func(t *testing.T) {
		corrected := initial
		corrected.AfterReceipt, corrected.Summary = accepted.ID, "Task A corrected"
		correctionKey := uuid.NewString()
		apitest.RequireRefused(t, submit(later, corrected, correctionKey), http.StatusForbidden, apicode.RunReportForbidden.Name())
		if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, correctionKey); got != 0 {
			t.Fatalf("the wrong key claimed %d request keys, want zero", got)
		}
		apitest.WantStatus(t, "A's original key can correct A", submit(original, corrected, correctionKey), http.StatusOK)
	})
	apitest.WantStatus(t, "B's key may submit B's own report", rig.Submit(t, b, bindingB, later,
		report.Facts{Summary: "Task B complete", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
}

func TestAnArchitectReplacementKeyCannotSubmitForItsOpenPredecessor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	apitest.WantStatus(t, "record the issue's current architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
		map[string]any{"holders": []map[string]string{{"role": "architect", "session": rig.Bound.Token}}}), http.StatusOK)
	binding, path := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	later := laterKeyForTaskConversation(t, rig.TaskWorkflowRig, rig.Bound.Token)
	input := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Work before restart", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, rig.Attempt, later, input, key)), http.StatusForbidden, apicode.RunReportForbidden.Name())
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 {
		t.Fatalf("the restarted architect claimed %d keys for the original launch, want zero", got)
	}
	apitest.WantStatus(t, "retire the original launch", rig.Call(t, http.MethodDelete, path, rig.Daemon, nil), http.StatusOK)
	next, _ := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 2, later)
	input.Launch, input.BindingID, input.Summary = 2, next, "Work after restart"
	apitest.WantStatus(t, "the restarted architect submits for the next launch", rig.Serve(rig.ReportRequest(t, rig.Attempt, later, input, key)), http.StatusOK)
}

func TestWrongReportBindingCannotClaimTheWorkersSavedKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	binding, _ := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	input := report.Submission{Launch: 1, BindingID: uuid.NewString(), Facts: report.Facts{Summary: "Completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key)), http.StatusForbidden, apicode.RunReportForbidden.Name())
	if count := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); count != 0 {
		t.Fatalf("the wrong binding claimed %d request keys, want zero", count)
	}
	input.BindingID = binding
	apitest.WantStatus(t, "the original worker writes with its exact binding and the original key", rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key)), http.StatusOK)
}
