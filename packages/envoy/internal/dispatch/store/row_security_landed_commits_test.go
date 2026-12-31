package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ciRowsOf(t *testing.T, database *Store, repo, commit, event string, onDefaultBranch bool) {
	t.Helper()
	const received = `now(), now(), 1, 1, 'delivery'`
	changeRow(t, database, `with given as (select nextval('ci_rows') as id, $1::text as repo, $2::text as sha), run as (
			insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, on_default_branch, status, updated_at,
					first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				select id, 1, id, repo, sha, 'ci.yml', $3, case when $4 then 'main' else 'work' end, $4, 'queued', now(), `+received+` from given
		), suite as (
			insert into ci_check_suites (stub, check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				select true, id, repo, sha, `+received+` from given
		), check_run as (
			insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				select true, id, repo, sha, `+received+` from given
		), job as (
			insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				select id, repo, sha, id, 1, 'queued', `+received+` from given
		) insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
			select repo, 1, sha, 'status', id, 'success', now(), `+received+` from given`, repo, commit, event, onDefaultBranch)
}

func openUnknownCommits(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	changeRow(t, database, `create sequence ci_rows; insert into branch_commits (repo, branch, sha, on_branch)
		values ('acme/default', 'main', '`+commitNumber(0)+`', true), ('acme/default', 'main', '`+commitNumber(1)+`', true);
		update merge_window_repositories set base_sha = '`+commitNumber(1)+`' where repo = 'acme/default'`)
	storePullRequest(t, database, "acme/default", 99, "VISA-1", false)
	settleLandedCommits(t, database)
	return database
}

func commitNumber(number int) string { return fmt.Sprintf("%040x", number) }

func settleLandedCommits(t *testing.T, database *Store) {
	t.Helper()
	if left, err := database.SettleLandedCommits(t.Context()); err != nil || left != 0 {
		t.Fatalf("settle the landed commits: %d left, %v", left, err)
	}
}

func commitRowsOf(t *testing.T, database *Store, commit string) {
	t.Helper()
	ciRowsOf(t, database, "acme/default", commit, "push", false)
	changeRow(t, database, `with given as (select nextval('ci_rows') as id, $1::text as sha, $2::text as landed), hold as (
			insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
				select 'acme/default', sha, landed, true, now() from given union all select 'acme/default', landed, sha, true, now() from given
		), pull_read as (
			insert into commit_pull_reads (repo, sha, not_before) select 'acme/default', sha, now() from given
		), branch as (
			insert into branch_commits (repo, branch, sha, on_branch) select 'acme/default', 'elsewhere', sha, false from given
		), cause as (
			insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
				select 'acme/default', id, 1, sha, now(), 'unknown', '{}', '{}', false from given
		), run as (
			insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
				select 'acme/default', id, 'deploy', sha, now(), now(), 'https://github.com/acme/default/actions/runs/' || id from given
		), stacked as (
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
				select 'acme/default', 'stacked ' || sha, 'refs/heads/gh-readonly-queue/main/pr-99-x', sha from given
		) insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) select 'acme/default', 'web', sha, now(), 'route', '{}' from given`,
		commit, commitNumber(1))
}

func storeKnownCommit(t *testing.T, database *Store, commit string) {
	t.Helper()
	changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'main', $1, true)
		on conflict (repo, branch, sha) do update set on_branch = true`, commit)
}

func storeRunOfMain(t *testing.T, database *Store, commit, event string) {
	t.Helper()
	changeRow(t, database, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, on_default_branch, status, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select id, 1, id, 'acme/default', $1, 'ci.yml', $2, 'main', true, 'queued', now(), now(), now(), 1, 1, 'main' from nextval('ci_rows') id`, commit, event)
}

func rowsOfCommitSQL(commit, condition string) string {
	var reads []string
	awaiting := repositoryEventRegistry.columnsAwaitingLanding()
	for _, name := range slices.Sorted(maps.Keys(awaiting)) {
		for _, column := range awaiting[name] {
			reads = append(reads, fmt.Sprintf("select '%[1]s.%[2]s ' || count(*) from public.%[1]s where %[2]s = '%[3]s' and %[4]s having count(*) <> 0", name, column, commit, condition))
		}
	}
	return "select * from (" + strings.Join(reads, " union all ") + ") read(relation) order by relation"
}

