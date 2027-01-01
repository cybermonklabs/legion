//go:build testhooks

package routes_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type createProofTables struct {
	reason string
	tables []string
}

var createProofDomain = []createProofTables{
	{"issues", []string{
		"issues", "issue_links", "issue_external_links", "issue_component_members", "issue_role_holders",
		"issue_role_session_holders", "issue_close_requests", "design_gates", "handoffs", "event_write_ids",
	}},
	{"documents", []string{
		"artifacts", "artifact_versions", "artifact_reviews", "artifact_retirements", "doc_updates", "decision_keeps",
	}},
	{"conversation", []string{
		"asks", "ask_followers", "ask_rewrites", "comments", "comment_mentions", "comment_deliveries",
		"comment_thread_follows", "messages", "message_deliveries", "broadcasts", "delivery_intents", "post_body_history",
		"definitions", "word_questions",
	}},
	{"checks", []string{
		"check_results", "check_result_retractions", "check_result_supersessions", "spec_check_results",
	}},
	{"projects and access", []string{
		"projects", "project_access", "project_controllers", "legion_fences", "access_groups", "access_group_members", "agent_tokens",
		"agent_read_tokens", "push_subscriptions", "priority_nodes",
	}},
	{"repositories and outages", []string{
		"architecture_sources", "architecture_snapshots", "components", "component_depends", "deploys", "core_outage_items",
		"core_outage_effects", "spec_sources",
	}},
	{"command runs", []string{
		"going_requests", "going_request_posts", "going_request_sources", "going_runs", "going_run_steps",
		"going_run_grants", "going_plans", "going_plan_rows", "going_plan_landings",
	}},
	{"search", []string{
		"search_opened_hits",
	}},
	{"workflow", []string{
		"workflow_nodes", "workflow_run_launches", "workflow_run_reports", "workflow_run_report_acceptances",
		"workflow_task_attempts", "workflow_task_imports", "workflow_task_import_continuations", "workflow_task_waits",
		"workflow_people_waits", "workflow_task_slots", "workflow_task_defects", "workflow_task_pull_requests",
		"workflow_task_take_requests", "workflow_run_launch_seals", "workflow_plan_cancellation_answers",
		"workflow_task_failure_rounds", "workflow_task_attempt_inputs", "workflow_task_ci_failures",
	}},
	{"the secrets broker", []string{
		"broker.credential_requests", "broker.requests", "broker.grants", "broker.launcher_credentials",
		"broker.credential_request_dismissals", "broker.withheld_secrets",
	}},
}

