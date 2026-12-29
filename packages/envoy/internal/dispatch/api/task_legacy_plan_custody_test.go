package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestOutsidePlanTakeRespectsActiveLegacyArchitect(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	wantStatus(t, "give the source an admitted legacy team", source.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	wantStatus(t, "publish the original source architect without taking the new plan task",
		source.call(t, http.MethodPut, "/role-holder-session-set", source.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-original-source-architect"}},
		}), http.StatusOK)
	read := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read original source plan custody",
			source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	initial := read()
	if initial.Plan == nil || initial.PlanCustody == nil || initial.PlanCustody.Attempt != "" || initial.PlanCustody.ReleaseID != "" {
		t.Fatalf("the original architect should still be in legacy custody: %+v", initial.TaskWorkflow)
	}
	other, otherTeam := activeTaskTeam(t, source.routeTour)
	planPath := "/tasks/@plan"
	wantStatus(t, "the outside daemon cannot take the live original architect's plan",
		source.call(t, http.MethodPost, planPath+"/take", other.daemon,
			outsideTaskTakeBody(other.issue.Key, otherTeam, initial.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusConflict)
	if current := read(); current.PlanCustody == nil || current.PlanCustody.Attempt != "" || len(current.Attempts) != 0 {
		t.Fatalf("refused takeover materialized a plan grant: %+v", current.TaskWorkflow)
	}
	// Model the rollout window after the holder is recorded and before its daemon proof arrives.
	seedExec(t, source.database, "hold the existing architect's daemon proof pending", `update issue_role_session_holders
		set daemon_proven = false where issue_key = $1 and session = $2`, source.issue.Key, "session-original-source-architect")
	wantStatus(t, "the existing source holder keeps its plan while proof is pending", source.call(t, http.MethodPost, planPath+"/take", other.daemon,
		outsideTaskTakeBody(other.issue.Key, otherTeam, initial.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusConflict)
	if current := read(); current.PlanCustody == nil || current.PlanCustody.Attempt != "" || len(current.Attempts) != 0 {
		t.Fatalf("the pending proof changed plan custody: %+v", current.TaskWorkflow)
	}
	wantStatus(t, "complete the same holder's daemon proof",
		source.call(t, http.MethodPut, "/role-holder-session-set", source.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-original-source-architect"}},
		}), http.StatusOK)

	wantStatus(t, "independent outside work can still be taken",
		source.call(t, http.MethodPost, "/tasks/work/take", other.daemon,
			outsideTaskTakeBody(other.issue.Key, otherTeam, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK)

	ownTeam := uuid.NewString()
	own := decodeBody[taskTakeResult](t, wantStatus(t, "the source daemon materializes its own plan grant",
		source.call(t, http.MethodPost, planPath+"/take", source.daemon,
			takeTaskBody(ownTeam, uuid.NewString(), read().PlanCustody.ReadinessRevision)), http.StatusOK))
	release := decodeBody[struct {
		ID string `json:"release_id"`
	}](t, wantStatus(t, "close the original team's plan grant", source.call(t, http.MethodPost, planPath+"/release/close", source.daemon,
		map[string]any{"team_run": ownTeam, "attempt": own.Attempt}), http.StatusOK))
	wantStatus(t, "complete release after all plan launches have ended", source.call(t, http.MethodPost, planPath+"/release/open", source.daemon,
		map[string]any{"team_run": ownTeam, "release_id": release.ID, "ended": []any{}}), http.StatusOK)
	next := decodeBody[taskTakeResult](t, wantStatus(t, "the completed release permits an outside team to take the plan",
		source.call(t, http.MethodPost, planPath+"/take", other.daemon,
			outsideTaskTakeBody(other.issue.Key, otherTeam, read().PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if next.Attempt == "" || next.Attempt == own.Attempt || next.TeamRun != otherTeam {
		t.Fatalf("handover did not produce fresh custody for the other team: old %+v, new %+v", own, next)
	}
}
