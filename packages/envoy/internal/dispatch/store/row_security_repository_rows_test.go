package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	wordsNamingNothing = `attribution_title_keys = '{}', attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}',
		attribution_body_trailer_keys = '{}', attribution_commit_trailer_keys = '{}', attribution_title_only_keys = '{}',
		attribution_head_repo = repo, attribution_inputs_stale = false`

	unfillRepositoryKeys = ` set target_project_keys = null, target_owner_required = null, target_parties = null, source_rule_required = null, words_unread = null`
)

func repositoryRowRelations(t *testing.T) []string {
	t.Helper()
	names := slices.DeleteFunc(relationshipSurfaceRelations(t), func(name string) bool { return !RowSecurityClasses[name].sourceRuled() })
	for name, table := range RowSecurityClasses {
		if slices.Contains(table.Parents, repositoryOf) != slices.Contains(names, name) {
			t.Fatalf("%s holds rows of a repository and the source rule=%t, want both or neither", name, table.sourceRuled())
		}
	}
	return names
}

func repositoryRowsKeyCase(t *testing.T) rowSecurityKeyCase {
	t.Helper()
	const noPullRequest = "its rows describe the repository and name no pull request"
	return rowSecurityKeyCase{
		Name:   "repository-rows",
		Tables: repositoryRowRelations(t),
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			dropRowConstraints(t, database)
			seedTargetSources(t, database)
			fillRowSecurityKeys(t, database)
		},
		Move: func(t *testing.T, database *Store) {
			changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing+` where repo = 'acme/widgets' and number = 1`)
			changeRow(t, database, `update delivery_pull_requests set issue_key = 'KEYCASE-2', attribution_title_keys = '{KEYCASE-2}' where repo = 'acme/widgets' and number = 1`)
			changeRow(t, database, `update pull_request_heads set issue_key = 'KEYCASE-2' where repo = 'acme/widgets' and number = 1`)
			settleItems(t, database)
		},
		MoveUnchanged: map[string]string{
			"merge_window_code_owners":  noPullRequest,
			"merge_window_repositories": noPullRequest,
		},
		WriteOld: repositoryRowsOldWrites,
		Verify: func(t *testing.T, database *Store, phase string) {
			t.Helper()
			want := "{SEEDA} t t"
			if phase == "moved" {
				want = "{SEEDB} f f"
			}
			for _, row := range []struct{ table, where, want string }{
				{"deploys", "commit_sha = 'shared'", want},
				{"pull_request_reviews", "number = 1", want},
				{"merge_bot_staging_pushes", "run = 1", want},
				{"merge_window_merge_groups", "head_sha = 'none'", want},
				{"merge_window_repositories", "true", "{} t f"},
			} {
				var held string
				if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', target_project_keys, source_rule_required, words_unread)
					from public.`+row.table+` where `+row.where).Scan(&held); err != nil || held != row.want {
					t.Errorf("%s: the row of %s holds %q (%v), want %q", phase, row.table, held, err, row.want)
				}
			}
		},
	}
}

// repositoryRowsOldWrites writes the rows that others take their keys from first, as an unfilled source leaves them unfilled.
func repositoryRowsOldWrites(t *testing.T, database *Store) {
	t.Helper()
	tables := []string{"pull_request_heads", "delivery_pull_requests", "ci_workflow_runs", "delivery_runs", "merge_window_merge_groups", "merge_bot_stagings"}
	for _, table := range repositoryRowRelations(t) {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	written := map[string]string{
		"delivery_run_jobs":             "apply_step = 'an earlier build'",
		"delivery_run_warnings":         "apply_step = 'an earlier build'",
		"merge_bot_pull_request_claims": "updated_at = now()",
		"merge_bot_staging_left":        "log = 'an earlier build'",
		"pull_request_heads":            "checked_at = now()",
	}
	for _, table := range tables {
		assignment := written[table]
		if assignment == "" {
			var column string
			if err := database.Pool.QueryRow(t.Context(), `select quote_ident(attname) from pg_attribute where attrelid = ('public.' || $1)::regclass
				and attnum > 0 and not attisdropped and attnotnull and atttypid = 'timestamptz'::regtype order by attnum limit 1`, table).Scan(&column); err != nil {
				t.Fatalf("find a time that an earlier build writes in %s: %v", table, err)
			}
			assignment = column + " = " + column + " + interval '1 minute'"
		}
		changeRow(t, database, "update public."+table+" set "+assignment)
	}
}

// openRepositories stores repositories that HIDE, a private project, and VISA, a public one, name: acme/closed for HIDE
// alone, acme/linked with no more than a link of VISA, and acme/default, acme/source, acme/spec and acme/issue, each
// opened by VISA in the way of its name. No project names acme/free. Each repository has one deploy of the commit that its
// default branch ends at, which is no pull request's head.
func openRepositories(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `
		insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('VISA', 'Visible', 'carol', 'carol', 'public', 'acme/default'),
			('HIDE', 'Hidden', 'carol', 'carol', 'private', 'acme/closed');
		insert into issues (key, project_key, number, title, rank, created_by, repo) values
			('VISA-1', 'VISA', 1, 'Visible', 'U', '{"kind":"user","id":"carol"}', 'acme/issue'),
			('HIDE-1', 'HIDE', 1, 'Hidden', 'U', '{"kind":"user","id":"carol"}', null);
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by, created_at)
			values ('VISA', 'acme/source', 'main', true, 1, '{"kind":"user","id":"carol"}', now());
		insert into spec_sources (project_key, repo, branch, enabled, created_by, created_at, updated_at)
			values ('VISA', 'acme/spec', 'main', true, '{"kind":"user","id":"carol"}', now(), now());
		insert into issue_external_links (issue_key, url, kind)
			select 'HIDE-1', 'https://github.com/' || repo || '/pull/900', 'url'
			from unnest(array['acme/default', 'acme/source', 'acme/spec', 'acme/issue', 'acme/linked']) named(repo);
		insert into issue_external_links (issue_key, url, kind) values ('VISA-1', 'https://github.com/acme/linked/pull/901', 'url');
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			select repo, 'main', repeat('0', 40), '{}', now()
			from unnest(array['acme/closed', 'acme/default', 'acme/free', 'acme/issue', 'acme/linked', 'acme/source', 'acme/spec']) named(repo);
		insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
			select repo, 'web', base_sha, now(), 'route', '{}' from merge_window_repositories`)
	settleItems(t, database)
	return database
}

// storePullRequest stores a pull request whose own words name issue, or no issue where it is empty. unread leaves out the
// record that holds those words.
func storePullRequest(t *testing.T, database *Store, repo string, number int, issue string, unread bool) {
	t.Helper()
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ($1, $2, $3, 'work', 'open')`,
		repo, number, fmt.Sprintf("%040x", number))
	if !unread {
		changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author)
			values ($1::text, $2::int, 'Work', 'https://github.com/' || $1::text || '/pull/' || $2::int, 'carol')`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing+` where repo = $1 and number = $2`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set attribution_title_keys = array_remove(array[nullif($3, '')], null) where repo = $1 and number = $2`, repo, number, issue)
	}
	settleItems(t, database)
}

