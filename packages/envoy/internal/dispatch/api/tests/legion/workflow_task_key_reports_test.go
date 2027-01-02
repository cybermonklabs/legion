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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func otherProjectForTaskWorker(t *testing.T, rig testserver.TaskWorkflowRig, worker testserver.TourCaller) (testserver.TourCaller, string) {
	t.Helper()
	project := core.LegionProjectOfForTest(rig.RouteTour.Issue(t).Key)
	return taskWorkerForProject(t, rig, worker, project), project
}

func taskWorkerForProject(t *testing.T, rig testserver.TaskWorkflowRig, worker testserver.TourCaller, project string) testserver.TourCaller {
	t.Helper()
	claims, found := rig.BrokerAnswer(worker.Token)
	if !found || project == core.LegionProjectOfForTest(rig.Issue.Key) {
		t.Fatalf("the worker's claims were found = %t and the other project is %s, want known claims and a second project", found, project)
	}
	caller := testserver.TourCaller{Token: "other-project-" + uuid.NewString(), Broker: worker.Broker}
	claims.Projects = []string{project}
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
	t.Run("read", func(t *testing.T) {
		elsewhere, _ := otherProjectForTaskWorker(t, rig, original)
		for _, address := range []string{"/reports/" + accepted.ID, "/report"} {
			for _, reader := range []struct {
				name string
				as   testserver.TourCaller
			}{{"the original worker", original}, {"the executing daemon", rig.Daemon}} {
				read := apitest.WantStatus(t, reader.name+" reads A's receipt at "+address, rig.Call(t, http.MethodGet, "/runs/"+a+address, reader.as, nil), http.StatusOK)
				if got := apitest.DecodeBody[report.Receipt](t, read); got.ID != accepted.ID || got.Status != report.Returned {
					t.Errorf("%s read %+v at %s, want returned receipt %s", reader.name, got, address, accepted.ID)
				}
			}
			for _, reader := range []struct {
				name string
				as   testserver.TourCaller
			}{{"B's key", later}, {"A's key for another project", elsewhere}} {
				if read := rig.Call(t, http.MethodGet, "/runs/"+a+address, reader.as, nil); read.Code != http.StatusForbidden {
					t.Errorf("%s read A's receipt at %s: %d %s, want 403", reader.name, address, read.Code, read.Body)
				} else {
					apitest.RequireRefused(t, read, http.StatusForbidden, apicode.RunReportForbidden.Name())
				}
			}
		}
	})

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
	apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, rig.Attempt, later, input, key)), http.StatusForbidden, apicode.RunReportForbidden.Name())
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.Issue.Key, rig.Attempt); got != 0 {
		t.Fatalf("the replacement key stored %d reports for the retired launch, want none", got)
	}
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

func TestAnUnboundLaunchStillServesItsWorkersLaterKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	binding := rig.Confirm(t, rig.Attempt, rig.Team, rig.Bound)
	later := laterKeyForTaskConversation(t, rig.TaskWorkflowRig, rig.Bound.Token)
	apitest.WantStatus(t, "the worker of a launch without a key reads its launch",
		rig.Call(t, http.MethodGet, "/runs/"+rig.Attempt+"/launches/1?task=work", later, nil), http.StatusOK)
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the worker of a launch without a key reports", rig.Submit(t, rig.Attempt, binding, later,
		report.Facts{Summary: "Completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	read := apitest.WantStatus(t, "the worker of a launch without a key reads its receipt",
		rig.Call(t, http.MethodGet, "/runs/"+rig.Attempt+"/reports/"+accepted.ID, later, nil), http.StatusOK)
	if got := apitest.DecodeBody[report.Receipt](t, read); got.ID != accepted.ID || got.Status != report.Accepted {
		t.Fatalf("the read returned %+v, want accepted receipt %s", got, accepted.ID)
	}
}

func TestAWorkersCredentialForAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	binding, _ := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	var team string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(task->>'team_issue', '') from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		rig.Issue.Key, rig.Attempt).Scan(&team); err != nil || team != "" {
		t.Fatalf("the native attempt names team issue %q (%v), want none", team, err)
	}
	elsewhere, _ := otherProjectForTaskWorker(t, rig.TaskWorkflowRig, rig.Bound)
	input := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	refused := rig.Serve(rig.ReportRequest(t, rig.Attempt, elsewhere, input, key))
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
		t.Errorf("the other project's credential claimed %d request keys and was answered key %q, want none", got, refused.Header().Get(contracts.IdempotencyKeyHeader))
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, rig.Issue.Key); got != 0 {
		t.Errorf("the other project's credential stored %d reports, want none", got)
	}
	apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.RunReportForbidden.Name())
	apitest.RequireRefused(t, rig.AgentTask(t, rig.Bound.Token, elsewhere), http.StatusForbidden, apicode.RunReportForbidden.Name())
	apitest.WantStatus(t, "the same report under the executing project", rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key)), http.StatusOK)
}

