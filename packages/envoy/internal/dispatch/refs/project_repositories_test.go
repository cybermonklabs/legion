package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// projectRepositoryForms are the two forms of the read (ProjectRepositories): from the rows of
// issue_resolved the triggers keep, the form a server reads once the fill is done, and by the walk
// of each issue's chain, its form until then. Every test of the read holds both to one answer.
var projectRepositoryForms = []struct {
	name   string
	filled bool
}{
	{"from issue_resolved", true},
	{"by the walk", false},
}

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

	want := []string{"acme/gadgets", "acme/web-ui", "acme/webapp", "acme/widgets", "other/thing"}
	for _, form := range projectRepositoryForms {
		got, err := ProjectRepositories(context.Background(), database.Pool, "WID", form.filled)
		if err != nil {
			t.Fatalf("read WID's repositories %s: %v", form.name, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("WID's repositories %s are %q, want %q", form.name, got, want)
		}
	}
}

// A project's repositories hold the repositories of its issues' pull requests too, so a role's
// pull requests in another repository than its issue's are inside them: a stored pull request
// attributed to an issue of the project, in any state (pull_request_heads' Acme/Heads, closed,
// and delivery_pull_requests' acme/merged), and a pull request an issue of the project links
// (https://GitHub.com/Acme/Linked/pull/7), each in lower case. The control adds nothing: a pull
// request attributed to, or linked from, an issue of another project (other/heads, other/merged,
// other/linked); a pull request attributed to no issue (nobody/heads); a link naming an issue,
// one naming another host, and one naming the repository `..`.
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

	want := []string{"acme/heads", "acme/linked", "acme/merged", "acme/widgets"}
	for _, form := range projectRepositoryForms {
		got, err := ProjectRepositories(context.Background(), database.Pool, "WID", form.filled)
		if err != nil {
			t.Fatalf("read WID's repositories %s: %v", form.name, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("WID's repositories %s are %q, want %q", form.name, got, want)
		}
	}
}