type repositoryReader struct {
	name, sees string
	open       bool
}

var (
	openOutsider    = repositoryReader{"an open viewer outside HIDE", "VISA", true}
	limitedOutsider = repositoryReader{"a limited member of VISA", "VISA", false}
	openMember      = repositoryReader{"an open member of HIDE", "HIDE,VISA", true}
	everyReader     = repositoryReader{"an open member of every project", EveryProjectTarget + ",HIDE,VISA", true}
	limitedMember   = repositoryReader{"a limited member of HIDE", "HIDE", false}
	noReader        = repositoryReader{name: "a connection without a viewer"}
)

// readRepositoryRows reads query as reader, after the owner's statement before, and reverts both.
func readRepositoryRows(t *testing.T, database *Store, reader repositoryReader, before, query string) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if before != "" {
		if _, err := tx.Exec(t.Context(), before); err != nil {
			t.Fatalf("%s: %v", before, err)
		}
	}
	if reader.sees != "" {
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', $2, true)`,
			reader.sees, fmt.Sprint(reader.open)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func requireRepositoryRows(t *testing.T, database *Store, reader repositoryReader, when, before, query string, want ...string) {
	t.Helper()
	if read := readRepositoryRows(t, database, reader, before, query); !slices.Equal(read, want) {
		t.Errorf("%s: %s reads %q, want %q", when, reader.name, read, want)
	}
}

func repositoryPolicyWith(t *testing.T, table string, viewer RowSecurityViewer, change func(string) string) string {
	t.Helper()
	predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "", viewer)
	if err != nil {
		t.Fatal(err)
	}
	changed := change(predicate)
	if held, err := RowSecurityPredicate(RowSecurityClasses, table, "", requestRowViewer); err != nil || changed == held {
		t.Fatalf("the control keeps the policy of %s (%v)", table, err)
	}
	return "alter policy " + RowSecurityPolicyName + " on public." + table + " using (" + changed + ")"
}

