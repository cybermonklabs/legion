//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// A row that a result's commit read made gives no pull request's identity until GitHub is read
// again (pull_request_commit_read_heads). A plan that binds the pull request reads it, and that
// read ends the mark in the plan's own transaction: the plan binds the pull request by GitHub's
// ids, and a plan refused after the read leaves the mark. The mark of another pull request stays.
func TestAPlanBindsAPullRequestWhoseRowAResultsCommitReadMade(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	repositoryID, pullID := apitest.TestPullIDs(repo, 73)
	for _, test := range []struct {
		name       string
		unrecorded bool
		wantStatus int
		wantReason string
		wantMarks  []int
		wantBound  []int64
	}{
		{name: "the plan is saved", wantStatus: http.StatusOK, wantMarks: []int{74}, wantBound: []int64{pullID}},
		{name: "the plan is refused after its read", unrecorded: true, wantStatus: http.StatusBadRequest,
			wantReason: "recorded no GitHub repository id", wantMarks: []int{73, 74}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			if !test.unrecorded {
				rig.ServeRepositoryRead(repo)
			}
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			at := time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)
			apitest.SeedExec(t, rig.Database, "store the head a result's commit read wrote, with GitHub's ids", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
					verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id)
				values ($1, 73, $2, 'deps/x', 'main', 'open', $3, $3, $1, $2, $3, $4, $5)`,
				repo, apitest.TaskWorkflowHead, at, repositoryID, pullID)
			apitest.SeedExec(t, rig.Database, "mark it and another pull request as a commit read's", `
				insert into pull_request_commit_read_heads (repo, number) values ($1, 73), ($1, 74)`, repo)
			calls := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 1,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			})
			apitest.WantStatus(t, "select a plan naming a pull request whose row a commit read made", response, test.wantStatus)
			if !strings.Contains(response.Body.String(), test.wantReason) {
				t.Errorf("the plan's answer = %s, want %q", response.Body, test.wantReason)
			}
			if calls.Load() == 0 {
				t.Error("the plan did not read from GitHub the pull request whose row a commit read made")
			}
			rows, err := rig.Database.Pool.Query(t.Context(), `select number from pull_request_commit_read_heads where repo = $1 order by number`, repo)
			if err != nil {
				t.Fatal(err)
			}
			if marks, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(marks, test.wantMarks) {
				t.Errorf("the commit read marks of %s are %v, %v; want %v", repo, marks, err, test.wantMarks)
			}
			rows, err = rig.Database.Pool.Query(t.Context(), `
				select original_pull_request_id from workflow_task_pull_requests where repo = $1 and number = 73`, repo)
			if err != nil {
				t.Fatal(err)
			}
			if bound, err := pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil || !slices.Equal(bound, test.wantBound) {
				t.Errorf("the plan bound %s#73 by the pull request ids %v, %v; want %v", repo, bound, err, test.wantBound)
			}
		})
	}
}
