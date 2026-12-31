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
		if hasRepositoryParent(table) != slices.Contains(names, name) {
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
		Tables: repositoryRowsInSourceOrder(t),
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			dropRowConstraints(t, database)
			seedTargetSources(t, database)
			fillRowSecurityKeyCaseTables(t, database, repositoryRowsInSourceOrder(t)...)
		},
		Move: func(t *testing.T, database *Store) {
			changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing+` where repo = 'acme/widgets' and number = 1`)
			changeRow(t, database, `update delivery_pull_requests set issue_key = 'KEYCASE-2', attribution_title_keys = '{KEYCASE-2}' where repo = 'acme/widgets' and number = 1`)
			changeRow(t, database, `update pull_request_heads set issue_key = 'KEYCASE-2' where repo = 'acme/widgets' and number = 1`)
			changeRow(t, database, `update workflow_task_pull_requests set issue_key = 'KEYCASE-2' where repo = 'acme/widgets' and number = 1`)
			readWords(t, database, "acme/widgets", 1, "KEYCASE-2")
		},
		MoveUnchanged: map[string]string{
			"merge_window_code_owners":  noPullRequest,
			"merge_window_repositories": noPullRequest,

			"repository_default_branches":          noPullRequest,
			"workflow_task_readiness_repositories": noPullRequest,
		},
		WriteOld:      repositoryRowsOldWrites,
		WriteOldNever: repositoryRowsNeverUpdated,
		Verify: func(t *testing.T, database *Store, phase string) {
			t.Helper()
			want := "{*,SEEDA} t t"
			if phase == "moved" {
				want = "{SEEDB} f f"
			}
			history := "{*,SEEDA,SEEDB} t t"
			if phase == "moved" {
				history = "{SEEDA,SEEDB} f f"
			}
			for _, row := range []struct{ table, where, want string }{
				{"deploys", "commit_sha = 'shared'", want},
				{"pull_request_reviews", "number = 1", want},
				{"merge_bot_staging_pushes", "run = 1", want},
				{"merge_window_merge_groups", "head_sha = 'none'", want},
				{"merge_window_stack_lending", "lower_issue = 'KEYCASE-1' and lender_issue = 'KEYCASE-2'", history},
				{"pull_request_attribution_moves", "from_key = 'KEYCASE-1' and to_key = 'KEYCASE-2'", history},
				{"merge_window_repositories", "true", "{} t f"},
			} {
				var held string
				if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', target_project_keys, source_rule_required, words_unread)
					from public.`+row.table+` where `+row.where).Scan(&held); err != nil || held != row.want {
					t.Errorf("%s: the row of %s holds %q (%v), want %q", phase, row.table, held, err, row.want)
				}
			}
			for _, projects := range []string{"SEEDA", "SEEDB", "SEEDA,SEEDB", ""} {
				tx := graphRelationshipViewerOpen(t, database, projects, false)
				var admitted bool
				if err := tx.QueryRow(t.Context(), `select admitted from public.pull_request_item_admission('acme/widgets', 1)`).Scan(&admitted); err != nil {
					t.Fatal(err)
				}
				wantAdmitted := phase == "moved" && (projects == "SEEDB" || projects == "SEEDA,SEEDB")
				if admitted != wantAdmitted {
					t.Errorf("%s: viewer %q admitted to the pull request=%t, want %t", phase, projects, admitted, wantAdmitted)
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
}

func repositoryRowsInSourceOrder(t *testing.T) []string {
	t.Helper()
	tables := []string{"pull_request_heads", "delivery_pull_requests", "ci_workflow_runs", "delivery_runs", "merge_window_merge_groups", "merge_bot_stagings"}
	for _, table := range repositoryRowRelations(t) {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}
	return tables
}

var repositoryRowsNeverUpdated = map[string]string{
	"workflow_task_pull_requests":          "a binding is permanent: its writer inserts it and passes over a second one",
	"workflow_task_readiness_repositories": "its writer takes out a repository that is gone and puts in a new one",
}

func repositoryRowsOldWrites(t *testing.T, database *Store) {
	t.Helper()
	written := map[string]string{
		"delivery_run_jobs":             "apply_step = 'an earlier build'",
		"delivery_run_warnings":         "apply_step = 'an earlier build'",
		"merge_bot_pull_request_claims": "updated_at = now()",
		"merge_bot_staging_left":        "log = 'an earlier build'",
		"pull_request_heads":            "checked_at = now()",
		"workflow_task_carried_heads":   "joined_withdrawn = true",
	}
	for _, table := range repositoryRowsInSourceOrder(t) {
		if _, never := repositoryRowsNeverUpdated[table]; never {
			continue
		}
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

func readWords(t *testing.T, database *Store, repo string, number int, issue string) {
	t.Helper()
	settleItems(t, database)
	tag, err := database.Pool.Exec(t.Context(), `update pull_request_items i set own_inputs = jsonb_build_object('version', 1, 'url', 'x',
			'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest,
			'inputs', '{"CitedIssues":[],"BranchKeys":[],"CommitKeys":[],"BodyTrailerKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[]}'::jsonb
				|| jsonb_build_object('HeadRepo', h.repo, 'TitleKeys', array_remove(array[nullif($3::text, '')], null)))
		from pull_request_heads h where h.repo = $1 and h.number = $2 and i.repo = lower(h.repo) and i.number = h.number`, repo, number, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the words of %s#%d in %d items: %v", repo, number, tag.RowsAffected(), err)
	}
	changeRow(t, database, `select public.refresh_pull_request_item_claims(lower($1), $2)`, repo, number)
}

func storePullRequest(t *testing.T, database *Store, repo string, number int, issue string, unread bool) {
	t.Helper()
	changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ($1, $2, $3, 'work', 'open')`,
		repo, number, fmt.Sprintf("%040x", number))
	if !unread {
		changeRow(t, database, `insert into delivery_pull_requests (repo, number, title, url, author)
			values ($1::text, $2::int, 'Work', 'https://github.com/' || $1::text || '/pull/' || $2::int, 'carol')`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set `+wordsNamingNothing+` where repo = $1 and number = $2`, repo, number)
		changeRow(t, database, `update delivery_pull_requests set attribution_title_keys = array_remove(array[nullif($3, '')], null) where repo = $1 and number = $2`, repo, number, issue)
		readWords(t, database, repo, number, issue)
	}
	settleItems(t, database)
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
	for _, late := range []struct{ name, row, source, table, want string }{
		{
			"the pull request's run",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 7, 1, repeat('0', 40), now(), 'unknown', '{}', '{}', false)`,
			`insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url) values ('Acme/Free', 7, 'pr_checks', 11, 'none', now(), now(), 'https://github.com/acme/free/actions/runs/7')`,
			`merge_bot_run_causes`, "{HIDE} f",
		},
		{
			"the run of the pull request's commit",
			`insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 1, 8, 'work')`,
			`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (8, 1, 8, 'Acme/Free', lpad('b', 40, '0'), 'ci.yaml', 'pull_request', 'completed', now(), now(), now(), 8, 1, 'late')`,
			`merge_bot_staging_cancels`, "{HIDE} f",
		},
		{
			"the queue's group",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 9, 1, 'queued', now(), 'unknown', '{}', '{}', false)`,
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/free', 'queued', 'refs/heads/gh-readonly-queue/main/pr-11-base', repeat('0', 40))`,
			`merge_bot_run_causes`, "{HIDE} f",
		},
		{
			"the queue's group by the name of its branch alone",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 9, 1, 'queued', now(), 'unknown', '{}', '{}', false)`,
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/free', 'queued', 'gh-readonly-queue/main/pr-11-base', repeat('0', 40))`,
			`merge_bot_run_causes`, "{HIDE} f",
		},
		{
			"the queue's group on a base that nobody knows",
			`insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled) values ('acme/free', 9, 1, 'queued', now(), 'unknown', '{}', '{}', false)`,
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/free', 'queued', 'refs/heads/gh-readonly-queue/main/pr-11-base', 'base')`,
			`merge_bot_run_causes`, "{HIDE} t",
		},
		{
			"the batch's staging",
			`insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 1, 'late', 'group')`,
			`insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits) values ('acme/free', 'b0000000-0000-4000-8000-000000000009', 'a0000000-0000-4000-8000-000000000009', 'b', '[{"number":11}]', '[]')`,
			`merge_bot_staging_pushes`, "{HIDE} f",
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
			require("after "+late.name, late.want)
		})
	}
}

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