func TestARepositoryIsClosedToAViewerWhoseProjectsDoNotOpenIt(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const deploys = `select repo from deploys order by repo`
	opened := []string{"acme/default", "acme/free", "acme/issue", "acme/source", "acme/spec"}
	every := []string{"acme/closed", "acme/default", "acme/free", "acme/issue", "acme/linked", "acme/source", "acme/spec"}
	requireRepositoryRows(t, database, openOutsider, "as stored", "", deploys, opened...)
	requireRepositoryRows(t, database, openMember, "as stored", "", deploys, every...)
	for _, reader := range []repositoryReader{limitedOutsider, limitedMember, noReader} {
		requireRepositoryRows(t, database, reader, "as stored", "", deploys)
	}
	targetsAlone, err := RowSecurityTargetPredicate(RowSecurityClasses, "deploys", "", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	requireRepositoryRows(t, database, openOutsider, "with no source rule", `alter policy dispatch_row_security on deploys using (`+targetsAlone+`)`, deploys, every...)
	requireRepositoryRows(t, database, openOutsider, "while no project is private", `update projects set visibility = 'public'`, deploys, every...)
	for _, opening := range []struct{ repo, removed string }{
		{"acme/default", `update projects set default_repo = null where key = 'VISA'`},
		{"acme/source", `delete from architecture_sources`},
		{"acme/spec", `delete from spec_sources`},
		{"acme/issue", `update issues set repo = null where key = 'VISA-1'`},
	} {
		left := slices.DeleteFunc(slices.Clone(opened), func(repo string) bool { return repo == opening.repo })
		requireRepositoryRows(t, database, openOutsider, "without what opens "+opening.repo, opening.removed, deploys, left...)
	}
}

func TestThePullRequestsOfARowDecideWhoReadsIt(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	for _, pull := range []struct {
		repo   string
		number int
		issue  string
		unread bool
	}{
		{"acme/closed", 1, "VISA-1", false},
		{"acme/closed", 2, "", false},
		{"acme/default", 3, "", true},
		{"acme/default", 4, "", false},
		{"acme/default", 5, "HIDE-1", false},
	} {
		storePullRequest(t, database, pull.repo, pull.number, pull.issue, pull.unread)
		changeRow(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
			values ($1, $2::int, 'carol', $2::int, 'APPROVED', 'reviewed', now())`, pull.repo, pull.number)
	}
	const reviews = `select number::text from pull_request_reviews order by number`
	requireRepositoryRows(t, database, openOutsider, "as stored", "", reviews, "1", "4")
	requireRepositoryRows(t, database, limitedOutsider, "as stored", "", reviews, "1")
	requireRepositoryRows(t, database, openMember, "as stored", "", reviews, "1", "2", "3", "4", "5")
	requireRepositoryRows(t, database, limitedMember, "as stored", "", reviews, "5")
	requireRepositoryRows(t, database, noReader, "as stored", "", reviews)

	unnamed := requestRowViewer
	unnamed.HiddenNamedRepositories = "'{}'::text[]"
	requireRepositoryRows(t, database, openOutsider, "with no rule for unread words",
		repositoryPolicyWith(t, "pull_request_reviews", unnamed, func(predicate string) string { return predicate }), reviews, "1", "3", "4")
	unclaimed := repositoryPolicyWith(t, "pull_request_reviews", requestRowViewer, func(predicate string) string {
		return strings.Replace(predicate, `"source_rule_required" is false`, "false", 1)
	})
	requireRepositoryRows(t, database, openOutsider, "with no exemption for its own claims", unclaimed, reviews, "4")
	requireRepositoryRows(t, database, limitedOutsider, "with no exemption for its own claims", unclaimed, reviews)
}

func TestAPullRequestThatIsNotStoredHasUnreadWords(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, ended_at)
			select repo, gen_random_uuid(), gen_random_uuid(), 'b', '[{"number":99}]', '[]', now() from unnest(array['acme/default', 'acme/free']) named(repo);
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
			select repo, 99, 'carol', 99, 'APPROVED', 'reviewed', now() from unnest(array['acme/default', 'acme/free']) named(repo);
		insert into delivery_changes (at, kind, repo, ref)
			select now(), 'pull_request', repo, '99' from unnest(array['acme/default', 'acme/free']) named(repo)`)
	tables := []string{"delivery_changes", "merge_bot_stagings", "pull_request_reviews"}
	for _, table := range tables {
		query := "select repo from public." + table + " order by repo"
		requireRepositoryRows(t, database, openOutsider, table, "", query, "acme/free")
		requireRepositoryRows(t, database, openMember, table, "", query, "acme/default", "acme/free")
		requireRepositoryRows(t, database, limitedOutsider, table, "", query)
		requireRepositoryRows(t, database, openOutsider, table+" with its words taken as read",
			"set local session_replication_role = replica; update public."+table+" set words_unread = false; set local session_replication_role = origin",
			query, "acme/default", "acme/free")
	}
	storePullRequest(t, database, "acme/default", 99, "", false)
	for _, table := range tables {
		requireRepositoryRows(t, database, openOutsider, table+" once the pull request is stored and read", "",
			"select distinct repo from public."+table+" order by repo", "acme/default", "acme/free")
	}
}

func TestABatchWithOneHiddenPullRequestIsRefusedWhole(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 10, "VISA-1", false)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	changeRow(t, database, `
		insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode)
			values ('acme/free', 'a0000000-0000-4000-8000-000000000003', now(), 3, 'b', '[{"number":10}]', 1, '[{"number":11}]', 'print');
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, ended_at) values
			('acme/free', 'b0000000-0000-4000-8000-000000000001', 'a0000000-0000-4000-8000-000000000001', 'b', '[{"number":10}]', '[]', now()),
			('acme/free', 'b0000000-0000-4000-8000-000000000002', 'a0000000-0000-4000-8000-000000000001', 'b', '[{"number":10},{"number":11}]', '[]', now()),
			('acme/free', 'b0000000-0000-4000-8000-000000000003', 'a0000000-0000-4000-8000-000000000003', 'b', '[{"number":10}]', '[]', now());
		insert into merge_bot_merges (repo, staging, action, layers) values
			('acme/free', 'b0000000-0000-4000-8000-000000000001', 'drained', '[{"number":10}]'),
			('acme/free', 'b0000000-0000-4000-8000-000000000002', 'drained', '[{"number":10}]');
		insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values
			('acme/free', 'b0000000-0000-4000-8000-000000000001', 1, 'one', 'group'),
			('acme/free', 'b0000000-0000-4000-8000-000000000002', 1, 'two', 'group');
		insert into merge_bot_staging_cancels (repo, staging, n, run, work) values
			('acme/free', 'b0000000-0000-4000-8000-000000000001', 1, 1, 'work'),
			('acme/free', 'b0000000-0000-4000-8000-000000000002', 1, 2, 'work');
		insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values
			('acme/free', 1, 1, 'one', now(), 'leaves', '{10}', '{}', false),
			('acme/free', 2, 1, 'two', now(), 'leaves', '{10,11}', '{}', false)`)
	for _, batch := range []struct {
		table, label string
		whole        []string
		mixed        []string
	}{
		{"merge_bot_stagings", "right(id::text, 1)", []string{"1", "3"}, []string{"2"}},
		{"merge_bot_merges", "right(staging::text, 1)", []string{"1"}, []string{"2"}},
		{"merge_bot_staging_pushes", "right(staging::text, 1)", []string{"1"}, []string{"2"}},
		{"merge_bot_staging_cancels", "right(staging::text, 1)", []string{"1"}, []string{"2"}},
		{"merge_bot_run_causes", "run::text", []string{"1"}, []string{"2"}},
	} {
		t.Run(batch.table, func(t *testing.T) {
			query := "select " + batch.label + " from public." + batch.table + " order by 1"
			every := slices.Sorted(slices.Values(slices.Concat(batch.whole, batch.mixed)))
			requireRepositoryRows(t, database, openOutsider, "as stored", "", query, batch.whole...)
			requireRepositoryRows(t, database, limitedOutsider, "as stored", "", query, batch.whole...)
			requireRepositoryRows(t, database, limitedMember, "as stored", "", query)
			requireRepositoryRows(t, database, openMember, "as stored", "", query, every...)
			requireRepositoryRows(t, database, noReader, "as stored", "", query)
			anyMember := repositoryPolicyWith(t, batch.table, requestRowViewer, func(predicate string) string { return strings.Replace(predicate, " ?& ", " ?| ", 1) })
			requireRepositoryRows(t, database, openOutsider, "where one readable pull request is enough", anyMember, query, every...)
		})
	}
}

func TestACommitRowFollowsOnlyThePullRequestsOfItsCommit(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	head, former, other := fmt.Sprintf("%040x", 11), strings.Repeat("f", 40), strings.Repeat("e", 40)
	changeRow(t, database, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/free', 11, $1)`, former)
	settleItems(t, database)
	for name, commit := range map[string]string{"head": head, "former": former, "other": other} {
		changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('acme/free', $1, $2, now(), 'route', '{}')`, name, commit)
		changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/free', $1, $2, true)`, name, commit)
	}
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url) values
		('acme/free', 1, 'deploy', $1, now(), now(), 'https://github.com/acme/free/actions/runs/1'),
		('acme/free', 2, 'deploy', $2, now(), now(), 'https://github.com/acme/free/actions/runs/2')`, head, other)
	changeRow(t, database, `update delivery_pull_requests set deploy_id = (select id from deploys where program = 'other') where number = 11`)
	changeRow(t, database, `update deploys set repo = repo`)
	const held = `select concat_ws(' ', program, target_project_keys, source_rule_required) from deploys where repo = 'acme/free' and program <> 'web'
		union all select concat_ws(' ', branch, 'branch', target_project_keys, source_rule_required) from branch_commits
		union all select concat_ws(' ', run_id, 'run', target_project_keys, source_rule_required) from delivery_runs order by 1`
	rows, err := database.Pool.Query(t.Context(), held)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"1 run {HIDE} f", "2 run {} t", "former branch {HIDE} f", "former {HIDE} f", "head branch {HIDE} f", "head {HIDE} f", "other branch {} t", "other {} t",
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the rows of three commits hold %q, want %q", got, want)
	}
}

func TestARowFollowsWhatItNamesAlsoWhereThatIsStoredLater(t *testing.T) {
	t.Parallel()
	for _, late := range []struct{ name, row, source, table string }{
		{
			"the pull request's run",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 7, 1, 'none', now(), 'unknown', '{}', '{}', false)`,
			`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url) values ('Acme/Free', 7, 'pr_checks', 11, 'none', now(), now(), 'https://github.com/acme/free/actions/runs/7')`,
			`merge_bot_run_causes`,
		},
		{
			"the run of the pull request's commit",
			`insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 1, 8, 'work')`,
			`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (8, 1, 8, 'Acme/Free', lpad('b', 40, '0'), 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 8, 1, 'late')`,
			`merge_bot_staging_cancels`,
		},
		{
			"the queue's group",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 9, 1, 'queued', now(), 'unknown', '{}', '{}', false)`,
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/free', 'queued', 'refs/heads/gh-readonly-queue/main/pr-11-base', 'base')`,
			`merge_bot_run_causes`,
		},
		{
			"the queue's group by the name of its branch alone",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 9, 1, 'queued', now(), 'unknown', '{}', '{}', false)`,
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/free', 'queued', 'gh-readonly-queue/main/pr-11-base', 'base')`,
			`merge_bot_run_causes`,
		},
		{
			"the batch's staging",
			`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 1, 'late', 'group')`,
			`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 'a0000000-0000-4000-8000-000000000009', 'b', '[{"number":11}]', '[]')`,
			`merge_bot_staging_pushes`,
		},
	} {
		t.Run(late.name, func(t *testing.T) {
			t.Parallel()
			database := openRepositories(t)
			storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
			require := func(when, want string) {
				t.Helper()
				var held string
				if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', target_project_keys, source_rule_required) from public.`+late.table).Scan(&held); err != nil || held != want {
					t.Errorf("%s, the row of %s holds %q (%v), want %q", when, late.table, held, err, want)
				}
			}
			changeRow(t, database, late.row)
			require("before "+late.name, "{} t")
			changeRow(t, database, late.source)
			require("after "+late.name, "{HIDE} f")
		})
	}
}

