//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A child's read asks GitHub whether its parent's merge holds the child's work only once the read
// has decided whether it crosses names, and then under the one name it decided on (review round 9,
// finding 7). The child has no merge of its own, and its work is placed in acme/widgets with the
// repository's GitHub id. The parent's #70 merged into main at M under acme/widgets before GitHub
// renamed the repository. After the rename, #72, stored under the new name with the id, merged from
// head M into main at J, which shows the rename. The repository that took acme/widgets holds neither
// M nor the child's commit, so GitHub cannot compare them there; under the new name M holds the
// child's commit. The child's check compares with J on the renamed repository's main.
func TestAChildReadAsksWhetherItsParentsMergeHoldsItsWorkOnlyUnderTheNameItDecidedOn(t *testing.T) {
	t.Parallel()
	const (
		renamed                        = "acme/widgets-renamed"
		childCommit                    = "8888888888888888888888888888888888888888"
		intermediatePull, terminalPull = 70, 72
	)
	repositoryID := apitest.TestRepositoryIDOf(apitest.CloseRepo)
	child, github := testserver.NewAfterMergeCloseRig(t, "RNACD")
	parent := child
	parent.Issue = apitest.IssueOfProject(t, child.Handler, child.Project, "The parent delivering the child's work", apitest.CloseDocumentCheck)
	terminalIssue := apitest.IssueOfProject(t, child.Handler, child.Project, "The issue owning the pull request that joined the parent's", apitest.CloseDocumentCheck)
	apitest.WantStatus(t, "attach the child", apitest.DispatchRequest(t, child.Handler, http.MethodPatch, "/api/v1/issues/"+child.Issue,
		map[string]string{"parent": parent.Issue}, "alice"), http.StatusOK)
	apitest.PublishGatedSteps(t, child.Handler, child.Project, []string{model.GatedStepCriteria})
	child.ApproveVerification(t, ":::check{#d1 when=\"after_merge\"}\nThe merge contains the child's work.\n:::\n")
	apitest.WantStatus(t, "select the child's work without a separate pull", child.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": false})},
	}), http.StatusOK)
	apitest.WantStatus(t, "select the parent's delegation and delivery", parent.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("delegate", map[string]any{"child_issue": child.Issue, "merges": false}), apitest.CloseTask("deliver", map[string]any{"merges": true})},
	}), http.StatusOK)
	apitest.SeedExec(t, child.Database, "the default branch of the new name",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, renamed)

	placement := report.Placement{Repository: apitest.CloseRepo, Revision: childCommit, RepositoryID: repositoryID}
	childAttempt, childReceipt := uuid.NewString(), uuid.NewString()
	child.SeedAttempt(t, "work", childAttempt, childReceipt, "null")
	apitest.SeedExec(t, child.Database, "accept a child result with no pull", `update workflow_run_reports
		set commit_id = $2, task_decision = 'pass', result_pull_request = null, pull_repository_id = null, pull_request_id = null
		where id = $1`, childReceipt, childCommit)
	apitest.SeedExec(t, child.Database, "place the child's work", `update workflow_run_launches
		set placement = $3 where issue_key = $1 and run_id = $2 and launch = 1`, child.Issue, childAttempt, placement)
	deliveryAttempt, deliveryReceipt := uuid.NewString(), uuid.NewString()
	parent.SeedAttempt(t, "deliver", deliveryAttempt, deliveryReceipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, intermediatePull))
	apitest.SeedExec(t, child.Database, "the parent's report holds the GitHub ids of its pull", `update workflow_run_reports
		set pull_repository_id = $2, pull_request_id = $3 where id = $1`,
		deliveryReceipt, repositoryID, apitest.TestPullID(repositoryID, intermediatePull))
	input := report.TaskDependencyResult{Issue: child.Issue, TaskKey: "default/work", Attempt: childAttempt, Repository: apitest.CloseRepo, Revision: childCommit}
	apitest.SeedExec(t, child.Database, "bind the parent's delivery to the accepted child revision", `update workflow_task_attempts
		set task = jsonb_set(task, '{dependency_inputs}', $3::jsonb) where issue_key = $1 and id = $2`,
		parent.Issue, deliveryAttempt, []report.TaskDependencyResult{input})

	observe := func(repo, issue string, number int, head, merge string) {
		t.Helper()
		at := time.Now().UTC()
		pull := delivery.PullRequestHead{Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
			BaseRef: "main", State: "merged", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
			VerifiedHeadRepository: repo, EventAt: &at, CheckedAt: &at, MergeCommitSHA: merge, MergedAt: &at,
			PullRepositoryID: repositoryID, PullRequestID: apitest.TestPullID(repositoryID, number)}
		if err := delivery.UpsertPullRequestHead(t.Context(), child.Database.Pool, api.ServerDepsForTest(child.Served).Events, pull); err != nil {
			t.Fatalf("record %s#%d for %s: %v", repo, number, issue, err)
		}
	}
	observe(apitest.CloseRepo, parent.Issue, intermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
	github.Rename(apitest.CloseRepo, renamed)
	github.ReplaceWithHistory(apitest.CloseRepo, "main", apitest.TestRepositoryIDOf("acme/gizmos"))
	github.Hold(childCommit, apitest.IntegrationCommit)
	observe(renamed, terminalIssue, terminalPull, apitest.IntegrationCommit, apitest.MergeCommit)

	d1 := apitest.ReadAfterMerge(t, child.Handler, child.Issue)["d1"]
	apitest.WantBases(t, "the child's check after #72 joined the parent's merge under the new name", d1, apitest.BranchBasis("main", apitest.MergeCommit))
}