// A pull request of a fork's parent, which Dispatch keeps under the parent's own repository and
// reads through the fork (read_via), adds no repository to the project of the issue it is
// attributed to: the App is installed on the parent nowhere, and the broker holds a credential's
// repositories to this list, so listing the parent would let a role ask for a token of a
// repository its project does not own. The issue's own repository, the fork, is listed as before.
// The control is the same row with no read_via, a pull request of a repository its issue's project
// holds a row of, which is listed.
func TestProjectRepositoriesLeaveOutAParentsPullRequestReadThroughAFork(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, repo, created_by, rank) values
			('WID-1', 'WID', 1, 'Upstream work', 'todo', 'acme/fork', '{"kind":"user","id":"alice"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key, read_via) values
			('Upstream/Widgets', 22415, '1111111111111111111111111111111111111111', 'open', 'WID-1', 'acme/fork'),
			('acme/attributed', 7, '2222222222222222222222222222222222222222', 'open', 'WID-1', null)`)

	for _, form := range projectRepositoryForms {
		got, err := ProjectRepositories(context.Background(), database.Pool, "WID", form.filled)
		if err != nil {
			t.Fatalf("read WID's repositories %s: %v", form.name, err)
		}
		want := []string{"acme/attributed", "acme/fork"}
		if !slices.Equal(got, want) {
			t.Errorf("WID's repositories %s are %q, want %q: a parent's pull request read through a fork names no repository of the project", form.name, got, want)
		}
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
	for _, form := range projectRepositoryForms {
		for _, project := range []string{"BARE", "NONE", "NOT-HELD"} {
			got, err := ProjectRepositories(context.Background(), database.Pool, project, form.filled)
			if err != nil {
				t.Fatalf("read %s's repositories %s: %v", project, form.name, err)
			}
			if got == nil || len(got) != 0 {
				t.Errorf("%s's repositories %s are %#v, want an empty list that is not nil", project, form.name, got)
			}
		}
	}
}

// One issue whose parent chain the walk cannot finish makes the whole read an error, never a
// shorter list: a chain one link past the cap, and a loop. The chain at the cap still answers the
// project's default, so the refusal is the cap's. issue_resolved holds the walk's too_deep for the
// issue past the cap and for both issues of the loop, so its form refuses them alike.
func TestProjectRepositoriesRefuseAProjectWithAChainTheWalkCannotFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	atCap := newIssueRepoChain(t, issueRepoCap+1)
	pastCap := newIssueRepoChain(t, issueRepoCap+2)
	looped := newIssueRepoChain(t, 2)
	if _, err := looped.Pool.Exec(ctx, `update issues set parent_key = 'CORE-2' where key = 'CORE-1'`); err != nil {
		t.Fatalf("loop the chain: %v", err)
	}
	pastKey := fmt.Sprintf("CORE-%d", issueRepoCap+2)
	for _, form := range projectRepositoryForms {
		if got, err := ProjectRepositories(ctx, atCap.Pool, "CORE", form.filled); err != nil || !slices.Equal(got, []string{issueRepoChainDefault}) {
			t.Fatalf("a chain of %d links %s: %q, %v; want [%s]", issueRepoCap, form.name, got, err, issueRepoChainDefault)
		}

		got, err := ProjectRepositories(ctx, pastCap.Pool, "CORE", form.filled)
		if err == nil || got != nil {
			t.Fatalf("a chain of %d links %s: %q, %v; want an error and no list", issueRepoCap+1, form.name, got, err)
		}
		if !strings.Contains(err.Error(), pastKey) || !strings.Contains(err.Error(), "its parent chain is deeper than") {
			t.Errorf("the refusal %s %q names neither %s nor the chain's depth", form.name, err, pastKey)
		}

		if got, err := ProjectRepositories(ctx, looped.Pool, "CORE", form.filled); err == nil || got != nil {
			t.Errorf("a looped chain %s: %q, %v; want an error and no list", form.name, got, err)
		}
	}
}

// The read ends at its own bound (ProjectRepositoriesBound), which its transaction's BEGIN carries
// (ProjectRepositoriesBegin): while another transaction holds issues ACCESS EXCLUSIVE, the read's
// statement waits for the table, and PostgreSQL ends it at its statement_timeout with SQLSTATE
// 57014 before the client's deadline (projectRepositoriesDeadline). Each form reads in a
// transaction begun as its route begins it, on a connection that has read in that form before, so
// its statement is prepared there and waits as it binds, and on one that has not read at all, so
// it waits as PostgreSQL parses it, in the round trip pgx sends before the one that runs it. The
// caller's context gives up at 6 s, past both, so a read with no bound in force at its wait
// answers its client's end instead.
func TestProjectRepositoriesEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('WID-1', 'WID', 1, 'Takes the default', 'todo', '{"kind":"user","id":"alice"}', '00000001')`)
	ctx := context.Background()
	prepared := storetest.SingleConnection(t, database)
	unprepared := storetest.SingleConnection(t, database)
	read := func(ctx context.Context, reader *store.Store, filled bool) error {
		tx, err := reader.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: ProjectRepositoriesBegin})
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		_, err = ProjectRepositories(ctx, tx, "WID", filled)
		return err
	}
	for _, form := range projectRepositoryForms {
		if err := read(ctx, prepared, form.filled); err != nil {
			t.Fatalf("read WID's repositories %s before the table is held: %v", form.name, err)
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table issues in access exclusive mode`); err != nil {
		t.Fatalf("hold issues: %v", err)
	}
	for _, connection := range []struct {
		name   string
		reader *store.Store
	}{
		{"on a connection that prepared it", prepared},
		{"on a connection that never read it", unprepared},
	} {
		for _, form := range projectRepositoryForms {
			caller, cancel := context.WithTimeout(ctx, 6*time.Second)
			started := time.Now()
			err := read(caller, connection.reader, form.filled)
			elapsed := time.Since(started)
			cancel()
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57014" || elapsed >= projectRepositoriesDeadline {
				t.Fatalf("the read %s %s beside the held table answered after %s with %v; want PostgreSQL to end it at its %s bound with 57014, before the client's %s deadline",
					form.name, connection.name, elapsed, err, ProjectRepositoriesBound, projectRepositoriesDeadline)
			}
			t.Logf("the read %s %s ended after %s with %v", form.name, connection.name, elapsed, err)
		}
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
