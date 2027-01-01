//go:build testhooks

package store

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const missingPost = "b9000000-0000-4000-8000-000000000009"

func storedKeys(t *testing.T, database *Store, table, where string) string {
	t.Helper()
	class := RowSecurityClasses[table]
	keys := "coalesce(t." + pgx.Identifier{class.KeyColumn()}.Sanitize() + ", '-')"
	if RowSecurityClasses.HoldsOwner(table) {
		keys += " || ' ' || coalesce(t." + class.OwnerColumn() + ", '-') || ' ' || coalesce(t." + class.PartiesColumn() + "::text, '-')"
	}
	if class.HasTargets() {
		keys += " || ' ' || coalesce(t." + class.TargetColumn() + "::text, '-')"
	}
	var held string
	if err := database.Pool.QueryRow(t.Context(), "select "+keys+" from "+pgx.Identifier{"public", table}.Sanitize()+" t where "+where).Scan(&held); err != nil {
		t.Fatalf("read the keys of %s where %s: %v", table, where, err)
	}
	return held
}

// TestARowWithoutAnOwnerIsClosedWhileItsSourceIsMissing covers the rows that no foreign key and no owner holds: without the
// mark they would have no key, and every full member reads a row without one. Each row is complete, and a fill keeps it
// closed. Those that a post, a version or a document can still bring open again get the keys of that source.
func TestARowWithoutAnOwnerIsClosedWhileItsSourceIsMissing(t *testing.T) {
	t.Parallel()
	const document = "b1000000-0000-4000-8000-000000000001"
	const comment = `insert into comments (id, issue_key, author, body) values ('` + missingPost + `', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Stored later.')`
	const version = `insert into artifact_versions (id, artifact_id, number, markdown) values ('` + missingPost + `', '` + document + `', 9, '')`
	again := func(table string) string { return "update " + table + " set project_key = project_key" }
	for table, row := range map[string]struct {
		insert, closed string
		source         []string
		open           string
	}{
		"artifact_version_forms": {
			insert: `insert into artifact_version_forms (version_id) values ('` + missingPost + `')`, closed: "! - -",
		},
		"kept_delivery_expiries": {
			insert: `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('kept', 'role', 'comment', '` + missingPost + `')`,
			closed: "! - - {!}", source: []string{comment, again("kept_delivery_expiries")}, open: "SEEDA - - {}",
		},
		"kept_delivery_forwards": {
			insert: `insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id) values ('kept', 'role', 'comment', '` + missingPost + `', 'ses_kept')`,
			closed: "! - - {!}", source: []string{comment, again("kept_delivery_forwards")}, open: "SEEDA - - {}",
		},
		"delivery_intents": {
			insert: `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
				values ('comment', '` + missingPost + `', 'role:tester', 1, 'tester', 'mention', 'queue', 'dedupe')`,
			closed: "! - - {!}", source: []string{comment, again("delivery_intents")}, open: "SEEDA - - {}",
		},
		"outbox_role_copy_expiries": {
			insert: `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
				values (900000001, 'role', 1, 1, 'dedupe', now(), now())`,
			closed: "! - - {!}",
		},
		"document_block_texts": {
			insert: `insert into document_block_texts (artifact_id, block_id, version) values ('` + document + `', 'block', 9)`,
			closed: "! - -", source: []string{version, again("document_block_texts")}, open: "SEEDA - -",
		},
		"document_indexed_versions": {
			insert: `insert into document_indexed_versions (artifact_id, version) values ('` + document + `', 9)`,
			closed: "! - -", source: []string{version, again("document_indexed_versions")}, open: "SEEDA - -",
		},
		"word_questions": {
			insert: `insert into word_questions (source, text_key, event_id, written_at, day) values ('event', 'event:900000001', 900000001, now(), current_date)`,
			closed: "- deployment {} {!}",
		},
	} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			facts.LoadHandWrittenRows(t, database.Pool)
			seedContentProjects(t, database)
			contentExec(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ('`+document+`', 'SEEDA', 'a-document', 'A document', 'doc', '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, row.insert)
			if held := storedKeys(t, database, table, "true"); held != row.closed {
				t.Errorf("without its source a row of %s holds %q, want %q", table, held, row.closed)
			}
			requireRowSecurityExpectedKeys(t, database, []string{table})
			if row.open == "" {
				return
			}
			for _, statement := range row.source {
				contentExec(t, database, statement)
			}
			if held := storedKeys(t, database, table, "true"); held != row.open {
				t.Errorf("beside its source a row of %s holds %q, want %q", table, held, row.open)
			}
			requireRowSecurityExpectedKeys(t, database, []string{table})
		})
	}
}

// TestACopyNeverKeepsTheMarkOfAMissingSource: a Going request copies the projects of its posts. While a post is missing the
// request is closed. A copied mark would close it for good, since the request keeps each project that it ever copied. The
// next write of the link to the post finds the post, and passes its project on.
func TestACopyNeverKeepsTheMarkOfAMissingSource(t *testing.T) {
	t.Parallel()
	const request = "e7400000-0000-4000-8000-0000000000f1"
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, created_at, ends_at)
		values ('`+request+`', '{"kind":"user","id":"carol"}', 'SEEDA', 'words', now(), now())`)
	contentExec(t, database, `insert into going_request_posts (request_id, comment_id) values ('`+request+`', '`+missingPost+`')`)
	contentWant(t, database, `select coalesce(target_project_keys::text, 'none yet') || ' ' || copied_project_keys::text from going_requests`, "none yet {NULL}")
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values ('`+missingPost+`', 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'Stored later.')`)
	contentExec(t, database, `update going_request_posts set project_key = project_key`)
	contentWant(t, database, `select target_project_keys::text || ' ' || copied_project_keys::text from going_requests`, "{SEEDB} {SEEDB}")
	requireRowSecurityExpectedKeys(t, database, []string{"going_requests", "going_request_posts"})
}

