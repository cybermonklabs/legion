//go:build testhooks

package asks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestPlanDocumentWritesRequireTheCurrentPlanHolder(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	const original = "The original plan paragraph."
	official := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", original)
	selected := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "workflow.md", original+"\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
	notes := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "notes.md", original)
	apitest.WantStatus(t, "select the workflow document by version", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)

	edit := func(t *testing.T, actor testserver.TourCaller, document, text string, status int) {
		t.Helper()
		request := source.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + document + "/edits"}}),
			testserver.TourRequest{As: actor, Body: map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
			}}, "")
		response := source.Serve(request)
		if response.Code != status {
			t.Errorf("edit %s as %s%s got %d, want %d: %s", document, actor.Login, actor.Token, response.Code, status, response.Body.String())
		}
		if stored := apitest.StoredDocumentText(t, source.Database, document); strings.Contains(stored, text) != (status == http.StatusOK) {
			t.Errorf("stored text after edit to %s as %s%s = %q, want %q present: %t", document, actor.Login, actor.Token, stored, text, status == http.StatusOK)
		}
	}
	edit(t, testserver.TourPerson("alice"), official.ID, "Written before plan custody.", http.StatusOK)

	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	contributor, contributingTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	planRevision := func() int64 {
		t.Helper()
		workflow := apitest.DecodeBody[api.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source workflow",
			source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if workflow.PlanCustody == nil || workflow.PlanCustody.ReadinessRevision < 1 {
			t.Fatalf("no plan task in the source workflow: %+v", workflow)
		}
		return workflow.PlanCustody.ReadinessRevision
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source plan",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon,
			apitest.OutsideTaskTakeBody(holder.Issue.Key, team, planRevision(), "acme/source", "planner")), http.StatusOK))
	tasks := source.Snapshot(t).Plan.Tasks
	if len(tasks) != 1 || tasks[0].ID != "work" || tasks[0].BlockID == "" {
		t.Fatalf("the selected plan has no block identity for its implementation task: %+v", tasks)
	}
	taskKey := tasks[0].BlockID
	contribution := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take an implementation task on the same source issue",
		source.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take", contributor.Daemon,
			apitest.OutsideTaskTakeBody(contributor.Issue.Key, contributingTeam, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	if grant.Attempt == "" || contribution.Attempt == "" || grant.Attempt == contribution.Attempt {
		t.Fatalf("want distinct plan and implementation grants, got %+v and %+v", grant, contribution)
	}
	previous := holder.Worker(t, "session-architect")
	apitest.WantStatus(t, "replace the architect of the plan holder", holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": "session-plan-replacement"}}}), http.StatusOK)
	current := holder.Worker(t, "session-plan-replacement")
	worker := contributor.Worker(t, "session-plan-contributor")
	apitest.WantStatus(t, "confirm the contributor's implementation on the source issue",
		source.Call(t, http.MethodPut, "/runs/"+contribution.Attempt+"/launches/1", contributor.Daemon, map[string]any{
			"team_run": contributingTeam, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": source.LaunchRevision(t, contribution.Attempt),
		}), http.StatusOK)
	apitest.WantStatus(t, "the contributor can work the exact implementation attempt",
		source.Call(t, http.MethodGet, "/runs/"+contribution.Attempt+"/launches/1?task="+url.QueryEscape(taskKey), worker, nil), http.StatusOK)

	t.Run("contributor cannot edit the official role", func(t *testing.T) {
		edit(t, worker, official.ID, "A contributor edits the official plan.", http.StatusForbidden)
	})
	t.Run("contributor cannot edit the selected source", func(t *testing.T) {
		edit(t, worker, selected.ID, "A contributor edits the selected source.", http.StatusForbidden)
	})
	t.Run("unrelated same-issue notes retain their own authority", func(t *testing.T) {
		edit(t, worker, notes.ID, "A contributor edits separate notes.", http.StatusOK)
	})
	t.Run("replaced architect cannot edit", func(t *testing.T) {
		edit(t, previous, official.ID, "The replaced architect edits the official plan.", http.StatusForbidden)
	})
	t.Run("current holder edits both plan documents", func(t *testing.T) {
		edit(t, current, official.ID, "The holder revises the official plan.", http.StatusOK)
		edit(t, current, selected.ID, "The holder revises the selected source.", http.StatusOK)
	})

	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the holder's plan attempt", source.Call(t, http.MethodPost, "/tasks/@plan/release/close", testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	t.Run("closed grant cannot edit", func(t *testing.T) {
		edit(t, current, official.ID, "An architect edits after the grant closes.", http.StatusConflict)
	})
	apitest.WantStatus(t, "release the plan after confirming there are no planner launches", source.Call(t, http.MethodPost, "/tasks/@plan/release/open", testserver.TourPerson("alice"),
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	t.Run("released grant does not restore earlier write access", func(t *testing.T) {
		edit(t, current, selected.ID, "An architect edits after the grant opens.", http.StatusConflict)
		edit(t, testserver.TourPerson("alice"), official.ID, "Edit before anyone takes the released plan.", http.StatusConflict)
	})
}
