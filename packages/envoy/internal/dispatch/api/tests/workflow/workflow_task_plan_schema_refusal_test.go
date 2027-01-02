//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// unreadablePlans are the texts a stored plan can hold that no read of it takes, each with the
// refusal it gives: one nested past the document schema, and one whose block pointer breaks a rule.
var unreadablePlans = []struct {
	detail, text string
	status       int
	code         apicode.Code
}{
	{"nests more blocks than a document holds", strings.Repeat("> ", 1000) + "deep\n", http.StatusConflict, apicode.DocSchema},
	{"holds a block pointer that breaks a rule", ":::plan_task{#work serves=\"bad\"}\nA task.\n:::\n", http.StatusConflict, apicode.DocSchema},
}

// A plan write binds its tasks to the blocks of the document it selects, and the read of a workflow,
// the take of a task and a task's first launch each read the requirements the selected plan names. A
// stored plan this build cannot read (unreadablePlans) refuses each as a problem, and binds no launch
// and no take; the same four requests are taken once the text is back.
func TestAnUnreadableTaskPlanIsRefusedToEachRequestThatReadsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
	apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
	testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
	apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 2)
	plan := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#work role=\"implementer\" serves=\"dispatch://%[1]s/spec#b-limit\"}\nReturn the entries.\n:::\n\n"+
			":::plan_task{#next role=\"implementer\" serves=\"dispatch://%[1]s/spec#b-limit\"}\nReturn the next entries.\n:::\n", rig.Issue.Key))
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	planPath := "/plans/" + uuid.NewString()
	selectPlan := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, planPath, rig.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}, {"id": "next", "role": "implementer"}},
		})
	}
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the plan", selectPlan(), http.StatusOK))
	keys := map[string]string{}
	for _, task := range selected.Tasks {
		keys[task.ID] = task.BlockID
	}
	if keys["work"] == "" || keys["next"] == "" {
		t.Fatalf("the selected plan leaves a task without its block: %+v", selected)
	}
	team := uuid.NewString()
	attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task",
		takeTaskApprovalFixture(t, rig, "work", keys["work"], team), http.StatusOK)).Attempt
	confirmation := map[string]any{
		"team_run": team, "session": rig.Worker(t, "session-plan-outside-schema").Token, "binding_id": uuid.NewString(),
		"readiness_revision": rig.LaunchRevision(t, attempt),
	}
	launch := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, confirmation)
	}
	taking := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), rig.Revision(t, "next"))
	requests := []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"the plan's write", selectPlan},
		{"the workflow's read", func() *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
		}},
		{"the next task's take", func() *httptest.ResponseRecorder {
			return rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(keys["next"])+"/take", rig.Daemon, taking)
		}},
		{"the task's first launch", launch},
	}

	stored := testserver.VersionMarkdown(t, rig.Handler, plan.ID, 1)
	setText := func(detail, text string) {
		apitest.SeedExec(t, rig.Database, detail, `
			update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, plan.ID, text)
	}
	for _, unreadable := range unreadablePlans {
		setText("the stored plan "+unreadable.detail, unreadable.text)
		for _, request := range requests {
			response := request.send()
			if code, _ := testserver.RefusalOf(t, response); response.Code != unreadable.status || code != unreadable.code.Name() ||
				response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Errorf("%s over a plan that %s: %d %s %s, want a %d %s problem", request.name, unreadable.detail,
					response.Code, response.Header().Get("Content-Type"), response.Body, unreadable.status, unreadable.code.Name())
			}
		}
	}
	setText("the stored plan has its own text again", stored)
	attempts := rig.Snapshot(t).Attempts
	if len(attempts) != 1 {
		t.Errorf("a refused take was bound: %+v", attempts)
	}
	for _, held := range attempts {
		if len(held.Launches) != 0 {
			t.Errorf("a refused launch was bound: %+v", held)
		}
	}
	for _, request := range requests {
		apitest.WantStatus(t, request.name+" over the plan's own text", request.send(), http.StatusOK)
	}
}
