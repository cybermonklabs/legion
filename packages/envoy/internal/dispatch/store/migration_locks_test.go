package store

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation reads the older release's
// up-migration files and SHA-256 digests from testdata/older_migrations.txt, selects every
// embedded migration whose file name is absent from that file or whose digest differs from it,
// and applies each selected migration in version order over a fresh store that ran every other
// embedded migration, as a deployed database of the older release meets them as pending. It
// reads from pg_locks every lock each migration's connection holds on a table or view that
// existed before this change's migrations ran, it logs every lock above ACCESS SHARE, and it logs
// how long each transactional migration holds its locks. No migration of this change takes
// ACCESS EXCLUSIVE on a relation of the held list, the 28 tables that long reads hold, but an
// admitted pair. The held list is this test's own rule. Each table of this branch's
// row security has a migration of its own, so each of those migrations takes one lock of SHARE or
// stronger and holds no table while it waits for another. Each
// admission is one exact pair, a migration and the one held table it locks (admittedHeldLocks),
// with the reason a sample of the production database's locks measured for that table
// (heldTableWaits), and the pair must be in the migration's exact list; a later migration that
// locks an admitted table is still refused. Each of main's migrations that wantAboveAccessRead
// names, each of the branch's row-security migrations of one table and each other migration of an
// admitted pair has an exact list of locks above ACCESS SHARE; a later migration added to
// migrations/ enters the selected set without an edit to this test and is held to the held-list
// check. The two restatements take ACCESS EXCLUSIVE on graph_edges, which the held list leaves
// out, because a sample of the production database's locks found graph_edges with no holder in
// 66.5% of samples, with gaps up to 9.2 s.
//
// Apart from that check, it logs each migration's all-table inventory (lockInventory): every
// relation lock of the migration's connection, each relation named by its OID through the
// relations it read on that connection just before the migration ran (relationsBefore), with
// whether the migration created it, and the count of its locks of SHARE or stronger on relations
// it did not create (countedStrongLocks), each mode one, so a list of every migration that takes
// more than one can be read from the log. It also logs how long 20261202191856's update of
// projects alone took (execAroundUpdate).
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	// Not parallel: it gives each concurrent index build a 10 s wall-clock window to be seen waiting on its holder's lock, which the load of the package's tests beside it could stretch.
	ctx := context.Background()

	older := readOlderMigrations(t, "testdata/older_migrations.txt")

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
	}

	// allMigrations is in version order, so pending keeps that order.
	var pending []pgmigrate.Migration
	var pendingStems []string
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		oldSum, ok := older[m.Name]
		if ok && oldSum == m.Checksum {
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

	// wantAboveAccessRead is the exact locks above ACCESS SHARE, on relations that existed before
	// this change, of main's migrations that it names, of this branch's row-security migrations of
	// one table each and of the five migrations of one table that lock issues or projects, keyed by
	// migration stem, with each relation's lock modes in ascending alphabetical order. Two of
	// main's, the concurrent builds of the write advice's indexes, hold events to SHARE UPDATE
	// EXCLUSIVE, which no read or write of an event waits on, and the concurrent build of
	// check_results_id_text holds check_results to the same lock. Three of main's hold issues to
	// SHARE UPDATE EXCLUSIVE, which no read or write of an issue waits on: the fillfactor change,
	// the concurrent build of issues_in_flight_projects, and the concurrent drop of issues_in_flight.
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
		lastRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261128165629_row_security_projects":                       {"projects": {"AccessExclusiveLock"}},
		"20261128165630_row_security_issues":                         {"issues": {"AccessExclusiveLock"}},
		"20261128165631_row_security_repo_projects":                  {"repo_projects": {"AccessExclusiveLock"}},
		"20261128165632_row_security_architecture_sources":           {"architecture_sources": {"AccessExclusiveLock"}},
		"20261128165633_row_security_architecture_snapshots":         {"architecture_snapshots": {"AccessExclusiveLock"}},
		"20261128165634_row_security_components":                     {"components": {"AccessExclusiveLock"}},
		"20261128165635_row_security_component_depends":              {"component_depends": {"AccessExclusiveLock"}},
		"20261128165636_row_security_issue_component_members":        {"issue_component_members": {"AccessExclusiveLock"}},
		"20261128165637_row_security_component_facts":                {"component_facts": {"AccessExclusiveLock"}},
		"20261128165638_row_security_related_checks":                 {"related_checks": {"AccessExclusiveLock"}},
		"20261128165639_row_security_search_term_stats":              {"search_term_stats": {"AccessExclusiveLock"}},
		"20261128165640_row_security_search_term_totals":             {"search_term_totals": {"AccessExclusiveLock"}},
		"20261128165641_row_security_near_copy_checks":               {"near_copy_checks": {"AccessExclusiveLock"}},
		"20261128165642_row_security_spec_check_results":             {"spec_check_results": {"AccessExclusiveLock"}},
		"20261128165643_row_security_project_access":                 {"project_access": {"AccessExclusiveLock"}},
		"20261128165644_row_security_project_role_holder_marks":      {"project_role_holder_marks": {"AccessExclusiveLock"}},
		"20261128165645_row_security_legion_settings":                {"legion_settings": {"AccessExclusiveLock"}},
		"20261128165646_row_security_legion_reads":                   {"legion_reads": {"AccessExclusiveLock"}},
		"20261128165647_row_security_legion_observations":            {"legion_observations": {"AccessExclusiveLock"}},
		"20261128165648_row_security_legion_current":                 {"legion_current": {"AccessExclusiveLock"}},
		"20261128165649_row_security_legion_event_cursors":           {"legion_event_cursors": {"AccessExclusiveLock"}},
		"20261128165650_row_security_legion_event_parts":             {"legion_event_parts": {"AccessExclusiveLock"}},
		"20261128165651_row_security_going_requests":                 {"going_requests": {"AccessExclusiveLock"}},
		"20261128165652_row_security_search_text_versions":           {"search_text_versions": {"AccessExclusiveLock"}},
		"20261128165653_row_security_user_threads":                   {"user_threads": {"AccessExclusiveLock"}},
		"20261128165654_row_security_issue_external_links":           {"issue_external_links": {"AccessExclusiveLock"}},
		"20261128165655_row_security_issue_components":               {"issue_components": {"AccessExclusiveLock"}},
		"20261128165656_row_security_handoffs":                       {"handoffs": {"AccessExclusiveLock"}},
		"20261128165657_row_security_design_gates":                   {"design_gates": {"AccessExclusiveLock"}},
		"20261128165658_row_security_issue_role_holders":             {"issue_role_holders": {"AccessExclusiveLock"}},
		"20261128165659_row_security_check_results":                  {"check_results": {"AccessExclusiveLock"}},
		"20261128165700_row_security_write_suggestions":              {"write_suggestions": {"AccessExclusiveLock"}},
		"20261128165701_row_security_embedding_issue_sources":        {"embedding_issue_sources": {"AccessExclusiveLock"}},
		"20261128165702_row_security_user_issue_state":               {"user_issue_state": {"AccessExclusiveLock"}},
		"20261128165703_row_security_pull_request_heads":             {"pull_request_heads": {"AccessExclusiveLock"}},
		"20261128165704_row_security_issue_links":                    {"issue_links": {"AccessExclusiveLock"}},
		"20261128165705_row_security_asks":                           {"asks": {"AccessExclusiveLock"}},
		"20261128165706_row_security_comments":                       {"comments": {"AccessExclusiveLock"}},
		"20261128165707_row_security_comment_watermarks":             {"comment_watermarks": {"AccessExclusiveLock"}},
		"20261128165708_row_security_search_term_queue":              {"search_term_queue": {"AccessExclusiveLock"}},
		"20261128165709_row_security_artifacts":                      {"artifacts": {"AccessExclusiveLock"}},
		"20261128165710_row_security_artifact_versions":              {"artifact_versions": {"AccessExclusiveLock"}},
		"20261128165711_row_security_doc_updates":                    {"doc_updates": {"AccessExclusiveLock"}},
		"20261128165712_row_security_doc_snapshots":                  {"doc_snapshots": {"AccessExclusiveLock"}},
		"20261128165713_row_security_doc_checkpoints":                {"doc_checkpoints": {"AccessExclusiveLock"}},
		"20261128165714_row_security_artifact_reviews":               {"artifact_reviews": {"AccessExclusiveLock"}},
		"20261128165715_row_security_doc_pending_authors":            {"doc_pending_authors": {"AccessExclusiveLock"}},
		"20261128165716_row_security_document_blocks":                {"document_blocks": {"AccessExclusiveLock"}},
		"20261128165717_row_security_block_refs":                     {"block_refs": {"AccessExclusiveLock"}},
		"20261128165718_row_security_document_block_versions":        {"document_block_versions": {"AccessExclusiveLock"}},
		"20261128165719_row_security_document_block_texts":           {"document_block_texts": {"AccessExclusiveLock"}},
		"20261128165720_row_security_document_indexed_versions":      {"document_indexed_versions": {"AccessExclusiveLock"}},
		"20261128165721_row_security_document_edit_notices":          {"document_edit_notices": {"AccessExclusiveLock"}},
		"20261128165722_row_security_decision_keeps":                 {"decision_keeps": {"AccessExclusiveLock"}},
		"20261128165723_row_security_doc_ask_block_authors":          {"doc_ask_block_authors": {"AccessExclusiveLock"}},
		"20261128165724_row_security_doc_conditional_edit_queue":     {"doc_conditional_edit_queue": {"AccessExclusiveLock"}},
		"20261128165725_row_security_document_search":                {"document_search": {"AccessExclusiveLock"}},
		"20261128165726_row_security_doc_closed_edit_sources":        {"doc_closed_edit_sources": {"AccessExclusiveLock"}},
		"20261128165727_row_security_user_document_reads":            {"user_document_reads": {"AccessExclusiveLock"}},
		"20261128165728_row_security_comment_mentions":               {"comment_mentions": {"AccessExclusiveLock"}},
		"20261128165729_row_security_comment_deliveries":             {"comment_deliveries": {"AccessExclusiveLock"}},
		"20261128165730_row_security_comment_blocks":                 {"comment_blocks": {"AccessExclusiveLock"}},
		"20261128165731_row_security_comment_block_texts":            {"comment_block_texts": {"AccessExclusiveLock"}},
		"20261128165732_row_security_comment_block_state":            {"comment_block_state": {"AccessExclusiveLock"}},
		"20261128165733_row_security_comment_block_refs":             {"comment_block_refs": {"AccessExclusiveLock"}},
		"20261128165734_row_security_comment_fallback_copies":        {"comment_fallback_copies": {"AccessExclusiveLock"}},
		"20261128165735_row_security_ask_followers":                  {"ask_followers": {"AccessExclusiveLock"}},
		"20261128165736_row_security_ask_blocks":                     {"ask_blocks": {"AccessExclusiveLock"}},
		"20261128165737_row_security_ask_block_texts":                {"ask_block_texts": {"AccessExclusiveLock"}},
		"20261128165738_row_security_ask_block_state":                {"ask_block_state": {"AccessExclusiveLock"}},
		"20261128165739_row_security_ask_block_refs":                 {"ask_block_refs": {"AccessExclusiveLock"}},
		"20261128165740_row_security_user_ask_snooze":                {"user_ask_snooze": {"AccessExclusiveLock"}},
		"20261128165741_row_security_post_body_history":              {"post_body_history": {"AccessExclusiveLock"}},
		"20261128165742_row_security_messages":                       {"messages": {"AccessExclusiveLock"}},
		"20261128165743_row_security_message_deliveries":             {"message_deliveries": {"AccessExclusiveLock"}},
		"20261128165744_row_security_message_blocks":                 {"message_blocks": {"AccessExclusiveLock"}},
		"20261128165745_row_security_message_block_state":            {"message_block_state": {"AccessExclusiveLock"}},
		"20261128165746_row_security_message_block_refs":             {"message_block_refs": {"AccessExclusiveLock"}},
		"20261128165747_row_security_user_agent_thread_dismissed":    {"user_agent_thread_dismissed": {"AccessExclusiveLock"}},
		"20261128165748_row_security_broadcasts":                     {"broadcasts": {"AccessExclusiveLock"}},
		"20261128165749_row_security_events":                         {"events": {"AccessExclusiveLock"}},
		"20261128165750_row_security_project_access_changes":         {"project_access_changes": {"AccessExclusiveLock"}},
		"20261128165751_row_security_outbox_role_copy_expiries":      {"outbox_role_copy_expiries": {"AccessExclusiveLock"}},
		"20261128165752_row_security_outbox_role_undelivered_notes":  {"outbox_role_undelivered_notes": {"AccessExclusiveLock"}},
		"20261128165753_row_security_graph_nodes":                    {"graph_nodes": {"AccessExclusiveLock"}},
		"20261128165754_row_security_graph_tuples":                   {"graph_tuples": {"AccessExclusiveLock"}},
		"20261128165755_row_security_refs":                           {"refs": {"AccessExclusiveLock"}},
		"20261128165756_row_security_workflow_nodes":                 {"workflow_nodes": {"AccessExclusiveLock"}},
		"20261128165757_row_security_workflow_tuples":                {"workflow_tuples": {"AccessExclusiveLock"}},
		"20261128165758_row_security_priority_nodes":                 {"priority_nodes": {"AccessExclusiveLock"}},
		"20261128165759_row_security_priority_tuples":                {"priority_tuples": {"AccessExclusiveLock"}},
		"20261128165800_row_security_embeddings":                     {"embeddings": {"AccessExclusiveLock"}},
		"20261128165801_row_security_embedding_window_states":        {"embedding_window_states": {"AccessExclusiveLock"}},
		"20261128165802_row_security_going_events":                   {"going_events": {"AccessExclusiveLock"}},
		"20261128165803_row_security_going_request_posts":            {"going_request_posts": {"AccessExclusiveLock"}},
		"20261128165804_row_security_check_result_retractions":       {"check_result_retractions": {"AccessExclusiveLock"}},
		"20261128165805_row_security_session_projects":               {"session_projects": {"AccessExclusiveLock"}},
		"20261128165806_row_security_session_reached_projects":       {"session_reached_projects": {"AccessExclusiveLock"}},
		"20261128165807_row_security_session_owners":                 {"session_owners": {"AccessExclusiveLock"}},
		"20261128165808_row_security_session_titles":                 {"session_titles": {"AccessExclusiveLock"}},
		"20261128165809_row_security_user_agent_state":               {"user_agent_state": {"AccessExclusiveLock"}},
		"20261128165810_row_security_user_agent_read":                {"user_agent_read": {"AccessExclusiveLock"}},
		"20261128165811_row_security_user_agent_reply_read":          {"user_agent_reply_read": {"AccessExclusiveLock"}},
		"20261128165812_row_security_user_agent_pin":                 {"user_agent_pin": {"AccessExclusiveLock"}},
		"20261128165813_row_security_delivery_session_group_members": {"delivery_session_group_members": {"AccessExclusiveLock"}},
		"20261128165814_row_security_route_roster":                   {"route_roster": {"AccessExclusiveLock"}},
		"20261128165815_row_security_route_roster_session_projects":  {"route_roster_session_projects": {"AccessExclusiveLock"}},
		"20261128165816_row_security_delivery_pull_requests":         {"delivery_pull_requests": {"AccessExclusiveLock"}},
		"20261128165817_row_security_delivery_runs":                  {"delivery_runs": {"AccessExclusiveLock"}},
		"20261128165818_row_security_delivery_run_jobs":              {"delivery_run_jobs": {"AccessExclusiveLock"}},
		"20261128165819_row_security_delivery_run_warnings":          {"delivery_run_warnings": {"AccessExclusiveLock"}},
		"20261128165820_row_security_branch_commits":                 {"branch_commits": {"AccessExclusiveLock"}},
		"20261128165821_row_security_commit_holds":                   {"commit_holds": {"AccessExclusiveLock"}},
		"20261128165822_row_security_deploys":                        {"deploys": {"AccessExclusiveLock"}},
		"20261128165823_row_security_delivery_changes":               {"delivery_changes": {"AccessExclusiveLock"}},
		"20261128230940_row_security_comment_thread_follows":         {"comment_thread_follows": {"AccessExclusiveLock"}},
		"20261128230941_row_security_search_coverage_issues":         {"search_coverage_issues": {"AccessExclusiveLock"}},
		// 20261128230939, a migration of this change, creates both coverage tables by project, so
		// neither existed before this change's migrations, and the check of those relations reads
		// no lock of the two migrations that give them their policies.
		"20261128230942_row_security_search_coverage_project_deltas": {},
		"20261128230943_row_security_search_coverage_project_counts": {},
		"20261130162054_row_security_pull_request_reviews":           {"pull_request_reviews": {"AccessExclusiveLock"}},
		"20261130162055_row_security_merge_window_merge_groups":      {"merge_window_merge_groups": {"AccessExclusiveLock"}},
		"20261130162056_row_security_merge_window_repositories":      {"merge_window_repositories": {"AccessExclusiveLock"}},
		"20261130162057_row_security_pull_request_window_facts":      {"pull_request_window_facts": {"AccessExclusiveLock"}},
		"20261130162058_row_security_pull_request_window_checks":     {"pull_request_window_checks": {"AccessExclusiveLock"}},
		"20261130181114_issues_repo_lower":                           {"issues": {"AccessExclusiveLock"}},
		"20261201042846_row_security_commit_pull_reads":              {"commit_pull_reads": {"AccessExclusiveLock"}},
		"20261201042847_row_security_pull_request_texts":             {"pull_request_texts": {"AccessExclusiveLock"}},
		"20261201042848_row_security_pull_request_reads_owed":        {"pull_request_reads_owed": {"AccessExclusiveLock"}},
		"20261201042849_row_security_pull_request_attribution_moves": {"pull_request_attribution_moves": {"AccessExclusiveLock"}},
		"20261202081226_row_security_project_controllers":            {"project_controllers": {"AccessExclusiveLock"}},
		"20261202081227_row_security_search_records":                 {"search_records": {"AccessExclusiveLock"}},
		"20261202081228_row_security_search_opened_hits":             {"search_opened_hits": {"AccessExclusiveLock"}},
		"20261202101400_row_security_issue_facts":                    {"issue_facts": {"AccessExclusiveLock"}},
		"20261202101401_row_security_issue_filings":                  {"issue_filings": {"AccessExclusiveLock"}},
		"20261202191818_projects_closing_since":                      {"projects": {"AccessExclusiveLock"}},
		"20261202191819_projects_closing_seen_at":                    {"projects": {"AccessExclusiveLock"}},
		"20261202191856_projects_private_since": {
			"projects": {"AccessExclusiveLock", "RowExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20261202192055_check_results_role_grammar": {"check_results": {"AccessExclusiveLock"}},
		"20261202234015_limited_member_own_writes":  {"projects": {"AccessExclusiveLock"}},
		"20261204094500_people_name":                {"people": {"AccessExclusiveLock"}},
		// main's 20261203165018_question_map_revisions, which creates the four revision tables, is
		// one of this change's migrations (its digest differs from testdata/older_migrations.txt's),
		// so none of the four existed before this change's migrations, and the check of those
		// relations reads no lock of the four migrations that give them their policies; the
		// inventory counts each one's lock on its table.
		"20261206023400_row_security_question_document_revisions": {},
		"20261206023401_row_security_question_owner_revisions":    {},
		"20261206023402_row_security_question_project_revisions":  {},
		"20261206023403_row_security_question_version_revisions":  {},
		"20261206023410_row_security_artifact_retirements":        {"artifact_retirements": {"AccessExclusiveLock"}},
		"20261206023413_row_security_merge_window_queues":         {"merge_window_queues": {"AccessExclusiveLock"}},
		"20261206113005_row_security_issue_role_session_holders":  {"issue_role_session_holders": {"AccessExclusiveLock"}},
		"20261206113006_row_security_pull_request_deploys":        {"pull_request_deploys": {"AccessExclusiveLock"}},
		// 20261202072449 differs from older_migrations.txt, so it is pending too and creates
		// search_text_versions_spec during this change. The table is absent from existingRelations,
		// but exists in relationsBefore at its row-security migration, so the inventory counts its lock.
		"20261206113007_row_security_search_text_versions_spec": {},
		"20261206140000_refs_store_forms_owed":                  {},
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
		// 20261129152640_graph_edges_leakproof_arms, a migration of this change, creates
		// graph_edge_links, so the view did not exist before this change's migrations, and the check
		// of those relations reads no lock of the migration that restates it; the inventory counts
		// its lock on graph_edge_links.
		"20261207104631_graph_edge_links_store_class_under_row_security": {},
		"20261207104632_graph_edges_store_class_under_row_security": {
			"graph_edges": {"AccessExclusiveLock"},
		},
		// definitions is created by a pending migration, so its owed-column migration names no
		// relation of existingRelations. The all-table inventory still counts its ALTER's
		// AccessExclusiveLock and its index build's ShareLock on that newly committed table.
		"20261208152428_definition_question_owed": {},
		// The extension creates catalog objects but no table or application index. Its
		// installation, or an already installed copy, locks no existing application relation.
		"20261208053027_pg_textsearch": {},
		// Their creation migrations (20261119050006, 20261119050003 and 20261207134734)
		// are absent from older_migrations.txt, so these four tables are absent from
		// existingRelations. Each exists in relationsBefore its policy migration runs; the
		// inventory below therefore counts its one AccessExclusiveLock mode on that table.
		// ENABLE RLS and CREATE POLICY acquire that same mode on the same relation, not two
		// distinct relation/mode pairs. No policy migration creates its table.
		"20261208164629_row_security_ask_rewrites":        {},
		"20261208164630_row_security_definitions":         {},
		"20261208164631_row_security_word_questions":      {},
		"20261208164632_row_security_event_write_ids":     {},
		"20261208164633_message_source_project":           {"messages": {"AccessExclusiveLock"}},
		"20261208173638_message_source_rules":             {},
		"20261209083726_primary_version_issue_lock_order": {},
		"20261209140658_pull_request_heads_attribution_complete": {
			"pull_request_heads": {"AccessExclusiveLock"},
		},
		// The owner lookup of a session write's advice count makes one function and changes only
		// the catalog: the analysis of its body opens events under ACCESS SHARE alone, so it takes
		// no lock above ACCESS SHARE on a table that existed before, and the inventory counts no
		// lock of SHARE or stronger.
		"20261210105051_owner_lookup_session_writes_since_person": {},
		// The anchor-target lookup likewise creates only a read-only SQL function.
		"20261210180438_owner_lookup_document_anchor_target_asks": {},
		"20261210181500_graph_supertags_plan_task_size_skills_docs": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261211035406_agent_token_scopes_issue_create": {
			"agent_tokens": {"AccessExclusiveLock"},
		},
		// The typed BM25 renderer and read-only candidates create only functions.
		"20261211145959_bm25_candidates": {},
		// main's 20261127073000_kept_delivery_expiries, which creates kept_delivery_expiries, is
		// one of this change's migrations (testdata/older_migrations.txt does not name it), so the
		// table did not exist before this change's migrations, and the check of those relations
		// reads no lock of the migration that gives it its policy; the inventory counts that
		// migration's one ACCESS EXCLUSIVE on the table.
		"20261211150004_row_security_kept_delivery_expiries": {},
		"20261211210457_graph_supertags_plan_task_issue": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261212064519_rule_functions_standard_bodies":             {},
		"20261212195102_rule_project_columns_artifact_versions":     {"artifact_versions": {"AccessExclusiveLock"}},
		"20261212195103_rule_project_columns_artifacts":             {"artifacts": {"AccessExclusiveLock"}},
		"20261212195104_rule_project_columns_ask_block_refs":        {"ask_block_refs": {"AccessExclusiveLock"}},
		"20261212195106_rule_project_columns_ask_block_texts":       {"ask_block_texts": {"AccessExclusiveLock"}},
		"20261212195107_rule_project_columns_ask_blocks":            {"ask_blocks": {"AccessExclusiveLock"}},
		"20261212195110_rule_project_columns_asks":                  {"asks": {"AccessExclusiveLock"}},
		"20261212195111_rule_project_columns_block_refs":            {"block_refs": {"AccessExclusiveLock"}},
		"20261212195114_rule_project_columns_comment_block_refs":    {"comment_block_refs": {"AccessExclusiveLock"}},
		"20261212195116_rule_project_columns_comment_block_texts":   {"comment_block_texts": {"AccessExclusiveLock"}},
		"20261212195117_rule_project_columns_comment_blocks":        {"comment_blocks": {"AccessExclusiveLock"}},
		"20261212195123_rule_project_columns_comments":              {"comments": {"AccessExclusiveLock"}},
		"20261212195136_rule_project_columns_document_block_texts":  {"document_block_texts": {"AccessExclusiveLock"}},
		"20261212195138_rule_project_columns_document_blocks":       {"document_blocks": {"AccessExclusiveLock"}},
		"20261212195141_rule_project_columns_document_search":       {"document_search": {"AccessExclusiveLock"}},
		"20261212195145_rule_project_columns_events":                {"events": {"AccessExclusiveLock"}},
		"20261212195148_rule_project_columns_graph_nodes":           {"graph_nodes": {"AccessExclusiveLock"}},
		"20261212195149_rule_project_columns_graph_tuples":          {"graph_tuples": {"AccessExclusiveLock"}},
		"20261212195151_rule_project_columns_issue_components":      {"issue_components": {"AccessExclusiveLock"}},
		"20261212195153_rule_project_columns_issue_links":           {"issue_links": {"AccessExclusiveLock"}},
		"20261212195158_rule_project_columns_message_block_refs":    {"message_block_refs": {"AccessExclusiveLock"}},
		"20261212195200_rule_project_columns_message_blocks":        {"message_blocks": {"AccessExclusiveLock"}},
		"20261212195203_rule_project_columns_messages":              {"messages": {"AccessExclusiveLock"}},
		"20261212195219_rule_project_columns_refs":                  {"refs": {"AccessExclusiveLock"}},
		"20261212195702_rule_project_policies_artifact_versions":    {"artifact_versions": {"AccessExclusiveLock"}},
		"20261212195703_rule_project_policies_artifacts":            {"artifacts": {"AccessExclusiveLock"}},
		"20261212195704_rule_project_policies_ask_block_refs":       {"ask_block_refs": {"AccessExclusiveLock"}},
		"20261212195706_rule_project_policies_ask_block_texts":      {"ask_block_texts": {"AccessExclusiveLock"}},
		"20261212195707_rule_project_policies_ask_blocks":           {"ask_blocks": {"AccessExclusiveLock"}},
		"20261212195710_rule_project_policies_asks":                 {"asks": {"AccessExclusiveLock"}},
		"20261212195711_rule_project_policies_block_refs":           {"block_refs": {"AccessExclusiveLock"}},
		"20261212195714_rule_project_policies_comment_block_refs":   {"comment_block_refs": {"AccessExclusiveLock"}},
		"20261212195716_rule_project_policies_comment_block_texts":  {"comment_block_texts": {"AccessExclusiveLock"}},
		"20261212195717_rule_project_policies_comment_blocks":       {"comment_blocks": {"AccessExclusiveLock"}},
		"20261212195723_rule_project_policies_comments":             {"comments": {"AccessExclusiveLock"}},
		"20261212195736_rule_project_policies_document_block_texts": {"document_block_texts": {"AccessExclusiveLock"}},
		"20261212195738_rule_project_policies_document_blocks":      {"document_blocks": {"AccessExclusiveLock"}},
		"20261212195741_rule_project_policies_document_search":      {"document_search": {"AccessExclusiveLock"}},
		"20261212195744_rule_project_policies_embeddings":           {"embeddings": {"AccessExclusiveLock"}},
		"20261212195746_rule_project_policies_events":               {"events": {"AccessExclusiveLock"}},
		"20261212195750_rule_project_policies_graph_nodes":          {"graph_nodes": {"AccessExclusiveLock"}},
		"20261212195751_rule_project_policies_graph_tuples":         {"graph_tuples": {"AccessExclusiveLock"}},
		"20261212195753_rule_project_policies_issue_components":     {"issue_components": {"AccessExclusiveLock"}},
		"20261212195755_rule_project_policies_issue_links":          {"issue_links": {"AccessExclusiveLock"}},
		"20261212195800_rule_project_policies_message_block_refs":   {"message_block_refs": {"AccessExclusiveLock"}},
		"20261212195802_rule_project_policies_message_blocks":       {"message_blocks": {"AccessExclusiveLock"}},
		"20261212195805_rule_project_policies_messages":             {"messages": {"AccessExclusiveLock"}},
		"20261212195820_rule_project_policies_refs":                 {"refs": {"AccessExclusiveLock"}},
		"20261212234329_request_key_wire_answers": {
			"request_keys": {"RowExclusiveLock", "ShareRowExclusiveLock"},
		},
		// The mark table is created by a pending migration, so this lock is counted only in
		// the all-table inventory; the policy and trigger-mode change read and rewrite no row.
		"20261213161747_row_security_artifact_deletions":   {},
		"20261213235000_row_security_parsed_session_rules": {},
	}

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

	// admittedHeldLocks is each migration whose ACCESS EXCLUSIVE on a relation of the held list is
	// admitted, keyed by stem, with the one held table it locks: this branch's row-security
	// migration of each held table, and each migration of one table that locks issues or projects.
	// heldTableWaits gives each table's reason. An admission is that one pair: the migration's
	// lock on another held table, or another migration's lock on the admitted one, is refused.
	admittedHeldLocks := map[string]string{
		"20261128165629_row_security_projects":                      "projects",
		"20261128165630_row_security_issues":                        "issues",
		"20261128165634_row_security_components":                    "components",
		"20261128165636_row_security_issue_component_members":       "issue_component_members",
		"20261128165655_row_security_issue_components":              "issue_components",
		"20261128165704_row_security_issue_links":                   "issue_links",
		"20261128165705_row_security_asks":                          "asks",
		"20261128165706_row_security_comments":                      "comments",
		"20261128165709_row_security_artifacts":                     "artifacts",
		"20261128165710_row_security_artifact_versions":             "artifact_versions",
		"20261128165716_row_security_document_blocks":               "document_blocks",
		"20261128165717_row_security_block_refs":                    "block_refs",
		"20261128165719_row_security_document_block_texts":          "document_block_texts",
		"20261128165725_row_security_document_search":               "document_search",
		"20261128165730_row_security_comment_blocks":                "comment_blocks",
		"20261128165731_row_security_comment_block_texts":           "comment_block_texts",
		"20261128165733_row_security_comment_block_refs":            "comment_block_refs",
		"20261128165736_row_security_ask_blocks":                    "ask_blocks",
		"20261128165737_row_security_ask_block_texts":               "ask_block_texts",
		"20261128165739_row_security_ask_block_refs":                "ask_block_refs",
		"20261128165742_row_security_messages":                      "messages",
		"20261128165744_row_security_message_blocks":                "message_blocks",
		"20261128165746_row_security_message_block_refs":            "message_block_refs",
		"20261128165749_row_security_events":                        "events",
		"20261128165753_row_security_graph_nodes":                   "graph_nodes",
		"20261128165754_row_security_graph_tuples":                  "graph_tuples",
		"20261128165755_row_security_refs":                          "refs",
		"20261128165800_row_security_embeddings":                    "embeddings",
		"20261130181114_issues_repo_lower":                          "issues",
		"20261202191818_projects_closing_since":                     "projects",
		"20261202191819_projects_closing_seen_at":                   "projects",
		"20261202191856_projects_private_since":                     "projects",
		"20261202234015_limited_member_own_writes":                  "projects",
		"20261208164633_message_source_project":                     "messages",
		"20261212195102_rule_project_columns_artifact_versions":     "artifact_versions",
		"20261212195103_rule_project_columns_artifacts":             "artifacts",
		"20261212195104_rule_project_columns_ask_block_refs":        "ask_block_refs",
		"20261212195106_rule_project_columns_ask_block_texts":       "ask_block_texts",
		"20261212195107_rule_project_columns_ask_blocks":            "ask_blocks",
		"20261212195110_rule_project_columns_asks":                  "asks",
		"20261212195111_rule_project_columns_block_refs":            "block_refs",
		"20261212195114_rule_project_columns_comment_block_refs":    "comment_block_refs",
		"20261212195116_rule_project_columns_comment_block_texts":   "comment_block_texts",
		"20261212195117_rule_project_columns_comment_blocks":        "comment_blocks",
		"20261212195123_rule_project_columns_comments":              "comments",
		"20261212195136_rule_project_columns_document_block_texts":  "document_block_texts",
		"20261212195138_rule_project_columns_document_blocks":       "document_blocks",
		"20261212195141_rule_project_columns_document_search":       "document_search",
		"20261212195145_rule_project_columns_events":                "events",
		"20261212195148_rule_project_columns_graph_nodes":           "graph_nodes",
		"20261212195149_rule_project_columns_graph_tuples":          "graph_tuples",
		"20261212195151_rule_project_columns_issue_components":      "issue_components",
		"20261212195153_rule_project_columns_issue_links":           "issue_links",
		"20261212195158_rule_project_columns_message_block_refs":    "message_block_refs",
		"20261212195200_rule_project_columns_message_blocks":        "message_blocks",
		"20261212195203_rule_project_columns_messages":              "messages",
		"20261212195219_rule_project_columns_refs":                  "refs",
		"20261212195702_rule_project_policies_artifact_versions":    "artifact_versions",
		"20261212195703_rule_project_policies_artifacts":            "artifacts",
		"20261212195704_rule_project_policies_ask_block_refs":       "ask_block_refs",
		"20261212195706_rule_project_policies_ask_block_texts":      "ask_block_texts",
		"20261212195707_rule_project_policies_ask_blocks":           "ask_blocks",
		"20261212195710_rule_project_policies_asks":                 "asks",
		"20261212195711_rule_project_policies_block_refs":           "block_refs",
		"20261212195714_rule_project_policies_comment_block_refs":   "comment_block_refs",
		"20261212195716_rule_project_policies_comment_block_texts":  "comment_block_texts",
		"20261212195717_rule_project_policies_comment_blocks":       "comment_blocks",
		"20261212195723_rule_project_policies_comments":             "comments",
		"20261212195736_rule_project_policies_document_block_texts": "document_block_texts",
		"20261212195738_rule_project_policies_document_blocks":      "document_blocks",
		"20261212195741_rule_project_policies_document_search":      "document_search",
		"20261212195744_rule_project_policies_embeddings":           "embeddings",
		"20261212195746_rule_project_policies_events":               "events",
		"20261212195750_rule_project_policies_graph_nodes":          "graph_nodes",
		"20261212195751_rule_project_policies_graph_tuples":         "graph_tuples",
		"20261212195753_rule_project_policies_issue_components":     "issue_components",
		"20261212195755_rule_project_policies_issue_links":          "issue_links",
		"20261212195800_rule_project_policies_message_block_refs":   "message_block_refs",
		"20261212195802_rule_project_policies_message_blocks":       "message_blocks",
		"20261212195805_rule_project_policies_messages":             "messages",
		"20261212195820_rule_project_policies_refs":                 "refs",
	}
	// No admission stands without its exact lock: each admitted migration is pending, lists
	// ACCESS EXCLUSIVE on its table in wantAboveAccessRead, and sets the lock_timeout its table's
	// reason states, and each reason is the reason of an admitted pair.
	admittedOn := map[string][]string{}
	admittedStems := make([]string, 0, len(admittedHeldLocks))
	for stem := range admittedHeldLocks {
		admittedStems = append(admittedStems, stem)
	}
	slices.Sort(admittedStems)
	for _, stem := range admittedStems {
		rel := admittedHeldLocks[stem]
		admittedOn[rel] = append(admittedOn[rel], stem)
		if !pendingSet[stem] {
			t.Errorf("admittedHeldLocks names %s, which is not among this change's migrations", stem)
			continue
		}
		if !heldRelations[rel] {
			t.Errorf("admittedHeldLocks admits %s's lock on %s, which is not a relation of the held list",
				stem, rel)
		}
		if !slices.Contains(wantAboveAccessRead[stem][rel], "AccessExclusiveLock") {
			t.Errorf("admittedHeldLocks admits %s's AccessExclusiveLock on %s, which wantAboveAccessRead does not list for it",
				stem, rel)
		}
		wait, ok := heldTableWaits[rel]
		if !ok {
			t.Errorf("admittedHeldLocks admits %s's lock on %s, for which heldTableWaits gives no reason",
				stem, rel)
			continue
		}
		setting := fmt.Sprintf("set local lock_timeout = '%s';", wait.lockTimeout)
		if !strings.Contains(embeddedByName[stem+".up.sql"].SQL, setting) {
			t.Errorf("%s does not hold the lock_timeout heldTableWaits gives %s: want %q in it",
				stem, rel, setting)
		}
	}
	for rel := range heldTableWaits {
		if len(admittedOn[rel]) == 0 {
			t.Errorf("heldTableWaits gives a reason for %s, on which admittedHeldLocks admits no lock", rel)
		}
	}
	if t.Failed() {
		t.FailNow()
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

	checkLocks := func(name, stem string, locks, wantAbove map[string][]string, hasWant bool) {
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
					if admittedHeldLocks[stem] == rel {
						t.Logf("%s's AccessExclusiveLock on %s, a relation of the held list, is admitted: %s",
							name, rel, heldTableWaits[rel].reason(rel, admittedOn[rel]))
					} else {
						t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list",
							name, rel)
					}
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

	// logInventory logs a migration's all-table inventory, apart from the check above of the
	// relations that existed before this change: each lock above ACCESS SHARE on a line of its
	// own, "<migration> inventory lock on <schema.relation>: <mode> (created here: yes|no)", then
	// one line that counts its locks of SHARE or stronger on relations it did not create, each
	// mode one, grouped by relation.
	logInventory := func(name string, locks []inventoryLock) {
		t.Helper()
		for _, lock := range locks {
			if lock.mode == "AccessShareLock" {
				continue
			}
			created := "no"
			if lock.createdHere {
				created = "yes"
			}
			t.Logf("%s inventory lock on %s: %s (created here: %s)", name, lock.relation, lock.mode, created)
		}
		counted := countedStrongLocks(locks)
		var groups []string
		for i := 0; i < len(counted); {
			var modes []string
			j := i
			for ; j < len(counted) && counted[j].oid == counted[i].oid; j++ {
				modes = append(modes, counted[j].mode)
			}
			groups = append(groups, fmt.Sprintf("%s (%s)", counted[i].relation, strings.Join(modes, ", ")))
			i = j
		}
		if len(groups) == 0 {
			groups = []string{"none"}
		}
		t.Logf("%s inventory counts %d locks of SHARE or stronger on relations it did not create: %s",
			name, len(counted), strings.Join(groups, "; "))
	}

	for _, m := range pending {
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		wantAbove, hasWant := wantAboveAccessRead[stem]

		if !m.NonTransactional {
			tx, err := runnerConn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", m.Name, err)
			}
			// The inventory names each relation by the OID it had in this read, taken on the
			// migration's own connection just before the migration's first statement.
			before, err := relationsBefore(ctx, tx)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read the relations before %s: %v", m.Name, err)
			}
			// The migration holds its locks from its first statement to its commit. The log gives
			// the deploy section the time each migration's catalog work holds them; a time
			// measured on a test database is no bound, so nothing asserts it. The pg_locks read
			// between the two spans is the test's own and is left out. A non-transactional
			// migration logs no time: the test keeps its build waiting on a holder, so its span
			// would measure the holder.
			start := time.Now()
			var update time.Duration
			var applyErr error
			if stem == projectsPrivateSince {
				update, applyErr = execAroundUpdate(ctx, tx, m.SQL)
			} else {
				_, applyErr = tx.Exec(ctx, m.SQL)
			}
			if applyErr != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("apply %s: %v", m.Name, applyErr)
			}
			statements := time.Since(start)
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read pg_locks during %s: %v", m.Name, err)
			}
			checkLocks(m.Name, stem, locks, wantAbove, hasWant)
			inventory, err := lockInventory(ctx, tx, runnerPID, before)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read the inventory of %s's locks: %v", m.Name, err)
			}
			logInventory(m.Name, inventory)
			commitStart := time.Now()
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", m.Name, err)
			}
			commit := time.Since(commitStart)
			t.Logf("%s held its locks for %v (statements %v, commit %v)",
				m.Name, statements+commit, statements, commit)
			if stem == projectsPrivateSince {
				t.Logf("%s's update alone took %v of its statements' %v", m.Name, update, statements)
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
		// Its connection runs the build, so the inventory's read of the relations before it is
		// taken on that connection first, and its locks are read from db.Pool while it waits.
		before, err := relationsBefore(ctx, runnerConn)
		if err != nil {
			t.Fatalf("read the relations before %s: %v", m.Name, err)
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
		for _, table := range tables {
			stmt := fmt.Sprintf("lock table %s in row exclusive mode",
				pgx.Identifier{table}.Sanitize())
			if _, err := holderTx.Exec(ctx, stmt); err != nil {
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				t.Fatalf("lock %s in row exclusive mode for %s: %v", table, m.Name, err)
			}
		}

		done := make(chan error, 1)
		go func() {
			_, execErr := runnerConn.Exec(ctx, m.SQL)
			done <- execErr
		}()

		var observed map[string][]string
		var observedInventory []inventoryLock
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			blocked, err := waiting(runnerPID)
			if err == nil && blocked {
				observed, err = readRelationLocks(runnerPID)
				if err == nil {
					observedInventory, err = lockInventory(ctx, db.Pool, runnerPID, before)
				}
			}
			if err != nil {
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				<-done
				t.Fatalf("poll pg_locks during %s: %v", m.Name, err)
			}
			if blocked {
				break
			}
			select {
			case execErr := <-done:
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				t.Fatalf("%s finished before its locks were observed (err=%v)", m.Name, execErr)
			case <-time.After(10 * time.Millisecond):
			}
		}

		if err := holderTx.Rollback(ctx); err != nil {
			holderConn.Close(ctx)
			<-done
			t.Fatalf("rollback holder tx for %s: %v", m.Name, err)
		}
		holderConn.Close(ctx)

		if execErr := <-done; execErr != nil {
			t.Fatalf("apply %s: %v", m.Name, execErr)
		}
		if len(observed) == 0 {
			t.Fatalf("timed out waiting for %s to wait on the holder and hold a relation lock", m.Name)
		}
		checkLocks(m.Name, stem, observed, wantAbove, hasWant)
		logInventory(m.Name, observedInventory)
	}
}

