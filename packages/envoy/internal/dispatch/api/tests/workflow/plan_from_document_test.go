//go:build testhooks

package workflow_test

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
)

type planFromDocumentRig struct {
	testserver.TaskWorkflowRig
}

func newPlanFromDocumentRig(t *testing.T) planFromDocumentRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/widgets")
	return planFromDocumentRig{rig}
}

func (rig planFromDocumentRig) architect(t *testing.T, of testserver.TaskWorkflowRig, session string) testserver.TourCaller {
	t.Helper()
	caller := rig.Worker(t, session)
	apitest.WantStatus(t, "publish the architect "+session, of.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": session}},
	}), http.StatusOK)
	return caller
}

func (rig planFromDocumentRig) beside(t *testing.T, title string) testserver.TaskWorkflowRig {
	t.Helper()
	other := rig.TaskWorkflowRig
	other.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create "+title,
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": title, "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	return other
}

func (rig planFromDocumentRig) starts(t *testing.T) {
	t.Helper()
	apitest.WantStatus(t, "start the issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
}

func (rig planFromDocumentRig) document(t *testing.T, content string) string {
	t.Helper()
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", content)
	testserver.AwaitSettled(t, rig.Database, document.ID)
	return document.ID
}

func (rig planFromDocumentRig) register(t *testing.T, caller testserver.TourCaller, plan, document string, more map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": nil, "tasks_from_document": true,
	}
	for name, value := range more {
		body[name] = value
	}
	return rig.Call(t, http.MethodPut, "/plans/"+plan, caller, body)
}

const oneTaskPlan = ":::plan_task{#work role=\"implementer\"}\nBuild the change.\n:::\n"

// The tasks that the document defines are those of the same plan written out: the second write, by the project's
// daemon, finds the plan as it is and records nothing. The last write shows that one different attribute records a plan.
//
//nolint:paralleltest // The staged writer setting is process-wide.
func TestAPlanReadFromItsDocumentIsThePlanWrittenOut(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	rig := newPlanFromDocumentRig(t)
	apitest.ActivateQualifiedNeedFixture(t, rig.Database)
	rig.ServeRepositoryRead("acme/widgets")
	testserver.ServeOriginalPull(t, rig.TaskWorkflowRig, http.StatusOK, "acme/widgets")
	rig.starts(t)
	architect := rig.architect(t, rig.TaskWorkflowRig, "session-architect")
	other := rig.beside(t, "The groundwork")
	block := func(id string) string { return fmt.Sprintf("dispatch://%s/artifact/plan-md#b-%s", rig.Issue.Key, id) }
	elsewhere := fmt.Sprintf("dispatch://%s/artifact/plan-md#b-groundwork", other.Issue.Key)
	groundwork := testserver.CreateIssueDocument(t, rig.Handler, other.Issue.Key, "plan.md",
		":::plan_task{#groundwork role=\"implementer\"}\nLay the ground.\n:::\n")
	testserver.AwaitSettled(t, rig.Database, groundwork.ID)
	apitest.WantStatus(t, "the daemon selects the other issue's plan",
		planFromDocumentRig{other}.register(t, rig.Daemon, uuid.NewString(), groundwork.ID, nil), http.StatusOK)
	document := rig.document(t, strings.Join([]string{
		"# The plan",
		":::plan_role{#prober type=\"testing\" model=\"fixture-a\"}\nProbe the built image.\n:::",
		":::plan_task{#work role=\"implementer\" agent=\"builder\" model=\"fixture-b\" workspace=\"worktree\" merges=\"true\" needs=\"" + elsewhere + "\"}\nBuild the change.\n:::",
		":::plan_task{#first-step parent=\"" + block("work") + "\"}\nRead the grammar.\n:::",
		":::plan_task{#under-the-step parent=\"" + block("first-step") + "\"}\nRead its comments.\n:::",
		":::plan_task{#probe role=\"prober\" needs=\"" + elsewhere + " " + block("work") + "\" merges=\"false\"}\nProbe the change.\n:::",
		":::plan_task{#check attests=\"" + block("work") + "\"}\nCheck the change.\n:::",
		":::plan_task{#audit role=\"reviewer\" pull_request=\"https://github.com/acme/widgets/pull/73\"}\nAudit the pull request.\n:::",
		"",
	}, "\n\n"))

	before, plan := apitest.EventHead(t, rig.Database), uuid.NewString()
	apitest.WantStatus(t, "the architect selects the plan from its document", rig.register(t, architect, plan, document, nil), http.StatusOK)
	recorded := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)

	task := func(id, role, kind string, more map[string]any) map[string]any {
		written := map[string]any{"id": id, "role": role, "type": kind, "needs": []string{}}
		for name, value := range more {
			written[name] = value
		}
		return written
	}
	writtenOut := func(probed string) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []map[string]any{
			task("work", "implementer", "implementation", map[string]any{
				"agent": "builder", "model": "fixture-b", "workspace": "worktree", "merges": true, "needs": []string{elsewhere},
			}),
			task("probe", "prober", "testing", map[string]any{"model": probed, "needs": []string{"work", elsewhere}, "merges": false}),
			task("check", "reviewer", "review", map[string]any{"attests": []string{"work"}}),
			task("audit", "reviewer", "review", map[string]any{"repository": "acme/widgets", "pull_request": 73}),
		}}
	}
	apitest.WantStatus(t, "the daemon writes the same plan out", rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, writtenOut("fixture-a")), http.StatusOK)
	apitest.WantStatus(t, "the architect selects it again", rig.register(t, architect, plan, document, nil), http.StatusOK)
	if again := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before); again != recorded {
		t.Fatalf("the same plan recorded event %d, want only %d", again, recorded)
	}

	before = apitest.EventHead(t, rig.Database)
	apitest.WantStatus(t, "the daemon writes another model", rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, writtenOut("fixture-c")), http.StatusOK)
	planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
}

