package store

import (
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var ownerRunFunctions = []string{
	"artifacts_item_guard",
	"ask_guard",
	"asks_fill",
	"asks_guard",
	"asks_search",
	"check_scope_owe_applicability",
	"check_scope_owe_document_version",
	"check_scope_owe_former_head",
	"check_scope_owe_head",
	"check_scope_owe_link",
	"check_scope_owe_window_repository",
	"check_states_owe_former_head",
	"check_states_owe_issue_tree",
	"check_states_owe_merge_basis",
	"check_states_owe_project",
	"check_states_owe_project_approval_requirement",
	"check_states_owe_reparented_approval",
	"check_states_owe_verification_approval",
	"ci_check_map_heads_owe",
	"comment_guard",
	"comment_thread_follows_link",
	"comments_fill",
	"comments_guard",
	"component_facts_mirror",
	"components_drop_facts",
	"components_mirror_facts",
	"components_take_facts",
	"delivery_mirror_attribution",
	"delivery_mirror_deploy",
	"delivery_pull_requests_changed",
	"delivery_rank_commit_inputs",
	"delivery_rank_issue_revision",
	"delivery_rank_link_revision",
	"delivery_rank_queue_inputs",
	"delivery_rank_setting_revision",
	"delivery_rank_visibility_revision",
	"delivery_run_jobs_changed",
	"delivery_runs_changed",
	"delivery_session_groups_changed",
	"delivery_settings_changed",
	"dependency_trees_hold",
	"embedding_windows_dequeue",
	"embedding_windows_enqueue",
	"document_words_remove",
	"event_delivery_changed",
	"event_delivery_inserted",
	"event_delivery_removed",
	"event_delivery_source_changed",
	"event_delivery_truncated",
	"event_recipients_comment_id",
	"event_recipients_kept",
	"events_session_projects_inserted",
	"file_text_search_items_queue",
	"github_repository_decision_from_old",
	"github_repository_decision_to_old",
	"github_repository_files_clear",
	"going_request_guard",
	"going_requests_fill",
	"going_requests_guard",
	"going_run_guard",
	"going_runs_fill",
	"going_runs_guard",
	"graph_copy_store_node",
	"graph_copy_store_tuples",
	"graph_nodes_interaction_guard",
	"graph_nodes_item_guard",
	"graph_tuples_interaction_guard",
	"graph_tuples_item_guard",
	"graph_tuples_state_fill",
	"interaction_guard",
	"issue_sessions_session_projects_inserted",
	"item_guard",
	"meaning_vectors_document_marked",
	"meaning_vectors_document_unmarked",
	"meaning_vectors_owner_changed",
	"meaning_vectors_owner_hidden",
	"meaning_vectors_queue_repeats",
	"meaning_vectors_queue_text_change",
	"merge_bot_mirror_mark",
	"merge_bot_mirror_marker",
	"merge_bot_mirror_queue_read",
	"merge_window_mirror_queue",
	"note_search_items_unwritten",
	"person_nodes_bring",
	"person_nodes_lock",
	"person_nodes_note_comment",
	"person_nodes_note_document",
	"person_nodes_note_tie",
	"person_nodes_settle",
	"priority_members_recompute",
	"pull_request_former_heads_to_items",
	"pull_request_heads_left_commits",
	"pull_request_item_heads_same_commit",
	"pull_request_item_heads_to_former",
	"refs_grammar_owe_ask_scope",
	"search_upkeep_artifact_versions_mark",
	"search_upkeep_artifacts_mark",
	"search_upkeep_count_rows",
	"search_upkeep_embedding_rows",
	"search_upkeep_issues_mark",
	"search_upkeep_off",
	"search_upkeep_preserve_truncated_markdown",
	"search_upkeep_queue_truncate_refused",
	"search_upkeep_touch_slots",
	"search_upkeep_truncated",
	"user_agents_from_old_table",
	"user_agents_to_old_tables",
	"user_ask_snooze_moves_to_threads",
	"user_threads_item_time",
	"user_threads_snooze_states_old",
}

var (
	sqlCommentLine = regexp.MustCompile(`(?m)^\s*--.*$`)
	functionRights = regexp.MustCompile(`(?is)\balter function (?:public\.)?"?(\w+)"?\s*\([^)]*\)([^;]*);` +
		`|\bcreate (?:or replace )?function (?:public\.)?"?(\w+)"?\s*\((.*?)\b(?:as \$|begin atomic\b|return\b)`)
	runsAsOwner  = regexp.MustCompile(`(?i)\bsecurity definer\b`)
	runsAsCaller = regexp.MustCompile(`(?i)\bsecurity invoker\b`)
)

func functionsGivenToTheirOwner(migrations []pgmigrate.Migration) map[string]string {
	given := map[string]string{}
	for _, migration := range migrations {
		for _, match := range functionRights.FindAllStringSubmatch(sqlCommentLine.ReplaceAllString(migration.SQL, ""), -1) {
			name, rights := match[1]+match[3], match[2]+match[4]
			switch {
			case runsAsOwner.MatchString(rights):
				given[name] = migration.Name
			case runsAsCaller.MatchString(rights):
				delete(given, name)
			}
		}
	}
	return given
}

func inRunOrder(migrations []pgmigrate.Migration) []pgmigrate.Migration {
	last := pgmigrate.PlanRun(migrations, nil, pgmigrate.Through(latestVersion)).Steps
	first := slices.DeleteFunc(slices.Clone(migrations), func(m pgmigrate.Migration) bool {
		return slices.ContainsFunc(last, func(after pgmigrate.Migration) bool { return after.Name == m.Name })
	})
	return append(first, last...)
}

func functionsWithTheirCallersRights(t *testing.T, q Queryer, names []string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `select distinct p.proname::text from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname = any($1::text[]) and not p.prosecdef order by 1`, names)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func ownerRunTriggerFunctionsOfPublic(t *testing.T, q Queryer) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `select p.proname::text from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype and p.prosecdef
		  and exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held
		    where held.grantee = 0 and held.privilege_type = 'EXECUTE') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestTheListedFunctionsRunAsTheirOwner holds ownerRunFunctions, the functions that keep something for everybody whoever
// writes. With their caller's rights they would miss the rows that a policy hides from the caller, and no error would say
// so. Add a line for each such function.
func TestTheListedFunctionsRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range functionsWithTheirCallersRights(t, database.Pool, ownerRunFunctions) {
		t.Errorf("%s runs with its caller's rights after every migration, so it misses the rows that a policy hides from the caller: end with security definer", name)
	}
	rows, err := database.Pool.Query(t.Context(), `select name from unnest($1::text[]) name
		where not exists (select from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = name)`, ownerRunFunctions)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 0 {
		t.Errorf("no migration makes %q any more: take the lines out", gone)
	}
}

// TestAReplacedFunctionKeepsRunningAsItsOwner: create or replace function gives a function its caller's rights again where
// the new text does not say security definer. It asks of every function that a migration has run as its owner, listed or
// not.
func TestAReplacedFunctionKeepsRunningAsItsOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	given := functionsGivenToTheirOwner(inRunOrder(shippedMigrations(t)))
	if len(given) == 0 {
		t.Fatal("no migration has a function run as its owner, so nothing is compared")
	}
	for _, name := range functionsWithTheirCallersRights(t, database.Pool, slices.Collect(maps.Keys(given))) {
		t.Errorf("%s has %s run as its owner, and a later migration replaces it without those rights: end its new definition with security definer set search_path = pg_catalog, public, pg_temp, or say security invoker there", given[name], name)
	}

	control := []pgmigrate.Migration{
		{Name: "1_make", SQL: `create function public.probe_kept() returns integer language sql as $$ select 1 $$;
			create function public.probe_lost() returns integer language sql as $$ select 1 $$;
			create function public.probe_returned() returns integer language sql return 1;
			create function public.probe_given_back() returns integer language sql security definer as $$ select 1 $$;`},
		{Name: "2_rights", SQL: `alter function public.probe_kept() security definer; alter function public.probe_lost() security definer;`},
		{Name: "3_replace", SQL: `create or replace function public.probe_kept() returns integer language sql security definer as $$ select 2 $$;
			create or replace function public.probe_lost() returns integer language sql as $$ select 2 $$;
			create or replace function public.probe_given_back() returns integer language sql security invoker as $$ select 2 $$;`},
	}
	for _, migration := range control {
		execFixture(t, t.Context(), database, migration.Name, migration.SQL)
	}
	if lost := functionsWithTheirCallersRights(t, database.Pool, slices.Collect(maps.Keys(functionsGivenToTheirOwner(control)))); !slices.Equal(lost, []string{"probe_lost"}) {
		t.Errorf("of the replaced functions %q count as lost, want probe_lost alone", lost)
	}
}

// TestALateReplacementLeavesAFunctionToItsOwner: 20261222230008 replaces a function that 20261229080219 has run as its
// owner. A database can hold the second migration before it runs the first one, or before an operator runs its down file.
func TestALateReplacementLeavesAFunctionToItsOwner(t *testing.T) {
	t.Parallel()
	const replaced = `p.proname = 'meaning_vectors_owner_changed'`
	database := openTestStore(t)
	before := publicFunctionRights(t, database, replaced)
	runLate := func(name string) string {
		t.Helper()
		execScript(t, t.Context(), database, "run "+name+" after every migration", readMigrationText(t, name))
		return publicFunctionRights(t, database, replaced)
	}
	const up, down = "20261222230008_meaning_vectors_hides_queue_no_repair.up.sql", "20261222230008_meaning_vectors_hides_queue_no_repair.down.sql"
	for _, name := range []string{down, up} {
		if after := runLate(name); after != before {
			t.Errorf("%s, run after every migration, leaves the function %s, want %s", name, after, before)
		}
	}
	execFixture(t, t.Context(), database, "forget the migration that gave the owner's rights", `delete from schema_migrations where version = 20261229080219`)
	if after := runLate(up); after == before {
		t.Errorf("control: without the migration that gives the owner's rights the function still stands as %s", after)
	}
}

// TestPublicMayExecuteNoOwnerRunTriggerFunction: a role that may execute a trigger function can bind it to a table of its
// own, whose column types run that role's casts with the rights of the function.
func TestPublicMayExecuteNoOwnerRunTriggerFunction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range ownerRunTriggerFunctionsOfPublic(t, database.Pool) {
		t.Errorf("%s runs as its owner and PUBLIC may execute it, so any role that has a table can run code with the owner's rights: revoke execute on it from public", name)
	}

	execFixture(t, t.Context(), database, "make the control's functions", `
		create function public.probe_owner_public() returns trigger language plpgsql security definer as $$ begin return null; end $$;
		create function public.probe_owner_revoked() returns trigger language plpgsql security definer as $$ begin return null; end $$;
		revoke execute on function public.probe_owner_revoked() from public;
		create function public.probe_caller_public() returns trigger language plpgsql as $$ begin return null; end $$`)
	if found := ownerRunTriggerFunctionsOfPublic(t, database.Pool); !slices.Equal(found, []string{"probe_owner_public"}) {
		t.Errorf("of three trigger functions %q count as open to PUBLIC, want probe_owner_public alone", found)
	}
}
