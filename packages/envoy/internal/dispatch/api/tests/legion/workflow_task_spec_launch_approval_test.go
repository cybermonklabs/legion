//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestFrozenApprovedVersionSelectedPlanEditHoldsUnconfirmedLaunch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	v3 := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "spec.md",
		":::requirement{#limit}\nReturn two archive entries.\n:::\n\n"+
			":::requirement{#details}\nReturn the new archived detail fields.\n:::\n")
	if v3.Artifact.ID != rig.Issue.Document || v3.Version.Number != 3 {
		t.Fatalf("the new scope must be introduced in Spec v3: %+v", v3)
	}
	testserver.AwaitSettled(t, rig.Database, rig.Issue.Document)
	const oldText = "Maintain the index for two existing entries."
	const newText = "Include the new archived detail fields in the index."
	markdown := func(pin int) string {
		term, instructions := "limit", oldText
		if pin == 3 {
			term, instructions = "details", newText
		}
		citation := fmt.Sprintf("dispatch://%s/spec#b-%s@v%d", rig.Issue.Key, term, pin)
		return fmt.Sprintf(":::plan_task{#live role=\"implementer\" serves=%q}\n%s\n:::\n\n"+
			":::plan_task{#queued role=\"implementer\" serves=%q}\nWrite the index.\n:::\n", citation, instructions, citation)
	}
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", markdown(2))
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	planID := uuid.NewString()
	selectPlan := func(version int) model.PlanRecord {
		t.Helper()
		return apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the exact plan version",
			rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version,
				"tasks": []map[string]any{{"id": "live", "role": "implementer"}, {"id": "queued", "role": "implementer"}},
			}), http.StatusOK))
	}
	first := selectPlan(1)
	if first.Version == nil || *first.Version != 1 || len(first.Tasks) != 2 || first.Tasks[0].BlockID == "" || first.Tasks[1].BlockID == "" {
		t.Fatalf("first selection lacks version or canonical task keys: %+v", first)
	}
	team := uuid.NewString()
	if !strings.Contains(first.Tasks[0].Text, oldText) || strings.Contains(first.Tasks[0].Text, newText) {
		t.Fatalf("first plan must authorize the original brief alone: %+v", first.Tasks[0])
	}
	liveGrant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task that already has a worker session",
		takeTaskApprovalFixture(t, rig, "live", first.Tasks[0].BlockID, team), http.StatusOK))
	live := liveGrant.Attempt
	liveWorker := rig.Worker(t, "session-exact-spec-lost-confirmation")
	liveBinding := uuid.NewString()
	liveConfirmation := map[string]any{"team_run": team, "session": liveWorker.Token, "binding_id": liveBinding,
		"readiness_revision": rig.LaunchRevision(t, live)}
	liveLaunchPath := "/runs/" + live + "/launches/1" + apitest.DurableReportBind
	apitest.WantStatus(t, "commit the v2 binding whose response the daemon loses before delivery",
		rig.Call(t, http.MethodPut, liveLaunchPath, rig.Daemon, liveConfirmation), http.StatusOK)
	if got := rig.Snapshot(t); len(got.Attempts) != 1 || got.Attempts[0].ID != live || len(got.Attempts[0].Launches) != 1 ||
		got.Attempts[0].Launches[0].Session != liveWorker.Token {
		t.Fatalf("the lost response must follow commitment of the exact v2 worker binding: %+v", got.Attempts)
	}
	path := "/tasks/" + url.PathEscape(first.Tasks[1].BlockID) + "/take"
	take := apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "queued"))
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take queued work under the approved v2 basis",
		rig.Call(t, http.MethodPost, path, rig.Daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.Attempt == live {
		t.Fatalf("queued work needs a separate held attempt: %+v", grant)
	}
	draft := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "plan.md", markdown(3))
	if draft.Artifact.ID != plan.ID || draft.Version.Number != 2 {
		t.Fatalf("updated plan was not stored as the next version of the selected document: %+v", draft)
	}
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	rig.RequireLaunchReady(t, grant.Attempt, true)
	second := selectPlan(2)
	if second.Version == nil || *second.Version != 2 || len(second.Tasks) != 2 ||
		second.Tasks[0].BlockID != first.Tasks[0].BlockID || second.Tasks[1].BlockID != first.Tasks[1].BlockID {
		t.Fatalf("editing both citations changed the retained task keys: first %+v second %+v", first, second)
	}
	if !strings.Contains(second.Tasks[0].Text, newText) || strings.Contains(second.Tasks[0].Text, oldText) {
		t.Fatalf("the selected plan must offer different instructions for the same task: %+v", second.Tasks[0])
	}
	if reviews := apitest.ListReviews(t, rig.Handler, rig.Issue.Document); len(reviews) != 1 || reviews[0].Version != 2 {
		t.Fatalf("the newly selected brief must still be awaiting Spec v3 approval: %+v", reviews)
	}
	rig.RequireLaunchReady(t, live, true)
	liveConfirmation["readiness_revision"] = rig.LaunchRevision(t, live)
	recovered := rig.Call(t, http.MethodPut, liveLaunchPath, rig.Daemon, liveConfirmation)
	if recovered.Code != http.StatusConflict {
		t.Errorf("bound-recovery-before-delivery: HTTP %d authorizes the daemon to send the newly selected v3 instructions %q: %s",
			recovered.Code, second.Tasks[0].Text, recovered.Body.String())
	} else if code, reason := testserver.RefusalOf(t, recovered); !strings.Contains(reason, "still needs its spec approval") {
		t.Errorf("bound-recovery-before-delivery: conflict was %s %s, want the current Spec v3 approval hold", code, reason)
	}
	apitest.WantStatus(t, "the bound session can still record a report under its original v2 authority",
		rig.Submit(t, live, liveBinding, liveWorker, report.Facts{
			Summary: "The authorized index work is complete", Commit: apitest.TaskWorkflowHead, Body: "{}",
		}), http.StatusOK)
	for _, slot := range rig.Snapshot(t).Tasks {
		if slot.Attempt == grant.Attempt && (slot.LaunchReady == nil || *slot.LaunchReady) {
			t.Errorf("selected-plan-edit: unconfirmed attempt %s still advertises launch readiness", grant.Attempt)
		}
	}
	replay := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "recover a valid grant without starting a worker",
		rig.Call(t, http.MethodPost, path, rig.Daemon, take), http.StatusOK))
	if replay != grant {
		t.Fatalf("take replay changed the held grant: %+v, want %+v", replay, grant)
	}
	worker := rig.Worker(t, "session-exact-spec-queued")
	confirmation := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.LaunchRevision(t, grant.Attempt)}
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	response := rig.Call(t, http.MethodPut, launchPath, rig.Daemon, confirmation)
	apitest.WantStatus(t, "selected-plan-edit: a fresh revision cannot bind an unapproved launch", response, http.StatusConflict)
	if code, reason := testserver.RefusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
		t.Fatalf("selected-plan-edit: conflict was %s %s, want the current Spec v3 approval hold", code, reason)
	}
	for _, attempt := range rig.Snapshot(t).Attempts {
		if attempt.ID == grant.Attempt && len(attempt.Launches) != 0 {
			t.Fatalf("the denied confirmation stored a partial launch: %+v", attempt)
		}
	}
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
	confirmation["readiness_revision"] = rig.LaunchRevision(t, grant.Attempt)
	apitest.WantStatus(t, "the same grant can launch once the person's v3 approval commits",
		rig.Call(t, http.MethodPut, launchPath, rig.Daemon, confirmation), http.StatusOK)
	got := rig.Snapshot(t)
	if len(got.Attempts) != 2 {
		t.Fatalf("grant replay or launch confirmation created a second attempt: %+v", got.Attempts)
	}
	for _, attempt := range got.Attempts {
		if len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 {
			t.Fatalf("each retained attempt should have one launch: %+v", attempt)
		}
	}
}
