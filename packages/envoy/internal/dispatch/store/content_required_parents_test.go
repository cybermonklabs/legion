package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestContentRequiredParentsRejectOwnerInsertsAndSourceReplacements(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "b1000000-0000-4000-8000-000000000001"
	const otherDocument = "b1000000-0000-4000-8000-000000000002"
	const comment = "b2000000-0000-4000-8000-000000000001"
	const otherComment = "b2000000-0000-4000-8000-000000000002"
	const message = "b3000000-0000-4000-8000-000000000001"
	const otherMessage = "b3000000-0000-4000-8000-000000000002"
	const missingUUID = "b9000000-0000-4000-8000-000000000009"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
		($1, 'KEYCASE-1', 'SEEDA', 'required-parent-a', 'Required parent A', 'doc', '{"kind":"user","id":"carol"}'),
		($2, 'KEYCASE-2', 'SEEDB', 'required-parent-b', 'Required parent B', 'doc', '{"kind":"user","id":"carol"}')`, document, otherDocument)
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values
		($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'required comment source A'),
		($2, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'required comment source B')`, comment, otherComment)
	contentExec(t, database, `insert into messages (id, issue_key, author, body) values
		($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'required message source A'),
		($2, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'required message source B')`, message, otherMessage)
	var event int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('KEYCASE-1', 1, 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false) returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	type source struct {
		column, present, replacement, missing string
	}
	issueSource := source{"issue_key", "KEYCASE-1", "KEYCASE-2", "MISSING-REQUIRED"}
	documentSource := source{"artifact_id", document, otherDocument, missingUUID}
	checkDocumentSource := source{"check_artifact_id", document, otherDocument, missingUUID}
	messageSource := source{"message_id", message, otherMessage, missingUUID}
	for _, test := range []struct {
		table, insert, project string
		sources                []source
	}{
		{
			table: "check_states", project: "SEEDA",
			insert: `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
				values ($1, 'example/repo', repeat('a', 40), 'required-check', $2, 1, 'yes', 1)`,
			sources: []source{issueSource, checkDocumentSource},
		},
		{
			table: "check_state_sets", project: "SEEDA",
			insert: `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, event_seq)
				values ($1, 'example/repo', repeat('a', 40), $2, 1)`,
			sources: []source{issueSource, checkDocumentSource},
		},
		{
			table: "comment_fallback_copies", project: "SEEDA",
			insert: `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
				values ($1, 'required-parent-copy', ` + fmt.Sprint(event) + `, 'required-parent-session')`,
			sources: []source{{"comment_id", comment, otherComment, missingUUID}},
		},
		{
			table: "document_search", project: "SEEDA",
			insert: `insert into document_search (artifact_id, number, created_at, search)
				values ($1, 1, now(), to_tsvector('simple', 'required parent'))`,
			sources: []source{documentSource},
		},
		{
			table: "embedding_issue_sources", project: "SEEDA",
			insert:  `insert into embedding_issue_sources (key, source) values ($1, 'required parent source')`,
			sources: []source{{"key", "KEYCASE-1", "KEYCASE-2", "MISSING-REQUIRED"}},
		},
		{
			table: "event_write_ids", project: "SEEDA",
			insert: `insert into event_write_ids (write_id, event_id, issue_key)
				values ('b4000000-0000-4000-8000-000000000001', ` + fmt.Sprint(event) + `, $1)`,
			sources: []source{issueSource},
		},
		{
			table: "issue_facts", project: "ALPHA",
			insert:  `insert into issue_facts (project_key, issue_key) values ('ALPHA', $1)`,
			sources: []source{issueSource},
		},
		{
			table: "issue_filings", project: "ALPHA",
			insert: `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
				values ('ALPHA', $1, now(), 'implementer', 'in_tree_at_design')`,
			sources: []source{issueSource},
		},
		{
			table: "message_send_request_keys", project: "SEEDA",
			insert:  `insert into message_send_request_keys (message_id, send_request_key) values ($1, 'required-parent-key')`,
			sources: []source{messageSource},
		},
		{
			table: "reference_excerpt_freshness", project: "SEEDA",
			insert:  `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1)`,
			sources: []source{documentSource},
		},
		{
			table: "reference_excerpt_owed", project: "SEEDA",
			insert:  `insert into reference_excerpt_owed (artifact_id, version) values ($1, 1)`,
			sources: []source{documentSource},
		},
		{
			table: "user_agent_thread_dismissed", project: "SEEDA",
			insert:  `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('carol', $1, now())`,
			sources: []source{messageSource},
		},
	} {
		t.Run(test.table, func(t *testing.T) {
			args := make([]any, len(test.sources))
			for index, parent := range test.sources {
				args[index] = parent.present
			}
			contentExec(t, database, test.insert, args...)
			relation := pgx.Identifier{"public", test.table}.Sanitize()
			contentWant(t, database, "select project_key from "+relation, test.project)
			contentRequiredParentVisible(t, database, test.table, "ALPHA,SEEDA", 1)
			for index, parent := range test.sources {
				t.Run(parent.column, func(t *testing.T) {
					args[index] = parent.missing
					contentRequiredParentRefused(t, database, test.insert, args...)
					args[index] = parent.present
					column := pgx.Identifier{parent.column}.Sanitize()
					update := "update " + relation + " set " + column + " = $1"
					contentRequiredParentRefused(t, database, update, parent.missing)
					contentWant(t, database, "select "+column+"::text from "+relation, parent.present)
					contentExec(t, database, update, parent.replacement)
					contentWant(t, database, "select "+column+"::text from "+relation, parent.replacement)
					contentExec(t, database, update, parent.present)
				})
			}
			contentWant(t, database, "select count(*)::text from "+relation, "1")
			contentWant(t, database, "select project_key from "+relation, test.project)
			contentRequiredParentVisible(t, database, test.table, "ALPHA,SEEDA", 1)
		})
	}
}