func TestOnlyTheBoundWorkerLearnsOfItsLaunch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	binding, path := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	rig.Binding = binding
	elsewhere, _ := otherProjectForTaskWorker(t, rig.TaskWorkflowRig, rig.Bound)
	others := []struct {
		name string
		as   testserver.TourCaller
	}{{"a later key", laterKeyForTaskConversation(t, rig.TaskWorkflowRig, rig.Bound.Token)}, {"the key for another project", elsewhere}}
	refuseOthers := func(when string) {
		t.Helper()
		for _, other := range others {
			asDaemon := rig.RequestFor(t, http.MethodGet, path+"?task=work", other.as, nil)
			asDaemon.Header.Set("X-Dispatch-Task-Session", rig.Bound.Token)
			asDaemon.Header.Set("X-Dispatch-Task-Team", rig.Team)
			asDaemon.Header.Set("X-Dispatch-Task-Binding", rig.Binding)
			for _, read := range []struct {
				name   string
				answer *httptest.ResponseRecorder
			}{
				{"the launch", rig.Call(t, http.MethodGet, path+"?task=work", other.as, nil)},
				{"the launch as its daemon", rig.Serve(asDaemon)},
				{"the task", rig.AgentTask(t, rig.Bound.Token, other.as)},
			} {
				if read.answer.Code != http.StatusForbidden || strings.Contains(read.answer.Body.String(), rig.Attempt) {
					t.Errorf("%s: %s read %s: %d %s, want 403 without the attempt", when, other.name, read.name, read.answer.Code, read.answer.Body)
				}
			}
		}
	}

	refuseOthers("while the launch is open")
	apitest.WantStatus(t, "the bound worker reads its launch", rig.Call(t, http.MethodGet, path+"?task=work", rig.Bound, nil), http.StatusOK)
	if state := rig.Eligibility(t); !state.Eligible {
		t.Fatal("the executing daemon finds the launch not eligible")
	}

	apitest.WantStatus(t, "end the launch", rig.Call(t, http.MethodDelete, path+"?cancel=true", rig.Daemon, nil), http.StatusOK)
	refuseOthers("after the launch ended")
	apitest.RequireRefused(t, rig.Call(t, http.MethodGet, path+"?task=work", rig.Bound, nil), http.StatusConflict, apicode.RunReportConflict.Name())
	taken := rig.AgentTask(t, rig.Bound.Token, rig.Bound)
	if taken.Code != http.StatusConflict || apitest.ResponseCode(t, taken) != apicode.TaskLaunchTaken.Name() || !strings.Contains(taken.Body.String(), rig.Attempt) {
		t.Fatalf("the bound worker was told %d %s of its ended launch, want its attempt and %s", taken.Code, taken.Body, apicode.TaskLaunchTaken.Name())
	}
}

func TestAWorkersTaskReadPassesOverALaunchOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	second := rig.RouteTour.Issue(t)
	testserver.SeedAgentTask(t, rig.RouteTour, second, rig.Bound.Token)
	elsewhere := taskWorkerForProject(t, rig.TaskWorkflowRig, rig.Bound, core.LegionProjectOfForTest(second.Key))
	for _, read := range []struct {
		name, issue string
		as          testserver.TourCaller
	}{{"the first project", rig.Issue.Key, rig.Bound}, {"the second project", second.Key, elsewhere}} {
		got := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, "read the task of "+read.name, rig.AgentTask(t, rig.Bound.Token, read.as), http.StatusOK))
		if got.Issue != read.issue {
			t.Errorf("the credential for %s read the task of %s, want %s", read.name, got.Issue, read.issue)
		}
	}
}