// projectsPrivateSince is the one migration whose update the lock test times apart from its file's
// statements: its update of projects scans projects under the ACCESS EXCLUSIVE its first statement
// takes, and the deploy section states how long that update alone holds the lock.
const projectsPrivateSince = "20261202191856_projects_private_since"

// execAroundUpdate runs sql in tx in three parts, each the file's own bytes, in their order: the
// statements before its one statement that starts with update (as pgmigrate.Statements splits it,
// its comments blanked), that update alone, and the rest. They are the statements one Exec of the
// whole file sends, in the same order and in the same transaction. It answers how long the update
// alone took.
func execAroundUpdate(ctx context.Context, tx pgx.Tx, sql string) (time.Duration, error) {
	var update string
	for _, statement := range pgmigrate.Statements(sql) {
		if !strings.HasPrefix(strings.ToLower(statement), "update ") {
			continue
		}
		if update != "" {
			return 0, fmt.Errorf("it holds more than one update")
		}
		update = statement
	}
	if update == "" {
		return 0, fmt.Errorf("it holds no update")
	}
	// WithoutComments keeps every offset, so the update's place in the blanked text is its place in
	// sql, whose bytes, its comments kept, are what each part sends.
	blanked := pgmigrate.WithoutComments(sql)
	if strings.Count(blanked, update) != 1 {
		return 0, fmt.Errorf("its update's text is not in it exactly once")
	}
	at := strings.Index(blanked, update)
	end := at + len(update)
	if _, err := tx.Exec(ctx, sql[:at]); err != nil {
		return 0, fmt.Errorf("the statements before its update: %w", err)
	}
	start := time.Now()
	if _, err := tx.Exec(ctx, sql[at:end]); err != nil {
		return 0, fmt.Errorf("its update: %w", err)
	}
	took := time.Since(start)
	if _, err := tx.Exec(ctx, sql[end:]); err != nil {
		return 0, fmt.Errorf("the statements after its update: %w", err)
	}
	return took, nil
}