// storeDeployOfRun stores a deploy of a commit that is no pull request's head, so only its run names the pull request that
// it is about, and an event that takes its keys from the deploy.
func storeDeployOfRun(t *testing.T, database *Store) {
	t.Helper()
	storePullRequest(t, database, "acme/default", 11, "VISA-1", false)
	storePullRequest(t, database, "acme/default", 12, "HIDE-1", false)
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
		values ('acme/default', 100, 'deploy', 12, repeat('d', 40), now(), now(), 'https://github.com/acme/default/actions/runs/100')`)
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by)
		select repo, 'delivery', head_sha, now(), 'delivery_run', run_id, url, '{}' from delivery_runs where run_id = 100`)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select 'VISA', 1, 'deploy.written', '{"kind":"system","id":"test"}', jsonb_build_object('id', id, 'repo', repo, 'run_id', run_id, 'url', url), false
		from deploys where run_id = 100`)
}

// TestADeployAndItsEventFollowTheirRun moves the run to another pull request and back.
func TestADeployAndItsEventFollowTheirRun(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storeDeployOfRun(t, database)
	const held = `select string_agg(concat_ws(' ', place, targets, required, unread), ', ' order by place) from (
		select 'run', target_project_keys, source_rule_required, words_unread from delivery_runs where run_id = 100
		union all select 'deploy', target_project_keys, source_rule_required, words_unread from deploys where run_id = 100
		union all select 'event', target_project_keys, source_rule_required, words_unread from events where type = 'deploy.written'
	) stored(place, targets, required, unread)`
	contentWant(t, database, held, "deploy {HIDE} f f, event {HIDE} f f, run {HIDE} f f")
	changeRow(t, database, `update delivery_runs set pr_number = 11 where run_id = 100`)
	contentWant(t, database, held, "deploy {VISA} f f, event {VISA} f f, run {VISA} f f")
	changeRow(t, database, `update delivery_runs set pr_number = 12 where run_id = 100`)
	contentWant(t, database, held, "deploy {HIDE} f f, event {HIDE} f f, run {HIDE} f f")
}

// TestADeployIsReadByWhoReadsItsRun reads what storeDeployOfRun stores as a reader who may not see HIDE.
func TestADeployIsReadByWhoReadsItsRun(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storeDeployOfRun(t, database)
	const run = `select 'run' from delivery_runs where run_id = 100
		union all select 'deploy' from deploys where run_id = 100
		union all select 'event' from events where type = 'deploy.written' order by 1`
	for _, outsider := range []repositoryReader{openOutsider, limitedOutsider} {
		requireRepositoryRows(t, database, outsider, "a run for a pull request of HIDE", "", run)
	}
	requireRepositoryRows(t, database, openMember, "a run for a pull request of HIDE", "", run, "deploy", "event", "run")
	requireRepositoryRows(t, database, openOutsider, "while no project is private", `update projects set visibility = 'public'`, run, "deploy", "event", "run")
	changeRow(t, database, `update delivery_runs set pr_number = 11 where run_id = 100`)
	requireRepositoryRows(t, database, openOutsider, "once the run names a pull request of VISA", "", run, "deploy", "event", "run")
	changeRow(t, database, `update delivery_runs set pr_number = 12 where run_id = 100`)
	requireRepositoryRows(t, database, openOutsider, "once the run names the pull request of HIDE again", "", run)
}

func TestARowStoredBeforeItsPullRequestFollowsEachRecordOfIt(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	dropRowConstraints(t, database)
	const repo, number = "acme/free", 12
	first, second := fmt.Sprintf("%040x", 12), fmt.Sprintf("%040x", 13)
	rows := map[string]map[string]any{
		"branch_commits":             {"sha": first},
		"ci_check_suites":            {"head_sha": first},
		"delivery_changes":           {"kind": "pull_request", "ref": fmt.Sprint(number)},
		"merge_bot_stagings":         {"members": []any{}, "commits": []any{}, "sha": first},
		"merge_window_stack_lending": {"lower_pr": number, "lender_pr": number},
		"pull_request_reviews":       {"number": number},
	}
	tables := slices.Sorted(maps.Keys(rows))
	for _, table := range tables {
		rows[table]["repo"] = repo
		plant(t, database, table, rows[table])
		// An update stamps a row without keys only as the fill of its table.
		contentExec(t, database, keyFillTableSetting(table)+"; update public."+table+" set repo = repo")
	}
	for _, record := range []struct{ name, stored string }{
		{"its head", `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ('acme/free', 12, '` + first + `', 'work', 'open')`},
		{"its delivery row", `insert into delivery_pull_requests (repo, number, title, url, author) values ('acme/free', 12, 'Work', 'https://github.com/acme/free/pull/12', 'carol')`},
		{"its words", `update delivery_pull_requests set ` + strings.Replace(wordsNamingNothing, "attribution_title_keys = '{}'", "attribution_title_keys = '{HIDE-1}'", 1)},
		{"another head", `update pull_request_heads set head_sha = '` + second + `'`},
		{"its former head", `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/free', 12, '` + first + `')`},
	} {
		changeRow(t, database, record.stored)
		settleItems(t, database)
		requireRowSecurityExpectedKeys(t, database, tables)
		if t.Failed() {
			t.Fatalf("a row stored before %s does not follow it", record.name)
		}
	}
	for _, table := range tables {
		contentWant(t, database, "select target_project_keys::text from public."+table+" where repo = 'acme/free'", "{HIDE}")
	}
}

