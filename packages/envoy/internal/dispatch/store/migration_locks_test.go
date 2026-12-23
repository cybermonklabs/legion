package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockListFloor is the version from which every pending migration, main's and this change's alike,
// lists its locks in wantAboveAccessRead, so one a merge brings in without its entry fails whatever
// the change base is. Below it, main's migrations hold an entry only where a reading of their locks
// gave them one.
const lockListFloor = 20261220000000

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation reads the older release's
// up-migration identities from testdata/older_migrations.txt and body digests from
// testdata/older_migration_bodies.txt. It keeps a migration in the initial fixture only when
// olderFixtureKeeps accepts both its historical identity and body digest. It applies every other
// embedded migration in version order over that fixture, keeping SQL rewrites under the same
// lock checks as new versions. It reads from pg_locks every lock each migration's connection
// holds on a table or view that
// existed before this change's migrations ran, and it logs every lock above ACCESS SHARE. No
// migration of this change takes ACCESS EXCLUSIVE on a relation of the held list, the 28 tables
// that long reads hold. The held list is this test's own rule. A pending migration has an exact
// list of locks above ACCESS SHARE where its version is lockListFloor or above, whichever side
// wrote it, and where the change base does not hold it; a later migration added to migrations/
// enters the selected set without an edit to this test and is held to the held-list check. The
// three restatements' ACCESS EXCLUSIVE on graph_edges is the one such lock, and the held list
// admits it, because a sample of the production database's locks found graph_edges with no holder
// in 66.5% of samples, with gaps up to 9.2 s.
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	older := readOlderMigrations(t, "testdata/older_migrations.txt")
	olderBodies := readOlderMigrations(t, "testdata/older_migration_bodies.txt")

	allMigrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	embeddedByName := make(map[string]pgmigrate.Migration, len(allMigrations))
	for _, m := range allMigrations {
		embeddedByName[m.Name] = m
	}

	olderNames := make([]string, 0, len(older))
	for name := range older {
		olderNames = append(olderNames, name)
	}
	slices.Sort(olderNames)
	for _, name := range olderNames {
		if _, ok := embeddedByName[name]; !ok {
			t.Fatalf("testdata/older_migrations.txt names %s, which migrations/ does not hold", name)
		}
		if _, ok := olderBodies[name]; !ok {
			t.Fatalf("testdata/older_migration_bodies.txt has no body digest of %s, which testdata/older_migrations.txt names", name)
		}
	}
	if extra := len(olderBodies) - len(older); extra != 0 {
		t.Fatalf("testdata/older_migration_bodies.txt names %d files that testdata/older_migrations.txt does not", extra)
	}

	// The comment of 20261125125702_after_merge_states.up.sql was corrected after the fixture's
	// commit: it printed the drops and the delete of its down file as separate statements to copy.
	// A database of the older release recorded the identity the fixture lists and applied that text,
	// and the runner accepts that row against the corrected file, through the file's replaces line
	// (pgmigrate.Reconcile), so it applies the file nowhere. The test prepares
	// the file with the rest rather than selecting it: selected, it would be missing from the
	// preparation when 20261203074731_deploy_fan_out, which the fixture lists unchanged, alters its
	// deploys. olderFixtureKeeps keeps it as it keeps every file whose replaces lines accept the
	// listed identity and whose body is the listed one; a text of the file whose body changed would
	// be selected, as every changed file is, so the test stops here instead.
	afterMergeStatesListed := pgmigrate.Identity{Name: "20261125125702_after_merge_states.up.sql", Checksum: "a8befc85b8bc53b6679e2d6f7829ca99018c6492df49baeaeaf04facbd61bd1c"}
	if older[afterMergeStatesListed.Name] != afterMergeStatesListed.Checksum {
		t.Fatalf("testdata/older_migrations.txt does not list %s", afterMergeStatesListed)
	}
	afterMergeStates := embeddedByName[afterMergeStatesListed.Name]
	olderRow := pgmigrate.Recorded{Version: afterMergeStates.Version, Identity: afterMergeStatesListed, Applied: afterMergeStatesListed.Checksum}
	if _, err := pgmigrate.Reconcile([]pgmigrate.Migration{afterMergeStates}, []pgmigrate.Recorded{olderRow}); err != nil {
		t.Fatalf("the runner refuses a database that applied %s against %s: %v", afterMergeStatesListed, afterMergeStates.Identity(), err)
	}
	if !olderFixtureKeeps(afterMergeStates, older, olderBodies) {
		t.Fatalf("%s changed its body since testdata/older_migration_bodies.txt, so the preparation would leave it out under 20261203074731_deploy_fan_out", afterMergeStates.Identity())
	}

	// allMigrations is in version order, so pending keeps that order. A baseline is never one of
	// this change's migrations: it runs only on a version table that records nothing, and the older
	// release's database records every file it covers.
	var pending []pgmigrate.Migration
	var pendingStems []string
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		if m.Baseline != nil || olderFixtureKeeps(m, older, olderBodies) {
			continue
		}
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		pending = append(pending, m)
		pendingStems = append(pendingStems, stem)
		pendingSet[stem] = true
	}
	if len(pending) == 0 {
		t.Fatal("no embedded migration differs from testdata/older_migrations.txt")
	}

	// wantAboveAccessRead is each of this change's migrations' exact locks above ACCESS
	// SHARE on relations that existed before this change, keyed by migration stem, with each
	// relation's lock modes in ascending alphabetical order. The two concurrent builds of the
	// write advice's indexes hold events to SHARE UPDATE EXCLUSIVE, which no read or write of an
	// event waits on, and the concurrent build of check_results_id_text holds check_results to the
	// same lock. The three after those hold issues to SHARE UPDATE EXCLUSIVE, which no read or write
	// of an issue waits on: the fillfactor change, the concurrent build of
	// issues_in_flight_projects, and the concurrent drop of issues_in_flight. The four concurrent
	// builds of the read of a project's repositories hold issues, pull_request_heads,
	// delivery_pull_requests and issue_resolved to the same lock, each its own table, and the
	// concurrent build of the boot snapshot's index of visibility events holds events to it, as
	// the concurrent build of graph_tuples_current_in holds graph_tuples. check_states and
	// check_state_sets, which the widening of a head's check alters, came with this change
	// (20261206090012_check_states), and the outage's migration and the merge window's reconcile
	// attempts migration each make two new tables, and the merge window's file failures migration
	// and the history floors migration one each, so none of those five migrations locks a relation
	// that existed before this change. The move of vector to 0.8.7 alters the extension alone,
	// which locks no relation. Block schema 19's restatement updates the eight supertag nodes and
	// inserts their version tuples, ROW EXCLUSIVE on graph_nodes and graph_tuples, as the lens
	// catalogue's migrations do. The issue spec table's migration adds a column to
	// search_term_queue, which no long read holds, under ACCESS EXCLUSIVE, and its spec table's
	// foreign key takes SHARE ROW EXCLUSIVE on issues to add its trigger; its other tables are new.
	// The document search chunks migration makes new tables and replaces a trigger's function, which
	// locks no table. The related checks' tie mark adds a column to related_checks, which no long
	// read holds, under ACCESS EXCLUSIVE.
	wantAboveAccessRead := map[string]map[string][]string{
		"20261116081010_block_pointer_targets_present": {},
		"20261116172615_graph_nodes_proposed_index": {
			"graph_nodes": {"ShareUpdateExclusiveLock"},
		},
		"20261117042519_block_moved_to_lens": {},
		"20261122230406_interaction_source": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261122230407_graph_nodes_interaction_live_index": {
			"graph_nodes": {"ShareUpdateExclusiveLock"},
		},
		"20261123174710_lens_catalogue": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261123174720_lens_catalogue_further_kinds": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		storeClassRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		storeClassLastRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		lastRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261206140000_refs_store_forms_owed": {},
		"20261206140100_refs_forms_store_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
		"20261210003351_events_issue_person_events": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261210003352_events_issue_session_writes": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261210232943_check_results_id_text": {
			"check_results": {"ShareUpdateExclusiveLock"},
		},
		"20261211023000_refs_result_forms_owed": {},
		"20261211023100_refs_forms_result_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
		"20261205093459_issues_fillfactor": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261207080200_issues_in_flight_projects": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261207080201_drop_issues_in_flight": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261211035406_agent_token_scopes_issue_create": {
			"agent_tokens": {"AccessExclusiveLock"},
		},
		// The delivery-rank revisions live in tables of their own, so the only locks above ACCESS
		// SHARE are the trigger creations' SHARE ROW EXCLUSIVE, which no read waits on.
		// project_rank_orders is this change's own table, so its trigger locks no existing one.
		"20261212070412_delivery_rank_revisions":         {},
		"20261212070437_delivery_rank_project_revisions": {},
		"20261212070505_delivery_rank_issue_trigger": {
			"issues": {"ShareRowExclusiveLock"},
		},
		"20261212070521_delivery_rank_link_trigger": {
			"issue_links": {"ShareRowExclusiveLock"},
		},
		"20261212070554_delivery_rank_setting_trigger": {},
		"20261212092902_delivery_rank_visibility_trigger": {
			"projects": {"ShareRowExclusiveLock"},
		},
		"20261217081055_issues_project_keys": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261217081056_pull_request_heads_issue_repo": {
			"pull_request_heads": {"ShareUpdateExclusiveLock"},
		},
		"20261217081057_delivery_pull_requests_issue_repo": {
			"delivery_pull_requests": {"ShareUpdateExclusiveLock"},
		},
		"20261217091456_issue_resolved_repo": {
			"issue_resolved": {"ShareUpdateExclusiveLock"},
		},
		"20261217175329_check_states_sha256_heads": {},
		"20261217230838_core_outage_items":         {},
		"20261219225547_window_reconcile_attempts": {},
		"20261220000107_graph_tuples_current_in": {
			"graph_tuples": {"ShareUpdateExclusiveLock"},
		},
		"20261220003939_events_project_visibility": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261220063613_vector_0_8_7": {},
		"20261220103500_graph_supertags_version_19": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261220122548_window_file_failures": {},
		"20261220170000_doc_history_floors":   {},
		"20261221032447_issue_spec_search": {
			"issues":            {"ShareRowExclusiveLock"},
			"search_term_queue": {"AccessExclusiveLock"},
		},
		"20261221060000_server_process_batched_flush": {},
		"20261221070000_document_search_chunks":       {},
		"20261221073000_related_checks_tie_capped": {
			"related_checks": {"AccessExclusiveLock"},
		},
		"20261221131500_related_rows_by_key": {},
		"20261221200000_meaning_walk_within": {},
		// The search coverage parts hold the tables they recount in SHARE mode, under a lock_timeout
		// of 500 ms; the change log's kind check is a catalog change under ACCESS EXCLUSIVE of
		// delivery_changes_pending, which no long read holds; the embeddings claims' trigger takes
		// SHARE ROW EXCLUSIVE on embeddings, under 500 ms; events' artifact-created index is a
		// concurrent build.
		"20261209031040_search_coverage_window_parts": {
			"embeddings": {"ShareLock"},
		},
		"20261209040244_events_artifact_created": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261209104327_search_coverage_row_parts": {
			"artifact_versions": {"ShareLock"},
			"check_results":     {"ShareLock"},
			"handoffs":          {"ShareLock"},
		},
		"20261209161923_document_search_fastupdate": {},
		"20261209213003_embeddings_issue_owed":      {},
		"20261210105529_delivery_change_log_pending": {
			"delivery_changes_pending": {"AccessExclusiveLock"},
		},
		"20261211002449_user_threads_writer_read_mark":        {},
		"20261211140312_embeddings_issue_spec_vectorless_row": {},
		"20261215120225_meaning_vectors_owner_tries":          {},
		"20261215130306_meaning_vectors_owner_repair_batches": {},
		"20261216004846_search_items_bm25_manual_compaction":  {},
		"20261216010614_meaning_vectors_partition_repairs":    {},
		"20261216012128_search_index_rebuilds":                {},
		"20261216173438_pg_prewarm":                           {},
		"20261216173439_cache_replay":                         {},
		"20261217104500_embeddings_claims": {
			"embeddings": {"ShareRowExclusiveLock"},
		},
		"20261217104501_meaning_vectors_owed_copy":                {},
		"20261217104502_embeddings_pending_head":                  {},
		"20261218025452_meaning_vectors_repair_owner_window_read": {},
		"20261218031417_meaning_vectors_default_writes":           {},
		"20261220161500_meaning_vectors_repair_owner_seek":        {},
		// Main's migrations that the merge brings in, which the older release's fixture does not keep
		// either, so they run here as pending. The backlink counts' triggers and the merge bot's claims
		// take SHARE ROW EXCLUSIVE on the table they trigger on or name; the commit-SHA checks drop and
		// add a CHECK NOT VALID, a catalog change under ACCESS EXCLUSIVE; the text trees' check and
		// partitioning lock text_trees, which no long read holds, each under a lock_timeout of 1 s.
		"20261220151619_merge_bot_staging_left_log":       {},
		"20261221001222_meaning_vectors_fill_progress_at": {},
		"20261221010251_merge_bot_merges_refusals":        {},
		"20261221015400_backlink_counts":                  {},
		"20261221015401_backlink_counts_artifacts_triggers": {
			"artifacts": {"ShareRowExclusiveLock"},
		},
		"20261221015402_backlink_counts_ask_block_refs_triggers": {
			"ask_block_refs": {"ShareRowExclusiveLock"},
		},
		"20261221015403_backlink_counts_ask_blocks_triggers": {
			"ask_blocks": {"ShareRowExclusiveLock"},
		},
		"20261221015404_backlink_counts_block_refs_triggers": {
			"block_refs": {"ShareRowExclusiveLock"},
		},
		"20261221015405_backlink_counts_comment_block_refs_triggers": {
			"comment_block_refs": {"ShareRowExclusiveLock"},
		},
		"20261221015406_backlink_counts_comment_blocks_triggers": {
			"comment_blocks": {"ShareRowExclusiveLock"},
		},
		"20261221015407_backlink_counts_document_blocks_triggers": {
			"document_blocks": {"ShareRowExclusiveLock"},
		},
		"20261221015408_backlink_counts_graph_nodes_triggers": {
			"graph_nodes": {"ShareRowExclusiveLock"},
		},
		"20261221015409_backlink_counts_graph_tuples_triggers": {
			"graph_tuples": {"ShareRowExclusiveLock"},
		},
		"20261221015410_backlink_counts_message_block_refs_triggers": {
			"message_block_refs": {"ShareRowExclusiveLock"},
		},
		"20261221015411_backlink_counts_message_blocks_triggers": {
			"message_blocks": {"ShareRowExclusiveLock"},
		},
		"20261221015412_backlink_counts_refs_triggers": {
			"refs": {"ShareRowExclusiveLock"},
		},
		"20261221052955_check_results_commit_sha256": {
			"check_results": {"AccessExclusiveLock"},
		},
		"20261221052956_spec_check_results_commit_sha256": {
			"spec_check_results": {"AccessExclusiveLock"},
		},
		"20261221052957_deploys_commit_sha256": {
			"deploys": {"AccessExclusiveLock"},
		},
		"20261221052958_spec_check_run_reads_head_sha256": {
			"spec_check_run_reads": {"AccessExclusiveLock"},
		},
		"20261221052959_check_states_sha256_remark": {},
		"20261221081300_text_trees_legacy_check": {
			"text_trees": {"AccessExclusiveLock"},
		},
		"20261221081301_text_trees_legacy_validate": {
			"text_trees": {"ShareUpdateExclusiveLock"},
		},
		"20261221081302_text_trees_partitioned": {
			"text_trees": {"AccessExclusiveLock"},
		},
		"20261221082654_owner_lock_gate_retired": {
			"dashboard_builds": {"ShareRowExclusiveLock"},
			"server_processes": {"ShareRowExclusiveLock"},
		},
		"20261221100612_user_threads_unread_covering": {
			"user_threads": {"ShareUpdateExclusiveLock"},
		},
		"20261221120305_user_threads_dismissed_covering": {
			"user_threads": {"ShareUpdateExclusiveLock"},
		},
		"20261221211037_legion_current_tree_above": {
			"legion_current": {"ShareUpdateExclusiveLock"},
		},
		"20261221220000_merge_bot_pull_request_claims": {
			"pull_request_heads": {"ShareRowExclusiveLock"},
		},
		"20261222110000_backlink_marks_unnotified": {},
		// Main's migrations that the seventh merge brings in, pending here as the others are. The
		// controller's status binding adds two columns and copies the binding into them, on a table
		// of one row a project; the announcements' emits, the token expiries and the supertags'
		// plan-task rows each change a table no long read holds.
		"20261221220100_merge_bot_drop_person_order_journal": {},
		"20261221234500_project_controller_status_binding": {
			"project_controllers": {"AccessExclusiveLock", "RowExclusiveLock"},
		},
		"20261222010748_artifact_versions_text_form":     {},
		"20261222010749_artifact_version_text_functions": {},
		"20261222010750_server_processes_version_forms":  {},
		// Adding the nullable token_write takes duty_holds' ACCESS EXCLUSIVE for the catalog write
		// alone. duty_holds is no held relation: the transactions that read it, the text-versions
		// fill's batch and the outbox's role-expiry check, are short, and each attempt's wait for the
		// lock is bounded by pgmigrate's LockTimeout (the migration's comment names what that wait
		// costs).
		"20261222023259_duty_holds_token_write": {
			"duty_holds": {"AccessExclusiveLock"},
		},
		"20261222051742_server_build_announcements_emits": {
			"server_build_announcements": {"AccessExclusiveLock"},
		},
		"20261222054128_merge_bot_runner_events":   {},
		"20261222072730_pull_request_head_in_repo": {},
		"20261222114300_agent_token_expiry": {
			"agent_read_tokens": {"AccessExclusiveLock"},
			"agent_tokens":      {"AccessExclusiveLock"},
		},
		"20261222114350_check_run_publications": {},
		"20261222135642_graph_supertags_plan_task_pull_request": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261222135742_graph_supertags_plan_task_needs": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261222140000_artifact_versions_issues_search_forms": {},
		// Main's migrations that the eighth merge brings in. The new tables, functions and receipts lock
		// no existing relation above a read; each nullable column takes its table's ACCESS EXCLUSIVE for
		// the catalog write alone, on tables no long read holds; going_run_grants' foreign key adds its
		// trigger on agent_tokens; the moves' two triggers take pull_request_heads in SHARE ROW
		// EXCLUSIVE; and the plan-task supertags restate their nodes as the earlier supertag rows do.
		"20261222135800_merge_bot_claim_held": {},
		"20261222135801_merge_window_repositories_private": {
			"merge_window_repositories": {"AccessExclusiveLock"},
		},
		"20261222141718_ci_check_runs": {},
		"20261222141800_role_holder_session_proof": {
			"issue_role_session_holders": {"AccessExclusiveLock"},
		},
		"20261222141900_going_run_tables": {
			"agent_tokens":     {"ShareRowExclusiveLock"},
			"server_processes": {"AccessExclusiveLock"},
		},
		"20261222142000_pull_request_heads_read_via": {
			"pull_request_heads": {"AccessExclusiveLock"},
		},
		"20261222142001_pull_request_moves_owed": {
			"pull_request_heads": {"ShareRowExclusiveLock"},
		},
		"20261222142100_graph_supertags_plan_task_workspace": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261222174908_merge_window_step_pull_request": {},
		"20261222175000_release_pass_receipts":          {},
		// Main's migrations that the ninth merge brings in. Each trigger takes its table's SHARE ROW
		// EXCLUSIVE, under the 500 ms lock_timeout its file sets where it names one; each concurrent
		// build takes SHARE UPDATE EXCLUSIVE, which no read or write of its table waits on; the
		// nullable columns take ACCESS EXCLUSIVE for the catalog write alone; and the seed and the
		// fill write rows of the new owed table and of legion_current. ask_rewrites and
		// issue_task_progress_rules are newer than the older release, so the draft's columns and the
		// rule's index lock no table that existed before.
		"20261222175200_ask_rewrite_draft": {},
		"20261222175300_server_processes_membership_notify": {
			"server_processes": {"ShareRowExclusiveLock"},
		},
		"20261222175301_search_items_queue_notify": {
			"search_items_queue": {"ShareRowExclusiveLock"},
		},
		"20261222175302_build_announcements_notify": {
			"server_build_announcements": {"ShareRowExclusiveLock"},
		},
		"20261222175303_build_announcements_unpublished": {
			"server_build_announcements": {"ShareUpdateExclusiveLock"},
		},
		"20261222175304_task_progress_owed":             {},
		"20261222175305_issue_task_progress_rules_rule": {},
		"20261222175306_task_progress_owe":              {},
		"20261222175307_task_progress_owe_versions": {
			"artifact_versions": {"ShareRowExclusiveLock"},
		},
		"20261222175308_task_progress_owe_issues": {
			"issues": {"ShareRowExclusiveLock"},
		},
		"20261222175309_task_progress_owed_seed": {},
		"20261222175310_server_processes_heartbeat_at": {
			"server_processes": {"ShareUpdateExclusiveLock"},
		},
		"20261222175400_merge_window_base_force_pushes": {},
		"20261222194300_legion_current_changed_at": {
			"legion_current":      {"AccessExclusiveLock"},
			"legion_observations": {"AccessExclusiveLock"},
		},
		"20261222194310_legion_current_changed_at_fill": {
			"legion_current": {"RowExclusiveLock"},
		},
		// The nullable columns and the trigger of github_rate_limits take its ACCESS EXCLUSIVE and
		// SHARE ROW EXCLUSIVE. It is no held relation: each statement on it is one short row read or
		// upsert.
		"20261222194400_github_rate_limits_shared_until": {
			"github_rate_limits": {"AccessExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20261222194500_going_plans": {},
		// Main's migrations that the eleventh merge brings in. The nullable columns and the NOT VALID
		// check take ACCESS EXCLUSIVE for the catalog write alone; new_issue_settings and
		// delivery_intents are new tables, and merge_bot_groups is newer than the older release, so
		// no lock of theirs is logged on an existing relation.
		"20261222194900_github_rate_limits_cause": {
			"github_rate_limits": {"AccessExclusiveLock"},
		},
		"20261222194901_new_issue_settings": {},
		"20261222194902_agent_token_scopes_settings": {
			"agent_tokens": {"AccessExclusiveLock"},
		},
		"20261222210717_delivery_intents": {
			"comment_deliveries": {"AccessExclusiveLock"},
			"comment_mentions":   {"AccessExclusiveLock"},
		},
		"20261222213930_merge_bot_groups_verdicts": {},
	}

	for _, m := range pending {
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		if _, ok := wantAboveAccessRead[stem]; !ok && m.Version >= lockListFloor {
			t.Errorf("%s is pending at or above version %d, and wantAboveAccessRead has no entry for it", stem, lockListFloor)
		}
	}
	t.Run("each migration the change base does not hold has an entry", func(t *testing.T) {
		base, from := changeBase(t)
		for _, m := range pending {
			stem := strings.TrimSuffix(m.Name, ".up.sql")
			if _, ok := wantAboveAccessRead[stem]; ok {
				continue
			}
			embedded, err := fs.ReadFile(migrationFiles, "migrations/"+m.Name)
			if err != nil {
				t.Fatalf("read the embedded %s: %v", m.Name, err)
			}
			held, err := fs.ReadFile(base, "migrations/"+m.Name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("read %s at the change base (%s): %v", m.Name, from, err)
			}
			if err != nil || !bytes.Equal(held, embedded) {
				t.Errorf("%s is this change's own against the change base (%s), and wantAboveAccessRead has no entry for it", stem, from)
			}
		}
	})

	wantStems := make([]string, 0, len(wantAboveAccessRead))
	for stem := range wantAboveAccessRead {
		wantStems = append(wantStems, stem)
	}
	slices.Sort(wantStems)
	for _, stem := range wantStems {
		if !pendingSet[stem] {
			t.Fatalf("wantAboveAccessRead names %s, which is not among this change's migrations",
				stem)
		}
	}

	// The database runs every embedded migration except this change's own, as a deployed
	// database of the older release has run them.
	db := openEmptyTestStore(t)
	if err := db.migrate(ctx, migrationsWithout(t, pendingStems...)); err != nil {
		t.Fatalf("migrate without this change's migrations: %v", err)
	}

	existingRelations := map[string]bool{}
	relRows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p', 'v')
	`)
	if err != nil {
		t.Fatalf("list existing relations before this change's migrations: %v", err)
	}
	for relRows.Next() {
		var name string
		if err := relRows.Scan(&name); err != nil {
			relRows.Close()
			t.Fatalf("scan existing relation name: %v", err)
		}
		existingRelations[name] = true
	}
	if err := relRows.Err(); err != nil {
		t.Fatalf("read existing relations: %v", err)
	}

	// heldRelations is the held list, this test's own rule: the 28 tables that long reads hold, on
	// which this test refuses an ACCESS EXCLUSIVE lock.
	heldRelations := map[string]bool{
		"graph_nodes":             true,
		"artifacts":               true,
		"comments":                true,
		"messages":                true,
		"message_blocks":          true,
		"asks":                    true,
		"document_blocks":         true,
		"issues":                  true,
		"artifact_versions":       true,
		"graph_tuples":            true,
		"document_block_texts":    true,
		"ask_block_texts":         true,
		"comment_block_texts":     true,
		"projects":                true,
		"document_search":         true,
		"embeddings":              true,
		"refs":                    true,
		"block_refs":              true,
		"ask_block_refs":          true,
		"comment_block_refs":      true,
		"message_block_refs":      true,
		"comment_blocks":          true,
		"ask_blocks":              true,
		"events":                  true,
		"issue_components":        true,
		"issue_links":             true,
		"components":              true,
		"issue_component_members": true,
	}
	for rel := range heldRelations {
		if !existingRelations[rel] {
			t.Fatalf("held relation %s does not exist before this change's migrations", rel)
		}
	}

	runnerConn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect migration runner connection: %v", err)
	}
	defer runnerConn.Close(ctx)

	var runnerPID int32
	if err := runnerConn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&runnerPID); err != nil {
		t.Fatalf("read runner backend pid: %v", err)
	}

	// readRelationLocks reads every relation lock that pid holds or waits for: a lock a
	// non-transactional migration requests while the holder below blocks it is not granted yet,
	// and it is the lock the migration takes once the holder ends.
	readRelationLocks := func(pid int32) (map[string][]string, error) {
		rows, err := db.Pool.Query(ctx, `
			select distinct c.relname, l.mode
			from pg_locks l
			join pg_class c on c.oid = l.relation
			where l.pid = $1
			  and l.locktype = 'relation'
			  and l.database = (select oid from pg_database where datname = current_database())
			  and c.relnamespace = current_schema()::regnamespace
			  and c.relkind in ('r', 'p', 'v')
			order by c.relname, l.mode
		`, pid)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		locks := map[string][]string{}
		for rows.Next() {
			var rel, mode string
			if err := rows.Scan(&rel, &mode); err != nil {
				return nil, err
			}
			locks[rel] = append(locks[rel], mode)
		}
		return locks, rows.Err()
	}

	// waiting reports whether pid waits for a lock of any kind: a relation lock that a holder's
	// ROW EXCLUSIVE conflicts with, or the virtualxid wait of a concurrent index build.
	waiting := func(pid int32) (bool, error) {
		var blocked bool
		err := db.Pool.QueryRow(ctx,
			`select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&blocked)
		return blocked, err
	}

	checkLocks := func(name string, locks, wantAbove map[string][]string, hasWant bool) {
		t.Helper()
		aboveRead := map[string][]string{}
		rels := make([]string, 0, len(locks))
		for rel := range locks {
			if existingRelations[rel] {
				rels = append(rels, rel)
			}
		}
		slices.Sort(rels)
		for _, rel := range rels {
			for _, mode := range locks[rel] {
				if mode == "AccessShareLock" {
					continue
				}
				t.Logf("%s lock on existing relation %s: %s", name, rel, mode)
				if heldRelations[rel] && mode == "AccessExclusiveLock" {
					t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list",
						name, rel)
				}
				aboveRead[rel] = append(aboveRead[rel], mode)
			}
		}
		if len(aboveRead) == 0 {
			t.Logf("%s took no lock above AccessShareLock on any existing relation", name)
		}
		if !hasWant {
			return
		}
		checkedRels := make([]string, 0, len(aboveRead)+len(wantAbove))
		for rel := range aboveRead {
			checkedRels = append(checkedRels, rel)
		}
		for rel := range wantAbove {
			if _, ok := aboveRead[rel]; !ok {
				checkedRels = append(checkedRels, rel)
			}
		}
		slices.Sort(checkedRels)
		for _, rel := range checkedRels {
			got, want := aboveRead[rel], wantAbove[rel]
			if !slices.Equal(got, want) {
				t.Errorf("%s locked existing relation %s with %v, want %v", name, rel, got, want)
			}
		}
	}

	for _, m := range pending {
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		wantAbove, hasWant := wantAboveAccessRead[stem]

		if !m.NonTransactional {
			tx, err := runnerConn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", m.Name, err)
			}
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("apply %s: %v", m.Name, err)
			}
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read pg_locks during %s: %v", m.Name, err)
			}
			checkLocks(m.Name, locks, wantAbove, hasWant)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", m.Name, err)
			}
			continue
		}

		// A non-transactional migration builds or drops an index concurrently. A third connection
		// holds ROW EXCLUSIVE on the migration's table, which a drop names only through its index,
		// so the statement waits on that transaction after it takes its own lock. The test reads
		// pg_locks from db.Pool while the statement waits, then releases the holder and waits for
		// the migration to finish.
		tables := pgmigrate.TouchedTables(m.SQL)
		if dropped := droppedConcurrentIndex.FindStringSubmatch(m.SQL); dropped != nil {
			var table string
			if err := db.Pool.QueryRow(ctx, "select indrelid::regclass::text from pg_index where indexrelid = to_regclass($1)", dropped[1]).Scan(&table); err != nil {
				t.Fatalf("read the table of the index %s drops: %v", m.Name, err)
			}
			tables = append(tables, table)
		}
		if len(tables) == 0 {
			t.Fatalf("non-transactional migration %s names no table to lock", m.Name)
		}
		holderConn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect lock holder for %s: %v", m.Name, err)
		}
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			holderConn.Close(ctx)
			t.Fatalf("begin holder tx for %s: %v", m.Name, err)
		}
		// release ends the holder's transaction and closes its connection, once. It runs after the
		// locks are read and on every exit, so a wait that gave up leaves the migration free to end.
		var rollbackErr error
		release := sync.OnceFunc(func() {
			rollbackErr = holderTx.Rollback(ctx)
			holderConn.Close(ctx)
		})
		defer release()
		for _, table := range tables {
			stmt := fmt.Sprintf("lock table %s in row exclusive mode",
				pgx.Identifier{table}.Sanitize())
			if _, err := holderTx.Exec(ctx, stmt); err != nil {
				t.Fatalf("lock %s in row exclusive mode for %s: %v", table, m.Name, err)
			}
		}

		// done closes after Exec returns and publishes execErr. Register the join only once the
		// migration starts, after runnerConn's Close defer, so every exit releases and joins first.
		var execErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, execErr = runnerConn.Exec(ctx, m.SQL)
		}()
		defer func() {
			release()
			<-done
		}()

		observed := testwait.Until(t, fmt.Sprintf("%s to wait on the holder and hold a relation lock", m.Name), func() (map[string][]string, bool) {
			blocked, err := waiting(runnerPID)
			var locks map[string][]string
			if err == nil && blocked {
				locks, err = readRelationLocks(runnerPID)
			}
			if err != nil {
				t.Fatalf("poll pg_locks during %s: %v", m.Name, err)
			}
			if blocked && len(locks) > 0 {
				return locks, true
			}
			select {
			case <-done:
				t.Fatalf("%s finished before its locks were observed (err=%v)", m.Name, execErr)
			default:
			}
			return locks, false
		})

		release()
		<-done
		if rollbackErr != nil {
			t.Fatalf("rollback holder tx for %s: %v", m.Name, rollbackErr)
		}
		if execErr != nil {
			t.Fatalf("apply %s: %v", m.Name, execErr)
		}
		checkLocks(m.Name, observed, wantAbove, hasWant)
	}
}

