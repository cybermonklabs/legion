//go:build testhooks

package legion_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createsIssue(key, project string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, 900, 'New work', 'todo', '{"kind":"system","id":"test"}', '900')`, key, project)
		return err
	}
}

// TestASaveOfAPlanAndANewIssueWithALinkDoNotDeadlock saves a plan of two pull requests that Dispatch does not know yet, while
// another server creates an issue. The first pull request cites the link of the issue and the second names its key, which
// the create takes first.
func TestASaveOfAPlanAndANewIssueWithALinkDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo, link = "acme/widgets", "https://github.com/acme/widgets/issues/60"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	created := project + "-900"
	for number, title := range map[int]string{72: "Work", 73: created + ": work"} {
		repositoryID, pullID := apitest.TestPullIDs(repo, number)
		repository := map[string]any{"id": repositoryID, "full_name": repo}
		rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]any{
				"id": pullID, "number": number, "title": title, "body": "", "state": "open", "user": map[string]any{"login": "octocat"},
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T01:00:00Z",
				"head": map[string]any{"ref": "work", "sha": fmt.Sprintf("%040x", number), "repo": repository},
				"base": map[string]any{"ref": "main", "sha": apitest.OriginalPullBaseCommit, "repo": repository},
			})
		})
	}
	apitest.SeedExec(t, rig.Database, "cite the link in the first pull request", `
		insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
		values ($1, 72, 'Work', 'https://github.com/' || $1 || '/pull/72', 'octocat', '{}', array[$2::text], '{}', '{}')`, repo, link)
	create, answered, response, ended := savesBeside(t, rig, createsIssue(created, project), map[string]any{"id": "cites", "role": "reviewer", "repository": repo, "pull_request": 72},
		map[string]any{"id": "names", "role": "reviewer", "repository": repo, "pull_request": 73})
	if ended {
		t.Fatalf("the save answered %d %s beside the open create of the issue that a pull request names", response.Code, response.Body.String())
	}
	var early int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and granted and mode = 'ShareLock'
		and classid = $1 and database = (select oid from pg_database where datname = current_database())`, store.ValueLockNamespace).Scan(&early); err != nil {
		t.Fatal(err)
	}
	if early != 0 {
		t.Errorf("the save waits for the new issue and holds %d locks on addresses, want none", early)
	}
	if _, err := create.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, created, link); err != nil {
		t.Fatalf("store the link of the new issue beside the save: %v", err)
	}
	if err := create.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "save the plan", testwait.Receive(t, "the plan after the create committed", answered), http.StatusOK)
}

// A pull request that Dispatch knows is only bound. That leaves a mark, which a worker settles, so the save takes no lock that
// a new issue holds.
func TestASaveOfAPlanOfAKnownPullRequestDoesNotWaitForTheIssueThatItNames(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	created := project + "-900"
	known := knowsHead(t, rig, repo, 73, "open")
	apitest.SeedExec(t, rig.Database, "name the issue in the pull request", `update pull_request_heads set title = $2 where repo = $1 and number = 73`, repo, created+": work")
	create, _, response, ended := savesBeside(t, rig, createsIssue(created, project), known)
	if !ended {
		t.Fatal("the save waits for the new issue")
	}
	apitest.WantStatus(t, "save the plan beside the open create", response, http.StatusOK)
	if err := create.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}