var viewerRepositoryLists = []string{viewerClosedRepositories, viewerHiddenNamedRepositories}

func TestTheRepositoryListsAnswerTheRequestRoleAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range viewerRepositoryLists {
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', prosecdef, provolatile, proparallel, proconfig,
				has_function_privilege('dispatch_app', oid, 'EXECUTE'),
				exists (select from aclexplode(coalesce(proacl, acldefault('f', proowner))) held
					where held.grantee not in (proowner, 'dispatch_app'::regrole::oid) and held.grantee is distinct from to_regrole('dispatch_open')::oid))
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

func readByFullMember(t *testing.T, database *Store, projects, table, row, where string) []string {
	t.Helper()
	predicate, err := RowSecurityPredicate(repositoryEventRegistry, table, "t", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', 'true', true)`, projects); err != nil {
			return err
		}
		rows, err := tx.Query(t.Context(), `select t.`+row+`::text from public.`+table+` t where `+where+` and `+predicate+` order by 1`)
		if err != nil {
			return err
		}
		read, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("read %s as a member who sees %s: %v", table, projects, err)
	}
	return read
}

// TestARowOfALinkedPullRequestThatNobodyStoredStaysClosed: an issue of HIDE links acme/default#900, which Dispatch never
// stored, and VISA opens the repository. A reader who does not see HIDE finds no row about that pull request, whether the
// row or the link came first. The row about a pull request of the same repository that nobody claims shows that the
// repository itself is open to them, and a reader who sees both projects finds every row.
func TestARowOfALinkedPullRequestThatNobodyStoredStaysClosed(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/default", 902, "", false)
	changeRow(t, database, `insert into merge_window_events (repo, number, head, kind, source, event_at)
		select 'acme/default', number, 'head', 'push', 'github', now() from unnest(array[900, 901, 902]) given(number)`)
	changeRow(t, database, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		select 'acme/default', number, 'carol', number, 'APPROVED', 'head', now() from unnest(array[900, 901, 902]) given(number)`)
	changeRow(t, database, `insert into issue_external_links (issue_key, url, kind) values ('HIDE-1', 'https://github.com/acme/default/pull/901', 'url')`)
	for _, settled := range []bool{false, true} {
		if settled {
			settleItems(t, database)
		}
		for _, table := range []string{"merge_window_events", "pull_request_reviews"} {
			for projects, want := range map[string][]string{"VISA": {"902"}, "HIDE,VISA": {"900", "901", "902"}} {
				if read := readByFullMember(t, database, projects, table, "number", "t.repo = 'acme/default'"); !slices.Equal(read, want) {
					t.Errorf("a reader of %s reads the rows of %s about %q with the links settled=%t, want %q", projects, table, read, settled, want)
				}
			}
		}
	}
}

// TestARepositoryNameThatEndsInGitIsClosedAlike: HIDE alone names acme/closed. A row that a client stored under
// acme/closed.git is closed to a reader who does not see HIDE, as the one under the bare name, and one of acme/free.git is not.
func TestARepositoryNameThatEndsInGitIsClosedAlike(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
		select repo, 'web', repeat('0', 40), now(), 'route', '{}' from unnest(array['acme/closed.git', 'acme/free.git']) named(repo)`)
	const named = `t.repo in ('acme/closed', 'acme/closed.git', 'acme/free', 'acme/free.git')`
	for projects, want := range map[string][]string{
		"VISA":      {"acme/free", "acme/free.git"},
		"HIDE,VISA": {"acme/closed", "acme/closed.git", "acme/free", "acme/free.git"},
	} {
		if read := readByFullMember(t, database, projects, "deploys", "repo", named); !slices.Equal(read, want) {
			t.Errorf("a reader of %s reads the deploys of %q, want %q", projects, read, want)
		}
	}
}

