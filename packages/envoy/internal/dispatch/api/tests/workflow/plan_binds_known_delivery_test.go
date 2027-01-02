//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPlanBindsAKnownHeadAndItsUnattributedDeliveryOnAReusedConnection(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	handler, _ := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	var tasks []map[string]any
	for round, number := range []int{73, 74} {
		apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", "")
		apitest.SeedExec(t, rig.Database, "record the known head's source repository", `
			insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
				verified_pull_repository_id, verified_pull_request_id)
			select repo, number, head_sha, event_at, $3, true, pull_repository_id, pull_request_id from pull_request_heads where repo=$1 and number=$2`, repo, number, rig.Issue.Key)
		apitest.SeedExec(t, rig.Database, "store an unattributed delivery", `
			insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ($1, $2, 'Work', $3, 'octocat', now())`, repo, number, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
		tasks = append(tasks, map[string]any{"id": fmt.Sprintf("verify-%d", number), "role": "reviewer", "repository": repo, "pull_request": number})
		request := rig.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": round + 1, "tasks": tasks,
		})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		apitest.WantStatus(t, "bind the known head and follow its delivery", response, http.StatusOK)
		var credited *string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select issue_key from delivery_pull_requests where repo=$1 and number=$2`, repo, number).Scan(&credited); err != nil || credited == nil || *credited != rig.Issue.Key {
			t.Errorf("round %d left delivery credit %v, error %v, want %s", round+1, credited, err, rig.Issue.Key)
		}
		if current := apitest.DecodeBody[model.PlanRecord](t, response); len(current.Tasks) != round+1 {
			t.Errorf("round %d selected %d tasks, want %d", round+1, len(current.Tasks), round+1)
		}
	}
}
