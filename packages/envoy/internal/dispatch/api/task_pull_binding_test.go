package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
			rig := newTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const number = 73
			rig.serveRepositoryRead(repo)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			writeHead(t, rig.database, repo, number, taskWorkflowHead, "open", rig.issue.Key)
			selected := func() model.PlanRecord {
				t.Helper()
				response := rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil)
				return decodeBody[struct{ Plan model.PlanRecord }](t, wantStatus(t, "read the selected plan", response, http.StatusOK)).Plan
			}
			if example.read {
				seedExec(t, rig.database, "read the repository of the branch", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					select repo, number, head_sha, event_at, $3, $4 from pull_request_heads
					where repo = $1 and number = $2`, repo, number, rig.issue.Key, example.sourceHead)
			}
			rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			original := selected().ID
			id := uuid.NewString()
			response := rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			wantStatus(t, "select the plan for an existing pull request", response, example.want)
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
			response = rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
				"source": "default", "generation": 3,
				"tasks": []map[string]any{{"id": "second-task", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			wantStatus(t, "select a second task for the same pull request", response, http.StatusBadRequest)
			if selected().ID != id {
				t.Fatalf("the conflicting second binding moved the selected plan away from %s", id)
			}
		})
	}
}
