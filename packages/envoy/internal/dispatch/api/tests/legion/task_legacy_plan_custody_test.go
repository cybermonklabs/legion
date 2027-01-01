//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

func TestOutsidePlanTakeRespectsActiveLegacyArchitect(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	apitest.WantStatus(t, "give the source an admitted legacy team", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	apitest.WantStatus(t, "publish the original source architect without taking the new plan task",
		source.Call(t, http.MethodPut, "/role-holder-session-set", source.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-original-source-architect"}},
		}), http.StatusOK)
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read original source plan custody",
			source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	initial := read()
	if initial.Plan == nil || initial.PlanCustody == nil || initial.PlanCustody.Attempt != "" || initial.PlanCustody.ReleaseID != "" {
		t.Fatalf("the original architect should still be in legacy custody: %+v", initial.TaskWorkflow)
	}
	other, otherTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	planPath := "/tasks/@plan"
	apitest.WantStatus(t, "the outside daemon cannot take the live original architect's plan",
		source.Call(t, http.MethodPost, planPath+"/take", other.Daemon,
			apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, initial.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusConflict)
	if current := read(); current.PlanCustody == nil || current.PlanCustody.Attempt != "" || len(current.Attempts) != 0 {
		t.Fatalf("refused takeover materialized a plan grant: %+v", current.TaskWorkflow)
	}
	// Model the rollout window after the holder is recorded and before its daemon proof arrives.
	apitest.SeedExec(t, source.Database, "hold the existing architect's daemon proof pending", `update issue_role_session_holders
		set daemon_proven = false where issue_key = $1 and session = $2`, source.Issue.Key, "session-original-source-architect")
	apitest.WantStatus(t, "the existing source holder keeps its plan while proof is pending", source.Call(t, http.MethodPost, planPath+"/take", other.Daemon,
		apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, initial.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusConflict)
	if current := read(); current.PlanCustody == nil || current.PlanCustody.Attempt != "" || len(current.Attempts) != 0 {
		t.Fatalf("the pending proof changed plan custody: %+v", current.TaskWorkflow)
	}
	apitest.WantStatus(t, "complete the same holder's daemon proof",
		source.Call(t, http.MethodPut, "/role-holder-session-set", source.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-original-source-architect"}},
		}), http.StatusOK)

	apitest.WantStatus(t, "independent outside work can still be taken",
		source.Call(t, http.MethodPost, "/tasks/work/take", other.Daemon,
			apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK)

	ownTeam := uuid.NewString()
	own := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the source daemon materializes its own plan grant",
		source.Call(t, http.MethodPost, planPath+"/take", source.Daemon,
			apitest.TakeTaskBody(ownTeam, uuid.NewString(), read().PlanCustody.ReadinessRevision)), http.StatusOK))
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the original team's plan grant", source.Call(t, http.MethodPost, planPath+"/release/close", source.Daemon,
		map[string]any{"team_run": ownTeam, "attempt": own.Attempt}), http.StatusOK))
	apitest.WantStatus(t, "complete release after all plan launches have ended", source.Call(t, http.MethodPost, planPath+"/release/open", source.Daemon,
		map[string]any{"team_run": ownTeam, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	next := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the completed release permits an outside team to take the plan",
		source.Call(t, http.MethodPost, planPath+"/take", other.Daemon,
			apitest.OutsideTaskTakeBody(other.Issue.Key, otherTeam, read().PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if next.Attempt == "" || next.Attempt == own.Attempt || next.TeamRun != otherTeam {
		t.Fatalf("handover did not produce fresh custody for the other team: old %+v, new %+v", own, next)
	}
}