var createProofAuxiliary = []createProofTables{
	{"each case expects its events one by one", []string{
		"events",
	}},
	{"a trigger writes it from a row that the case counts", []string{
		"person_answers", "issue_sessions", "issue_last_event", "issue_resolved", "issue_folds", "user_threads",
		"artifact_version_counts", "ask_block*", "comment_block*", "message_block*", "comment_list_marks", "comment_watermarks",
		"question_*_revisions", "issue_list_times", "workflow_step_order", "workflow_task_attempt_keys",
	}},
	{"a projection of a document or a reference", []string{
		"document_block*", "document_indexed_versions", "document_scope_questions", "document_search", "artifact_version_forms", "file_text",
		"text_trees", "refs", "block_refs", "backlink_pending", "backlink_marks", "reference_excerpt_freshness",
		"component_facts", "item_person_mentions",
	}},
	{"search and embeddings", []string{
		"search_*", "embeddings", "embedding_queue", "embedding_window_states", "meaning_vectors*",
	}},
	{"a check beside the write, which can come late or not at all", []string{
		"near_copy_checks", "related_checks", "write_suggestions",
	}},
	{"work that is owed", []string{
		"document_edit_notices", "doc_compaction_owed", "doc_room_state", "refs_*_owed", "check_states_owed",
		"check_state_pull_scope_owed", "check_state_serials", "ci_check_maps", "ci_check_map_heads", "push_waits",
		"push_deliveries", "merge_window_dispatch_changes", "block_grammar_owed", "reference_excerpt_owed",
		"delivery_rank_order_wakes", "machine_login_revocations", "artifact_version_pass_owed",
		"broker.ended_rights",
	}},
	{"who an event goes to, written at its commit or when it is sent", []string{
		"event_recipients", "event_recipients_written",
	}},
	{"what a document's room and its settlement still hold", []string{
		"doc_settlements_pending", "doc_pending_authors", "doc_ask_block_authors", "doc_closed_edit_sources", "doc_guarded_ranges",
		"doc_conditional_edit_queue", "doc_retired_clients",
	}},
	{"what GitHub answered, which a close or a repository's name reads and keeps", []string{
		"pull_request_heads", "pull_request_former_heads", "pull_request_link_reads", "commit_holds", "commit_pull_reads", "branch_commits",
		"repository_default_branches", "project_repository_ids", "merge_bot_pull_request_claims", "applied_deliveries", "workflow_merge_inclusions",
	}},
	{"the history or the revision of a change", []string{
		"going_run_events", "going_events", "project_access_changes", "project_privacy_preparations",
		"design_gate_changes", "design_gate_publications", "writing_check_events", "delivery_rank_*_revisions", "issue_role_holder_revisions",
		"question_document_removals",
	}},
	{"a setting", []string{
		"new_issue_settings", "issue_components", "issue_task_progress_rules", "project_rank_orders",
	}},
	{"bookkeeping of keys and proofs", []string{
		"request_keys", "request_key_steps", "request_invocations", "request_invocation_steps", "message_send_request_keys", "dpop_proofs", "workflow_run_report_refusals",
	}},
	{"who a caller is, which its sign-in check writes on any call", []string{
		"session_owners", "people", "agent_sessions",
	}},
	{"which projects a session wrote in or reached", []string{
		"session_projects", "session_reached_projects",
	}},
	{"a lock with an end", []string{
		"duty_holds",
	}},
	{"a person's own mark", []string{
		"user_*",
	}},
	{"the secrets broker's history and proofs", []string{
		"broker.credential_request_events", "broker.audit", "broker.oauth_dpop_proofs", "broker.proof_jtis",
	}},
}

var createProofTuples = []createProofTables{
	{"tuples and nodes: a case counts a kind only where that tuple is the record itself", []string{
		"graph_nodes", "graph_tuples", "workflow_tuples", "priority_tuples",
	}},
}

var createProofRecordTuples = []string{
	"changed_by_run", "has_kind", "triggered_by", "constrained_by", "prevented_by", "kept_by", "kept_text_sum", "moved_to",
}

func createProofListed(lists []createProofTables, table string) bool {
	return slices.ContainsFunc(lists, func(list createProofTables) bool {
		return slices.ContainsFunc(list.tables, func(pattern string) bool {
			matched, err := path.Match(pattern, table)
			return err == nil && matched
		})
	})
}

type createProofPool interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type createProofSource struct {
	pool      createProofPool
	statement string
}