func TestAnUnfilledRepositoryRowAdmitsAnOpenViewerAlone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const (
		unfilled = `set local session_replication_role = replica; update deploys` + unfillRepositoryKeys + `; set local session_replication_role = origin`
		deploys  = `select repo from deploys order by repo`
	)
	every := readRepositoryRows(t, database, openMember, "", deploys)
	requireRepositoryRows(t, database, openMember, "unfilled", unfilled, deploys, every...)
	requireRepositoryRows(t, database, openOutsider, "unfilled", unfilled, deploys, "acme/free")
	for _, reader := range []repositoryReader{limitedOutsider, limitedMember, noReader} {
		requireRepositoryRows(t, database, reader, "unfilled", unfilled, deploys)
	}
	requireRepositoryRows(t, database, openOutsider, "unfilled while no project is private",
		`update projects set visibility = 'public'; `+unfilled, deploys, every...)
}

func TestAChangeThatNamesNoRepositoryKeepsItsRule(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into delivery_changes (at, kind, run_kind, repo, ref, t_old) values
		(now(), 'settings', null, null, null, '2026-01-01T00:00:00Z'),
		(now(), 'issue_facts', null, 'VISA', 'VISA-1', '2026-01-01T00:00:00Z'),
		(now(), 'issue_facts', null, 'HIDE', 'HIDE-1', '2026-01-01T00:00:00Z'),
		(now(), 'run', 'deploy', 'acme/closed', '1', '2026-01-01T00:00:00Z'),
		(now(), 'run', 'deploy', 'acme/free', '1', '2026-01-01T00:00:00Z')`)
	const changes = `select concat_ws(' ', kind, repo) from delivery_changes where t_old = '2026-01-01T00:00:00Z' order by 1`
	requireRepositoryRows(t, database, openOutsider, "as stored", "", changes, "issue_facts VISA", "run acme/free", "settings")
	requireRepositoryRows(t, database, limitedOutsider, "as stored", "", changes, "issue_facts VISA")
	requireRepositoryRows(t, database, openMember, "as stored", "", changes,
		"issue_facts HIDE", "issue_facts VISA", "run acme/closed", "run acme/free", "settings")
	requireRepositoryRows(t, database, noReader, "as stored", "", changes)
	judged := repositoryPolicyWith(t, "delivery_changes", requestRowViewer, func(predicate string) string {
		return strings.Replace(predicate, ` or ("repo" like '%/%') is not true`, "", 1)
	})
	requireRepositoryRows(t, database, limitedOutsider, "with the source rule for every change", judged, changes)
}

var viewerRepositoryLists = []string{viewerClosedRepositories, viewerHiddenNamedRepositories}

func TestTheRepositoryListsAnswerTheRequestRoleAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range viewerRepositoryLists {
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', prosecdef, provolatile, proparallel, proconfig,
				has_function_privilege('dispatch_app', oid, 'EXECUTE'),
				exists (select from aclexplode(coalesce(proacl, acldefault('f', proowner))) held
					where held.grantee not in (proowner, 'dispatch_app'::regrole::oid, 'dispatch_open'::regrole::oid)))
			from pg_proc where oid = ('public.' || $1 || '()')::regprocedure`, name).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if want := `t s s {"search_path=pg_catalog, public, pg_temp"} t f`; held != want {
			t.Errorf("%s is %q, want %q", name, held, want)
		}
	}
}

