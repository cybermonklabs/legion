//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTaskPlanBindsOnlyAReadHeadInItsSourceRepository(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name       string
		read       bool
		sourceHead bool
		want       int
	}{
		{name: "read source branch", read: true, sourceHead: true, want: http.StatusOK},
		{name: "read fork branch", read: true, want: http.StatusBadRequest},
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
			if example.read {
				apitest.SeedExec(t, rig.Database, "read the repository of the branch", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
						verified_pull_repository_id, verified_pull_request_id)
					select repo, number, head_sha, event_at, $3, $4, pull_repository_id, pull_request_id from pull_request_heads
					where repo = $1 and number = $2`, repo, number, rig.Issue.Key, example.sourceHead)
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
