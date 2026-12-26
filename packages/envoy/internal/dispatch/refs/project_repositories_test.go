package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProjectRepositoriesAreTheRepositoriesItsIssuesResolveTo(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t, `
		insert into issues (key, project_key, number, title, status, parent_key, repo, created_by, rank, closed_at) values
			('WID-1', 'WID', 1, 'Names a repository', 'todo', null, 'acme/gadgets', '{"kind":"user","id":"alice"}', '00000001', null),
			('WID-2', 'WID', 2, 'Inherits it', 'in_progress', 'WID-1', null, '{"kind":"user","id":"alice"}', '00000002', null),
			('WID-3', 'WID', 3, 'Takes the default', 'todo', null, null, '{"kind":"user","id":"alice"}', '00000003', null),
			('WID-4', 'WID', 4, 'Closed, in another case', 'done', null, 'Other/Thing', '{"kind":"user","id":"alice"}', '00000004', now()),
			('OTH-1', 'OTH', 1, 'Another project''s', 'todo', null, 'other/elsewhere', '{"kind":"user","id":"alice"}', '00000001', null),
			('WID-5', 'WID', 5, 'Under another project', 'todo', 'OTH-1', null, '{"kind":"user","id":"alice"}', '00000005', null),
			('WID-6', 'WID', 6, 'The same repository again', 'todo', null, 'ACME/Gadgets', '{"kind":"user","id":"alice"}', '00000006', null),
			('WID-7', 'WID', 7, 'A hyphen', 'todo', null, 'acme/web-ui', '{"kind":"user","id":"alice"}', '00000007', null),
			('WID-8', 'WID', 8, 'No hyphen', 'todo', null, 'acme/webapp', '{"kind":"user","id":"alice"}', '00000008', null)`)

	got, err := ProjectRepositories(context.Background(), database.Pool, "WID")
	if err != nil {
		t.Fatalf("read WID's repositories: %v", err)
	}
	want := []string{"acme/gadgets", "acme/web-ui", "acme/webapp", "acme/widgets", "other/thing"}
	if !slices.Equal(got, want) {
		t.Errorf("WID's repositories are %q, want %q", got, want)
	}
}

func TestProjectRepositoriesHoldTheRepositoriesOfTheirIssuesPullRequests(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('WID-1', 'WID', 1, 'Takes the default', 'todo', '{"kind":"user","id":"alice"}', '00000001'),
			('OTH-1', 'OTH', 1, 'Another project''s', 'todo', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('Acme/Heads', 1, '1111111111111111111111111111111111111111', 'closed', 'WID-1'),
			('other/heads', 2, '2222222222222222222222222222222222222222', 'open', 'OTH-1'),
			('nobody/heads', 3, '3333333333333333333333333333333333333333', 'merged', null)`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key) values
			('acme/merged', 4, 'Merged', 'https://example.test/pull/4', 'alice', now(), 'WID-1'),
			('other/merged', 5, 'Merged', 'https://example.test/pull/5', 'alice', now(), 'OTH-1')`,
		`insert into issue_external_links (issue_key, url, kind) values
			('WID-1', 'https://GitHub.com/Acme/Linked/pull/7', 'url'),
			('WID-1', 'https://github.com/acme/issue-only/issues/8', 'github_issue'),
			('WID-1', 'https://example.com/acme/elsewhere/pull/9', 'url'),
			('WID-1', 'https://github.com/acme/../pull/11', 'url'),
			('OTH-1', 'https://github.com/other/linked/pull/10', 'url')`)

	got, err := ProjectRepositories(context.Background(), database.Pool, "WID")
	if err != nil {
		t.Fatalf("read WID's repositories: %v", err)
	}
	want := []string{"acme/heads", "acme/linked", "acme/merged", "acme/widgets"}
	if !slices.Equal(got, want) {
		t.Errorf("WID's repositories are %q, want %q", got, want)
	}
}

func TestProjectRepositoriesLeaveOutAParentsPullRequestReadThroughAFork(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, repo, created_by, rank) values
			('WID-1', 'WID', 1, 'Upstream work', 'todo', 'acme/fork', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key, read_via) values
			('Upstream/Widgets', 22415, '1111111111111111111111111111111111111111', 'open', 'WID-1', 'acme/fork'),
			('acme/attributed', 7, '2222222222222222222222222222222222222222', 'open', 'WID-1', null)`)

	got, err := ProjectRepositories(context.Background(), database.Pool, "WID")
	if err != nil {
		t.Fatalf("read WID's repositories: %v", err)
	}
	want := []string{"acme/attributed", "acme/fork"}
	if !slices.Equal(got, want) {
		t.Errorf("WID's repositories are %q, want %q: a parent's pull request read through a fork names no repository of the project", got, want)
	}
}

func TestProjectRepositoriesOfAProjectWhoseIssuesResolveToNoneAreEmpty(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into projects (key, name, default_assignee) values ('BARE', 'BARE project', 'alice'), ('NONE', 'NONE project', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('BARE-1', 'BARE', 1, 'Names nothing', 'todo', '{"kind":"user","id":"alice"}', '00000001')`)
	for _, project := range []string{"BARE", "NONE", "NOT-HELD"} {
		got, err := ProjectRepositories(context.Background(), database.Pool, project)
		if err != nil {
			t.Fatalf("read %s's repositories: %v", project, err)
		}
		if got == nil || len(got) != 0 {
			t.Errorf("%s's repositories are %#v, want an empty list that is not nil", project, got)
		}
	}
}

func TestProjectRepositoriesRefuseAProjectWithAChainTheWalkCannotFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	atCap := newIssueRepoChain(t, issueRepoCap+1)
	if got, err := ProjectRepositories(ctx, atCap.Pool, "CORE"); err != nil || !slices.Equal(got, []string{issueRepoChainDefault}) {
		t.Fatalf("a chain of %d links: %q, %v; want [%s]", issueRepoCap, got, err, issueRepoChainDefault)
	}

	pastCap := newIssueRepoChain(t, issueRepoCap+2)
	got, err := ProjectRepositories(ctx, pastCap.Pool, "CORE")
	if err == nil || got != nil {
		t.Fatalf("a chain of %d links: %q, %v; want an error and no list", issueRepoCap+1, got, err)
	}
	pastKey := fmt.Sprintf("CORE-%d", issueRepoCap+2)
	if !strings.Contains(err.Error(), pastKey) || !strings.Contains(err.Error(), "its parent chain is deeper than") {
		t.Errorf("the refusal %q names neither %s nor the chain's depth", err, pastKey)
	}

	looped := newIssueRepoChain(t, 2)
	if _, err := looped.Pool.Exec(ctx, `update issues set parent_key = 'CORE-2' where key = 'CORE-1'`); err != nil {
		t.Fatalf("loop the chain: %v", err)
	}
	if got, err := ProjectRepositories(ctx, looped.Pool, "CORE"); err == nil || got != nil {
		t.Errorf("a looped chain: %q, %v; want an error and no list", got, err)
	}
}

func newProjectRepositoriesGround(t *testing.T, statements ...string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "WID")
	createReferenceProject(t, tx, "OTH")
	if _, err := tx.Exec(ctx, `update projects set default_repo = 'acme/widgets' where key = 'WID'`); err != nil {
		t.Fatalf("set WID's default repository: %v", err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("write the fixture: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	return database
}
