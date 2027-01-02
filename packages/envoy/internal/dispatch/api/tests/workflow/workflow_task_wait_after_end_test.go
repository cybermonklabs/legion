//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAWaitSavedBeforeItsAgentsProcessEndedIsTakenWhileItsLaunchStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, rig testserver.TaskWorkflowRig, launch string, execution report.LaunchExecution)
		want int
	}{
		{name: "the process runs", end: func(*testing.T, testserver.TaskWorkflowRig, string, report.LaunchExecution) {}, want: http.StatusOK},
		{name: "the process ended", end: func(t *testing.T, rig testserver.TaskWorkflowRig, launch string, execution report.LaunchExecution) {
			t.Helper()
			execution.EndedAt = new(time.Now().UTC())
			apitest.WantStatus(t, "record the end of the process", rig.Call(t, http.MethodPut, launch+"/execution", rig.Daemon, execution), http.StatusOK)
		}, want: http.StatusOK},
		{name: "the scope of the launch ended", end: func(t *testing.T, rig testserver.TaskWorkflowRig, launch string, execution report.LaunchExecution) {
			t.Helper()
			execution.ScopeEnd = &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Generation: 1, At: time.Now().UTC()}
			apitest.WantStatus(t, "record the end of the scope", rig.Call(t, http.MethodPut, launch+"/execution", rig.Daemon, execution), http.StatusOK)
		}, want: http.StatusConflict},
		{name: "the launch is retired", end: func(t *testing.T, rig testserver.TaskWorkflowRig, launch string, _ report.LaunchExecution) {
			t.Helper()
			apitest.WantStatus(t, "retire the launch", rig.Call(t, http.MethodDelete, launch, rig.Daemon, nil), http.StatusOK)
		}, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team, binding := uuid.NewString(), uuid.NewString()
			grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the task", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon,
				apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))), http.StatusOK))
			worker := rig.Worker(t, "session-worker-of-a-saved-wait")
			launch := fmt.Sprintf("/runs/%s/launches/1", grant.Attempt)
			apitest.WantStatus(t, "confirm the task launch", rig.Call(t, http.MethodPut, launch, rig.Daemon, report.Binding{
				Session: worker.Token, TeamRun: team, BindingID: binding, ReadinessRevision: rig.LaunchRevision(t, grant.Attempt), WorkerKey: &worker.Broker.Jkt,
			}), http.StatusOK)
			tc.end(t, rig, launch, report.LaunchExecution{TeamRun: team, BindingID: binding})

			id := uuid.Must(uuid.NewV7()).String()
			request := rig.RequestFor(t, http.MethodPut, "/workflow/waits/"+id, worker, map[string]any{"task_wait": report.TaskWaitDeclaration{
				TaskWaitProof: report.TaskWaitProof{Task: grant.Task, Attempt: grant.Attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding},
				WaitingOn:     "the checks of the pull request",
				WakeAt:        time.Now().Add(time.Hour),
			}})
			request.Header.Set(contracts.IdempotencyKeyHeader, id)
			got := rig.Serve(request)
			if tc.want == http.StatusConflict {
				apitest.RequireRefused(t, got, http.StatusConflict, "RUN_REPORT_CONFLICT")
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_waits where issue_key = $1`, issue.Key); count != 0 {
					t.Fatalf("the refused wait left %d rows, want none", count)
				}
				return
			}
			declared := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare the saved wait", got, tc.want))
			if !declared.Current || declared.TaskWait == nil || declared.TaskWait.EndedAt != nil {
				t.Fatalf("the wait reads %+v (task wait %+v), want it current", declared, declared.TaskWait)
			}
		})
	}
}
