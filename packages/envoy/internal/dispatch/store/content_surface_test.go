package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func init() {
	registerRowSecurityKeyCases("content", contentRowSecurityKeyCases)
}

func contentRowSecurityKeyCases(t *testing.T, database *Store) []rowSecurityKeyCase {
	t.Helper()
	cases := []rowSecurityKeyCase{
		contentWriterKeyCase(),
		contentConversationFileKeyCase(),
		contentCopiedSourceKeyCase(),
		contentSearchRecordKeyCase(),
	}
	claimed := map[string]bool{}
	for _, fixture := range cases {
		for _, table := range fixture.Tables {
			claimed[table] = true
		}
	}
	var remaining []string
	for name, entry := range RowSecurityClasses {
		if entry.Surface == "content" && entry.Keyed() && !entry.View && !claimed[name] {
			remaining = append(remaining, name)
		}
	}
	slices.Sort(remaining)
	var seeded map[string]string
	cases = append(cases, rowSecurityKeyCase{
		Name: "catalog-content-families",
		Tables: remaining,
		Seed: func(t *testing.T, database *Store) {
			seedContentCatalog(t, database, remaining)
			seeded = rowSecurityContentRows(t, database, remaining)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update issues set project_key = 'SEEDB' where project_key = 'SEEDA'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			writeOldContentCatalog(t, database, remaining)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			if phase == "seed" || phase == "filled" {
				requireRowSecuritySameContent(t, seeded, rowSecurityContentRows(t, database, remaining))
			}
			var title string
			if err := database.Pool.QueryRow(context.Background(), `select title from issues where key = 'KEYCASE-1'`).Scan(&title); err != nil || title != "catalog source control" {
				t.Fatalf("catalog source title=%q (%v), want catalog source control", title, err)
			}
			if phase == "moved" {
				contentWant(t, database, `select project_key from handoffs where issue_key = 'KEYCASE-1'`, "SEEDB")
			}
			if phase == "old-write" {
				contentWant(t, database, `select phase from handoffs where issue_key = 'KEYCASE-1' order by id limit 1`, "plan")
			}
		},
	})
	return cases
}

func contentWriterKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name: "writing-credential-and-recipient",
		Tables: []string{"agent_sessions", "messages", "session_titles"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			for _, use := range []SessionUse{
				{Session: "writer", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true},
				{Session: "recipient", Person: "dave", Project: "BETA", Projects: []string{"BETA"}, Broker: true},
			} {
				if _, err := RecordSessionUse(context.Background(), database.Pool, use); err != nil {
					t.Fatal(err)
				}
			}
			contentExec(t, database, `insert into messages (id, target, author, body) values
				('10000000-0000-4000-8000-000000000001', 'session:recipient', '{"kind":"session","id":"writer","project":"GAMMA"}', 'credential words'),
				('10000000-0000-4000-8000-000000000002', 'person:dave', '{"kind":"user","id":"carol"}', 'owner words'),
				('10000000-0000-4000-8000-000000000003', 'person:dave', 'null', 'unknown writer words')`)
			contentExec(t, database, `insert into session_titles (session_id, title, titled_at, writer_actor)
				values ('writer', 'credential title', '2026-01-02', '{"kind":"session","id":"writer","project":"GAMMA"}')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update messages set author = '{"kind":"session","id":"writer","project":"BETA"}' where id = '10000000-0000-4000-8000-000000000001'`)
			contentExec(t, database, `update session_titles set writer_actor = '{"kind":"session","id":"writer","project":"BETA"}', title = 'moved title' where session_id = 'writer'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update messages set body = body || ' updated'`)
			contentExec(t, database, `update session_titles set title = 'updated title'`)
			contentExec(t, database, `update agent_sessions set person = person`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "GAMMA"
			if phase == "moved" {
				want = "BETA"
			}
			contentWant(t, database, `select project_key from messages where id = '10000000-0000-4000-8000-000000000001'`, want)
			contentWant(t, database, `select project_key from session_titles where session_id = 'writer'`, want)
			contentWant(t, database, `select project_key from agent_sessions where id = 'writer'`, "ALPHA")
			contentWant(t, database, `select owner || ' ' || parties::text from messages where id = '10000000-0000-4000-8000-000000000002'`, "person:carol {person:carol,person:dave}")
			contentWant(t, database, `select writer_project_known::text from messages where id = '10000000-0000-4000-8000-000000000003'`, "false")
			body := "credential words"
			if phase == "old-write" {
				body += " updated"
			}
			contentWant(t, database, `select body from messages where id = '10000000-0000-4000-8000-000000000001'`, body)
			contentWant(t, database, `select body from messages where id = '10000000-0000-4000-8000-000000000003'`, map[bool]string{false: "unknown writer words", true: "unknown writer words updated"}[phase == "old-write"])
		},
	}
}

func contentConversationFileKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name: "conversation-current-and-historical-text",
		Tables: []string{"artifacts", "artifact_versions", "document_blocks", "document_block_texts", "document_search", "document_indexed_versions"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ('20000000-0000-4000-8000-000000000001', 'conversation', 'note', 'conversation note', 'doc', '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, `insert into artifact_versions (id, artifact_id, number, markdown, authors) values
				('21000000-0000-4000-8000-000000000001', '20000000-0000-4000-8000-000000000001', 1, 'first text', '[{"kind":"user","id":"carol","project":"ALPHA"}]'),
				('21000000-0000-4000-8000-000000000002', '20000000-0000-4000-8000-000000000001', 2, 'current text', '[{"kind":"user","id":"dave","project":"BETA"}]')`)
			contentExec(t, database, `insert into document_blocks (artifact_id, block_id, node_id, position)
				values ('20000000-0000-4000-8000-000000000001', 'key-block', 'agent/conversation/note#key-block', 1)`)
			contentExec(t, database, `insert into document_block_texts (artifact_id, block_id, version, text) values
				('20000000-0000-4000-8000-000000000001', 'key-block', 1, 'first text'),
				('20000000-0000-4000-8000-000000000001', 'key-block', 2, 'current text')`)
			contentExec(t, database, `insert into document_indexed_versions (artifact_id, version) values
				('20000000-0000-4000-8000-000000000001', 1), ('20000000-0000-4000-8000-000000000001', 2) on conflict do nothing`)
			seedContentCatalog(t, database, []string{"document_search"})
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update artifact_versions set authors = '[{"kind":"user","id":"eve","project":"GAMMA"}]' where number = 2`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update artifact_versions set markdown = markdown || ' updated'`)
			contentExec(t, database, `update artifacts set name = 'updated conversation note'`)
			contentExec(t, database, `update document_blocks set position = position + 1`)
			contentExec(t, database, `update document_block_texts set text = text || ' updated'`)
			contentExec(t, database, `update document_indexed_versions set version = version`)
			contentExec(t, database, `update document_search set artifact_id = artifact_id`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			current := "BETA"
			if phase == "moved" {
				current = "GAMMA"
			}
			contentWant(t, database, `select subject_project from artifacts where id = '20000000-0000-4000-8000-000000000001'`, current)
			contentWant(t, database, `select project_key from document_blocks where block_id = 'key-block'`, current)
			contentWant(t, database, `select project_key from artifact_versions where number = 1 and artifact_id = '20000000-0000-4000-8000-000000000001'`, "ALPHA")
			contentWant(t, database, `select project_key from document_block_texts where version = 1 and block_id = 'key-block'`, "ALPHA")
			contentWant(t, database, `select project_key from document_block_texts where version = 2 and block_id = 'key-block'`, "BETA")
			text := "first text"
			if phase == "old-write" {
				text += " updated"
			}
			contentWant(t, database, `select text from document_block_texts where version = 1 and block_id = 'key-block'`, text)
		},
	}
}

func contentCopiedSourceKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name: "copied-words-live-index-and-party-intersection",
		Tables: []string{"comments", "comment_deliveries", "message_deliveries", "events", "delivery_intents", "search_items", "request_keys", "request_key_steps"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into messages (id, target, author, body) values
				('30000000-0000-4000-8000-000000000001', 'person:dave', '{"kind":"user","id":"carol","project":"ALPHA"}', 'copied source'),
				('30000000-0000-4000-8000-000000000002', 'person:dave', '{"kind":"user","id":"carol"}', 'owner source')`)
			contentExec(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote) values
				('30000000-0000-4000-8000-000000000003', 'person:eve', '{"kind":"user","id":"carol","project":"BETA"}', 'copied reply', '30000000-0000-4000-8000-000000000001', 'copied source'),
				('30000000-0000-4000-8000-000000000004', 'person:eve', '{"kind":"user","id":"carol"}', 'owner reply', '30000000-0000-4000-8000-000000000002', 'owner source')`)
			contentExec(t, database, `insert into comments (id, issue_key, author, body) values
				('31000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'comment words')`)
			contentExec(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
				values ('31000000-0000-4000-8000-000000000001', 'person:dave', 1, 'btw', 'sent')`)
			contentExec(t, database, `insert into message_deliveries (message_id, attempt, delivery, state)
				values ('30000000-0000-4000-8000-000000000003', 1, 'btw', 'sent')`)
			contentExec(t, database, `insert into events (type, actor, payload, notify, seq)
				values ('message.created', '{"kind":"user","id":"carol","project":"BETA"}', '{"id":"30000000-0000-4000-8000-000000000003"}', false, 1)`)
			contentExec(t, database, `insert into delivery_intents (post_kind, post_id, target, reason, delivery, state)
				values ('message', '30000000-0000-4000-8000-000000000003', 'person:dave', 'mention', 'btw', 'pending')`)
			contentExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search)
				values ('message', '30000000-0000-4000-8000-000000000003', '2026-01-02', 'message', '30000000-0000-4000-8000-000000000003', 'reply marker', 'copied reply', to_tsvector('simple', 'copied reply'))`)
			contentExec(t, database, `insert into request_keys (login, idempotency_key, request_digest, method, path, recovery, source_relation, source_id)
				values ('carol', 'surface-copy', 'surface-digest', 'POST', '/api/v2/messages', '{"message_id":"30000000-0000-4000-8000-000000000003"}', 'messages', '30000000-0000-4000-8000-000000000003')`)
			contentExec(t, database, `insert into request_key_steps (login, idempotency_key, entry)
				values ('carol', 'surface-copy', '{"key":"KEYCASE-1","step":"copied step"}')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update messages set author = '{"kind":"user","id":"carol","project":"GAMMA"}' where id in ('30000000-0000-4000-8000-000000000001', '30000000-0000-4000-8000-000000000003')`)
			contentExec(t, database, `update comments set issue_key = 'KEYCASE-2' where id = '31000000-0000-4000-8000-000000000001'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update comments set body = body || ' updated'`)
			contentExec(t, database, `update message_deliveries set state = 'failed', error = 'writer error', error_author = '{"kind":"user","id":"eve","project":"GAMMA"}'`)
			contentExec(t, database, `update comment_deliveries set state = 'failed'`)
			contentExec(t, database, `update events set payload = payload || '{"writer_update":true}'`)
			contentExec(t, database, `update delivery_intents set state = 'sent'`)
			contentExec(t, database, `update search_items set name = 'updated reply marker'`)
			contentExec(t, database, `update request_key_steps set moved = '{"updated":true}'`)
			contentExec(t, database, `update request_keys set attempt = attempt + 1`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			contentWant(t, database, `select project_key || ' ' || target_project_keys::text from message_deliveries where message_id = '30000000-0000-4000-8000-000000000003'`, map[bool]string{false: "BETA {ALPHA}", true: "BETA {ALPHA,GAMMA}"}[phase == "old-write"])
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from events where type = 'message.created'`, "BETA {ALPHA}")
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from request_keys where idempotency_key = 'surface-copy'`, "BETA {ALPHA,SEEDA}")
			live := "BETA {ALPHA}"
			if phase == "moved" {
				live = "GAMMA {ALPHA}"
			}
			contentWant(t, database, `select subject_project || ' ' || target_project_keys::text from search_items where name in ('reply marker', 'updated reply marker')`, live)
			contentWant(t, database, `select parties::text || ' ' || target_parties::text from messages where id = '30000000-0000-4000-8000-000000000004'`, "{person:carol,person:eve} {person:carol,person:dave}")
			contentWant(t, database, `select body from messages where id = '30000000-0000-4000-8000-000000000003'`, "copied reply")
			if phase == "old-write" {
				contentWant(t, database, `select body from comments where id = '31000000-0000-4000-8000-000000000001'`, "comment words updated")
			}
		},
	}
}

func contentSearchRecordKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name: "search-filter-maker-and-opened-hit",
		Tables: []string{"search_records", "search_opened_hits"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into search_records
				(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
				values ('40000000-0000-4000-8000-000000000001', '2026-01-02', '/api/v2/search-results', 'user', 'carol', 'surface-client', 'needle words', false, '{"projects":["ALPHA","BETA"],"number_project":"ALPHA","project_count":3}', true, 10, 0, 1, false, 'surface-shape', '{issue}', '{KEYCASE-1}', '[]', 12, 'ok', 'surface-pipeline')`)
			contentExec(t, database, `insert into search_opened_hits (search_id, rank, kind, item_id)
				values ('40000000-0000-4000-8000-000000000001', 1, 'issue', 'KEYCASE-1')`)
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set filters = '{"projects":["GAMMA"],"project_count":1}', caller_id = 'dave'`)
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update search_records set words = 'updated needle words'`)
			contentExec(t, database, `update search_opened_hits set rank = 2`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			want := "{ALPHA,BETA} true person:carol"
			if phase == "moved" {
				want = "{GAMMA} false person:dave"
			}
			for _, table := range []string{"search_records", "search_opened_hits"} {
				contentWant(t, database, `select filter_project_keys::text || ' ' || filter_projects_truncated::text || ' ' || maker_key from `+table, want)
			}
			words := "needle words"
			if phase == "old-write" {
				words = "updated needle words"
			}
			contentWant(t, database, `select words from search_records`, words)
			contentWant(t, database, `select item_id from search_opened_hits`, "KEYCASE-1")
		},
	}
}

func seedContentProjects(t *testing.T, database *Store) {
	t.Helper()
	contentExec(t, database, `insert into projects (key, name) values ('ALPHA', 'alpha control'), ('BETA', 'beta control'), ('GAMMA', 'gamma control'), ('SEEDA', 'seed alpha'), ('SEEDB', 'seed beta')`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, created_by) values
		('KEYCASE-1', 'SEEDA', 1, 'catalog source control', '{"kind":"user","id":"carol"}'),
		('KEYCASE-2', 'SEEDB', 2, 'other source control', '{"kind":"user","id":"dave"}')`)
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
	for _, name := range append(slices.Clone(allocated), "projects", "issues", "artifacts", "artifact_versions", "asks", "comments", "messages", "going_requests", "going_runs", "going_plans", "events") {
		add(name)
	}
	for name, table := range needed {
		entry, found := RowSecurityClasses[name]
		if !found || !entry.Keyed() || entry.Unkeyed {
			continue
		}
		_, stripped := rowSecurityStoredProtection(t, database, name)
		table.columns = slices.DeleteFunc(table.columns, func(column seedColumn) bool {
			return slices.Contains(stripped, column.name)
		})
	}
	order, err := seedOrder(needed)
	if err != nil {
		t.Fatal(err)
	}
	var refusals []error
	for _, table := range order {
		if err := seedContentTable(t, ctx, conn.Conn(), table); err != nil {
			refusals = append(refusals, err)
		}
	}
	for _, name := range allocated {
		var count int
		if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", name}.Sanitize()).Scan(&count); err != nil || count == 0 {
			t.Errorf("content catalog fixture %s rows=%d (%v); seed refusals: %v", name, count, err, refusals)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func seedContentTable(t *testing.T, ctx context.Context, conn *pgx.Conn, table *seedTable) error {
	t.Helper()
	var held int
	if err := conn.QueryRow(ctx, "select count(*) from "+table.name).Scan(&held); err != nil || held > 0 {
		return err
	}
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil, nil}
	}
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
	landed := 0
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for i, values := range rows {
			row := maps.Clone(values)
			if row == nil {
				row = map[string]string{}
			}
			maps.Copy(row, contentSeedOverrides(table.name, i+1))
			statement, args, err := seedInsert(table, row, i+1, parents)
			if err != nil {
				return err
			}
			err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
				_, err := savepoint.Exec(ctx, statement, args...)
				return err
			})
			if err != nil {
				state := ReadSQLState(err)
				if refusal := state.PgError(); landed > 0 && state.Is(pgerrcode.UniqueViolation, pgerrcode.CheckViolation) && refusal.TableName == table.relname && refusal.SchemaName == table.schema {
					continue
				}
				return fmt.Errorf("seed %s row %d: %w", table.name, i+1, err)
			}
			landed++
		}
		return nil
	})
}

