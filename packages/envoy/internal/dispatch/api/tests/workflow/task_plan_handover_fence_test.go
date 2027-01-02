//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

// After another team takes the released plan task of an issue, the issue's own project daemon cannot
// select a plan with the plan attempt that the former team held: Dispatch answers 409.
func TestFormerSourceDaemonCannotSelectPlanAfterHandover(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/source"
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), repo)
	work := map[string]any{"id": "work", "role": "implementer"}
	source.SetPlan(t, work)
	formerTeam := testserver.ActivateTaskTeam(t, source)
	readWorkflow := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
			source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	former := readWorkflow().PlanCustody
	if former == nil || former.Attempt == "" {
		t.Fatalf("source team has no plan attempt: %+v", former)
	}

	closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the source team's plan grant",
		source.Call(t, http.MethodPost, "/tasks/@plan/release/close", source.Daemon,
			report.TaskCloseInput{TeamRun: formerTeam, Attempt: former.Attempt}), http.StatusOK))
	apitest.WantStatus(t, "open the source team's plan grant", source.Call(t, http.MethodPost, "/tasks/@plan/release/open", source.Daemon,
		report.TaskOpenInput{TeamRun: formerTeam, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{}}), http.StatusOK)
	opened := readWorkflow().PlanCustody
	if opened == nil || !opened.Ready {
		t.Fatalf("released plan task is unavailable: %+v", opened)
	}

	incoming, incomingTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the incoming team takes the released plan task",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", incoming.Daemon, apitest.OutsideTaskTakeBody(
			incoming.Issue.Key, incomingTeam, opened.ReadinessRevision, repo, "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.Attempt == former.Attempt || grant.TeamRun != incomingTeam {
		t.Fatalf("handover did not grant the incoming team a new plan attempt: %+v", grant)
	}

	response := source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon, map[string]any{
		"source": "default", "generation": 2, "plan_attempt": former.Attempt, "architect_session": "session-architect",
		"tasks": []map[string]any{work, apitest.GraphTester("check", "work")},
	})
	if response.Code != http.StatusConflict {
		t.Fatalf("former source daemon plan write returned HTTP %d, want HTTP %d\n%s", response.Code, http.StatusConflict, response.Body.String())
	}
}
