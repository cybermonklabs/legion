package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestFrozenApprovedVersionSelectedPlanEditHoldsUnconfirmedLaunch(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	assignIssue(t, rig.handler, rig.issue.Key, "alice")
	publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
	writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two archive entries.")
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 2)
	v3 := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "spec.md",
		":::requirement{#limit}\nReturn two archive entries.\n:::\n\n"+
			":::requirement{#details}\nReturn the new archived detail fields.\n:::\n")
	if v3.Artifact.ID != rig.issue.Document || v3.Version.Number != 3 {
		t.Fatalf("the new scope must be introduced in Spec v3: %+v", v3)
	}
	awaitSettled(t, rig.database, rig.issue.Document)
	const oldText = "Maintain the index for two existing entries."
	const newText = "Include the new archived detail fields in the index."
	markdown := func(pin int) string {
		term, instructions := "limit", oldText
		if pin == 3 {
			term, instructions = "details", newText
		}
		citation := fmt.Sprintf("dispatch://%s/spec#b-%s@v%d", rig.issue.Key, term, pin)
		return fmt.Sprintf(":::plan_task{#live role=\"implementer\" serves=%q}\n%s\n:::\n\n"+
			":::plan_task{#queued role=\"implementer\" serves=%q}\nWrite the index.\n:::\n", citation, instructions, citation)
	}
	plan := seedPlanWithStagedAttributes(t, rig.handler, rig.issue.Key, "plan.md", markdown(2))
	awaitSettled(t, rig.database, plan.ID)
	planID := uuid.NewString()
	selectPlan := func(version int) model.PlanRecord {
		t.Helper()
		return decodeBody[model.PlanRecord](t, wantStatus(t, "select the exact plan version",
			rig.call(t, http.MethodPut, "/plans/"+planID, rig.daemon, map[string]any{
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
	liveGrant := decodeBody[taskTakeResult](t, wantStatus(t, "take the task that already has a worker session",
		takeTaskApprovalFixture(t, rig, "live", first.Tasks[0].BlockID, team), http.StatusOK))
	live := liveGrant.Attempt
	liveWorker := rig.worker(t, "session-exact-spec-lost-confirmation")
	liveBinding := uuid.NewString()
	liveConfirmation := map[string]any{"team_run": team, "session": liveWorker.Token, "binding_id": liveBinding,
		"readiness_revision": rig.launchRevision(t, live)}
	liveLaunchPath := "/runs/" + live + "/launches/1" + durableReportBind
	wantStatus(t, "commit the v2 binding whose response the daemon loses before delivery",
		rig.call(t, http.MethodPut, liveLaunchPath, rig.daemon, liveConfirmation), http.StatusOK)
	if got := rig.snapshot(t); len(got.Attempts) != 1 || got.Attempts[0].ID != live || len(got.Attempts[0].Launches) != 1 ||
		got.Attempts[0].Launches[0].Session != liveWorker.Token {
		t.Fatalf("the lost response must follow commitment of the exact v2 worker binding: %+v", got.Attempts)
	}
	path := "/tasks/" + url.PathEscape(first.Tasks[1].BlockID) + "/take"
	take := takeTaskBody(team, uuid.NewString(), rig.revision(t, "queued"))
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take queued work under the approved v2 basis",
		rig.call(t, http.MethodPost, path, rig.daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.Attempt == live {
		t.Fatalf("queued work needs a separate held attempt: %+v", grant)
	}
	draft := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "plan.md", markdown(3))
	if draft.Artifact.ID != plan.ID || draft.Version.Number != 2 {
		t.Fatalf("updated plan was not stored as the next version of the selected document: %+v", draft)
	}
	awaitSettled(t, rig.database, plan.ID)
	rig.requireLaunchReady(t, grant.Attempt, true)
	second := selectPlan(2)
	if second.Version == nil || *second.Version != 2 || len(second.Tasks) != 2 ||
		second.Tasks[0].BlockID != first.Tasks[0].BlockID || second.Tasks[1].BlockID != first.Tasks[1].BlockID {
		t.Fatalf("editing both citations changed the retained task keys: first %+v second %+v", first, second)
	}
	if !strings.Contains(second.Tasks[0].Text, newText) || strings.Contains(second.Tasks[0].Text, oldText) {
		t.Fatalf("the selected plan must offer different instructions for the same task: %+v", second.Tasks[0])
	}
	if reviews := listReviews(t, rig.handler, rig.issue.Document); len(reviews) != 1 || reviews[0].Version != 2 {
		t.Fatalf("the newly selected brief must still be awaiting Spec v3 approval: %+v", reviews)
	}
	rig.requireLaunchReady(t, live, true)
	liveConfirmation["readiness_revision"] = rig.launchRevision(t, live)
	recovered := rig.call(t, http.MethodPut, liveLaunchPath, rig.daemon, liveConfirmation)
	if recovered.Code != http.StatusConflict {
		t.Errorf("bound-recovery-before-delivery: HTTP %d authorizes the daemon to send the newly selected v3 instructions %q: %s",
			recovered.Code, second.Tasks[0].Text, recovered.Body.String())
	} else if code, reason := refusalOf(t, recovered); !strings.Contains(reason, "still needs its spec approval") {
		t.Errorf("bound-recovery-before-delivery: conflict was %s %s, want the current Spec v3 approval hold", code, reason)
	}
	wantStatus(t, "the bound session can still record a report under its original v2 authority",
		rig.submit(t, live, liveBinding, liveWorker, report.Facts{
			Summary: "The authorized index work is complete", Commit: taskWorkflowHead, Body: "{}",
		}), http.StatusOK)
	for _, slot := range rig.snapshot(t).Tasks {
		if slot.Attempt == grant.Attempt && (slot.LaunchReady == nil || *slot.LaunchReady) {
			t.Errorf("selected-plan-edit: unconfirmed attempt %s still advertises launch readiness", grant.Attempt)
		}
	}
	replay := decodeBody[taskTakeResult](t, wantStatus(t, "recover a valid grant without starting a worker",
		rig.call(t, http.MethodPost, path, rig.daemon, take), http.StatusOK))
	if replay != grant {
		t.Fatalf("take replay changed the held grant: %+v, want %+v", replay, grant)
	}
	worker := rig.worker(t, "session-exact-spec-queued")
	confirmation := map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.launchRevision(t, grant.Attempt)}
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	response := rig.call(t, http.MethodPut, launchPath, rig.daemon, confirmation)
	wantStatus(t, "selected-plan-edit: a fresh revision cannot bind an unapproved launch", response, http.StatusConflict)
	if code, reason := refusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
		t.Fatalf("selected-plan-edit: conflict was %s %s, want the current Spec v3 approval hold", code, reason)
	}
	for _, attempt := range rig.snapshot(t).Attempts {
		if attempt.ID == grant.Attempt && len(attempt.Launches) != 0 {
			t.Fatalf("the denied confirmation stored a partial launch: %+v", attempt)
		}
	}
	approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
	confirmation["readiness_revision"] = rig.launchRevision(t, grant.Attempt)
	wantStatus(t, "the same grant can launch once the person's v3 approval commits",
		rig.call(t, http.MethodPut, launchPath, rig.daemon, confirmation), http.StatusOK)
	got := rig.snapshot(t)
	if len(got.Attempts) != 2 {
		t.Fatalf("grant replay or launch confirmation created a second attempt: %+v", got.Attempts)
	}
	for _, attempt := range got.Attempts {
		if len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 {
			t.Fatalf("each retained attempt should have one launch: %+v", attempt)
		}
	}
}
