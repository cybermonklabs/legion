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

// A project's repositories are the repositories its issues resolve to, each by IssueRepository's
// rule, every status alike: WID-1's own acme/gadgets, which WID-2 under it inherits and WID-6
// names as ACME/Gadgets; WID-3's project default acme/widgets; WID-4's other/thing, written in
// another case on a closed issue; and WID-7's and WID-8's acme/web-ui and acme/webapp, which a
// byte-wise sort orders the other way round from a collation that skips the hyphen. WID-5 sits
// under OTH-1, which names other/elsewhere, and takes its own project's default; OTH-1's
// repository is no repository of WID's. Each is answered once, in lower case, sorted byte by
// byte.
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

// A project's repositories hold the repositories of its issues' pull requests too, so a role's
// pull requests in another repository than its issue's are inside them: beside the project's default
// (acme/widgets) and an issue's own (acme/own), a stored pull request attributed to an issue of the
// project, in any state (pull_request_heads' Acme/Heads, closed), and a pull request an issue of the
// project links (https://GitHub.com/Acme/Linked/pull/7), each in lower case. The control adds nothing: a pull
// request attributed to, or linked from, an issue of another project (other/heads, other/linked); a
// pull request attributed to no issue (nobody/heads); a link naming an issue, one naming another
// host, and one naming the repository `..`.
func TestProjectRepositoriesHoldTheRepositoriesOfTheirIssuesPullRequests(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, repo, created_by, rank) values
			('WID-1', 'WID', 1, 'Takes the default', 'todo', null, '{"kind":"user","id":"alice"}', '00000001'),
			('WID-2', 'WID', 2, 'Names its own', 'todo', 'acme/own', '{"kind":"user","id":"alice"}', '00000002'),
			('OTH-1', 'OTH', 1, 'Another project''s', 'todo', null, '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('Acme/Heads', 1, '1111111111111111111111111111111111111111', 'closed', 'WID-1'),
			('other/heads', 2, '2222222222222222222222222222222222222222', 'open', 'OTH-1'),
			('nobody/heads', 3, '3333333333333333333333333333333333333333', 'merged', null)`,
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
	want := []string{"acme/heads", "acme/linked", "acme/own", "acme/widgets"}
	if !slices.Equal(got, want) {
		t.Errorf("WID's repositories are %q, want %q", got, want)
	}
}

// A row of the delivery record that ties a pull request to an issue of the project adds no
// repository to the project's. A link of the issue adds it.
func TestProjectRepositoriesLeaveOutARepositoryThatOnlyTheDeliveryRecordTies(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('WID-1', 'WID', 1, 'Takes the default', 'todo', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key) values
			('Acme/Recorded', 4, 'Merged', 'https://github.com/acme/recorded/pull/4', 'alice', now(), 'WID-1')`)
	requireRepositories := func(when string, want ...string) {
		t.Helper()
		got, err := ProjectRepositories(t.Context(), database.Pool, "WID")
		if err != nil {
			t.Fatalf("read WID's repositories: %v", err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, WID's repositories are %q, want %q", when, got, want)
		}
	}

	requireRepositories("with a row of the delivery record alone", "acme/widgets")
	if _, err := database.Pool.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind)
		values ('WID-1', 'https://github.com/acme/recorded/pull/4', 'url')`); err != nil {
		t.Fatalf("link the pull request from WID-1: %v", err)
	}
	requireRepositories("once WID-1 links the pull request", "acme/recorded", "acme/widgets")
}

// A pull request of a fork's parent, which Dispatch keeps under the parent's own repository with
// the fork as its head repository (head_repo; read_via too where the App is not installed on the
// parent, and read_via alone on a row the release before wrote), adds no repository to the project
// of the issue it is attributed to, whether the App is installed on the parent or not: the broker
// holds a credential's repositories to this list, so listing the parent would let a role ask for a
// token of a repository its project does not own. Its merged delivery row, which names the fork as
// its attribution_head_repo, adds none either, as no row of the delivery record does. The issue's
// own repository, the fork, is listed as before. The control is a pull request whose head is its
// own repository's (head_repo null, or head_repo its own key in another case), which is listed.
func TestProjectRepositoriesLeaveOutAParentsPullRequestReadThroughAFork(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, repo, created_by, rank) values
			('WID-1', 'WID', 1, 'Upstream work', 'todo', 'acme/fork', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key, head_repo, head_repo_id, read_via) values
			('Upstream/Installed', 22417, '5555555555555555555555555555555555555555', 'open', 'WID-1', 'acme/fork', 4242, null),
			('Upstream/InstalledMerged', 22418, '6666666666666666666666666666666666666666', 'merged', 'WID-1', 'Acme/Fork', 4242, null),
			('Upstream/Widgets', 22415, '1111111111111111111111111111111111111111', 'open', 'WID-1', 'acme/fork', 4242, 'acme/fork'),
			('Upstream/Gadgets', 22416, '3333333333333333333333333333333333333333', 'merged', 'WID-1', null, null, 'acme/fork'),
			('acme/attributed', 7, '2222222222222222222222222222222222222222', 'open', 'WID-1', null, null, null),
			('acme/own', 9, '7777777777777777777777777777777777777777', 'open', 'WID-1', 'Acme/Own', 77, null),
			('acme/merged', 8, '4444444444444444444444444444444444444444', 'merged', 'WID-1', null, null, null)`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_head_repo) values
			('upstream/installedmerged', 22418, 'Merged', 'https://example.test/pull/22418', 'alice', now(), 'WID-1', 'acme/fork'),
			('upstream/gadgets', 22416, 'Merged', 'https://example.test/pull/22416', 'alice', now(), 'WID-1', 'acme/fork'),
			('acme/merged', 8, 'Merged', 'https://example.test/pull/8', 'alice', now(), 'WID-1', 'acme/merged')`)

	got, err := ProjectRepositories(context.Background(), database.Pool, "WID")
	if err != nil {
		t.Fatalf("read WID's repositories: %v", err)
	}
	want := []string{"acme/attributed", "acme/fork", "acme/merged", "acme/own"}
	if !slices.Equal(got, want) {
		t.Errorf("WID's repositories are %q, want %q: a parent's pull request whose head is the fork's names no repository of the project", got, want)
	}
}

// A project none of whose issues resolves to a repository answers an empty list, never nil: one
// with no issues, one whose issues name none and whose project has no default, and a key no
// project has, which holds no issue either (whether Dispatch holds the project is its caller's
// question).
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

// One issue whose parent chain the walk cannot finish makes the whole read an error, never a
// shorter list: a chain one link past the cap, and a loop. The chain at the cap still answers the
// project's default, so the refusal is the cap's.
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

// newProjectRepositoriesGround is a database holding the projects WID, whose default repository
// is acme/widgets, and OTH, with none, and what each of statements writes besides.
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