func TestTheRepositoryListsReadNoNamingRowWhileTheyHideNothing(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	read := func(name, visibility string, open bool) (repositories []string, scans int) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `update projects set visibility = $1 where key = 'HIDE'`, visibility); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', 'VISA', true), set_config('dispatch.viewer_open', $1, true)`, fmt.Sprint(open)); err != nil {
			t.Fatal(err)
		}
		count := func() (scans int) {
			t.Helper()
			if err := tx.QueryRow(t.Context(), `select coalesce(sum(pg_stat_get_xact_numscans(c.oid)), 0)::bigint from pg_class c left join pg_index i on i.indexrelid = c.oid
				where coalesce(i.indrelid, c.oid) = any(array['architecture_sources', 'spec_sources', 'issue_external_links', 'pull_request_heads',
					'delivery_pull_requests', 'pull_request_closes', 'check_results', 'merge_window_stack_lending', 'merge_bot_staging_left', 'merge_bot_stagings']::regclass[]::oid[])`).Scan(&scans); err != nil {
				t.Fatal(err)
			}
			return scans
		}
		before := count()
		if err := tx.QueryRow(t.Context(), `select array(select unnest(public.`+name+`()) order by 1)`).Scan(&repositories); err != nil {
			t.Fatal(err)
		}
		return repositories, count() - before
	}
	want := map[string][]string{
		viewerClosedRepositories:      {"acme/closed", "acme/linked"},
		viewerHiddenNamedRepositories: {"acme/closed", "acme/default", "acme/issue", "acme/linked", "acme/source", "acme/spec"},
	}
	for _, name := range viewerRepositoryLists {
		if repositories, scans := read(name, "public", true); len(repositories) != 0 || scans != 0 {
			t.Errorf("with no private project %s answers %v after %d scans, want none", name, repositories, scans)
		}
		if repositories, scans := read(name, "private", false); len(repositories) != 0 || scans != 0 {
			t.Errorf("for a limited member %s answers %v after %d scans, want none", name, repositories, scans)
		}
		if repositories, scans := read(name, "private", true); !slices.Equal(repositories, want[name]) || scans == 0 {
			t.Errorf("for an open viewer %s answers %v after %d scans, want %v", name, repositories, scans, want[name])
		}
	}
}

func receiverOf(projects string) RowSecurityViewer {
	return RowSecurityViewer{
		Projects:                projects,
		Open:                    "true",
		Parties:                 "'{}'::text[]",
		ClosedRepositories:      ClosedRepositoriesSQL(projects, "true"),
		HiddenNamedRepositories: HiddenNamedRepositoriesSQL(projects, "true"),
	}
}

func TestAReceiverWithoutItsRepositoryListsIsRefused(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const outside, inside = "'{VISA}'::text[]", "'{HIDE,VISA}'::text[]"
	reads := func(viewer RowSecurityViewer, from string, q Queryer) []string {
		t.Helper()
		predicate, err := RowSecurityPredicate(RowSecurityClasses, "deploys", "t", viewer)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := q.Query(t.Context(), `select t.repo from `+from+` t where `+predicate+` order by t.repo`)
		if err != nil {
			t.Fatal(err)
		}
		repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return repositories
	}
	opened := []string{"acme/default", "acme/free", "acme/issue", "acme/source", "acme/spec"}
	every := []string{"acme/closed", "acme/default", "acme/free", "acme/issue", "acme/linked", "acme/source", "acme/spec"}
	if got := reads(receiverOf(outside), "deploys", database.Pool); !slices.Equal(got, opened) {
		t.Errorf("a receiver outside HIDE reads the deploys of %v, want %v", got, opened)
	}
	if got := reads(receiverOf(inside), "deploys", database.Pool); !slices.Equal(got, every) {
		t.Errorf("a receiver who sees HIDE reads the deploys of %v, want %v", got, every)
	}
	settings := receiverOf(outside)
	settings.ClosedRepositories, settings.HiddenNamedRepositories = requestRowViewer.ClosedRepositories, requestRowViewer.HiddenNamedRepositories
	if got := reads(settings, "deploys", database.Pool); !slices.Equal(got, every) {
		t.Errorf("with the lists of a transaction without a viewer, a receiver outside HIDE reads the deploys of %v, want each of %v", got, every)
	}

	const free = `(select 'acme/free' as repo, '{}'::text[] as target_project_keys, false as target_owner_required, '{}'::text[] as target_parties, true as source_rule_required, false as words_unread)`
	if got := reads(receiverOf(outside), free, database.Pool); !slices.Equal(got, []string{"acme/free"}) {
		t.Errorf("the owner judges the open repository as %v, want it read", got)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if got := reads(receiverOf(outside), free, tx); len(got) != 0 {
		t.Errorf("a request's role, which sees no hidden name, judges %v as read, want none", got)
	}

	const unfilled = `(select 'acme/free' as repo, 'deploy.written' as type, '{"repo":"acme/free"}'::jsonb as payload, 'VISA' as subject_project, null::text as owner,
			null::text[] as parties, '{VISA}'::text[] as target_project_keys, false as target_owner_required, '{}'::text[] as target_parties,
			flags.source_rule_required, flags.words_unread
		from (values (false, null::boolean), (null, false), (null, null)) flags(source_rule_required, words_unread)) t`
	readOnlyLogin := RowSecurityViewer{Projects: outside, Open: "false", Parties: "'{}'::text[]", Anonymous: true}
	nullPasses := strings.NewReplacer(`"source_rule_required" is false`, `"source_rule_required" is not true`, `"words_unread" is false`, `"words_unread" is not true`)
	for _, table := range append(repositoryRowRelations(t), "events") {
		for name, missing := range map[string]func(*RowSecurityViewer){
			"closed":       func(viewer *RowSecurityViewer) { viewer.ClosedRepositories = "" },
			"hidden-named": func(viewer *RowSecurityViewer) { viewer.HiddenNamedRepositories = "" },
			"two lists of": func(viewer *RowSecurityViewer) { viewer.ClosedRepositories, viewer.HiddenNamedRepositories = "", "" },
		} {
			viewer := receiverOf(outside)
			missing(&viewer)
			if predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", viewer); err == nil || predicate != "" {
				t.Errorf("without the %s repositories %s has the rule %q (%v), want a refusal", name, table, predicate, err)
			}
		}
		predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", readOnlyLogin)
		if err != nil {
			t.Fatal(err)
		}
		admitted := func(predicate string) (rows int) {
			t.Helper()
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+unfilled+` where `+predicate).Scan(&rows); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			return rows
		}
		if rows := admitted(predicate); rows != 0 {
			t.Errorf("the read-only login's form of %s admits %d rows with an unfilled flag, want none", table, rows)
		}
		if rows := admitted(nullPasses.Replace(predicate)); rows != 3 && len(RowSecurityClasses[table].Targets) != 0 {
			t.Errorf("where an unfilled flag passes, the read-only login's form of %s admits %d rows, want 3", table, rows)
		}
	}
}