func TestAPlanDocumentThatCannotRunIsRefusedByItsTasks(t *testing.T) {
	t.Parallel()
	rig := newPlanFromDocumentRig(t)
	rig.starts(t)
	architect := rig.architect(t, rig.TaskWorkflowRig, "session-architect")
	block := func(id string) string { return fmt.Sprintf("dispatch://%s/artifact/plan-md#b-%s", rig.Issue.Key, id) }
	task := func(id, attributes string) string {
		return fmt.Sprintf(":::plan_task{#%s %s}\nDo the work of %s.\n:::\n\n", id, attributes, id)
	}
	work := task("work", `role="implementer"`)
	document := rig.document(t, strings.Join([]string{
		work,
		task("nobody", `owner="alice"`),
		task("detail", `parent="`+block("work")+`"`),
		task("waits-for-detail", `role="implementer" needs="`+block("detail")+`"`),
		task("acting-detail", `role="implementer" parent="`+block("work")+`"`),
		task("one", `parent="`+block("two")+`"`),
		task("two", `parent="`+block("one")+`"`),
	}, ""))
	before := apitest.EventHead(t, rig.Database)
	refused := apitest.WantStatus(t, "select a document that cannot run", rig.register(t, architect, uuid.NewString(), document, nil), http.StatusBadRequest)
	for _, want := range []string{
		"PLAN_INPUT",
		"Task nobody needs one role",
		"Task waits-for-detail names detail in needs, which is a detail of another task",
		"Block acting-detail is a detail of another task and cannot name a role",
		"Block one stands under itself",
	} {
		if !strings.Contains(refused.Body.String(), want) {
			t.Errorf("the refusal does not say %q:\n%s", want, refused.Body.String())
		}
	}
	empty := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", "# Notes\n\nNo task here.\n")
	apitest.WantStatus(t, "select a document without a task", rig.register(t, architect, uuid.NewString(), empty.ID, nil), http.StatusBadRequest)
	apitest.WantStatus(t, "give the tasks twice", rig.register(t, architect, uuid.NewString(), document, map[string]any{
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
	}), http.StatusBadRequest)
	apitest.WantStatus(t, "name no document", rig.register(t, architect, uuid.NewString(), document, map[string]any{
		"artifact_id": "", "version": 0,
	}), http.StatusBadRequest)
	for _, row := range apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key) {
		if row.ID > before {
			t.Fatalf("a refused selection recorded plan event %d", row.ID)
		}
	}
}

// Until a team takes the plan task, the issue's own current architect selects its plan, and no other session does.
func TestOnlyTheCurrentArchitectSelectsAnUntakenPlan(t *testing.T) {
	t.Parallel()
	rig := newPlanFromDocumentRig(t)
	rig.starts(t)
	earlier := rig.architect(t, rig.TaskWorkflowRig, "session-earlier-architect")
	current := rig.architect(t, rig.TaskWorkflowRig, "session-architect")
	worker := rig.Worker(t, "session-worker")
	document := rig.document(t, oneTaskPlan)
	for name, caller := range map[string]testserver.TourCaller{"an earlier architect": earlier, "a worker": worker} {
		apitest.WantStatus(t, name+" selects the plan", rig.register(t, caller, uuid.NewString(), document, nil), http.StatusForbidden)
	}
	apitest.WantStatus(t, "the current architect selects the plan", rig.register(t, current, uuid.NewString(), document, nil), http.StatusOK)
}

// The nearest architect above a child plans it until the child has an architect of its own.
func TestTheArchitectAbovePlansAChildWithoutItsOwnArchitect(t *testing.T) {
	t.Parallel()
	rig := newPlanFromDocumentRig(t)
	parent := rig.beside(t, "The parent of the work")
	above := rig.architect(t, parent, "session-parent-architect")
	document := rig.document(t, oneTaskPlan)
	apitest.WantStatus(t, "an architect of another issue selects the plan",
		rig.register(t, above, uuid.NewString(), document, nil), http.StatusForbidden)
	apitest.WantStatus(t, "attach the child to its parent", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)

	plan := uuid.NewString()
	apitest.WantStatus(t, "the architect above plans the child", rig.register(t, above, plan, document, nil), http.StatusOK)
	rig.starts(t)
	apitest.WantStatus(t, "the architect above plans the running child",
		rig.register(t, above, plan, document, map[string]any{"generation": 2}), http.StatusOK)
	own := rig.architect(t, rig.TaskWorkflowRig, "session-architect")
	apitest.WantStatus(t, "the architect above plans a child that has its own architect",
		rig.register(t, above, plan, document, map[string]any{"generation": 3}), http.StatusForbidden)
	apitest.WantStatus(t, "the child's own architect plans it",
		rig.register(t, own, plan, document, map[string]any{"generation": 3}), http.StatusOK)
}