func requireRowsOpenOnceTheirCommitIsKnown(t *testing.T, database *Store, open func(commit string) []string) {
	t.Helper()
	const first = 200
	for index, way := range []struct {
		name   string
		before func(commit string)
		learn  func(commit string, number int)
		opens  bool
		others []string
		stays  string
	}{
		{name: "nothing", learn: func(string, int) {}},
		{name: "the head of a visible pull request", learn: func(_ string, number int) { storePullRequest(t, database, "acme/default", number, "VISA-1", false) }, opens: true, stays: "merge_window_merge_groups"},
		{name: "the head of a hidden pull request", learn: func(_ string, number int) { storePullRequest(t, database, "acme/default", number, "HIDE-1", false) }},
		{name: "its record on the default branch", learn: func(commit string, _ int) { storeKnownCommit(t, database, commit) }, opens: true},
		{
			name: "a comparison that first answered no",
			before: func(commit string) {
				changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'main', $1, false)`, commit)
			},
			learn: func(commit string, _ int) { storeKnownCommit(t, database, commit) }, opens: true,
		},
		{name: "its record on a branch that GitHub names as the default one", learn: func(commit string, _ int) {
			changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'trunk', $1, true)`, commit)
			settleLandedCommits(t, database)
			changeRow(t, database, `insert into repository_default_branches (repo, default_branch, read_at) values ('acme/default', 'trunk', now())`)
			settleLandedCommits(t, database)
			changeRow(t, database, `delete from repository_default_branches`)
		}, opens: true},
		{name: "a run of the default branch", learn: func(commit string, _ int) { storeRunOfMain(t, database, commit, "push") }, opens: true},
		{name: "control: a run of a fork's branch of the same name", learn: func(commit string, _ int) { storeRunOfMain(t, database, commit, "pull_request") }},
		{name: "control: its record on another branch", learn: func(commit string, _ int) {
			changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'work', $1, true)`, commit)
		}},
		{name: "control: no mark", learn: func(commit string, _ int) {
			storeKnownCommit(t, database, commit)
			changeRow(t, database, `delete from landed_commits`)
		}, others: []string{"branch_commits.sha 1"}},
		{name: "its branch becomes the default branch", learn: func(commit string, _ int) {
			changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'next', $1, true)`, commit)
			changeRow(t, database, `update merge_window_repositories set default_branch = 'next' where repo = 'acme/default'`)
		}, opens: true},
	} {
		number := first + index
		commit := commitNumber(number)
		if way.before != nil {
			way.before(commit)
		}
		commitRowsOf(t, database, commit)
		if read := open(commit); len(read) != 0 {
			t.Errorf("before %s the rows %q are open, want none", way.name, read)
		}
		way.learn(commit, number)
		settleLandedCommits(t, database)
		every := rowsAsStored(t, database, rowsOfCommitSQL(commit, "true"))
		if len(every) != len(repositoryEventRegistry.columnsAwaitingLanding())+1 {
			t.Errorf("after %s there are the rows %q, want some in each relation", way.name, every)
		}
		want := way.others
		if way.opens {
			want = slices.DeleteFunc(slices.Clone(every), func(relation string) bool { return way.stays != "" && strings.HasPrefix(relation, way.stays) })
		}
		if read := open(commit); !slices.Equal(read, want) {
			t.Errorf("after %s the rows %q are open, want %q", way.name, read, want)
		}
	}
}

func rowsAsStored(t *testing.T, database *Store, query string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return read
}

func TestARowOfAnUnknownCommitIsStampedOnceTheCommitIsKnown(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	requireRowsOpenOnceTheirCommitIsKnown(t, database, func(commit string) []string {
		return rowsAsStored(t, database, rowsOfCommitSQL(commit, "words_unread is false and 'HIDE' <> all(target_project_keys)"))
	})
}

