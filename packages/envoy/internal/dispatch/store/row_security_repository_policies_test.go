package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type repositoryReader struct {
	name, sees string
	open       bool
}

var (
	openOutsider    = repositoryReader{"an open viewer outside HIDE", "VISA", true}
	limitedOutsider = repositoryReader{"a limited member of VISA", "VISA", false}
	openMember      = repositoryReader{"an open member of HIDE", "HIDE,VISA", true}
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
	targetsAlone := rowSecurityTargetPredicate(RowSecurityClasses["deploys"], func(name string) string { return pgx.Identifier{name}.Sanitize() }, requestRowViewer)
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

// TestADeployIsReadByWhoReadsItsRun stores a deploy of a commit that is no pull request's head, so only its run names the
// pull request that it is about. The event of the deploy takes its keys from the deploy.
func TestADeployIsReadByWhoReadsItsRun(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/default", 11, "VISA-1", false)
	storePullRequest(t, database, "acme/default", 12, "HIDE-1", false)
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
		values ('acme/default', 100, 'deploy', 12, repeat('d', 40), now(), now(), 'https://github.com/acme/default/actions/runs/100')`)
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by)
		select repo, 'delivery', head_sha, now(), 'delivery_run', run_id, url, '{}' from delivery_runs where run_id = 100`)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select 'VISA', 1, 'deploy.written', '{"kind":"system","id":"test"}', jsonb_build_object('id', id, 'repo', repo, 'run_id', run_id, 'url', url), false
		from deploys where run_id = 100`)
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
