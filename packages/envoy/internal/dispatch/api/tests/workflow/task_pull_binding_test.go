//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTaskPlanBindsOnlyAReadHeadInItsSourceRepository(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name     string
		headRepo string
		want     int
	}{
		{name: "read source branch", headRepo: "acme/widgets", want: http.StatusOK},
		{name: "read fork branch", headRepo: "fork/widgets", want: http.StatusBadRequest},
		{name: "unread branch", want: http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const number = 73
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			selected := func() model.PlanRecord {
				t.Helper()
				response := rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
				return apitest.DecodeBody[struct{ Plan model.PlanRecord }](t, apitest.WantStatus(t, "read the selected plan", response, http.StatusOK)).Plan
			}
			if example.headRepo != "" {
				storetest.StoreHeadRepository(t, rig.Database.Pool, repo, number, example.headRepo)
			}
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			original := selected().ID
			id := uuid.NewString()
			response := rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			apitest.WantStatus(t, "select the plan for an existing pull request", response, example.want)
			got := selected()
			if example.want != http.StatusOK {
				if got.ID != original {
					t.Fatalf("refused binding changed the selected plan from %s to %s", original, got.ID)
				}
				return
			}
			if got.ID != id || len(got.Tasks) != 1 || got.Tasks[0].PullRequest != number || got.Tasks[0].Role != "reviewer" {
				t.Fatalf("selected plan = %+v, want one reviewer of existing pull request %s#%d", got, repo, number)
			}
			response = rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 3,
				"tasks": []map[string]any{{"id": "second-task", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			apitest.WantStatus(t, "select a second task for the same pull request", response, http.StatusBadRequest)
			if selected().ID != id {
				t.Fatalf("the conflicting second binding moved the selected plan away from %s", id)
			}
		})
	}
}