func createProofSourceOf(t *testing.T, prefix string, pool createProofPool, stores map[string]int) createProofSource {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select c.relname, coalesce((select array_agg(a.attname::text order by k.ordinality)
			from pg_index i cross join lateral unnest(i.indkey) with ordinality k(attnum, ordinality)
			join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
			where i.indrelid = c.oid and i.indisprimary), '{}')
		from pg_class c
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
			and c.relname not in ('duty_holds', 'duty_lease_generations')
		order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	var selects []string
	var table string
	var columns []string
	if _, err := pgx.ForEachRow(rows, []any{&table, &columns}, func() error {
		name := prefix + table
		_, counted := stores[name]
		body := "to_jsonb(t)"
		switch name {
		case "comment_deliveries", "message_deliveries":
			body += " - 'claimed_at'"
		case "delivery_intents":
			body += " - array['claimed_at', 'first_tried_at', 'attempt_count', 'last_error', 'next_attempt_at']"
		}
		switch {
		case counted, createProofListed(createProofDomain, name), createProofListed(createProofTuples, name):
		case createProofListed(createProofAuxiliary, name):
			return nil
		default:
			body = "null::jsonb"
		}
		identity := "jsonb_build_object('row', md5(to_jsonb(t)::text))"
		if len(columns) > 0 {
			var keys []string
			for _, column := range columns {
				keys = append(keys, "'"+column+"', to_jsonb(t."+pgx.Identifier{column}.Sanitize()+")")
			}
			identity = "jsonb_build_object(" + strings.Join(keys, ", ") + ")"
		}
		selects = append(selects, fmt.Sprintf("select '%s', %s::text, %s from %s t", name, identity, body, pgx.Identifier{table}.Sanitize()))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return createProofSource{pool: pool, statement: strings.Join(selects, "\nunion all\n") + "\norder by 1, 2"}
}

func createProofSources(t *testing.T, tour *testserver.RouteTour, broker *pgxpool.Pool, stores map[string]int) []createProofSource {
	t.Helper()
	sources := []createProofSource{createProofSourceOf(t, "", tour.Database.Pool, stores)}
	if broker != nil {
		sources = append(sources, createProofSourceOf(t, "broker.", broker, stores))
	}
	return sources
}

func createProofRows(t *testing.T, sources []createProofSource) []createProofRow {
	t.Helper()
	var result []createProofRow
	for _, source := range sources {
		rows, err := source.pool.Query(t.Context(), source.statement)
		if err != nil {
			t.Fatalf("snapshot the rows of every table: %v", err)
		}
		var row createProofRow
		var body []byte
		if _, err := pgx.ForEachRow(rows, []any{&row.Table, &row.Identity, &body}, func() error {
			row.Key, row.Body = nil, nil
			if err := json.Unmarshal([]byte(row.Identity), &row.Key); err != nil {
				return err
			}
			if body != nil {
				if err := json.Unmarshal(body, &row.Body); err != nil {
					return err
				}
			}
			if row.Table == "push_subscriptions" {
				digest := sha256.Sum256([]byte(createProofText(row.Key["endpoint"])))
				row.Body["endpoint_id"] = base64.RawURLEncoding.EncodeToString(digest[:])
				row.Identity = "endpoint-sha256:" + hex.EncodeToString(digest[:])
				row.Key = map[string]any{"endpoint_sha256": hex.EncodeToString(digest[:])}
			}
			result = append(result, row)
			return nil
		}); err != nil {
			t.Fatalf("snapshot the rows of every table: %v", err)
		}
	}
	return result
}

func (row createProofRow) counted() string {
	if createProofListed(createProofTuples, row.Table) {
		return row.Table + "/" + createProofText(row.Body["kind"])
	}
	return row.Table
}

func createProofStored(stores map[string]int, before, after []createProofRow) (created []createProofRow, problems []string, lost, doubled int) {
	stored := map[string][]createProofRow{}
	for _, row := range createProofNewRows(before, after) {
		name := row.counted()
		_, named := stores[name]
		switch {
		case row.Body == nil:
			problems = append(problems, fmt.Sprintf("the first call stored a row in %s, which is on neither list of tables: %v", name, row))
			continue
		case !named && name != row.Table && !(row.Table == "graph_tuples" && slices.Contains(createProofRecordTuples, createProofText(row.Body["kind"]))):
			continue
		}
		stored[name], created = append(stored[name], row), append(created, row)
	}
	names := maps.Clone(stores)
	if names == nil {
		names = map[string]int{}
	}
	for name := range stored {
		names[name] = stores[name]
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if want, rows := names[name], stored[name]; len(rows) != want {
			problems = append(problems, fmt.Sprintf("the first call stored %d new rows in %s, want %d: %v", len(rows), name, want, rows))
			lost, doubled = lost+max(want-len(rows), 0), doubled+max(len(rows)-want, 0)
		}
	}
	return created, problems, lost, doubled
}
