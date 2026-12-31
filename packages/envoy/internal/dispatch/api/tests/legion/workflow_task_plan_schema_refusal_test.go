//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A plan write binds its tasks to the blocks of the document it selects, and a task's first launch
// reads the requirements the selected plan names. A stored plan outside the document schema, here
// one nested too deep, makes each 409 DOC_SCHEMA as a problem and binds no launch; the same two
// writes are taken once the text is back.
//
//nolint:paralleltest // it makes the process create what the manifest stages (pmdoc.CreateStagedForTest).
func TestATaskPlanOutsideTheSchemaIsRefusedToItsPlanAndLaunchWrites(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=\"dispatch://%s/spec#b-limit\"}\nReturn the entries.\n:::\n", rig.Issue.Key))
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	planPath := "/plans/" + uuid.NewString()
	selectPlan := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, planPath, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		})
	}
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the plan", selectPlan(), http.StatusOK))
	if len(selected.Tasks) != 1 || selected.Tasks[0].BlockID == "" {
		t.Fatalf("the selected plan binds no task to its block: %+v", selected)
	}
	team := uuid.NewString()
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task",
		takeTaskApprovalFixture(t, rig, "work", selected.Tasks[0].BlockID, team), http.StatusOK)).Attempt
	confirmation := map[string]any{
		"team_run": team, "session": rig.Worker(t, "session-plan-outside-schema").Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.LaunchRevision(t, attempt),
	}
	launch := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, confirmation)
	}
	writes := []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{{"the plan's write", selectPlan}, {"the task's first launch", launch}}

	stored := testserver.VersionMarkdown(t, rig.Handler, plan.ID, 1)
	setText := func(detail, text string) {
		apitest.SeedExec(t, rig.Database, detail, `
			update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, text)
	}
	setText("the stored plan nests more blocks than a document holds", strings.Repeat("> ", 1000)+"deep\n")
	for _, write := range writes {
		response := write.send()
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "DOC_SCHEMA" ||
			response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
			t.Errorf("%s: %d %s %s, want a 409 DOC_SCHEMA problem", write.name, response.Code, response.Header().Get("Content-Type"), response.Body)
		}
	}
	setText("the stored plan has its own text again", stored)
	for _, held := range rig.Snapshot(t).Attempts {
		if len(held.Launches) != 0 {
			t.Errorf("a refused launch was bound: %+v", held)
		}
	}
	for _, write := range writes {
		apitest.WantStatus(t, write.name+" over the plan's own text", write.send(), http.StatusOK)
	}
}
