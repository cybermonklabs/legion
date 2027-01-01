//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASaveOfAPlanAndANewIssueWithALinkDoNotDeadlock saves a plan of two pull requests while the release before creates an
// issue. The first pull request cites the link of the issue and the second names its key, which the create takes first.
func TestASaveOfAPlanAndANewIssueWithALinkDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo, link = "acme/widgets", "https://github.com/acme/widgets/issues/60"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	created := project + "-900"
	cites, names := knowsHead(t, rig, repo, 72, "open"), knowsHead(t, rig, repo, 73, "open")
	cites["id"], names["id"] = "cites", "names"
	apitest.SeedExec(t, rig.Database, "cite the link in the first pull request", `
		insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
		values ($1, 72, 'Work', 'https://github.com/' || $1 || '/pull/72', 'octocat', '{}', array[$2::text], '{}', '{}')`, repo, link)
	apitest.SeedExec(t, rig.Database, "name the issue in the second pull request", `
		update pull_request_heads set title = $2 where repo = $1 and number = 73`, repo, created+": work")

	create, answered, response, ended := savesBeside(t, rig, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, 900, 'New work', 'todo', '{"kind":"system","id":"test"}', '900')`, created, project)
		return err
	}, cites, names)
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
