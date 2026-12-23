package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestSelectedPlanRetainsItsEvidenceAndCancelsDroppedChildRequests(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	child := createChildIssue(t, rig.handler, "WORK", parent, "Bound child").Key
	path := "/api/v2/issues/" + parent + "/work-record"
	send := func(expected int, action engineevent.EnginePlanSelectAction) {
		t.Helper()
		body := workLedgerBody(revision)
		body["expected_record_revision"] = expected
		body["actions"] = []any{action}
		requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", body)), http.StatusOK)
	}
	read := func() engineevent.EngineWorkRecord {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodGet, path, "architect", nil))
		requireWorkEngineStatus(t, response, http.StatusOK)
		return decodeBody[engineevent.EngineWorkRecord](t, response)
	}
	role := engineevent.EnginePlanRole{Name: "component-builder", Type: "implementer", Model: "claude", Prompt: "Build the component."}
	step := engineevent.EnginePlanSelectionStep{StepID: "build", Role: role.Name, JoinedWith: []string{}}
	task := engineevent.EnginePlanSelectionTask{TaskID: "component", Needs: []engineevent.EnginePlanNeed{},
		SubOwner: &engineevent.EnginePlanSubOwner{ChildIssue: child}, PullRequests: []engineevent.EngineEventPullRequest{{Repo: "example/project", Number: 81}}, Steps: []engineevent.EnginePlanSelectionStep{step}}
	selection := engineevent.EnginePlanSelectAction{ActionID: uuid.NewString(), Kind: "plan_select", Source: "architect", PlanRevision: 1,
		Tasks: []engineevent.EnginePlanSelectionTask{task}, Roles: []engineevent.EnginePlanRole{role}, Dispositions: []engineevent.EnginePlanDisposition{}}
	send(0, selection)
	got := read()
	if got.Plan == nil || got.Plan.Roles == nil || len(*got.Plan.Roles) != 1 || (*got.Plan.Roles)[0] != role ||
		got.Plan.SelectedTasks == nil || len(*got.Plan.SelectedTasks) != 1 || len((*got.Plan.SelectedTasks)[0].Steps) != 1 || (*got.Plan.SelectedTasks)[0].Steps[0].StepID != "build" ||
		len(got.Tasks) != 1 || got.Tasks[0].SubOwner == nil || len(got.Tasks[0].PullRequests) != 1 || got.Tasks[0].PullRequests[0].Number != 81 {
		t.Fatalf("the selected plan's role, step, child or binding was lost: %+v", got)
	}
	request := got.Tasks[0].SubOwner.RequestID
	selection.ActionID, selection.PlanRevision = uuid.NewString(), 2
	selection.Tasks = []engineevent.EnginePlanSelectionTask{}
	selection.Dispositions = []engineevent.EnginePlanDisposition{{TaskID: "component", Disposition: "cancelled", Reason: "No longer needed"}}
	send(1, selection)
	got = read()
	if len(got.Tasks) != 1 || got.Tasks[0].State != "cancelled" || got.Tasks[0].Disposition == nil || got.Tasks[0].SubOwner != nil {
		t.Fatalf("the revised plan lost the disposition or retained the open child: %+v", got.Tasks)
	}
	var notices int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1
		and type='work.session_cancelled' and engine_payload->'payload'->>'request_id'=$2`, parent, request).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("the removed child should have one cancellation fact: %d (%v)", notices, err)
	}
}

func TestControllerCanReparentWithoutTakingCustody(t *testing.T) {
	t.Parallel()
	rig, caller, root, _ := newWorkLedgerRig(t)
	child := createChildIssue(t, rig.handler, "WORK", root, "Move me").Key
	parent := createChildIssue(t, rig.handler, "WORK", root, "Destination").Key
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set mode='a2',claimed_by='{"kind":"session","id":"architect"}',claimed_at=now() where key=$1`, child); err != nil {
		t.Fatal(err)
	}
	rig.broker.Says("controller", liveIssueCreateToken(caller.jkt, "WORK", "project-controller"))
	got := rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, "controller", map[string]any{
		"parent": parent, "actor": map[string]string{"kind": "session", "id": "project-controller"},
	}))
	requireWorkEngineStatus(t, got, http.StatusOK)
	var attached, holder string
	if err := rig.database.Pool.QueryRow(t.Context(), `select parent_key,claimed_by->>'id' from issues where key=$1`, child).Scan(&attached, &holder); err != nil || attached != parent || holder != "architect" {
		t.Fatalf("move should keep its manager: parent=%q holder=%q (%v)", attached, holder, err)
	}
}
