//go:build testhooks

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

func openCIRows(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	changeRow(t, database, `create sequence ci_rows`)
	return database
}

func commitNumber(number int) string { return fmt.Sprintf("%040x", number) }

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

// TestARowAtAnUnknownCommitTakesTheProjectsOfThePullRequestThatBringsIt: a row that names a commit which no pull request has
// belongs to its repository alone, in every relation that finds pull requests by a commit. The first head with that commit gives
// the row its projects.
func TestARowAtAnUnknownCommitTakesTheProjectsOfThePullRequestThatBringsIt(t *testing.T) {
	t.Parallel()
	const number = 70
	named, commits := regexp.MustCompile(`\bt\.(\w*sha)\b`), map[string][]string{}
	for name, table := range RowSecurityClasses {
		for _, edge := range table.Targets {
			if column := named.FindStringSubmatch(edge.Value); edge.Table == "pull_request_item_heads" && column != nil {
				commits[name] = append(commits[name], column[1])
			}
		}
	}
	if len(commits) == 0 {
		t.Fatal("no relation finds a pull request by a commit, so the test judges nothing")
	}
	lists := map[string]map[string]any{
		"merge_bot_stagings":    {"members": []any{}, "commits": []any{}},
		"merge_bot_tree_checks": {"members": []any{}},
	}
	for issue, known := range map[string]string{"HIDE-1": "{HIDE} f f", "VISA-1": "{VISA} f f"} {
		t.Run("a pull request of "+issue, func(t *testing.T) {
			t.Parallel()
			database := openRepositories(t)
			dropRowConstraints(t, database)
			require := func(when, want string) {
				t.Helper()
				for _, table := range slices.Sorted(maps.Keys(commits)) {
					for _, column := range commits[table] {
						contentWant(t, database, "select concat_ws(' ', target_project_keys, source_rule_required, words_unread) from public."+table+
							" where "+column+" = '"+commitNumber(number)+"'", want)
					}
				}
				if t.Failed() {
					t.Fatal(when)
				}
			}
			for _, table := range slices.Sorted(maps.Keys(commits)) {
				for _, column := range commits[table] {
					row := map[string]any{"repo": "acme/default", column: commitNumber(number)}
					maps.Copy(row, lists[table])
					plant(t, database, table, row)
				}
				contentExec(t, database, keyFillTableSetting(table)+"; update public."+table+" set repo = repo")
			}
			require("before a pull request has the commit", "{} t f")
			storePullRequest(t, database, "acme/default", number, issue, false)
			require("once a pull request has the commit", known)
		})
	}
}