// TestALandingAtTheMomentOfARowLeavesTheRowOpen runs the statement and the commit of a row and of its commit's landing in
// every order. The worker starts once the landing is committed, and comes back where it left the commit.
func TestALandingAtTheMomentOfARowLeavesTheRowOpen(t *testing.T) {
	t.Parallel()
	const look = "if not pg_try_advisory_xact_lock("
	orders := []string{"rRlLw", "rlRLw", "rlLRw", "rlLwR", "lrRLw", "lrLRw", "lrLwR", "lLrRw", "lLrwR", "lLwrR"}
	for _, form := range []struct {
		name, instead string
		closed        []string
	}{
		{"with the look at the open writes", look, nil},
		{"control: without it", "if false and not pg_try_advisory_xact_lock(", []string{"rlLwR", "lrLwR"}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			database := openUnknownCommits(t)
			var settle string
			if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.settle_landed_commit'::regproc)`).Scan(&settle); err != nil || strings.Count(settle, look) != 1 {
				t.Fatalf("read the settlement (%v), which has to look once at the open writes:\n%s", err, settle)
			}
			changeRow(t, database, strings.Replace(settle, look, form.instead, 1))
			var closed []string
			for index, order := range orders {
				commit := commitNumber(300 + index)
				begin := func() pgx.Tx {
					tx, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					return tx
				}
				write := func(tx pgx.Tx, statement string) {
					if _, err := tx.Exec(t.Context(), statement, commit); err != nil {
						t.Fatalf("%s: %s: %v", order, statement, err)
					}
				}
				end := func(tx pgx.Tx) {
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatalf("%s: %v", order, err)
					}
				}
				row, landing := begin(), begin()
				for _, step := range order {
					switch step {
					case 'r':
						write(row, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('acme/default', 'web', $1, now(), 'route', '{}')`)
					case 'R':
						end(row)
					case 'l':
						write(landing, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', 'main', $1, true)`)
					case 'L':
						end(landing)
					case 'w':
						if _, err := database.SettleLandedCommits(t.Context()); err != nil {
							t.Fatalf("%s: %v", order, err)
						}
					}
				}
				settleLandedCommits(t, database)
				if read := rowsAsStored(t, database, `select 'deploy' from deploys where words_unread is false and commit_sha = '`+commit+`'`); len(read) == 0 {
					closed = append(closed, order)
				}
			}
			if !slices.Equal(closed, form.closed) {
				t.Errorf("the row stays closed after the orders %q, want %q", closed, form.closed)
			}
		})
	}
}

// TestARecordAtTheMomentOfANewDefaultBranchLands runs the statement and the commit of a commit's record on a branch and of the
// write that makes that branch the default one in every order, and the worker between them.
func TestARecordAtTheMomentOfANewDefaultBranchLands(t *testing.T) {
	t.Parallel()
	const look = "if not pg_try_advisory_xact_lock_shared("
	orders := []string{"cCnNw", "cnCNw", "cnNCw", "cnNwC", "cnCwN", "ncCNw", "ncNCw", "ncNwC", "ncCwN", "nNcCw", "nNcwC", "cCnwN", "cCwnN"}
	for _, form := range []struct {
		name, instead string
		closed        []string
	}{
		{"with the look at the open name", look, nil},
		{"control: without it", "if false and not pg_try_advisory_xact_lock_shared(", []string{"cnCwN", "ncCwN"}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			database := openUnknownCommits(t)
			var settle string
			if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.settle_landed_commit'::regproc)`).Scan(&settle); err != nil || strings.Count(settle, look) != 1 {
				t.Fatalf("read the settlement (%v), which has to look once at the open name:\n%s", err, settle)
			}
			changeRow(t, database, strings.Replace(settle, look, form.instead, 1))
			var closed []string
			for index, order := range orders {
				commit, branch := commitNumber(500+index), fmt.Sprintf("next-%d", index)
				changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('acme/default', 'web', $1, now(), 'route', '{}')`, commit)
				run := func(tx pgx.Tx, statement string, values ...any) {
					t.Helper()
					if _, err := tx.Exec(t.Context(), statement, values...); err != nil {
						t.Fatalf("%s: %s: %v", order, statement, err)
					}
				}
				end := func(tx pgx.Tx) {
					t.Helper()
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatalf("%s: %v", order, err)
					}
				}
				record, name := beginAt(t, database), beginAt(t, database)
				for _, step := range order {
					switch step {
					case 'c':
						run(record, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', $1, $2, true)`, branch, commit)
					case 'C':
						end(record)
					case 'n':
						run(name, `select pg_advisory_xact_lock(`+RepositoryBranchLockKey+`) from (values ('acme/default')) named(repo)`)
						run(name, `update merge_window_repositories set default_branch = $1 where repo = 'acme/default'`, branch)
					case 'N':
						end(name)
					case 'w':
						if _, err := database.SettleLandedCommits(t.Context()); err != nil {
							t.Fatalf("%s: %v", order, err)
						}
					}
				}
				settleLandedCommits(t, database)
				if read := rowsAsStored(t, database, `select 'deploy' from deploys where words_unread is false and commit_sha = '`+commit+`'`); len(read) == 0 {
					closed = append(closed, order)
				}
			}
			if !slices.Equal(closed, form.closed) {
				t.Errorf("the deploy stays closed after the orders %q, want %q", closed, form.closed)
			}
		})
	}
}