// readOlderMigrations parses a file of `#` comments and `<file name> <sha256 hex>` lines into a
// map from file name to lowercase SHA-256 hex digest.
func readOlderMigrations(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	older := map[string]string{}
	for lineNo, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("%s:%d: expected `<file name> <sha256 hex>`, got %q", path, lineNo+1, line)
		}
		name, sum := fields[0], fields[1]
		if _, dup := older[name]; dup {
			t.Fatalf("%s:%d: duplicate entry for %s", path, lineNo+1, name)
		}
		older[name] = sum
	}
	return older
}

// olderFixtureKeeps requires both an accepted historical name-and-checksum identity and the
// same body digest. Replaces alone also accepts SQL rewrites, which the lock test must check.
func olderFixtureKeeps(m pgmigrate.Migration, older, olderBodies map[string]string) bool {
	oldSum, ok := older[m.Name]
	oldIdentity := pgmigrate.Identity{Name: m.Name, Checksum: oldSum}
	return ok && (oldIdentity == m.Identity() || slices.Contains(m.Replaces, oldIdentity)) &&
		migrationBodyChecksum(m.SQL) == olderBodies[m.Name]
}

// migrationBodyChecksum removes only initial blank lines and ordinary whole-line -- comments.
// It retains pgmigrate: directives and every byte after the preamble, including internal comments
// and quoted contents. WithoutComments and Statements treat outer dollar quotes as SQL bodies
// and can erase literal differences, so neither is suitable here. The companion fixture's header
// records the same algorithm for regeneration from the verified historical files.
func migrationBodyChecksum(text string) string {
	const sqlSpace = " \t\r\v\f"
	var directives strings.Builder
	for text != "" {
		line, rest, newline := strings.Cut(text, "\n")
		// A CR before the line's final byte can expose SQL after a -- comment.
		if cr := strings.IndexByte(line, '\r'); cr >= 0 && cr < len(line)-1 {
			break
		}
		trimmed := strings.Trim(line, sqlSpace)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			break
		}
		if strings.HasPrefix(strings.Trim(strings.TrimPrefix(trimmed, "--"), sqlSpace), "pgmigrate:") {
			directives.WriteString(line)
			if newline {
				directives.WriteByte('\n')
			}
		}
		text = rest
	}
	if directives.Len() == 0 {
		return pgmigrate.Checksum([]byte(text))
	}
	directives.WriteString(text)
	return pgmigrate.Checksum([]byte(directives.String()))
}