func TestAnAnonymousViewerReadsOnlyAClaimedReadPullRequestsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	viewer := RowSecurityViewer{Projects: "'{VISA}'::text[]", Open: "false", Parties: "'{}'::text[]", Anonymous: true}
	const rows = `(values
		('claimed', 'acme/free', '{VISA}'::text[], false, '{}'::text[], false, false),
		('hidden', 'acme/free', '{HIDE}', false, '{}', false, false),
		('source rule', 'acme/free', '{VISA}', false, '{}', true, false),
		('null source rule', 'acme/free', '{VISA}', false, '{}', null::boolean, false),
		('null words', 'acme/free', '{VISA}', false, '{}', false, null::boolean),
		('no repository', null, '{VISA}', false, '{}', true, true),
		('no repository and no target', null, '{}', false, '{}', true, true)
	) t (name, repo, target_project_keys, target_owner_required, target_parties, source_rule_required, words_unread)`
	for _, read := range []struct {
		what, table string
		change      func(string) string
		want        []string
	}{
		{"a review", "pull_request_reviews", nil, []string{"claimed"}},
		{"a review where a null flag passes", "pull_request_reviews", func(predicate string) string {
			return strings.NewReplacer(`"source_rule_required" is false`, `"source_rule_required" is not true`, `"words_unread" is false`, `"words_unread" is not true`).Replace(predicate)
		}, []string{"claimed", "null source rule", "null words"}},
		{"a delivery change", "delivery_changes", nil, []string{"claimed", "no repository"}},
		{"a repository", "merge_window_repositories", nil, nil},
	} {
		predicate, err := RowSecurityPredicate(RowSecurityClasses, read.table, "t", viewer)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(predicate, "public.") {
			t.Errorf("the rule of %s calls a function that an anonymous viewer may not run: %s", read.table, predicate)
		}
		if read.change != nil {
			predicate = read.change(predicate)
		}
		var got []string
		if err := database.Pool.QueryRow(t.Context(), `select array(select t.name from `+rows+` where `+predicate+` order by t.name)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("an anonymous viewer reads %q of %s, want %q", got, read.what, read.want)
		}
	}
}

func TestAStoredRowTakesItsSourceRuleThoughItsTargetsWereFilled(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 10, "VISA-1", false)
	changeRow(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('acme/free', 10, 'carol', 10, 'APPROVED', 'reviewed', now())`)
	fillRowSecurityKeys(t, database)
	const review = `select concat_ws(' ', target_project_keys, coalesce(source_rule_required::text, 'null'), coalesce(words_unread::text, 'null')) from pull_request_reviews`
	contentWant(t, database, review, "{VISA} false false")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
			update pull_request_reviews set source_rule_required = null, words_unread = null;
			delete from key_fills where table_name = 'pull_request_reviews_source_rule'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, review, "{VISA} null null")
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Fatalf("while a row lacks its source rule KeyFillsDone=%t (%v), want false", done, err)
	}
	fillRowSecurityKeys(t, database)
	contentWant(t, database, review, "{VISA} false false")

	places := map[string]int{}
	for place, fill := range rowSecurityKeyFills() {
		places[fill.progress+"/"+fill.table] = place
	}
	for _, table := range repositoryRowRelations(t) {
		own, found := places[table+"_source_rule/"+table]
		if !found {
			t.Errorf("no fill gives the stored rows of %s their source rule", table)
		}
		for _, edge := range RowSecurityClasses[table].Targets {
			if above := places[edge.Table+"_source_rule/"+edge.Table]; edge.Second && edge.Table != table && above > own {
				t.Errorf("the fill of %s runs before the fill of %s, which gives it the source rule", table, edge.Table)
			}
		}
	}
}

var repositoryAlone = regexp.MustCompile(`^\(*(?:lower\()?repo\)? = `)