func TestContentOptionalIssueParentsMayBeAbsent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key)
		values ('ALPHA', 'KEYCASE-1', 'MISSING-ROOT')`)
	contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class, filer_issue, root_key)
		values ('ALPHA', 'KEYCASE-1', now(), 'implementer', 'out_of_tree', 'MISSING-FILER', 'MISSING-ROOT')`)
	for _, table := range []string{"issue_facts", "issue_filings"} {
		relation := pgx.Identifier{"public", table}.Sanitize()
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentExec(t, database, "update "+relation+" set root_key = 'KEYCASE-2'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA,SEEDB}")
		contentExec(t, database, "update "+relation+" set root_key = 'MISSING-OTHER-ROOT'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentExec(t, database, "update "+relation+" set root_key = ''")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentRequiredParentVisible(t, database, table, "ALPHA,SEEDA", 1)
	}
	contentExec(t, database, `update issue_filings set filer_issue = 'KEYCASE-2'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA,SEEDB}")
	contentExec(t, database, `update issue_filings set filer_issue = 'MISSING-OTHER-FILER'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA}")
	contentExec(t, database, `update issue_filings set filer_issue = ''`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA}")
}

func TestRetainedSpecMarksRequireExactIssueHistory(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into search_text_versions
		(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search) values
		('issue', 'RETAINED-1', 'RETAINED-1', 'SEEDA', 100, 7, now(), 'retained issue source', 'row', to_tsvector('simple', 'retained issue source')),
		('issue', 'RETAINED-1', 'RETAINED-1', 'SEEDB', 101, 8, now(), 'later retained source', 'row', to_tsvector('simple', 'later retained source')),
		('issue', 'RETAINED-2', 'RETAINED-2', 'SEEDA', 102, 8, now(), 'other retained source', 'row', to_tsvector('simple', 'other retained source')),
		('comment', 'COMMENT-HISTORY', null, 'SEEDA', 103, 7, now(), 'comment source', 'row', to_tsvector('simple', 'comment source'))`)
	contentWant(t, database, `select count(*)::text from issues where key in ('RETAINED-1', 'RETAINED-2')`, "0")
	const insert = `insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token)
		values ($1, $2, 'row', 'b5000000-0000-4000-8000-000000000001')`
	contentExec(t, database, insert, "RETAINED-1", 7)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDA")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDA", 1)
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDB", 0)
	for _, missing := range []struct {
		id       string
		sequence int
	}{
		{"MISSING-HISTORY", 7},
		{"KEYCASE-2", 7},
		{"RETAINED-1", 9},
		{"RETAINED-2", 7},
		{"COMMENT-HISTORY", 7},
	} {
		t.Run(fmt.Sprintf("%s/%d", missing.id, missing.sequence), func(t *testing.T) {
			contentRequiredParentRefused(t, database, insert, missing.id, missing.sequence)
			contentRequiredParentRefused(t, database, `update search_text_versions_spec set id = $1, event_seq = $2`, missing.id, missing.sequence)
		})
	}
	contentWant(t, database, `select id || ':' || event_seq::text || ':' || project_key from search_text_versions_spec`, "RETAINED-1:7:SEEDA")
	contentExec(t, database, `update search_text_versions_spec set event_seq = 8`)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDB")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDB", 1)
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDA", 0)
	contentExec(t, database, `update search_text_versions_spec set id = 'RETAINED-2'`)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDA")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDA", 1)
}

func contentRequiredParentRefused(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("owner write returned %v, want SQLSTATE %s: %s", err, pgerrcode.ForeignKeyViolation, statement)
	}
}

func contentRequiredParentVisible(t *testing.T, database *Store, table, projects string, want int) {
	t.Helper()
	var count int
	err := contentIssueRequest(context.Background(), database, projects, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count)
	})
	if err != nil || count != want {
		t.Errorf("authorized reader of %s sees %d rows (%v), want %d", table, count, err, want)
	}
}