func beginAt(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestTheNameOfADefaultBranchIsProofForAnHour: the repository has no merge window, and Dispatch knows the name of its default
// branch from its own read of the repository. A deploy of a commit of that branch and a run that names the branch stay unread
// while the name is missing or older than an hour. The next read of the same name opens both.
func TestTheNameOfADefaultBranchIsProofForAnHour(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/bare', 'trunk', $1, true)`, commitNumber(1))
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('acme/bare', 'web', $1, now(), 'route', '{}')`, commitNumber(1))
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, event, head_branch, head_sha, head_commit_at, started_at, url)
		values ('acme/bare', 1, 'deploy', 'push', 'trunk', $1, now(), now(), 'x')`, commitNumber(2))
	for _, step := range []struct {
		name, change string
		want         []string
	}{
		{"without a name", `select 1`, nil},
		{"with a name of two hours ago", `insert into repository_default_branches (repo, default_branch, read_at) values ('acme/bare', 'trunk', now() - interval '2 hours')`, nil},
		{"with the same name read again", `update repository_default_branches set read_at = now() where repo = 'acme/bare'`, []string{"branch_commits", "delivery_runs", "deploys"}},
		{"once that name is old", `update repository_default_branches set read_at = now() - interval '2 hours' where repo = 'acme/bare'`, []string{"branch_commits", "delivery_runs", "deploys"}},
	} {
		changeRow(t, database, step.change)
		settleLandedCommits(t, database)
		read := rowsAsStored(t, database, `select relation from (
			select 'branch_commits' as relation from branch_commits where repo = 'acme/bare' and words_unread is false union all
			select 'delivery_runs' from delivery_runs where repo = 'acme/bare' and words_unread is false union all
			select 'deploys' from deploys where repo = 'acme/bare' and words_unread is false) open order by relation`)
		if !slices.Equal(read, step.want) {
			t.Errorf("%s the rows %q are read, want %q", step.name, read, step.want)
		}
	}
	changeRow(t, database, `insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ('acme/bare', 1, $1, 'late', 1, 'success', now(), now(), now(), 1, 1, 'delivery')`, commitNumber(1))
	if read := rowsAsStored(t, database, `select context from ci_commit_statuses where repo = 'acme/bare' and words_unread is false`); len(read) != 1 {
		t.Error("a status at a commit that has landed is unread while the name is old")
	}
}

