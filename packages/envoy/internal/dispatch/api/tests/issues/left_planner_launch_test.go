//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestALaunchWithASessionThatThePlanLeavesIsFinishedOnceItIsRetired(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	rig := newRunsRig(t, testserver.NewRouteTour(t))
	team, binding := uuid.NewString(), uuid.NewString()
	planner := map[string]any{"id": "planner", "role": "planner", "needs": []string{}, "merges": false}
	runs := func() []map[string]any {
		t.Helper()
		return apitest.DecodeBody[struct {
			Runs []map[string]any `json:"runs"`
		}](t, apitest.WantStatus(t, "read the runs", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+rig.Issue.Key+"/runs", nil, "alice"), http.StatusOK)).Runs
	}
	rig.SetPlan(t, planner, apitest.GraphTask("work", "planner"))
	attempt := rig.Take(t, "planner", team)
	launch := "/runs/" + attempt + "/launches/1"
	worker := rig.Worker(t, "session-planner-that-never-ran")
	apitest.WantStatus(t, "launch the planner with a session", rig.Call(t, http.MethodPut, launch+apitest.DurableReportBind, rig.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, attempt)}), http.StatusOK)
	rig.SetPlan(t, apitest.GraphTask("work"))
	t.Logf("once the plan left it: %v", runs())

	refused := rig.Call(t, http.MethodPut, launch+"/execution", rig.Daemon, report.LaunchExecution{TeamRun: team, BindingID: binding,
		ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeNotStarted, At: ended}})
	t.Logf("an end that says it never started: %d %s", refused.Code, refused.Body)
	if refused.Code == http.StatusOK {
		t.Errorf("a launch with a session took an end that says it never started")
	}

	retired := apitest.WantStatus(t, "retire the launch", rig.Call(t, http.MethodDelete, launch, rig.Daemon, nil), http.StatusOK)
	t.Logf("the retirement: %d %s", retired.Code, retired.Body)
	if answer := apitest.DecodeBody[report.Retirement](t, retired); answer.Receipt != nil {
		t.Errorf("the retirement gave the receipt %+v, want none", answer.Receipt)
	}
	held := ""
	for _, a := range apitest.DecodeBody[struct {
		Attempts []map[string]any `json:"attempts"`
	}](t, apitest.WantStatus(t, "read the workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).Attempts {
		if a["id"] == attempt {
			held = fmt.Sprint(a["launches"])
		}
	}
	t.Logf("the workflow's launches of the attempt: %s", held)
	if !strings.Contains(held, "retired:true") {
		t.Errorf("the workflow does not show the launch as retired: %s", held)
	}
	read := runs()
	if len(read) != 1 || read[0]["id"] != attempt {
		t.Fatalf("the runs are %v, want the planner's run alone", read)
	}
	t.Logf("once retired: %v", read[0])
	if read[0]["ended_at"] == nil && read[0]["result"] == "" {
		t.Errorf("the retired launch's run reads as not finished: %v", read[0])
	}
	again := rig.Call(t, http.MethodDelete, launch, rig.Daemon, nil)
	t.Logf("the same retirement again: %d %s", again.Code, again.Body)

	rig.SetPlan(t, planner, apitest.GraphTask("work", "planner"))
	for _, task := range rig.Snapshot(t).Tasks {
		t.Logf("the plan holds the task again: %+v", task)
	}
	next := uuid.NewString()
	second := rig.Take(t, "planner", next)
	if second == attempt {
		t.Errorf("the task that came back gave the old attempt %s", attempt)
	}
	apitest.WantStatus(t, "launch the planner that came back", rig.Call(t, http.MethodPut, "/runs/"+second+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		map[string]any{"team_run": next, "session": rig.Worker(t, "session-second-planner").Token, "binding_id": uuid.NewString(), "readiness_revision": rig.LaunchRevision(t, second)}), http.StatusOK)
	for _, run := range runs() {
		t.Logf("after the second launch: %v", run)
	}
}
