package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// ciRowsOf stores a row of commit in each relation of ciRows. A run says its event and whether its branch has the name of the
// default branch.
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

// openUnknownCommits is openRepositories with a default branch of acme/default, on which commit 1 stands.
func openUnknownCommits(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	changeRow(t, database, `create sequence ci_rows; insert into branch_commits (repo, branch, sha, on_branch)
		values ('acme/default', 'main', '`+commitNumber(0)+`', true), ('acme/default', 'main', '`+commitNumber(1)+`', true);
		update merge_window_repositories set base_sha = '`+commitNumber(1)+`' where repo = 'acme/default'`)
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

// commitRowsOf stores a row of commit in every relation of commitColumns, and one more hold, whose merge it is. The other
// commit of each hold is on the default branch.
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

// rowsOfCommitSQL reads how many rows of commit each relation has where condition holds, by each column that names it.
func rowsOfCommitSQL(commit, condition string) string {
	var reads []string
	for _, name := range slices.Sorted(maps.Keys(commitColumns)) {
		for _, column := range commitColumns[name] {
			reads = append(reads, fmt.Sprintf("select '%[1]s.%[2]s ' || count(*) from public.%[1]s where %[2]s = '%[3]s' and %[4]s having count(*) <> 0", name, column, commit, condition))
		}
	}
	return "select * from (" + strings.Join(reads, " union all ") + ") read(relation) order by relation"
}

// requireRowsOpenOnceTheirCommitIsKnown goes through each way by which Dispatch learns whose a commit is, after the rows
// that name it alone are stored. open reads the rows of a commit that are open to who sees no hidden project.
func requireRowsOpenOnceTheirCommitIsKnown(t *testing.T, database *Store, open func(commit string) []string) {
	t.Helper()
	const first = 200
	for index, way := range []struct {
		name   string
		before func(commit string)
		learn  func(commit string, number int)
		opens  bool
		// others are the rows of the commit that are open although the earlier ones stay closed.
		others []string
	}{
		{name: "nothing", learn: func(string, int) {}},
		{name: "the head of a visible pull request", learn: func(_ string, number int) { storePullRequest(t, database, "acme/default", number, "VISA-1", false) }, opens: true},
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
			changeRow(t, database, `update branch_commits set on_default_branch = true where branch = 'trunk' and sha = $1`, commit)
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
		if len(every) != len(commitColumns)+1 {
			t.Errorf("after %s there are the rows %q, want some in each relation", way.name, every)
		}
		want := way.others
		if way.opens {
			want = every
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
	for _, named := range relationNamed.FindAllStringSubmatch(onDefaultBranch("t.commit_sha"), -1) {
		records = append(records, named[1])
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
// is stamped again when the commit lands.
func TestALandingStampsEveryRowThatAwaitsIt(t *testing.T) {
	t.Parallel()
	awaiting := map[string][]string{}
	for name, table := range repositoryEventRegistry {
		for _, edge := range table.Targets {
			if edge.Table != "pull_request_item_heads" || !strings.Contains(edge.Awaited, "public.branch_commits") {
				continue
			}
			on := strings.Fields(edge.On[strings.Index(edge.On, "p.head_sha = t."):])
			awaiting[name] = append(awaiting[name], strings.TrimPrefix(on[2], "t."))
		}
	}
	if !maps.EqualFunc(awaiting, commitColumns, slices.Equal) {
		t.Errorf("rows await a commit by %v, and a landing stamps them by %v", awaiting, commitColumns)
	}
}