// TestALandedBaseOpensTheGroupOnItAndTheRowsOfThatGroup covers the ways by which Dispatch learns that the base of a merge group
// is on the default branch.
func TestALandedBaseOpensTheGroupOnItAndTheRowsOfThatGroup(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	for index, way := range []struct {
		name  string
		learn func(base string)
	}{
		{"a push", func(base string) { storeKnownCommit(t, database, base) }},
		{"a run of the default branch", func(base string) { storeRunOfMain(t, database, base, "push") }},
		{"the base of the merge window", func(base string) {
			changeRow(t, database, `update merge_window_repositories set base_sha = $1 where repo = 'acme/default'`, base)
		}},
	} {
		base, head := commitNumber(600+index), commitNumber(700+index)
		changeRow(t, database, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/default', $1, 'refs/heads/gh-readonly-queue/main/pr-99-x', $2)`, head, base)
		ciRowsOf(t, database, "acme/default", head, "merge_group", false)
		unread := func() []string {
			return rowsAsStored(t, database, `select relation from (
				select 'ci_check_runs' as relation from ci_check_runs where head_sha = '`+head+`' and words_unread union all
				select 'ci_workflow_runs' from ci_workflow_runs where head_sha = '`+head+`' and words_unread union all
				select 'merge_window_merge_groups' from merge_window_merge_groups where head_sha = '`+head+`' and words_unread) waiting order by relation`)
		}
		if read, want := unread(), []string{"ci_check_runs", "ci_workflow_runs", "merge_window_merge_groups"}; !slices.Equal(read, want) {
			t.Errorf("before %s the rows %q are unread, want %q", way.name, read, want)
		}
		way.learn(base)
		settleLandedCommits(t, database)
		if read := unread(); len(read) != 0 {
			t.Errorf("after %s the rows %q are unread, want none", way.name, read)
		}
	}
}

// TestALandingHoldsItsCommitWhileItsRowsAreItsOwn: a write that names the commit takes the commit's lock before its first
// row, so it cannot come between the rows of a landing.
func TestALandingHoldsItsCommitWhileItsRowsAreItsOwn(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	commit := commitNumber(401)
	commitRowsOf(t, database, commit)
	storeKnownCommit(t, database, commit)
	free := func() bool {
		t.Helper()
		var taken bool
		if err := database.Pool.QueryRow(t.Context(), `select pg_try_advisory_xact_lock_shared($1, `+ValueLockKey("pull_request_item_heads", "$2::text")+`)`,
			ValueLockNamespace, commit).Scan(&taken); err != nil {
			t.Fatal(err)
		}
		return taken
	}
	landing, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer landing.Rollback(t.Context())
	var settled bool
	if err := landing.QueryRow(t.Context(), `select public.settle_landed_commit('acme/default', $1)`, commit).Scan(&settled); err != nil || !settled {
		t.Fatalf("the landing settled %t, %v", settled, err)
	}
	if free() {
		t.Error("a write that names the commit gets its lock while the landing holds the rows")
	}
	if err := landing.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !free() {
		t.Error("the commit is still locked after its landing")
	}
}

// TestALandingStepsBackFromARowThatAnotherWriteHolds: a batch of CI messages holds the check suite of a commit and then
// wants its run, which the landing locks first.
func TestALandingStepsBackFromARowThatAnotherWriteHolds(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	commit := commitNumber(400)
	commitRowsOf(t, database, commit)
	storeKnownCommit(t, database, commit)
	batch, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Rollback(t.Context())
	hold := func(relation string) {
		t.Helper()
		if tag, err := batch.Exec(t.Context(), `select from `+relation+` where head_sha = $1 for update nowait`, commit); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("lock the commit's row of %s: %d rows, %v", relation, tag.RowsAffected(), err)
		}
	}
	unread := func() []string {
		return rowsAsStored(t, database, rowsOfCommitSQL(commit, "words_unread"))
	}
	before := unread()
	hold("ci_check_suites")
	if left, err := database.SettleLandedCommits(t.Context()); err != nil || left != 1 {
		t.Fatalf("the landing beside a write that holds a row left %d commits, %v, want 1", left, err)
	}
	if read := unread(); !slices.Equal(read, before) {
		t.Errorf("a landing that stepped back leaves the rows %q unread, want %q as before", read, before)
	}
	hold("ci_workflow_runs")
	if err := batch.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	settleLandedCommits(t, database)
	if read := unread(); len(read) != 0 {
		t.Errorf("the landing after the write leaves the rows %q unread, want none", read)
	}
}

var (
	relationNamed  = regexp.MustCompile(`public\.(\w+)`)
	landingTrigger = regexp.MustCompile(`(?m)^create trigger (\w+)_landed after [^;]* on public\.(\w+)\s`)
)

// TestEveryRecordOfTheDefaultBranchLeavesAMark: whatever says that a commit is on the default branch has to leave the mark
// that opens the rows of the commit.
func TestEveryRecordOfTheDefaultBranchLeavesAMark(t *testing.T) {
	t.Parallel()
	migration, err := LandedCommitsMigration()
	if err != nil {
		t.Fatal(err)
	}
	var records, marked []string
	for _, named := range relationNamed.FindAllStringSubmatch(onDefaultBranch("t.commit_sha")+defaultBranchOf("t.repo"), -1) {
		records = append(records, named[1])
	}
	for name := range repositoryEventRegistry.columnsAwaitingLanding() {
		if strings.Contains(ownRowOfDefaultBranch(name), defaultBranchOf("t.repo")) {
			records = append(records, name)
		}
	}
	for _, trigger := range landingTrigger.FindAllStringSubmatch(migration.Up, -1) {
		if trigger[1] != trigger[2] {
			t.Errorf("the trigger %s_landed stands on %s", trigger[1], trigger[2])
		}
		marked = append(marked, trigger[2])
	}
	slices.Sort(records)
	slices.Sort(marked)
	if records = slices.Compact(records); !slices.Equal(marked, records) {
		t.Errorf("a landing leaves a mark in %q, and %q say what the default branch holds", marked, records)
	}
}