func TestAReservedLaunchHasNoWorkerUntilItsKeyIsConfirmed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	path := "/runs/" + rig.Attempt + "/launches/1"
	confirm := func(session string, key *string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, path+apitest.DurableReportBind, rig.Daemon, report.Binding{Session: session, TeamRun: rig.Team, BindingID: rig.Binding,
			ReadinessRevision: rig.LaunchRevision(t, rig.Attempt), WorkerKey: key, TaskText: &report.TaskText{Text: "Build it.", PlanID: rig.PlanID(t)}})
	}
	apitest.WantStatus(t, "reserve the launch", confirm("", nil), http.StatusOK)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches
		where issue_key = $1 and session = '' and durable_reports and worker_key_thumbprint is null`, rig.Issue.Key); got != 1 {
		t.Fatalf("premise: %d launches are reserved without a session and a key, want 1", got)
	}
	input := report.Submission{Launch: 1, BindingID: rig.Binding, Facts: report.Facts{Summary: "Completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	refuseWorker := func(who string, as testserver.TourCaller) {
		t.Helper()
		if read := rig.Call(t, http.MethodGet, path+"?task=work", as, nil); read.Code != http.StatusForbidden {
			t.Errorf("%s read the launch: %d %s, want 403", who, read.Code, read.Body)
		}
		if sent := rig.Serve(rig.ReportRequest(t, rig.Attempt, as, input, key)); sent.Code != http.StatusForbidden {
			t.Errorf("%s reported: %d %s, want 403", who, sent.Code, sent.Body)
		}
		if got := apitest.CountRows(t, rig.Database, `select (select count(*) from request_keys where idempotency_key = $1) +
			(select count(*) from workflow_run_reports where issue_key = $2)`, key, rig.Issue.Key); got != 0 {
			t.Errorf("%s left %d request keys and reports, want none", who, got)
		}
	}

	refuseWorker("the worker of a launch that is only reserved", rig.Bound)
	apitest.RequireRefused(t, rig.AgentTask(t, rig.Bound.Token, rig.Bound), http.StatusNotFound, apicode.NoTaskReady.Name())

	apitest.WantStatus(t, "confirm the worker and its key", confirm(rig.Bound.Token, &rig.Bound.Broker.Jkt), http.StatusOK)
	later := laterKeyForTaskConversation(t, rig.TaskWorkflowRig, rig.Bound.Token)
	refuseWorker("a later key", later)
	apitest.RequireRefused(t, rig.AgentTask(t, rig.Bound.Token, later), http.StatusForbidden, apicode.RunReportForbidden.Name())
	apitest.WantStatus(t, "the confirmed worker reads its launch", rig.Call(t, http.MethodGet, path+"?task=work", rig.Bound, nil), http.StatusOK)
	apitest.WantStatus(t, "the confirmed worker reads its task", rig.AgentTask(t, rig.Bound.Token, rig.Bound), http.StatusOK)
	apitest.WantStatus(t, "the confirmed worker reports", rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key)), http.StatusOK)
}

func TestAWorkersReportIsHeldToTheExecutingProjectAtItsCommit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskTextRig(t)
	binding, _ := confirmTaskKeyReportLaunch(t, rig.TaskWorkflowRig, rig.Attempt, rig.Team, rig.Bound.Token, 1, rig.Bound)
	_, project := otherProjectForTaskWorker(t, rig.TaskWorkflowRig, rig.Bound)
	held, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), held, store.IssueOwner(rig.Issue.Key)); err != nil {
		t.Fatal(err)
	}
	input := report.Submission{Launch: 1, BindingID: binding,
		Facts: report.Facts{Summary: "Completed", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	key := uuid.NewString()
	request := rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key)
	var originalProject string
	if err := held.QueryRow(t.Context(), `select team_project from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		rig.Issue.Key, rig.Attempt).Scan(&originalProject); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(request) }()
	storetest.WaitForLockWaiters(t, held, 1)
	moved, err := held.Exec(t.Context(), `update workflow_task_attempts set team_project = $3 where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, rig.Attempt, project)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("give the attempt to another project: %v (%d rows)", err, moved.RowsAffected())
	}
	if err := held.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the report after the attempt moved", answered)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, rig.Issue.Key); got != 0 {
		t.Errorf("the worker of the former project stored %d reports, want none", got)
	}
	apitest.RequireRefused(t, answer, http.StatusForbidden, apicode.RunReportForbidden.Name())
	apitest.SeedExec(t, rig.Database, "return the same attempt to its executing project", `update workflow_task_attempts
		set team_project = $3 where issue_key = $1 and id = $2::uuid`, rig.Issue.Key, rig.Attempt, originalProject)
	retry := rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, input, key))
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the restored authority retries the same report", retry, http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted || receipt.Run != rig.Attempt || receipt.Launch != input.Launch {
		t.Fatalf("the restored worker's receipt = %+v, want an accepted report for attempt %s launch %d", receipt, rig.Attempt, input.Launch)
	}
}