func unsearchedRepositoryRows(t *testing.T, plan json.RawMessage, alias string) []string {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	var searches func(at int) bool
	searches = func(at int) bool {
		switch node := nodes[at]; node.Type {
		case "BitmapOr":
			return !slices.ContainsFunc(children[at], func(child int) bool { return !searches(child) })
		case "BitmapAnd":
			return slices.ContainsFunc(children[at], searches)
		case "Bitmap Heap Scan":
			return slices.ContainsFunc(children[at], func(child int) bool { return strings.HasPrefix(nodes[child].Type, "Bitmap") && searches(child) })
		case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
			return node.IndexCond != "" && (!repositoryAlone.MatchString(node.IndexCond) || strings.Contains(node.IndexCond, " AND "))
		}
		return false
	}
	var problems []string
	read := false
	for at, node := range nodes {
		if node.Alias != alias || node.Relation == "" || node.Type == "ModifyTable" {
			continue
		}
		read = true
		if !searches(at) {
			problems = append(problems, explaintest.Outline(t, plan))
		}
	}
	if !read {
		problems = append(problems, "the plan reads no row of the child:\n"+explaintest.Outline(t, plan))
	}
	return problems
}

// longRepositoryHistory gives each indexed relation enough rows that a plan which reads a whole repository costs more than
// one that searches.
const longRepositoryHistory = `set local session_replication_role = replica;
	insert into branch_commits (repo, branch, sha, on_branch) select 'acme/free', 'main', to_hex(n), true from generate_series(1000, 1999) n;
	insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		select 'acme/free', to_hex(n), to_hex(n + 5000), true, now() from generate_series(1000, 1999) n;
	insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
		select 'acme/free', n, 'pr_checks', case when n % 2 = 0 then n end, to_hex(n), now(), now(), 'run' from generate_series(1000, 1999) n;
	insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
		select 'acme/free', 'web', lpad(to_hex(n), 40, '0'), now(), 'route', '{}' from generate_series(1000, 1999) n;
	insert into merge_bot_merges (repo, action, layers)
		select 'acme/free', 'drained', jsonb_build_array(jsonb_build_object('number', n)) from generate_series(1000, 1999) n;
	insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
		select 'acme/free', n, 1, to_hex(n), now(), 'leaves', array[n], '{}', false from generate_series(1000, 1999) n;
	insert into merge_bot_staging_cancels (repo, staging, n, run, work)
		select 'acme/free', gen_random_uuid(), 1, n, 'work' from generate_series(1000, 1999) n;
	insert into merge_bot_staging_pushes (repo, staging, n, ref, reason, run)
		select 'acme/free', gen_random_uuid(), 1, 'staging-' || n, 'group', n from generate_series(1000, 1999) n;
	insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
		select 'acme/free', gen_random_uuid(), gen_random_uuid(), 'b', jsonb_build_array(jsonb_build_object('number', n)), '[]', to_hex(n), now()
		from generate_series(1000, 1999) n;
	insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
		select 'acme/free', to_hex(n), 'refs/heads/gh-readonly-queue/main/pr-' || n || '-base', 'base' from generate_series(1000, 1999) n`

func TestAChangedPullRequestSearchesForItsRowsOfALongHistory(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), longRepositoryHistory)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	indexed := map[string]bool{}
	for _, index := range repositoryRowIndexes {
		indexed[index.table] = true
		changeRow(t, database, "analyze public."+index.table)
	}
	planner := newPropagationPlanner(t, database)
	problems := func() map[string][]string {
		t.Helper()
		found, planned := map[string][]string{}, map[string]bool{}
		for _, lookup := range installedPropagationLookups(t, database) {
			if lookup.source != "pull_request_items" && lookup.source != "pull_request_item_heads" || !indexed[lookup.child] {
				continue
			}
			planned[lookup.child] = true
			statement := propagationRow.ReplaceAllString(lookup.sql, "($$1).*")
			if !lookup.update {
				statement = "select" + strings.TrimPrefix(statement, "perform")
			}
			plan := explaintest.GenericPlan(t, t.Context(), planner.session, "repository_lookup", statement,
				[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
			if unsearched := unsearchedRepositoryRows(t, plan, lookup.alias); len(unsearched) != 0 {
				found[lookup.child] = append(found[lookup.child], lookup.String()+"\n"+strings.Join(unsearched, "\n"))
			}
		}
		for table := range indexed {
			if !planned[table] {
				t.Errorf("no change of a pull request looks for its rows of %s", table)
			}
		}
		return found
	}
	for table, unsearched := range problems() {
		t.Errorf("a changed pull request reads %s without searching an index:\n%s", table, strings.Join(unsearched, "\n"))
	}
	changeRow(t, database, `drop index deploys_commit`)
	if found := problems(); len(found) != 1 || len(found["deploys"]) == 0 {
		t.Errorf("without the index of its commits, the check finds %v, want deploys alone", found)
	}
}

func TestAStampLeavesTheVersionOfAWindowCheck(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, table := range []string{"pull_request_window_checks", "pull_request_event_window_checks"} {
		changeRow(t, database, `insert into `+table+` (repo, number, head_sha, settlement, failed_checks) values ('acme/widgets', 1, 'shared', '{}', '{}')`)
		version := func() (version int64) {
			t.Helper()
			if err := database.Pool.QueryRow(t.Context(), `select version from `+table).Scan(&version); err != nil {
				t.Fatal(err)
			}
			return version
		}
		inserted := version()
		changeRow(t, database, `update `+table+unfillRepositoryKeys)
		if held := version(); held != inserted {
			t.Errorf("a stamp of %s moves the version of its checks from %d to %d", table, inserted, held)
		}
		changeRow(t, database, `update `+table+` set failed_checks = '{lint}'`)
		if held := version(); held <= inserted {
			t.Errorf("other checks of %s keep the version %d", table, held)
		}
	}
}
