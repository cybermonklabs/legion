//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestFrozenApprovedVersionChangedDefaultPlanRecovery(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{
		id: "work", serves: "dispatch://" + rig.Issue.Key + "/spec#b-limit@v2",
	}})
	team := uuid.NewString()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task under the approved authored plan",
		takeTaskApprovalFixture(t, rig, "work", keys["work"], team), http.StatusOK))
	worker := rig.Worker(t, "session-exact-spec-default-recovery")
	binding := rig.Confirm(t, grant.Attempt, team, worker)
	initialRevision := rig.LaunchRevision(t, grant.Attempt)
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three archive entries.")
	ask := apitest.RequestApproval(t, rig.Handler, rig.Issue.Document)
	if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
		t.Fatalf("request must name Spec v3: %+v", ask)
	}
	defaultPlan := uuid.NewString()
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select a new default plan retaining the exact task",
		rig.Call(t, http.MethodPut, "/plans/"+defaultPlan, rig.Daemon, map[string]any{
			"source": "default", "generation": 2,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "block_id": keys["work"]}},
		}), http.StatusOK))
	if selected.ID != defaultPlan || selected.ArtifactID != nil || selected.Version != nil ||
		len(selected.Tasks) != 1 || selected.Tasks[0].BlockID != keys["work"] || selected.Tasks[0].Text != "" {
		t.Fatalf("the default selection must keep the exact task without the approved authored brief: %+v", selected)
	}
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
		t.Fatalf("only the original Spec v2 may be approved: %+v", reviews)
	}
	if snapshot := rig.Snapshot(t); len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != grant.Attempt ||
		len(snapshot.Attempts[0].Launches) != 1 || snapshot.Attempts[0].Launches[0].Session != worker.Token {
		t.Fatalf("default selection must retain the original committed worker binding: %+v", snapshot.Attempts)
	}
	revision := rig.LaunchRevision(t, grant.Attempt)
	if revision <= initialRevision {
		t.Fatalf("default selection did not advance the held attempt: %d to %d", initialRevision, revision)
	}
	recovered := rig.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1", rig.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": revision,
	})
	if recovered.Code != http.StatusConflict {
		t.Errorf("default-plan-recovery: HTTP %d authorizes delivery after selecting the unapproved default basis: %s", recovered.Code, recovered.Body.String())
	} else if code, reason := testserver.RefusalOf(t, recovered); !strings.Contains(reason, "still needs its spec approval") {
		t.Errorf("default-plan-recovery: conflict was %s %s, want the requested Spec v3 hold", code, reason)
	}
	apitest.WantStatus(t, "the original worker still reports under its committed v2 authority",
		rig.Submit(t, grant.Attempt, binding, worker, report.Facts{
			Summary: "The original two-entry work is complete", Commit: apitest.TaskWorkflowHead, Body: "{}",
		}), http.StatusOK)
}