// inventoryLock is one lock of a migration's all-table inventory: a mode its connection holds or
// waits for on a relation of the database, by the relation's OID from pg_locks.
type inventoryLock struct {
	oid uint32
	// relation is the relation's name qualified by its schema: the name the read just before the
	// migration gave the OID, so a relation the migration dropped keeps its name; else, for a
	// relation the migration created, its name in the catalog as the read of the locks sees it, or
	// "relation <oid>" where the catalog holds no row of it.
	relation string
	mode     string
	// createdHere says the read just before the migration held no relation of this OID: the
	// migration created it, and no other transaction sees it before the migration commits.
	createdHere bool
}

// relationsBefore reads the OID and schema-qualified name of every relation of the database, on
// the migration's own connection, just before the migration runs. A relation absent from it is one
// the migration created, and a relation the migration drops is still named through it. It reads no
// pg_class.xmin, which ENABLE ROW LEVEL SECURITY moves to the migration's own transaction on a
// table that existed before it.
func relationsBefore(ctx context.Context, q pgmigrate.Querier) (map[uint32]string, error) {
	rows, err := q.Query(ctx, `
		select c.oid, quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	before := map[uint32]string{}
	for rows.Next() {
		var oid uint32
		var name string
		if err := rows.Scan(&oid, &name); err != nil {
			return nil, err
		}
		before[oid] = name
	}
	return before, rows.Err()
}

// lockInventory reads every relation lock pid holds or waits for in the database, in the order of
// the relation's OID and then the mode, and names each relation through before first. Only an OID
// before does not hold is created here, named by the catalog as q reads it now, so a relation the
// migration dropped, whose pg_class row its own transaction no longer sees, is still named and
// counted, and a drop and a create of one name are two relations. A transactional migration's
// locks are read in its own transaction (q), after its SQL and before its commit; a
// non-transactional migration's are read from another connection while it waits, since its own
// connection is busy.
func lockInventory(ctx context.Context, q pgmigrate.Querier, pid int32, before map[uint32]string) ([]inventoryLock, error) {
	rows, err := q.Query(ctx, `
		select distinct l.relation, l.mode,
			coalesce(quote_ident(n.nspname) || '.' || quote_ident(c.relname), '')
		from pg_locks l
		left join pg_class c on c.oid = l.relation
		left join pg_namespace n on n.oid = c.relnamespace
		where l.pid = $1
		  and l.locktype = 'relation'
		  and l.database = (select oid from pg_database where datname = current_database())
		order by 1, 2
	`, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var locks []inventoryLock
	for rows.Next() {
		var lock inventoryLock
		var named string
		if err := rows.Scan(&lock.oid, &lock.mode, &named); err != nil {
			return nil, err
		}
		if name, ok := before[lock.oid]; ok {
			lock.relation = name
		} else {
			lock.createdHere = true
			lock.relation = named
			if named == "" {
				lock.relation = fmt.Sprintf("relation %d", lock.oid)
			}
		}
		locks = append(locks, lock)
	}
	return locks, rows.Err()
}

// strongLockModes are the lock modes of SHARE or stronger, each of which conflicts with ROW
// EXCLUSIVE, a writer's lock, so a migration that holds one while it waits for another lock can
// close a cycle with a request.
var strongLockModes = map[string]bool{
	"ShareLock":             true,
	"ShareRowExclusiveLock": true,
	"ExclusiveLock":         true,
	"AccessExclusiveLock":   true,
}

// countedStrongLocks is each lock of locks that counts toward a migration's one lock of SHARE or
// stronger: such a mode on a relation the migration did not create. Two such modes on one relation
// are two, since the migration holds the first through its wait for the second.
func countedStrongLocks(locks []inventoryLock) []inventoryLock {
	var counted []inventoryLock
	for _, lock := range locks {
		if strongLockModes[lock.mode] && !lock.createdHere {
			counted = append(counted, lock)
		}
	}
	return counted
}

// TestTheLockInventoryCountsEachStrongLockOnARelationItsMigrationDidNotCreate runs the inventory of
// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation over migrations of its own, each
// as that test runs a transactional migration: the relations read on the migration's connection
// just before it (relationsBefore), its SQL, and its locks read in its transaction before its
// commit (lockInventory). A table that existed before reads not created here; so does a table an
// earlier migration created, whose own migration read it created here; a relation the migration
// creates reads created here and counts no lock; an alter of two committed tables counts two
// strong locks; a dropped view is named and counted by the OID the read before gave it; and a
// dropped table whose name the migration creates again keeps its own OID and count.
func TestTheLockInventoryCountsEachStrongLockOnARelationItsMigrationDidNotCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the migration's connection: %v", err)
	}
	defer conn.Close(ctx)
	var pid int32
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the connection's backend pid: %v", err)
	}
	// Each committed relation the controls lock is made in a transaction before theirs.
	if _, err := conn.Exec(ctx, `
		create table public.lock_inventory_existing (id integer);
		create table public.lock_inventory_first (id integer);
		create table public.lock_inventory_second (id integer);
		create view public.lock_inventory_dropped as select 1 as one;
		create table public.lock_inventory_altered (id integer);
		create table public.lock_inventory_recreated (id integer);
	`); err != nil {
		t.Fatalf("create the committed relations: %v", err)
	}
	oidOf := func(t *testing.T, relation string) uint32 {
		t.Helper()
		var oid uint32
		if err := conn.QueryRow(ctx, `select $1::text::regclass::oid`, relation).Scan(&oid); err != nil {
			t.Fatalf("read the oid of %s: %v", relation, err)
		}
		return oid
	}
	// migrate runs sql as a migration of the lock test and answers its inventory.
	migrate := func(t *testing.T, sql string) []inventoryLock {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		before, err := relationsBefore(ctx, tx)
		if err != nil {
			t.Fatalf("read the relations before: %v", err)
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("apply %q: %v", sql, err)
		}
		locks, err := lockInventory(ctx, tx, pid, before)
		if err != nil {
			t.Fatalf("read the inventory: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return locks
	}
	// requireLock fails t unless locks holds mode on oid, named relation and created here or not.
	requireLock := func(t *testing.T, locks []inventoryLock, oid uint32, mode, relation string, createdHere bool) {
		t.Helper()
		for _, lock := range locks {
			if lock.oid == oid && lock.mode == mode {
				if lock.relation != relation || lock.createdHere != createdHere {
					t.Errorf("the inventory holds %s on oid %d as %+v, want relation %s, created here %v",
						mode, oid, lock, relation, createdHere)
				}
				return
			}
		}
		t.Errorf("the inventory holds no %s on oid %d (%s): %+v", mode, oid, relation, locks)
	}
	// requireCounted fails t unless the counted strong locks of locks are exactly want, by OID and
	// mode in the inventory's order.
	requireCounted := func(t *testing.T, locks []inventoryLock, want ...inventoryLock) {
		t.Helper()
		var got []inventoryLock
		for _, lock := range countedStrongLocks(locks) {
			got = append(got, inventoryLock{oid: lock.oid, mode: lock.mode})
		}
		slices.SortFunc(want, func(a, b inventoryLock) int {
			if a.oid != b.oid {
				return cmp.Compare(a.oid, b.oid)
			}
			return strings.Compare(a.mode, b.mode)
		})
		if !slices.Equal(got, want) {
			t.Errorf("the inventory counts %+v, want %+v; inventory %+v", got, want, locks)
		}
	}

	t.Run("a_table_that_existed_before_reads_not_created_here", func(t *testing.T) {
		existing := oidOf(t, "public.lock_inventory_existing")
		locks := migrate(t, `alter table public.lock_inventory_existing enable row level security`)
		requireLock(t, locks, existing, "AccessExclusiveLock", "public.lock_inventory_existing", false)
		requireCounted(t, locks, inventoryLock{oid: existing, mode: "AccessExclusiveLock"})
	})

	t.Run("a_table_an_earlier_migration_created_reads_not_created_here", func(t *testing.T) {
		created := migrate(t, `create table public.lock_inventory_earlier (id integer)`)
		earlier := oidOf(t, "public.lock_inventory_earlier")
		requireLock(t, created, earlier, "AccessExclusiveLock", "public.lock_inventory_earlier", true)
		requireCounted(t, created)
		altered := migrate(t, `alter table public.lock_inventory_earlier enable row level security`)
		requireLock(t, altered, earlier, "AccessExclusiveLock", "public.lock_inventory_earlier", false)
		requireCounted(t, altered, inventoryLock{oid: earlier, mode: "AccessExclusiveLock"})
	})

	t.Run("a_relation_the_migration_creates_reads_created_here_and_counts_no_lock", func(t *testing.T) {
		locks := migrate(t, `create table public.lock_inventory_new (id integer);
			create index lock_inventory_new_id on public.lock_inventory_new (id)`)
		table, index := oidOf(t, "public.lock_inventory_new"), oidOf(t, "public.lock_inventory_new_id")
		requireLock(t, locks, table, "AccessExclusiveLock", "public.lock_inventory_new", true)
		requireLock(t, locks, table, "ShareLock", "public.lock_inventory_new", true)
		requireLock(t, locks, index, "AccessExclusiveLock", "public.lock_inventory_new_id", true)
		requireCounted(t, locks)
	})

	t.Run("an_alter_of_two_committed_tables_counts_two_strong_locks", func(t *testing.T) {
		first, second := oidOf(t, "public.lock_inventory_first"), oidOf(t, "public.lock_inventory_second")
		locks := migrate(t, `alter table public.lock_inventory_first enable row level security;
			alter table public.lock_inventory_second enable row level security`)
		requireLock(t, locks, first, "AccessExclusiveLock", "public.lock_inventory_first", false)
		requireLock(t, locks, second, "AccessExclusiveLock", "public.lock_inventory_second", false)
		requireCounted(t, locks,
			inventoryLock{oid: first, mode: "AccessExclusiveLock"},
			inventoryLock{oid: second, mode: "AccessExclusiveLock"})
	})

	t.Run("a_dropped_view_beside_an_altered_table_is_named_and_counted_through_the_read_before", func(t *testing.T) {
		dropped, altered := oidOf(t, "public.lock_inventory_dropped"), oidOf(t, "public.lock_inventory_altered")
		locks := migrate(t, `drop view public.lock_inventory_dropped;
			alter table public.lock_inventory_altered enable row level security`)
		var gone bool
		if err := conn.QueryRow(ctx, `select to_regclass('public.lock_inventory_dropped') is null`).Scan(&gone); err != nil || !gone {
			t.Fatalf("public.lock_inventory_dropped is still there after its drop (err=%v)", err)
		}
		requireLock(t, locks, dropped, "AccessExclusiveLock", "public.lock_inventory_dropped", false)
		requireLock(t, locks, altered, "AccessExclusiveLock", "public.lock_inventory_altered", false)
		requireCounted(t, locks,
			inventoryLock{oid: dropped, mode: "AccessExclusiveLock"},
			inventoryLock{oid: altered, mode: "AccessExclusiveLock"})
	})

	t.Run("a_dropped_table_created_again_under_its_name_keeps_its_own_oid_and_count", func(t *testing.T) {
		old := oidOf(t, "public.lock_inventory_recreated")
		locks := migrate(t, `drop table public.lock_inventory_recreated;
			create table public.lock_inventory_recreated (id integer)`)
		recreated := oidOf(t, "public.lock_inventory_recreated")
		if recreated == old {
			t.Fatalf("public.lock_inventory_recreated has its old oid %d again", old)
		}
		requireLock(t, locks, old, "AccessExclusiveLock", "public.lock_inventory_recreated", false)
		requireLock(t, locks, recreated, "AccessExclusiveLock", "public.lock_inventory_recreated", true)
		requireCounted(t, locks, inventoryLock{oid: old, mode: "AccessExclusiveLock"})
	})
}

// drainSamples are the two windows of a sample of the production database's locks, in the order
// heldTableWait.samples holds them, each read at an interval of 0.5 s: the first read the 28 held
// tables, the second every table of this branch's row-security migrations of one table.
var drainSamples = [2]struct{ interval, start, end string }{
	{interval: "0.5 s", start: "2026-12-07T16:32:55Z", end: "2026-12-07T16:38:09Z"},
	{interval: "0.5 s", start: "2026-12-07T16:48:55Z", end: "2026-12-07T16:54:11Z"},
}

// heldTableWait is the reason a migration's ACCESS EXCLUSIVE on one held table is admitted: how
// long, in a sample of the production database's locks, such a lock would wait for the reads and
// writes before it on the table to end. lockTimeout is the lock_timeout each admitted migration
// on the table sets: 16 s, or longer where one attempt within 16 s is granted at under 90% of a
// window's times, so that it is granted at 90% or more of each window's; a lock wait that times
// out is tried again, as every lock wait is. samples holds the table's drainWait in each window
// of drainSamples.
type heldTableWait struct {
	lockTimeout string
	samples     [2]drainWait
}

// drainWait is one window's measure of a held table. share is the percentage of the window's
// times at which one attempt at ACCESS EXCLUSIVE asked for then is granted within lockTimeout;
// median, p90 and longest are the waits, in seconds, for the holders before it to end; and
// unresolved is the count of times at which a hold was still present at the window's end, so
// its wait is unknown, each of which share counts as a failure.
type drainWait struct {
	share, median, p90, longest float64
	unresolved                  int
}

// reason says, for the log, why migrations' ACCESS EXCLUSIVE on table is admitted.
func (w heldTableWait) reason(table string, migrations []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "each migration that locks %s (%s) sets lock_timeout %s", table,
		strings.Join(migrations, ", "), w.lockTimeout)
	for i, s := range w.samples {
		window := drainSamples[i]
		fmt.Fprintf(&b, "; a sample of the production database's locks, read every %s from %s to %s, "+
			"found one attempt granted within it at %.1f%% of its times, with a median wait of %.1f s, "+
			"a 90th percentile of %.1f s and a longest of %.1f s, and counted each of its %d unresolved times as a failure",
			window.interval, window.start, window.end, s.share, s.median, s.p90, s.longest, s.unresolved)
	}
	return b.String()
}

// heldTableWaits is the reason for each held table on which admittedHeldLocks admits a lock.
var heldTableWaits = map[string]heldTableWait{
	"artifact_versions": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.0, median: 9.2, p90: 14.7, longest: 16.8, unresolved: 10},
		{share: 90.0, median: 12.8, p90: 16.0, longest: 24.0, unresolved: 24},
	}},
	"artifacts": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.2, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"ask_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"ask_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"ask_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"asks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.2, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 97.1, median: 2.2, p90: 9.2, longest: 24.0, unresolved: 2},
	}},
	"comment_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"comment_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"comment_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"comments": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.2, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"components": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 1.7, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"document_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.0, median: 9.2, p90: 14.7, longest: 16.8, unresolved: 10},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"document_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 93.4, median: 10.8, p90: 15.1, longest: 24.4, unresolved: 10},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"document_search": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 91.8, median: 12.7, p90: 15.4, longest: 22.8, unresolved: 24},
	}},
	"embeddings": {lockTimeout: "58s", samples: [2]drainWait{
		{share: 90.4, median: 13.9, p90: 57.5, longest: 63.6, unresolved: 40},
		{share: 95.7, median: 12.7, p90: 15.9, longest: 23.3, unresolved: 24},
	}},
	"events": {lockTimeout: "20s", samples: [2]drainWait{
		{share: 90.0, median: 2.3, p90: 20.5, longest: 22.1, unresolved: 52},
		{share: 92.9, median: 2.2, p90: 12.8, longest: 40.0, unresolved: 5},
	}},
	"graph_nodes": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.1, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"graph_tuples": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.1, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"issue_component_members": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 1.7, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"issue_components": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 3.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.1, median: 2.2, p90: 4.8, longest: 14.1, unresolved: 5},
	}},
	"issue_links": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 3.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.1, median: 2.2, p90: 4.8, longest: 14.1, unresolved: 5},
	}},
	"issues": {lockTimeout: "17s", samples: [2]drainWait{
		{share: 94.1, median: 11.3, p90: 15.4, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.9, p90: 16.4, longest: 24.6, unresolved: 24},
	}},
	"message_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"message_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.1, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"messages": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.3, median: 10.6, p90: 15.1, longest: 24.4, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"projects": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 96.4, median: 9.8, p90: 14.9, longest: 19.0, unresolved: 6},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 97.1, median: 2.2, p90: 9.2, longest: 24.0, unresolved: 2},
	}},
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

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)
