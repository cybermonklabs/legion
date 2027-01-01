//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const frozenApprovalFaultEnv = "FROZEN_APPROVED_VERSION_FAULT"

// This is the authored-citation probe. The frozen launch authority currently
// gates on the issue's approval/request, so its first take is expected to expose
// the missing comparison when the only reference to v3 is on the authored task.
func TestFrozenApprovedVersionAuthoredSpecV3(t *testing.T) {
	frozenSpecV3(t, false)
}

// This independently checks the open-request behavior the frozen route does
// implement. It supplies a comparator for the stricter authored-citation probe.
func TestFrozenApprovedVersionRequestedSpecV3(t *testing.T) {
	frozenSpecV3(t, true)
}

func frozenSpecV3(t *testing.T, requestV3 bool) {
	t.Helper()
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	version := func(number int, words string) {
		t.Helper()
		body := ":::requirement{#limit}\n" + words + "\n:::\n"
		written := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "spec.md", body)
		if written.Artifact.ID != rig.Issue.Document || written.Version.Number != number {
			t.Fatalf("write Spec v%d = %s v%d, want %s v%d", number, written.Artifact.ID, written.Version.Number, rig.Issue.Document, number)
		}
		testserver.AwaitSettled(t, rig.Database, rig.Issue.Document)
	}
	version(2, "The reader accepts two records in a request.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	version(3, "The reader accepts three records in a request.")
	citation := "dispatch://" + rig.Issue.Key + "/spec#b-limit@v3"
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=%q}\nImplement the requirement at %s.\n:::\n", citation, citation))
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the authored plan that cites Spec v3",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK))
	if len(selected.Tasks) != 1 || selected.Tasks[0].ID != "work" || selected.Tasks[0].BlockID == "" {
		t.Fatalf("the selected authored task has no block identity: %+v", selected.Tasks)
	}
	taskKey := selected.Tasks[0].BlockID
	if requestV3 {
		ask := apitest.RequestApproval(t, rig.Handler, rig.Issue.Document)
		if ask.ID == "" || ask.Approval.RequestedVersion != 3 {
			t.Fatalf("request for Spec v3 = %+v", ask)
		}
	}
	reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document)
	if len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Actor.ID != "alice" {
		t.Fatalf("the control needs one personal approval at v2 and no approval at v3: %+v", reviews)
	}
	team := uuid.NewString()
	testserver.FrozenRefuseEarlyTake(t, rig, team, taskKey, "early-U", "Spec v3 has no personal approval")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	testserver.FrozenConfirmImplementer(t, rig, team, taskKey)
}

func TestFrozenApprovedVersionChildWaitsForParentOwner(t *testing.T) {
	fault := os.Getenv(frozenApprovalFaultEnv)
	if fault != "" && fault != "allow-child-before-parent-review" {
		t.Fatalf("unknown child fault %q", fault)
	}
	tour := testserver.NewRouteTour(t)
	project := tour.Project(t)
	handler := tour.Handler
	apitest.PublishGatedSteps(t, handler, project, []string{"spec"})
	create := func(title, spec, parent string) apitest.TourIssue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": spec, "assignee": "alice", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		issue := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create "+title,
			apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"), http.StatusCreated))
		testserver.AwaitSettled(t, tour.Database, issue.Document)
		apitest.SetIssueStatus(t, handler, issue.Key, "in_progress")
		return issue
	}
	parent := create("P: Archive service", ":::requirement{#read-entry}\nRead every archive entry.\n:::\n", "")
	apitest.ApproveVersion(t, handler, parent.Document, "alice", 1)
	parentRef := "dispatch://" + parent.Key + "/spec#b-read-entry"
	child := create("C: Archive reader", fmt.Sprintf(":::requirement{#read-title}\nReturn the title. [Parent requirement](%s)\n:::\n", parentRef), parent.Key)
	const ownerSession = "session-parent-approval-owner"
	daemon := testserver.OutageByItsDaemon(t, tour, project, nil).As
	p := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parent, Daemon: daemon}
	c := testserver.TaskWorkflowRig{RouteTour: tour, Issue: child, Daemon: daemon}
	owner := p.Worker(t, ownerSession)
	apitest.WantStatus(t, "publish P's proven current architect", p.Call(t, http.MethodPut, "/role-holder-session-set", daemon,
		map[string]any{"holders": testserver.ParentApprovalArchitectHolder(parent.Key, ownerSession)}), http.StatusOK)
	c.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})

	changed := apitest.UploadDocument(t, handler, "/api/v1/issues/"+child.Key, "spec.md",
		fmt.Sprintf(":::requirement{#read-title}\nReturn the title and its identifier. [Parent requirement](%s)\n:::\n", parentRef))
	if changed.Artifact.ID != child.Document || changed.Version.Number != 2 {
		t.Fatalf("the child requirements edit did not produce v2: %+v", changed)
	}
	testserver.AwaitSettled(t, tour.Database, child.Document)
	if reviews := apitest.ListReviews(t, handler, child.Document); len(reviews) != 0 {
		t.Fatalf("a review exists before P's owner acts: %+v", reviews)
	}
	// Project defaults cover roots. Publish and read back C's own Spec gate.
	publishHold := func(holds bool) {
		t.Helper()
		apitest.WantStatus(t, "publish C's exact Spec hold", c.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
			"design_gates": []map[string]any{{"step": "spec", "artifact_id": child.Document, "holds": holds}},
		}), http.StatusOK)
		gates := testserver.RecordedDesignGates(t, handler, child.Key)
		if len(gates) != 1 || gates[0].Step != "spec" || gates[0].ArtifactID != child.Document ||
			gates[0].Holds == nil || *gates[0].Holds != holds {
			t.Fatalf("C's stored design gates are %+v, want its Spec %s with holds=%t", gates, child.Document, holds)
		}
	}
	publishHold(true)
	if fault != "" {
		// The stored hold must change before the same take can admit C early.
		publishHold(false)
	}
	team := uuid.NewString()
	testserver.FrozenRefuseEarlyTake(t, c, team, "work", "early-C", "P's owner has not approved changed child Spec v2")

	apitest.WantStatus(t, "P's proven owner approves changed child Spec v2", c.Call(t, http.MethodPost, "/parent-approvals", owner, map[string]any{
		"spec_version": 2, "divides": map[string]string{"read-title": parentRef},
	}), http.StatusCreated)
	reviews := apitest.ListReviews(t, handler, child.Document)
	if len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != ownerSession || !reviews[0].Actor.Proven ||
		reviews[0].ParentIssueKey == nil || *reviews[0].ParentIssueKey != parent.Key {
		t.Fatalf("child approval evidence = %+v, want C v2 approved by P owner %s", reviews, ownerSession)
	}
	testserver.FrozenConfirmImplementer(t, c, team, "work")
}