// TestAGroupTakesTheProjectsOfTheGroupsInFrontUpToTheDefaultBranch: a merge group stands on the group in front of it, whose pull
// request it holds too. Where that commit is on the default branch already, the group holds its own pull request alone.
func TestAGroupTakesTheProjectsOfTheGroupsInFrontUpToTheDefaultBranch(t *testing.T) {
	t.Parallel()
	database := openCIRows(t)
	const infront, own = 51, 52
	storePullRequest(t, database, "acme/default", infront, "HIDE-1", false)
	storePullRequest(t, database, "acme/default", own, "VISA-1", false)
	group := func(head, base, number int) {
		t.Helper()
		changeRow(t, database, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/default', $1, $2, $3)`, commitNumber(head),
			fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, commitNumber(base)), commitNumber(base))
	}
	push := func(branch string) func(string) {
		return func(commit string) {
			changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', $1, $2, true)`, branch, commit)
		}
	}
	for index, base := range []struct {
		name   string
		record func(commit string)
		want   string
	}{
		{"on a push to the default branch", push("main"), "{VISA} f f"},
		{"on the commit of a run of the default branch", func(commit string) { ciRowsOf(t, database, "acme/default", commit, "push", true) }, "{VISA} f f"},
		{"on the tip that the merge window read", func(commit string) {
			changeRow(t, database, `update merge_window_repositories set base_sha = $1 where repo = 'acme/default'`, commit)
		}, "{VISA} f f"},
		{"on a push to another branch", push("work"), "{HIDE,VISA} f f"},
		{"on the commit of a pull request's run", func(commit string) { ciRowsOf(t, database, "acme/default", commit, "pull_request", true) }, "{HIDE,VISA} f f"},
		{"on a commit that only the group in front has", func(string) {}, "{HIDE,VISA} f f"},
	} {
		front, behind := 100+index, 200+index
		group(front, 0, infront)
		base.record(commitNumber(front))
		group(behind, front, own)
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', target_project_keys, source_rule_required, words_unread)
			from merge_window_merge_groups where head_sha = $1`, commitNumber(behind)).Scan(&held); err != nil || held != base.want {
			t.Errorf("a group %s holds %q (%v), want %q", base.name, held, err, base.want)
		}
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
		required, unread := RowSecurityClasses.sourceRuleOfRow(name, inPlace{})
		_, marked, found := strings.Cut(unread, " then null::boolean else ")
		if !found || !strings.HasSuffix(required, " or "+marked) {
			t.Errorf("%s marks a row as unread by %s\nand asks for the source rule by %s", name, unread, required)
		}
	}
	if judged == 0 {
		t.Error("no table takes the source rule from another one, so the test judges nothing")
	}
}

// TestAGroupAndTheRunOfItsCommitMeetWhicheverIsStoredFirst: a merge group or a staging, and a CI run of its commit, are
// stored in two transactions that are open together. Neither can see the other's row, so the second waits for the first on
// the commit's lock, and the run has the keys of the group's pull request in both orders.
func TestAGroupAndTheRunOfItsCommitMeetWhicheverIsStoredFirst(t *testing.T) {
	t.Parallel()
	groups := map[string]string{
		"merge_window_merge_groups": `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
			values ('acme/default', '` + commitNumber(300) + `', 'refs/heads/gh-readonly-queue/main/pr-51-x', '` + commitNumber(0) + `')`,
		"merge_bot_stagings": `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
			values ('acme/default', gen_random_uuid(), gen_random_uuid(), '` + commitNumber(0) + `', '[{"number":51}]', '` + commitNumber(300) + `', '[]')`,
	}
	run := `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (1, 1, 1, 'acme/default', '` + commitNumber(300) + `', 'ci.yml', 'merge_group', 'queued', now(), now(), now(), 1, 1, 'x')`
	for _, table := range slices.Sorted(maps.Keys(groups)) {
		for name, order := range map[string][2]string{"the run first": {run, groups[table]}, "the run second": {groups[table], run}} {
			t.Run(table+", "+name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openRepositories(t)
				storePullRequest(t, database, "acme/default", 51, "HIDE-1", false)
				first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := first.Exec(ctx, order[0]); err != nil {
					t.Fatal(err)
				}
				second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				stored := startRowSecurityStatement(t, ctx, second, order[1])
				if err, early := awaitBlockedBy(t, database, firstPID, secondPID, stored); early {
					t.Fatalf("the second row did not wait for the first: %v", err)
				}
				if err := first.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the second row once the first is stored", stored); err != nil {
					t.Fatal(err)
				}
				if err := second.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from ci_workflow_runs t where run_id = 1`),
					`{"target_project_keys":["HIDE"],"words_unread":false}`)
			})
		}
	}
}

// TestAnUnknownPullRequestOutweighsAClaimedOneAndAnUnknownCommitDoesNot: each row names a pull request that a visible issue
// claims. A second one that Dispatch does not know by its number can be of a hidden project, so the row stays unread. A commit
// says nothing until a pull request has it.
func TestAnUnknownPullRequestOutweighsAClaimedOneAndAnUnknownCommitDoesNot(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const claimed, later = 53, 54
	storePullRequest(t, database, "acme/default", claimed, "VISA-1", false)
	heldByRun := func(run int) string {
		return fmt.Sprintf("select concat_ws(' ', target_project_keys, source_rule_required, words_unread) from merge_bot_run_causes where run = %d", run)
	}
	for run, cause := range []struct {
		commit int
		named  []int
	}{{later, []int{claimed}}, {claimed, []int{claimed, later}}} {
		changeRow(t, database, `insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
			values ('acme/default', $1, 1, $2, now(), 'leaves', $3, '{}', false)`, run, commitNumber(cause.commit), cause.named)
	}
	contentWant(t, database, heldByRun(0), "{VISA} f f")
	contentWant(t, database, heldByRun(1), "{VISA} t t")
	storePullRequest(t, database, "acme/default", later, "HIDE-1", false)
	contentWant(t, database, heldByRun(0), "{HIDE,VISA} f f")
	contentWant(t, database, heldByRun(1), "{HIDE,VISA} f f")
}
