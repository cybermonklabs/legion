//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const addedKeyColumns = `
agent_sessions owner parties
answer_agreements project_key
artifact_deletions subject_project owner parties
artifact_retirements project_key owner parties
artifact_reviews project_key owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
artifact_version_counts project_key owner parties
artifact_version_forms project_key owner parties
artifact_versions project_key owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
artifacts subject_project owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
ask_block_refs project_key target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
ask_block_state project_key
ask_block_texts project_key
ask_blocks project_key
ask_followers project_key
ask_rewrites project_key
asks project_key
block_refs project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
broadcasts project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
check_result_retractions project_key target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
check_results project_key target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
check_state_serials project_key
check_state_sets project_key target_project_key target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
check_states project_key target_project_key target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
comment_block_refs project_key target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
comment_block_state project_key
comment_block_texts project_key
comment_blocks project_key
comment_deliveries project_key target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties error_author
comment_fallback_copies project_key
comment_list_marks project_key
comment_mentions project_key
comment_thread_follows project_key
comment_watermarks project_key
comments project_key
decision_keeps project_key owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
definitions subject_project owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
delivery_intents project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_projects
design_gate_changes project_key
design_gate_publications project_key
design_gates project_key
doc_ask_block_authors project_key owner parties
doc_checkpoints project_key owner parties
doc_closed_edit_sources project_key owner parties
doc_conditional_edit_queue project_key owner parties
doc_guarded_ranges project_key owner parties
doc_pending_authors project_key owner parties
doc_refused_clients project_key owner parties
doc_retired_clients project_key owner parties
doc_snapshots project_key owner parties
doc_updates project_key owner parties
document_block_texts project_key owner parties
document_block_versions project_key owner parties
document_blocks project_key owner parties
document_edit_notices project_key owner parties
document_indexed_versions project_key owner parties
document_search project_key owner parties
embedding_issue_sources project_key
embedding_window_states project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
embeddings subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
event_write_ids project_key
events subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project source_rule_required words_unread
file_text project_key owner parties
going_events project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_plan_landings project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_plan_rows project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_plans project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_request_posts project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_request_sources project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_requests project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
going_run_events project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_run_steps project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
going_runs project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
graph_nodes subject_project owner subject_parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
graph_tuples project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
handoffs project_key
issue_components project_key
issue_external_links project_key
issue_facts target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
issue_filings target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
issue_links project_key target_project_key target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
issue_role_holders project_key
issue_role_session_holders project_key
issue_sessions project_key
issue_task_progress_rules project_key
issues_never_appended project_key
item_person_mentions project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
kept_delivery_expiries project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
message_block_refs project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
message_block_state project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
message_blocks project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
message_deliveries project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties error_author
message_send_request_keys project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
messages project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project recipient_person recipient_decided
outbox_role_copy_expiries project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
post_body_history project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
project_access_changes project_key
push_waits project_key
question_document_revisions project_key owner parties
question_owner_revisions project_key owner parties
question_version_revisions project_key owner parties
reference_excerpt_freshness project_key owner parties
reference_excerpt_owed project_key owner parties
refs project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
request_key_steps project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
request_keys subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties source_relation source_id
route_roster project_key owner parties
search_coverage_issues project_key
search_items subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
search_text_versions subject_project target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
search_text_versions_spec project_key
session_owners project_key owner parties
session_titles project_key owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project writer_actor
user_agent_pin project_key owner parties
user_agent_read project_key owner parties
user_agent_reply_read project_key owner parties
user_agent_state project_key owner parties
user_agent_thread_dismissed project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
user_ask_snooze project_key
user_document_reads project_key owner parties writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project
user_issue_state project_key
user_threads subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
word_questions subject_project owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties
workflow_run_launch_seals project_key
workflow_run_launches project_key
workflow_run_reports project_key
write_suggestions project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties suggested_project_key
`

func emptyKeyColumns(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "edit-time-empty-columns")
	if err != nil {
		t.Fatalf("connect to empty the key columns: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var tables int
	var emptied int64
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for line := range strings.Lines(strings.TrimSpace(addedKeyColumns)) {
			names := strings.Fields(line)
			table, columns := names[0], names[1:]
			sets, filled := make([]string, len(columns)), make([]string, len(columns))
			for i, column := range columns {
				sets[i], filled[i] = `"`+column+`" = null`, `"`+column+`" is not null`
			}
			tag, err := tx.Exec(ctx, "update public."+table+" set "+strings.Join(sets, ", ")+" where "+strings.Join(filled, " or "))
			if err != nil {
				return fmt.Errorf("empty %s: %w", table, err)
			}
			if tag.RowsAffected() > 0 {
				tables++
				emptied += tag.RowsAffected()
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("empty the key columns: %v", err)
	}
	if _, err := conn.Exec(ctx, "vacuum (analyze)"); err != nil {
		t.Fatalf("vacuum after emptying the key columns: %v", err)
	}
	var artifacts, blocks, updates, begun int
	if err := conn.QueryRow(ctx, `
		select (select count(*) from artifacts where subject_project is not null or owner is not null),
			(select count(*) from document_blocks where project_key is not null or owner is not null),
			(select count(*) from doc_updates where project_key is not null or owner is not null),
			(select count(*) from key_fills)
	`).Scan(&artifacts, &blocks, &updates, &begun); err != nil {
		t.Fatalf("count the filled key columns: %v", err)
	}
	if emptied == 0 || artifacts+blocks+updates+begun != 0 {
		t.Fatalf("emptied %d rows; %d artifacts, %d blocks and %d updates still have their keys, and %d fills began", emptied, artifacts, blocks, updates, begun)
	}
	fmt.Printf("EMPTIED rows=%d tables=%d\n", emptied, tables)
}
