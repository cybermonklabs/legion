package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPlanBindsAKnownHeadAndItsUnattributedDeliveryOnAReusedConnection(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	handler, _ := oneConnectionHandler(t, rig.served.deps)
	var tasks []map[string]any
	for round, number := range []int{73, 74} {
		writeHead(t, rig.database, repo, number, taskWorkflowHead, "open", "")
		seedExec(t, rig.database, "record the known head's source repository", `
			insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
			select repo, number, head_sha, event_at, $3, true from pull_request_heads where repo=$1 and number=$2`, repo, number, rig.issue.Key)
		seedExec(t, rig.database, "store an unattributed delivery", `
			insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
			values ($1, $2, 'Work', $3, 'octocat', now())`, repo, number, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
		tasks = append(tasks, map[string]any{"id": fmt.Sprintf("verify-%d", number), "role": "reviewer", "repository": repo, "pull_request": number})
		request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "default", "generation": round + 1, "tasks": tasks,
		})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		wantStatus(t, "bind the known head and follow its delivery", response, http.StatusOK)
		var credited *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select issue_key from delivery_pull_requests where repo=$1 and number=$2`, repo, number).Scan(&credited); err != nil || credited == nil || *credited != rig.issue.Key {
			t.Errorf("round %d left delivery credit %v, error %v, want %s", round+1, credited, err, rig.issue.Key)
		}
		if current := decodeBody[model.PlanRecord](t, response); len(current.Tasks) != round+1 {
			t.Errorf("round %d selected %d tasks, want %d", round+1, len(current.Tasks), round+1)
		}
	}
}