func contentSeedOverrides(table string, ordinal int) map[string]string {
	text := func(value string) string { return "'"+strings.ReplaceAll(value, "'", "''")+"'" }
	issue := "(select min(key) from issues)"
	artifact := "(select id from artifacts order by id limit 1)"
	message := "(select id from messages order by id limit 1)"
	overrides := map[string]map[string]string{
		"issues": {"key": text(fmt.Sprintf("KEYCASE-%d", ordinal)), "project_key": "'SEEDA'", "title": "'catalog source control'", "created_by": `'{"kind":"user","id":"carol"}'`},
		"agent_sessions": {"id": text(fmt.Sprintf("catalog-session-%d", ordinal)), "person": "'carol'"},
		"artifacts": {"project_key": "'SEEDA'", "session_id": "null", "issue_key": issue, "created_by": `'{"kind":"user","id":"carol"}'`},
		"artifact_versions": {"artifact_id": artifact, "authors": `'[{"kind":"user","id":"carol"}]'`},
		"asks": {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`},
		"comments": {"issue_key": issue, "artifact_id": "null", "author": `'{"kind":"user","id":"carol"}'`, "reply_to": "null", "answers": "null"},
		"messages": {"issue_key": issue, "target": "null", "author": `'{"kind":"user","id":"carol"}'`},
		"events": {"issue_key": issue, "artifact_id": "null", "project_key": "null", "type": "'issue.updated'", "actor": `'{"kind":"user","id":"carol"}'`},
		"definitions": {"person": "'carol'", "project": "null"},
		"going_requests": {"project": "'SEEDA'", "author": `'{"kind":"user","id":"carol"}'`},
		"going_runs": {"context": `'{"issue":"KEYCASE-1"}'`, "author_login": "'carol'", "continues": "null", "issues": "'{}'"},
		"going_request_posts": {"comment_id": "null", "message_id": message},
		"delivery_intents": {"post_kind": "'message'", "post_id": message},
		"embedding_window_states": {"kind": "'document_block'", "owner_key": artifact+"::text"},
		"embeddings": {"kind": "'issue'", "id": issue},
		"search_items": {"kind": "'issue'", "id": issue},
		"search_term_queue": {"kind": "'message'", "item_id": message, "issue_key": issue, "artifact_id": "null"},
		"search_text_versions_spec": {"id": issue},
		"search_coverage_issues": {"key": issue},
		"embedding_issue_sources": {"key": issue},
		"word_questions": {"source": "'define'", "event_id": "null", "state": "'pending'", "verdict": "null", "text_key": "'define:' || (select id::text from definitions order by id limit 1)", "project": "null"},
		"request_keys": {"recovery": "jsonb_build_object('message_id', "+message+"::text)"},
		"request_key_steps": {"entry": "jsonb_build_object('key', "+issue+")"},
		"user_threads": {"kind": "'comment'", "thread_id": "(select id from comments order by id limit 1)", "project_key": "'SEEDA'"},
	}
	return overrides[table]
}

func writeOldContentCatalog(t *testing.T, database *Store, tables []string) {
	t.Helper()
	for _, table := range tables {
		if RowSecurityClasses[table].PartitionOf != "" {
			continue
		}
		var column string
		if err := database.Pool.QueryRow(context.Background(), `select a.attname::text from pg_attribute a
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and not a.attisdropped and a.attgenerated = ''
			and a.attname not in ('project_key', 'subject_project', 'owner', 'parties') order by a.attnum limit 1`, table).Scan(&column); err != nil {
			t.Fatal(err)
		}
		name := pgx.Identifier{column}.Sanitize()
		statement := "update "+pgx.Identifier{"public", table}.Sanitize()+" set "+name+" = "+name
		switch table {
		case "handoffs":
			statement = "update handoffs set phase = 'plan'"
		case "comment_watermarks", "comment_list_marks":
			statement = "update "+table+" set seq = seq + 1"
		}
		contentExec(t, database, statement)
	}
}