// TestALandingStampsEveryRowThatAwaitsIt: each row that is unread until its commit has a head or is on the default branch
// is stamped again when the commit lands, and so is a merge group that waits for its base.
func TestALandingStampsEveryRowThatAwaitsIt(t *testing.T) {
	t.Parallel()
	awaiting := map[string][]string{}
	for name, table := range repositoryEventRegistry {
		for _, edge := range table.Targets {
			if strings.Contains(edge.Awaited, "public.branch_commits") && !slices.Contains(awaiting[name], edge.Awaited) {
				awaiting[name] = append(awaiting[name], edge.Awaited)
			}
		}
	}
	stamped := repositoryEventRegistry.columnsAwaitingLanding()
	if !maps.EqualFunc(awaiting, stamped, func(edges, columns []string) bool { return len(edges) == len(columns) }) {
		t.Errorf("rows await a commit by %v, and a landing stamps them by %v", awaiting, stamped)
	}
	if columns := stamped["merge_window_merge_groups"]; !slices.Equal(columns, []string{"base_sha"}) {
		t.Errorf("a landing stamps a merge group by %v, want its base", columns)
	}
}

// A policy asks whether words are unread only of a row that takes the source rule. So a row that a stamp marks as unread has to
// take that rule, whatever its other sources allow.
func TestARowWithAnUnreadSourceTakesTheSourceRule(t *testing.T) {
	t.Parallel()
	judged := 0
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if !RowSecurityClasses[name].SourceRule || RowSecurityClasses[name].SourceRuleWhen != "" {
			continue
		}
		judged++
		required, unread := RowSecurityClasses.sourceRuleOfRow(name, nil)
		_, marked, found := strings.Cut(unread, " then null::boolean else ")
		if !found || !strings.HasSuffix(required, " or "+marked) {
			t.Errorf("%s marks a row as unread by %s\nand asks for the source rule by %s", name, unread, required)
		}
	}
	if judged == 0 {
		t.Error("no table takes the source rule from another one, so the test judges nothing")
	}
}

// Each row names a pull request that a visible issue claims, and beside it one that Dispatch does not know yet. That one can
// be of a hidden project.
func TestAnUnknownPullRequestOutweighsAClaimedOne(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	const claimed, waiting = 53, `{"target_project_keys":["VISA"],"source_rule_required":true,"words_unread":true}`
	storePullRequest(t, database, "acme/default", claimed, "VISA-1", false)
	mergeGroup := func(head, base, number int) {
		t.Helper()
		changeRow(t, database, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/default', $1, $2, $3)`, commitNumber(head),
			fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, commitNumber(base)), commitNumber(base))
	}
	deployOfRun := func(run int, commit, deployed string) {
		t.Helper()
		changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
			values ('acme/default', $1, 'deploy', $2, $3, now(), now(), 'x')`, run, claimed, commit)
		changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, recorded_by)
			values ('acme/default', 'web', $1, now(), 'delivery_run', $2, '{}')`, deployed, run)
	}
	for index, unknown := range []struct{ issue, known string }{
		{"HIDE-1", `{"target_project_keys":["HIDE","VISA"],"source_rule_required":false,"words_unread":false}`},
		{"VISA-1", `{"target_project_keys":["VISA"],"source_rule_required":false,"words_unread":false}`},
	} {
		number, front, behind := 200+index, 300+index, 400+index
		commit := commitNumber(number)
		changeRow(t, database, `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/default', $1, $2, false, now())`, commitNumber(claimed), commit)
		changeRow(t, database, `insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
			values ('acme/default', $1, 1, $2, now(), 'leaves', $3, '{}', false)`, 500+index, commit, []int{claimed})
		deployOfRun(600+index, commitNumber(claimed), commit)
		mergeGroup(behind, front, claimed)
		ciRowsOf(t, database, "acme/default", commitNumber(behind), "merge_group", false)
		changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, event, head_sha, head_commit_at, started_at, url)
			values ('acme/default', $1, 'deploy', 'merge_group', $2, now(), now(), 'x')`, 700+index, commitNumber(behind))
		require := func(when, want string) {
			t.Helper()
			rows := map[string]string{"commit_holds": "merge_sha", "merge_bot_run_causes": "group_sha", "deploys": "commit_sha"}
			for _, name := range append(slices.Clone(ciRows), "delivery_runs", "merge_window_merge_groups") {
				rows[name] = "head_sha"
			}
			for _, name := range slices.Sorted(maps.Keys(rows)) {
				named := commit
				if rows[name] == "head_sha" {
					named = commitNumber(behind)
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from public."+name+" t where "+rows[name]+" = $1", named), want)
				if t.Failed() {
					t.Fatalf("%s a pull request of %s: the row of %s", when, unknown.issue, name)
				}
			}
		}
		require("before Dispatch knows", waiting)
		storePullRequest(t, database, "acme/default", number, unknown.issue, false)
		mergeGroup(front, 1, number)
		require("once Dispatch knows", unknown.known)
	}
	deployOfRun(610, commitNumber(210), commitNumber(210))
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from deploys t where run_id = 610`),
		`{"target_project_keys":["VISA"],"source_rule_required":false,"words_unread":false}`)
}