// TestMigrationLockFixtureKeepsSQLChangesPending checks the same predicate the lock test uses,
// loading edited migration files without a database.
func TestMigrationLockFixtureKeepsSQLChangesPending(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		// old is the older release's file of the version, "" where it held none.
		old string
		// now is this change's file, given the replaces line that declares old's identity.
		now func(accepting string) string
		// kept says the fixture keeps the file; the lock test applies it as pending otherwise.
		kept bool
	}{
		{
			name: "20260101000001_unchanged.up.sql",
			old:  "-- Creates the table.\ncreate table unchanged (id int);\n",
			now:  func(string) string { return "-- Creates the table.\ncreate table unchanged (id int);\n" },
			kept: true,
		},
		{
			name: "20260101000002_header_edit.up.sql",
			old:  "-- Creates the table.\ncreate table header_edit (id int);\n",
			now: func(accepting string) string {
				return "\n-- Creates the table the reader reads.\n" + accepting + "\ncreate table header_edit (id int);\n"
			},
			kept: true,
		},
		{
			// Its replaces line names a text the older release did not hold.
			name: "20260101000003_wrong_identity.up.sql",
			old:  "-- Creates the table.\ncreate table wrong_identity (id int);\n",
			now: func(string) string {
				return "-- Creates the table the reader reads.\n" +
					"-- replaces: 20260101000003_wrong_identity.up.sql sha256:" + pgmigrate.Checksum([]byte("another text")) + "\n" +
					"create table wrong_identity (id int);\n"
			},
		},
		{
			name: "20260101000004_rewrite.up.sql",
			old:  "create table rewrite (id int);\n",
			now:  func(accepting string) string { return accepting + "create table rewrite (id bigint);\n" },
		},
		{
			// A comment after the preamble is part of the SQL.
			name: "20260101000005_inner_comment.up.sql",
			old:  "create table inner_comment (\n  id int -- the key\n);\n",
			now: func(accepting string) string {
				return accepting + "create table inner_comment (\n  id int -- the row's key\n);\n"
			},
		},
		{
			name: "20260101000006_dollar_quote.up.sql",
			old:  "select $x$-- old$x$;",
			now:  func(accepting string) string { return accepting + "select $x$-- new$x$;" },
		},
		{
			name: "20260101000007_string_space.up.sql",
			old:  "select 'a b';",
			now:  func(accepting string) string { return accepting + "select 'a  b';" },
		},
		{
			name: "20260101000008_identifier_space.up.sql",
			old:  `create table "a b" (id int);`,
			now:  func(accepting string) string { return accepting + `create table "a  b" (id int);` },
		},
		{
			name: "20260101000009_directive_added.up.sql",
			old:  "create index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n" + accepting + "create index concurrently x on y(z);"
			},
		},
		{
			// The directive is part of both bodies, and the comments after it are the preamble's.
			name: "20260101000010_directive_header_edit.up.sql",
			old:  "-- pgmigrate:non-transactional\n-- Builds the index.\ncreate index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n-- Builds the index the reader needs.\n" + accepting +
					"create index concurrently x on y(z);"
			},
			kept: true,
		},
		{
			name: "20260101000011_new_version.up.sql",
			now:  func(string) string { return "create table new_version (id int);\n" },
		},
		{
			// A matching checksum under another name is not the manifest's full identity.
			name: "20260101000012_wrong_name.up.sql",
			old:  "create table wrong_name (id int);\n",
			now: func(accepting string) string {
				return strings.Replace(accepting, "_wrong_name.up.sql", "_other_name.up.sql", 1) +
					"create table wrong_name (id int);\n"
			},
		},
		{
			// The unchanged old SQL follows the extra SQL, so dropping the CR line hides the rewrite.
			name: "20260101000013_cr_header_sql.up.sql",
			old:  "select 1;\n",
			now: func(accepting string) string {
				return accepting + "-- header\ralter table projects add column example text;\nselect 1;\n"
			},
		},
		{
			name: "20260101000014_crlf_header_edit.up.sql",
			old:  "-- Original header.\r\nselect 1;\n",
			now: func(accepting string) string {
				return accepting + "\r\n-- Edited header.\r\nselect 1;\n"
			},
			kept: true,
		},
	}

	files := fstest.MapFS{}
	older := map[string]string{}
	olderBodies := map[string]string{}
	kept := map[string]bool{}
	for _, row := range rows {
		oldIdentity := pgmigrate.Identity{Name: row.name, Checksum: pgmigrate.Checksum([]byte(row.old))}
		files["migrations/"+row.name] = &fstest.MapFile{Data: []byte(row.now("-- replaces: " + oldIdentity.String() + "\n"))}
		if row.old != "" {
			older[row.name] = oldIdentity.Checksum
			olderBodies[row.name] = migrationBodyChecksum(row.old)
		}
		kept[row.name] = row.kept
	}
	migrations, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatalf("load the edited files: %v", err)
	}
	if len(migrations) != len(rows) {
		t.Fatalf("loaded %d migrations of %d files", len(migrations), len(rows))
	}
	for _, m := range migrations {
		if got := olderFixtureKeeps(m, older, olderBodies); got != kept[m.Name] {
			t.Errorf("the fixture keeps %s: %v, want %v", m.Name, got, kept[m.Name])
		}
	}
}

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)
