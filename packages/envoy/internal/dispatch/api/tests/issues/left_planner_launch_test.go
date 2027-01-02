//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAPlannerLaunchWithNoSessionThatThePlanLeavesIsFinishedOnceItsEndIsRecorded(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, end := range []struct {
		name     string
		record   func(rig testserver.TaskWorkflowRig, launch, team, binding string) *httptest.ResponseRecorder
		finished bool
	}{
		{name: "nothing recorded"},
		{name: "its end time", finished: true, record: func(rig testserver.TaskWorkflowRig, launch, team, binding string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPut, launch+"/execution", rig.Daemon, report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &ended})
		}},
		{name: "that it never started", finished: true, record: func(rig testserver.TaskWorkflowRig, launch, team, binding string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPut, launch+"/execution", rig.Daemon, report.LaunchExecution{TeamRun: team, BindingID: binding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: ended}})
		}},
		{name: "its retirement", finished: true, record: func(rig testserver.TaskWorkflowRig, launch, team, binding string) *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodDelete, launch, rig.Daemon, nil)
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			rig := newRunsRig(t, testserver.NewRouteTour(t))
			team, binding := uuid.NewString(), uuid.NewString()
			rig.SetPlan(t, map[string]any{"id": "planner", "role": "planner", "needs": []string{}, "merges": false}, apitest.GraphTask("work", "planner"))
			planner := rig.Take(t, "planner", team)
			launch := "/runs/" + planner + "/launches/1"
			apitest.WantStatus(t, "launch the planner with no session", rig.Call(t, http.MethodPut, launch+apitest.DurableReportBind, rig.Daemon,
				map[string]any{"team_run": team, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, planner)}), http.StatusOK)
			rig.SetPlan(t, apitest.GraphTask("work"))
			if end.record != nil {
				apitest.WantStatus(t, "record "+end.name, end.record(rig, launch, team, binding), http.StatusOK)
			}

			read := apitest.DecodeBody[struct {
				Runs []map[string]any `json:"runs"`
			}](t, apitest.WantStatus(t, "read the runs", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue.Key+"/runs", nil, "alice"), http.StatusOK))
			if len(read.Runs) != 1 || read.Runs[0]["id"] != planner {
				t.Fatalf("the runs are %v, want the planner's run %s alone", read.Runs, planner)
			}
			run := read.Runs[0]
			t.Logf("after %s: session %q, ended_at %v, result %q", end.name, run["session"], run["ended_at"], run["result"])
			if finished := run["ended_at"] != nil || run["result"] != ""; finished != end.finished {
				t.Errorf("after %s the run reads finished %t, want %t: %v", end.name, finished, end.finished, run)
			}
		})
	}
}