// A merge group and a staging can be stored while a CI run of their commit is. The stamp of the run has looked for them by then,
// and gives the run nothing of them. If its last statement asked the tables again, it would find the commit known and leave the
// run open without their pull requests, which nobody would stamp again.
func TestAGroupThatIsStoredWhileItsRunIsStampedLeavesTheRunClosed(t *testing.T) {
	t.Parallel()
	const pause = 7_310_452
	joins := map[string]string{
		"merge_window_merge_groups": `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
			values ('acme/default', '` + commitNumber(300) + `', 'refs/heads/gh-readonly-queue/main/pr-51-x', '` + commitNumber(1) + `')`,
		"merge_bot_stagings": `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
			values ('acme/default', gen_random_uuid(), gen_random_uuid(), '` + commitNumber(1) + `', '[{"number":51,"lower":[]}]', '` + commitNumber(300) + `', '[]')`,
	}
	for _, table := range slices.Sorted(maps.Keys(joins)) {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, control %t", table, control), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openUnknownCommits(t)
				storePullRequest(t, database, "acme/default", 51, "HIDE-1", false)
				var stamp string
				if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.ci_workflow_runs_row_security_stamp()'::regprocedure)`).Scan(&stamp); err != nil {
					t.Fatal(err)
				}
				last := strings.LastIndex(stamp, "select * into k from")
				if last < 0 {
					t.Fatal("the stamp has no last statement that gives the keys")
				}
				looked, answers := stamp[:last], stamp[last:]
				if control {
					answers = askingAgain(t, answers)
				}
				changeRow(t, database, looked+fmt.Sprintf("perform pg_advisory_xact_lock(%d);\n", pause)+answers)

				holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, pause); err != nil {
					t.Fatal(err)
				}
				run, runPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				stored := startRowSecurityStatement(t, ctx, run, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
						first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
					values (1, 1, 1, 'acme/default', $1, 'ci.yml', 'merge_group', 'queued', now(), now(), now(), 1, 1, 'x')`, commitNumber(300))
				if err, early := awaitBlockedBy(t, database, holderPID, runPID, stored); early {
					t.Fatalf("the stamp did not pause: %v", err)
				}
				changeRow(t, database, joins[table])
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the run once the pause ends", stored); err != nil {
					t.Fatal(err)
				}
				if err := run.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from ci_workflow_runs t where run_id = 1`),
					fmt.Sprintf(`{"target_project_keys":[],"source_rule_required":true,"words_unread":%t}`, !control))
			})
		}
	}
}

func askingAgain(t *testing.T, answers string) string {
	t.Helper()
	const read = `source_fact_\d+_exists`
	asked := RowSecurityClasses["ci_workflow_runs"].Targets[slices.IndexFunc(RowSecurityClasses["ci_workflow_runs"].Targets, func(edge RowSecurityParent) bool { return edge.Awaited != "" })].Awaited
	remembered := regexp.QuoteMeta(asked)
	for _, join := range joinsOfCommit("ci_workflow_runs", "t.head_sha") {
		again := regexp.QuoteMeta("exists (select from public." + join.Table + " p where " + join.On + ")")
		if !strings.Contains(remembered, again) {
			t.Fatalf("the awaited head does not ask for %s", join.Table)
		}
		remembered = strings.Replace(remembered, again, read, 1)
	}
	pattern := regexp.MustCompile(remembered)
	if !pattern.MatchString(answers) {
		t.Fatalf("the last statement does not judge the commit by what the stamp has read:\n%s", answers)
	}
	return pattern.ReplaceAllLiteralString(answers, asked)
}