// TestAReaderOfEveryProjectReadsARowThatNeedsThemAll: a row whose projects nobody knows yet asks for every project. A
// member who sees each one reads it, and one who misses a project does not.
func TestAReaderOfEveryProjectReadsARowThatNeedsThemAll(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 903, "", false)
	changeRow(t, database, `insert into merge_window_events (repo, number, head, kind, source, event_at) values ('acme/free', 903, 'head', 'push', 'github', now())`)
	for _, target := range []string{"{}", "{" + EveryProjectTarget + "}"} {
		storedByAnEarlierRelease(t, database, `update merge_window_events set target_project_keys = '`+target+`'`)
		for projects, reads := range map[string]bool{"VISA": target == "{}", "HIDE,VISA": true} {
			if read := readByFullMember(t, database, projects, "merge_window_events", "number", "true"); (len(read) == 1) != reads {
				t.Errorf("a reader of %s reads the row for %s: %q, want it read: %t", projects, target, read, reads)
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
		select 'acme/free', to_hex(n), 'refs/heads/gh-readonly-queue/main/pr-' || n || '-base', 'base' from generate_series(1000, 1999) n;
	insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		select 'acme/free', n, 'VISA-1', 'task/' || n from generate_series(1000, 1999) n;
	insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
		select 'VISA-1', md5(n::text)::uuid, 'acme/free', n, 'main', repeat('b', 40), lpad(to_hex(n), 40, '0') from generate_series(1000, 1999) n`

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
	for _, index := range taskWorkflowIndexes {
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
