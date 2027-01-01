//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTaskApprovalChangesInvalidateReadiness(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "planning", "role": "planner"})
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
	apitest.WantStatus(t, "publish the source's spec gate", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
	}), http.StatusOK)
	apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
	planner := rig.Revision(t, "planning")
	team := uuid.NewString()
	take := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work"))
	restoreApproval := func() {
		t.Helper()
		apitest.ReviewDocument(t, rig.Handler, rig.Issue.Document, "alice", "changes_requested", "Recheck the source scope.")
		apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
		if got := rig.Revision(t, "planning"); got != planner {
			t.Fatalf("the approval moved the unrelated planner's revision from %d to %d", planner, got)
		}
	}
	restoreApproval()
	apitest.WantStatus(t, "an old take stays stale after restoring approval", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, take), http.StatusConflict)
	grant := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-approval-fence")
	binding := uuid.NewString()
	confirm := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": rig.LaunchRevision(t, grant)}
	restoreApproval()
	path := "/runs/" + grant + "/launches/1"
	apitest.WantStatus(t, "an old confirmation stays stale after restoring approval", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusConflict)
	confirm["readiness_revision"] = rig.LaunchRevision(t, grant)
	apitest.WantStatus(t, "the current readiness confirms the original team's grant", rig.Call(t, http.MethodPut, path, rig.Daemon, confirm), http.StatusOK)
}

// With approval on, the planner of a new issue takes and starts its plan task while the spec is
// not approved, and the implementation task the plan names starts only after the approval. With
// approval off, the implementation task starts as soon as the plan names it.
func TestThePlannerRunsBeforeApprovalAndImplementationWaitsOnlyWhereApprovalIsOn(t *testing.T) {
	for _, approvalOn := range []bool{true, false} {
		name := "approval off"
		if approvalOn {
			name = "approval on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			if approvalOn {
				apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{model.GatedStepSpec})
				apitest.WantStatus(t, "hold implementation on the spec's approval", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
					"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": rig.Issue.Document, "holds": true}},
				}), http.StatusOK)
			}
			read := func() legionkit.IssueWorkflowSnapshotForTest {
				t.Helper()
				return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the workflow",
					rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			team := testserver.ActivateTaskTeam(t, rig)
			custody := read().PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("the planner holds no plan attempt for team %s before any approval: %+v", team, custody)
			}
			architect := rig.Worker(t, "session-architect")
			apitest.WantStatus(t, "the planner starts before any approval", rig.Call(t, http.MethodPut, "/runs/"+custody.Attempt+"/launches/1"+apitest.DurableReportBind,
				rig.Daemon, map[string]any{"team_run": team, "session": architect.Token, "binding_id": uuid.NewString(), "readiness_revision": custody.ReadinessRevision}), http.StatusOK)
			if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 0 {
				t.Fatalf("the spec holds reviews %+v, want none while the planner runs", reviews)
			}
			apitest.WantStatus(t, "the planner's plan names the implementation task", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1, "plan_attempt": custody.Attempt, "architect_session": architect.Token,
				"tasks": []map[string]any{{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work")},
			}), http.StatusOK)
			take := func() *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work")))
			}
			if !approvalOn {
				apitest.WantStatus(t, "with approval off the implementation task starts right after the plan", take(), http.StatusOK)
				return
			}
			apitest.WantStatus(t, "with approval on the implementation task waits for the approval", take(), http.StatusConflict)
			if attempts := read().Attempts; len(attempts) != 1 {
				t.Fatalf("the refused take left attempts %+v, want the planner's alone", attempts)
			}
			apitest.ApproveAdviceDocument(t, rig.Handler, rig.Issue.Document)
			apitest.WantStatus(t, "the implementation task starts after the approval", take(), http.StatusOK)
		})
	}
}