// TestAMarkThatTheServerWroteIntoACopyStays: a Going run can continue one that has no keys yet, and the server can write
// the mark into the run's copy, because nothing can work the hidden source out again. Each later trigger works the copy
// out again, and the mark has to outlast that, also once the older run has its keys.
func TestAMarkThatTheServerWroteIntoACopyStays(t *testing.T) {
	t.Parallel()
	const older, run = "e7400000-0000-4000-8000-0000000000a1", "e7400000-0000-4000-8000-0000000000a2"
	const insert = `insert into going_runs (id, author_login, words, context, conversation_id, level, mode, state, shape, continues, copied_project_keys)
		values ($1, 'carol', 'What is next?', '{"project":"SEEDA"}'::jsonb, $1, 'standard', 'ask', 'queued', 1, $2, $3)`
	database := openTestStore(t)
	seedContentProjects(t, database)
	facts.Exec(t, database.Pool, insert, older, nil, nil)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
			update going_runs set project_key = null, owner = null, parties = null, target_project_keys = null, copied_project_keys = null`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	facts.Exec(t, database.Pool, insert, run, older, []string{NobodyTarget})
	for _, step := range []struct{ when, statement string }{
		{"at its insert", ""},
		{"after a save of the run", `update going_runs set context = context || '{"later":true}' where continues is not null`},
		{"after a second one", `update going_runs set project_key = project_key where continues is not null`},
		{"once the older run has keys", `update going_runs set project_key = project_key where continues is null`},
		{"after a save beside those keys", `update going_runs set project_key = project_key where continues is not null`},
	} {
		if step.statement != "" {
			contentExec(t, database, step.statement)
		}
		contentWant(t, database, `select ('!' = any(copied_project_keys))::text from going_runs where continues is not null`, "true")
		if t.Failed() {
			t.Fatalf("the mark is gone %s", step.when)
		}
	}
	contentWant(t, database, `select target_project_keys::text from going_runs where continues is not null`, "{!,SEEDA}")
}

// TestANoticeOfUndeliveredEventsNamesEveryProject: the outbox lists events by their ids alone, so its message and the event
// that records one of them are for a reader who sees every project. The receipt of a failed delivery has the same writer,
// and it belongs to its message or comment. A row from before the triggers gets the same keys at its next change.
func TestANoticeOfUndeliveredEventsNamesEveryProject(t *testing.T) {
	t.Parallel()
	const outbox, triggers = `{"kind":"system","id":"dispatch-outbox"}`, 20261229080211
	for _, stored := range []string{"before the triggers", "beside the triggers"} {
		t.Run(stored, func(t *testing.T) {
			t.Parallel()
			older := stored == "before the triggers"
			var database *Store
			if older {
				database = openMigratedTestStore(t, migrationBefore(t, triggers))
			} else {
				database = openTestStore(t)
				facts.LoadHandWrittenRows(t, database.Pool)
			}
			seedContentProjects(t, database)
			contentExec(t, database, `insert into messages (id, issue_key, author, body) values ('b3000000-0000-4000-8000-000000000001', 'KEYCASE-1', $1, 'Dispatch did not deliver 1 event.')`, outbox)
			contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('KEYCASE-1', 1, 'role.undelivered', '{"kind":"system","id":"dispatch"}', '{"event_id": 900000001}', false)`)
			for index, issue := range []string{"KEYCASE-1", "KEYCASE-2"} {
				post := fmt.Sprintf("b3000000-0000-4000-8000-00000000000%d", index+2)
				contentExec(t, database, `insert into messages (id, issue_key, author, body, target) values ($1, $2, '{"kind":"user","id":"carol"}', 'To a role.', 'role:tester')`, post, issue)
				contentExec(t, database, `insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"carol"}', 'To a role.')`, post, issue)
				contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify) values
					($1, 2, 'message.delivery', $2, jsonb_build_object('message_id', $3::text, 'attempt', 1, 'state', 'failed'), false),
					($1, 3, 'comment.delivery', $2, jsonb_build_object('comment_id', $3::text, 'target', 'role:tester', 'attempt', 1, 'state', 'failed'), false)`, issue, outbox, post)
			}
			if older {
				if err := database.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
				for _, table := range []string{"messages", "comments", "events"} {
					contentExec(t, database, "update "+table+" set project_key = project_key")
				}
			}
			for _, row := range []struct{ table, where, want string }{
				{"messages", "t.author ->> 'id' = 'dispatch-outbox'", "SEEDA - - {*}"},
				{"events", "t.type = 'role.undelivered'", "SEEDA - - {*}"},
				{"events", "t.type = 'message.delivery' and t.issue_key = 'KEYCASE-1'", "SEEDA - - {}"},
				{"events", "t.type = 'comment.delivery' and t.issue_key = 'KEYCASE-1'", "SEEDA - - {}"},
				{"events", "t.type = 'message.delivery' and t.issue_key = 'KEYCASE-2'", "SEEDB - - {}"},
				{"events", "t.type = 'comment.delivery' and t.issue_key = 'KEYCASE-2'", "SEEDB - - {}"},
			} {
				if held := storedKeys(t, database, row.table, row.where); held != row.want {
					t.Errorf("the row of %s where %s holds %q, want %q", row.table, row.where, held, row.want)
				}
			}
			requireRowSecurityExpectedKeys(t, database, []string{"messages", "events"})
		})
	}
}
