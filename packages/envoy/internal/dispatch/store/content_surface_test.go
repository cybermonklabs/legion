package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func seedContentProjects(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'alpha control', 'carol'), ('BETA', 'beta control', 'carol'), ('GAMMA', 'gamma control', 'carol'), ('SEEDA', 'seed alpha', 'carol'), ('SEEDB', 'seed beta', 'carol')`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-1', 'SEEDA', 1, 'catalog source control', '00000000000000000001', '{"kind":"user","id":"carol"}'), ('KEYCASE-2', 'SEEDB', 2, 'other source control', '00000000000000000002', '{"kind":"user","id":"dave"}')`)
}

func contentExec(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("content write affected %d rows: %s (%v)", tag.RowsAffected(), statement, err)
	}
}

func contentWant(t *testing.T, database *Store, statement, want string) {
	t.Helper()
	var got string
	if err := database.Pool.QueryRow(context.Background(), statement).Scan(&got); err != nil || got != want {
		t.Errorf("%s = %q (%v), want %q", statement, got, err, want)
	}
}

func seedContentCatalog(t *testing.T, database *Store, allocated []string) {
	t.Helper()
	seedContentRows(t, database, allocated, contentSeedOverrides)
}

func seedContentRows(t *testing.T, database *Store, allocated []string, overrides func(string) map[string]string) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tables, err := seedTables(ctx, conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	needed := map[string]*seedTable{}
	var add func(string)
	add = func(name string) {
		if needed[name] != nil || tables[name] == nil {
			return
		}
		table := *tables[name]
		table.columns = slices.Clone(table.columns)
		needed[name] = &table
		for _, key := range table.keys {
			add(key.parent)
		}
		if entry, ok := RowSecurityClasses[name]; ok {
			for _, parent := range slices.Concat(entry.Parents, entry.Targets) {
				if !RowSecurityClasses[parent.Table].View {
					add(parent.Table)
				}
			}
		}
	}
	parents := []string{"projects", "issues", "agent_sessions", "artifacts", "artifact_versions", "asks", "comments", "messages", "broadcasts", "definitions", "events", "going_requests", "going_runs", "going_plans", "check_results"}
	for _, name := range append(slices.Clone(allocated), parents...) {
		add(name)
	}
	for name, table := range needed {
		entry, found := RowSecurityClasses[name]
		if !found || !entry.Keyed() || entry.Unkeyed {
			continue
		}
		_, stripped := rowSecurityStoredProtection(t, database, name)
		table.columns = slices.DeleteFunc(table.columns, func(column seedColumn) bool { return slices.Contains(stripped, column.name) })
	}
	order, err := seedOrder(needed)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range parents {
		if table := needed[name]; table != nil {
			if err := seedContentTable(t, ctx, conn.Conn(), table, overrides); err != nil {
				t.Fatalf("seed content source %s: %v", name, err)
			}
		}
	}
	var refusals []error
	for _, table := range order {
		if err := seedContentTable(t, ctx, conn.Conn(), table, overrides); err != nil {
			refusals = append(refusals, err)
		}
	}
	for _, name := range allocated {
		var count int
		if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()).Scan(&count); err != nil || count == 0 {
			t.Errorf("content fixture %s rows=%d (%v); seed refusals: %v", name, count, err, refusals)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func seedContentTable(t *testing.T, ctx context.Context, conn *pgx.Conn, table *seedTable, overrides func(string) map[string]string) error {
	t.Helper()
	var held int
	if err := conn.QueryRow(ctx, "select count(*) from "+table.name).Scan(&held); err != nil || held > 0 {
		return err
	}
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil}
	}
	rows = rows[:1]
	parents := map[string][][]string{}
	for _, key := range table.keys {
		if key.parent != table.name {
			read, err := parentKeys(ctx, conn, key)
			if err != nil {
				return err
			}
			parents[key.name] = read
		}
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for i, values := range rows {
			row := maps.Clone(values)
			if row == nil {
				row = map[string]string{}
			}
			maps.Copy(row, overrides(table.name))
			statement, args, err := seedInsert(table, row, i+1, parents)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, statement, args...)
			if err != nil {
				state := ReadSQLState(err)
				if state.Is(pgerrcode.UniqueViolation) {
					return fmt.Errorf("seed duplicate %s: %w", table.name, err)
				}
				return fmt.Errorf("seed %s: %w", table.name, err)
			}
		}
		return nil
	})
}

func contentSeedOverrides(table string) map[string]string {
	issue := "'KEYCASE-1'"
	artifact := "(select id from artifacts order by id limit 1)"
	message := "(select id from messages order by id limit 1)"
	comment := "(select id from comments order by id limit 1)"
	ask := "(select id from asks order by id limit 1)"
	overrides := map[string]map[string]string{
		"agent_sessions":              {"id": "'catalog-session'", "person": "'carol'", "project_key": "'SEEDA'", "placed_by_broker": "true"},
		"artifacts":                   {"project_key": "'SEEDA'", "session_id": "null", "issue_key": issue, "created_by": `'{"kind":"user","id":"carol"}'`},
		"artifact_versions":           {"artifact_id": artifact, "authors": `'[{"kind":"user","id":"carol"}]'`},
		"artifact_version_forms":      {"version_id": "(select id from artifact_versions order by id limit 1)"},
		"artifact_reviews":            {"version": "1", "actor": `'{"kind":"user","id":"carol"}'`, "content_sha256": "null", "content_sha256_source": "null", "carries_version": "null", "event_seq": "null", "ask_id": "null"},
		"asks":                        {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`, "node_kind": "null", "node_address": "null", "block_artifact_id": "null", "block_id": "null"},
		"comments":                    {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`, "reply_to": "null", "answers": "null", "ask_id": "null", "turn": "null", "node_kind": "null", "node_address": "null"},
		"comment_fallback_copies":     {"comment_id": comment},
		"comment_list_marks":          {"comment_id": comment, "issue_key": issue, "artifact_id": "null"},
		"comment_watermarks":          {"issue_key": issue, "artifact_id": "null"},
		"messages":                    {"issue_key": issue, "target": "null", "author": `'{"kind":"user","id":"carol"}'`, "broadcast_id": "null", "in_reply_to": "null"},
		"message_send_request_keys":   {"message_id": message},
		"broadcasts":                  {"author": `'{"kind":"user","id":"carol","project":"SEEDA"}'`, "delivery": "'btw'"},
		"events":                      {"issue_key": issue, "artifact_id": "null", "project_key": "null", "type": "'issue.updated'", "actor": `'{"kind":"user","id":"carol"}'`, "seq": "1"},
		"event_write_ids":             {"issue_key": issue},
		"issue_sessions":              {"issue_key": issue, "session_id": "'catalog-session'", "first_at": "'2026-01-02'"},
		"issue_external_links":        {"issue_key": issue, "url": "'https://example.test/SEEDA/external'", "kind": "'url'"},
		"issue_facts":                 {"project_key": "'SEEDA'", "issue_key": issue, "root_key": issue},
		"issue_filings":               {"project_key": "'SEEDA'", "issue_key": issue, "filer_issue": issue, "root_key": issue, "filed_at": "'2026-01-02'", "filer_role": "'implementer'", "class": "'in_tree_at_design'"},
		"issue_role_holders":          {"issue_key": issue, "role": "'implementer'", "session": "'catalog-session'"},
		"issue_role_session_holders":  {"issue_key": issue, "role": "'implementer'", "session": "'catalog-session'"},
		"issue_task_progress_rules":   {"issue_key": issue, "counted_version": "1", "rule": "'paragraph-task-markers-v1'"},
		"issue_links":                 {"issue_key": issue, "kind": "'blocked_by'", "target_key": "'KEYCASE-2'"},
		"definitions":                 {"person": "'carol'", "project": "null", "artifact_id": artifact, "ask_id": "null"},
		"going_requests":              {"project": "'SEEDA'", "author": `'{"kind":"user","id":"carol"}'`},
		"going_runs":                  {"context": `'{"issue":"KEYCASE-1"}'`, "author_login": "'carol'", "continues": "null", "issues": "'{}'"},
		"going_plans":                 {"approver_kind": "'sign_in'", "approver_generation": "1", "approver_expires_at": "'2026-01-02'"},
		"going_request_posts":         {"comment_id": "null", "message_id": message},
		"going_request_sources":       {"kind": "'issue'", "item_id": issue},
		"going_plan_landings":         {"answer": `'{"ok":true,"body":"saved landing answer"}'`, "effect": `'{"kind":"patch","item":"KEYCASE-1","fields":["title"],"before":{"title":"before"},"after":{"title":"after"},"sequence":1}'`, "reversal": "null"},
		"document_blocks":             {"artifact_id": artifact, "node_id": "(select ref_key from artifacts order by id limit 1) || '#seed-1'", "block_id": "'seed-1'", "parent_block_id": "null"},
		"document_block_texts":        {"artifact_id": artifact, "version": "1"},
		"document_indexed_versions":   {"artifact_id": artifact, "version": "1"},
		"ask_followers":               {"node_kind": "null", "node_address": "null"},
		"embedding_window_states":     {"kind": "'document_block'", "owner_key": artifact + "::text"},
		"embeddings":                  {"kind": "'issue'", "id": issue, "embedding": "null", "project_key": "'SEEDA'"},
		"search_items":                {"kind": "'issue'", "id": issue},
		"search_text_versions":        {"kind": "'issue'", "id": issue, "event_seq": "1", "project_key": "'SEEDA'"},
		"search_text_versions_spec":   {"id": issue, "event_seq": "1"},
		"search_coverage_issues":      {"key": issue},
		"related_checks":              {"source_kind": "'issue'", "source_issue_key": issue, "source_artifact_id": "null", "source_ask_id": "null", "source_block_id": "null", "actor_kind": "'user'", "actor_id": "'carol'", "outcome": "'found'", "search": "'meaning_and_keywords'", "reason": "null", "terms": "'{catalog,control}'", "keyword_ms": "1", "meaning_ms": "2", "total_ms": "3", "related_count": "1"},
		"spec_sources":                {"repo": "'example/specs'", "branch": "'main'", "created_by": `'{"kind":"user","id":"carol"}'`},
		"embedding_issue_sources":     {"key": issue},
		"issues_never_appended":       {"key": issue},
		"workflow_run_launch_seals":   {"issue_key": issue},
		"workflow_run_launches":       {"issue_key": issue},
		"workflow_run_reports":        {"issue_key": issue},
		"word_questions":              {"source": "'define'", "event_id": "null", "state": "'pending'", "verdict": "null", "text_key": "'define:' || (select id::text from definitions order by id limit 1)", "project": "null"},
		"write_suggestions":           {"source_kind": "'issue'", "source_issue_key": issue, "source_artifact_id": "null", "source_ask_id": "null", "actor_kind": "'user'", "actor_id": "'carol'", "suggested_kind": "'issue'", "suggested_id": issue, "suggested_issue_key": issue, "suggested_project_key": "'SEEDA'"},
		"user_threads":                {"kind": "'comment'", "thread_id": comment, "project_key": "'SEEDA'", "login": "'carol'"},
		"user_agent_thread_dismissed": {"message_id": message},
		"user_agent_pin":              {"login": "'carol'"}, "user_agent_read": {"login": "'carol'"}, "user_agent_reply_read": {"login": "'carol'"}, "user_agent_state": {"login": "'carol'"},
		"session_owners":              {"session_id": "'catalog-session'", "login": "'carol'"},
		"kept_delivery_expiries":      {"post_kind": "'message'", "post_id": message},
		"item_person_mentions":        {"comment_id": comment, "ask_id": "null", "message_id": "null"},
		"question_document_revisions": {"artifact_id": artifact},
		"question_owner_revisions":    {"issue_key": issue, "artifact_id": "null"},
		"question_version_revisions":  {"artifact_id": artifact},
		"reference_excerpt_freshness": {"artifact_id": artifact},
		"reference_excerpt_owed":      {"artifact_id": artifact},
		"post_body_history":           {"comment_id": comment, "message_id": "null"},
		"file_text":                   {"state": "'text'", "text": "'file text control'"},
		"check_states":                {"check_artifact_id": artifact},
		"check_state_sets":            {"check_artifact_id": artifact},
		"push_waits":                  {"ask_id": ask},
	}
	row := overrides[table]
	if row == nil {
		row = map[string]string{}
	}
	entry := RowSecurityClasses[table]
	if entry.Keyed() && statesItsOwnKey(table) && entry.KeyColumn() != "key" && table != "agent_sessions" && table != "word_questions" {
		row[entry.KeyColumn()] = "'SEEDA'"
	}
	return row
}
