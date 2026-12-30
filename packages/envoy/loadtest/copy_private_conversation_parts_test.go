package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheScrubSelectsEachPartOfAConversationThatProductionHides holds seven direct messages to
// sessions, each under its own last digit, and the file of each of the first five sessions.
// Production hides #1 for its session's private project, #2 for a private project its session
// reached, #3 for an owner of its session who is on a private project, and #6 because no party of it
// is recorded. It shows #4, whose session only the listener's roster names, #5, whose session acted
// in a public project alone, and #7, which only a person is party to.
func TestTheScrubSelectsEachPartOfAConversationThatProductionHides(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`)
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('keeper@example.com', 'full'), ('member@example.com', 'full'), ('reader@example.com', 'full')`)
	exec(`insert into project_access (project_key, principal_kind, principal, added_by) values ('SHUT', 'person', 'member@example.com', '{"kind":"user","id":"keeper@example.com"}')`)
	exec(`insert into session_projects_filled default values on conflict do nothing`)
	exec(`insert into session_projects (session_id, project_key) values ('ses-pair-1', 'SHUT'), ('ses-reached-2', 'OPEN'), ('ses-owner-3', 'OPEN'), ('ses-open-5', 'OPEN')`)
	exec(`insert into session_reached_projects (session_id, project_key) values ('ses-reached-2', 'SHUT')`)
	exec(`insert into session_owners (session_id, login) values
		('ses-pair-1', 'alice@example.com'), ('ses-reached-2', 'alice@example.com'), ('ses-owner-3', 'member@example.com'), ('ses-rostered-4', 'alice@example.com'), ('ses-open-5', 'alice@example.com')`)
	exec(`insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[{"session_id":"ses-rostered-4","projects":["OPEN"]}]', now(), now() + interval '1 hour')`)

	const author = `'{"kind":"user","id":"alice@example.com"}'::jsonb`
	for _, m := range []struct{ digit, session, parties string }{
		{"1", "ses-pair-1", "person:alice@example.com session:ses-pair-1"},
		{"2", "ses-reached-2", "person:alice@example.com session:ses-reached-2"},
		{"3", "ses-owner-3", "person:alice@example.com session:ses-owner-3"},
		{"4", "ses-rostered-4", "person:alice@example.com session:ses-rostered-4"},
		{"5", "ses-open-5", "person:alice@example.com session:ses-open-5"},
		{"6", "ses-open-5", ""},
		{"7", "ses-open-5", "person:alice@example.com"},
	} {
		id := "30000000-0000-4000-8000-00000000000" + m.digit
		exec(`insert into messages (id, author, body, target) values ($1, `+author+`, 'The message.', 'session:' || $2::text)`, id, m.session)
		if m.parties != "" {
			exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ('message', $1, 'message', 'project', 'live', now(), `+author+`, 0, string_to_array($2, ' '))`, id, m.parties)
		}
		exec(`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at) values ($1::uuid, 'b-1', 'message/' || $1::text || '#b-1', 0, 'paragraph', repeat('c', 64), 'The message.', now(), now())`, id)
		exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, requested_by) values ($1, 1, 'steer', $2, 'failed', 'The error.', `+author+`)`, id, m.session)
		exec(`insert into post_body_history (message_id, body, edited_by) values ($1, 'The message before.', `+author+`)`, id)
		exec(`insert into events (seq, type, actor, payload, notify) values
			(1, 'message.created', `+author+`, jsonb_build_object('id', $1::text, 'body', 'The message.', 'target', 'session:' || $2::text), false),
			(1, 'message.delivery', `+author+`, jsonb_build_object('message_id', $1::text, 'title', 'The title.', 'session_id', $2::text), false)`, id, m.session)
		exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values ('message', $1, 'project', 'OPEN', 'The message.')`, id)
		exec(`insert into embeddings (kind, id, text_snapshot, content_hash) values ('message_block', 'message/' || $1::text || '#b-1', 'The message.', 'c') on conflict do nothing`, id)
	}
	for _, f := range []struct{ digit, session string }{{"1", "ses-pair-1"}, {"2", "ses-reached-2"}, {"3", "ses-owner-3"}, {"4", "ses-rostered-4"}, {"5", "ses-open-5"}} {
		file, version := "50000000-0000-4000-8000-00000000000"+f.digit, "51000000-0000-4000-8000-00000000000"+f.digit
		comment, ask := "10000000-0000-4000-8000-00000000000"+f.digit, "20000000-0000-4000-8000-00000000000"+f.digit
		exec(`insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, $2, 'file-' || $3::text, 'The file.txt', 'file', `+author+`)`, file, f.session, f.digit)
		exec(`insert into artifact_versions (id, artifact_id, number, content, mime, size, sha256, summary) values ($1, $2, 1, 'The file.', 'text/plain', 9, repeat('d', 64), 'The summary.')`, version, file)
		exec(`insert into artifact_version_forms (version_id, task_run_starts) values ($1, '{"b-1":1}')`, version)
		exec(`insert into comments (id, artifact_id, author, body) values ($1, $2, `+author+`, 'The comment.')`, comment, file)
		exec(`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at) values ($1::uuid, 'b-1', 'comment/' || $1::text || '#b-1', 0, 'paragraph', repeat('a', 64), 'The comment.', now(), 1, now())`, comment)
		exec(`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b-1', 1, 'The comment.')`, comment)
		exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, requested_by) values ($1, 'session:' || $2::text, 1, 'steer', $2, 'failed', 'The error.', `+author+`)`, comment, f.session)
		exec(`insert into post_body_history (comment_id, body, edited_by) values ($1, 'The comment before.', `+author+`)`, comment)
		exec(`insert into asks (id, artifact_id, author, question) values ($1, $2, `+author+`, 'Is the ask right?')`, ask, file)
		exec(`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, made_by, changed_revision, changed_at) values ($1::uuid, 'b-1', 'ask/' || $1::text || '#b-1', 0, 'paragraph', repeat('b', 64), 'Is the ask right?', now(), `+author+`, 1, now())`, ask)
		exec(`insert into ask_block_texts (ask_id, block_id, revision, text) values ($1, 'b-1', 1, 'Is the ask right?')`, ask)
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			select n.kind, n.id, n.kind, 'project', 'live', now(), `+author+`, 0, array['session:' || $4::text]
			from (values ('comment', $1::text), ('ask', $2::text), ('artifact', (select ref_key from artifacts where id = $3::uuid))) as n(kind, id)`, comment, ask, file, f.session)
		exec(`insert into events (seq, type, actor, payload, notify, artifact_id) values (1, 'artifact.created', `+author+`, '{"name":"The file.txt"}', false, $1)`, file)
		exec(`insert into events (seq, type, actor, payload, notify) values (1, 'user_agent_state.updated', `+author+`, jsonb_build_object('login', 'alice@example.com', 'session_id', $1::text), false)`, f.session)
		exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values ('comment', $1, 'project', 'OPEN', 'The comment.'), ('ask', $2, 'project', 'OPEN', 'Is the ask right?')`, comment, ask)
		exec(`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'comment/' || $1::text || '#b-1', 'The comment.', 'a'), ('ask_part', 'ask/' || $2::text || '#b-1', 'Is the ask right?', 'b') on conflict do nothing`, comment, ask)
		exec(`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version)
			select gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice@example.com', 'web', 'the words', false, '{}', true, 20, 0, false, 'keyword', array[hit.kind], array[hit.id], '[]', 100, 'ok', 200, '1'
			from (values ('comment', $1::text), ('ask', $2::text)) as hit(kind, id)`, comment, ask)
	}
	exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('comment', '10000000-0000-4000-8000-000000000008', 'comment', 'project', 'live', now(), ` + author + `, 0)`)

	labels := func(kind string, digits ...string) []string {
		for i, digit := range digits {
			digits[i] = strings.TrimSpace(kind + " " + digit)
		}
		return digits
	}
	reader, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: "reader@example.com", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		table, clause string
		seen          []string
	}{
		{"messages", access.MessageClause("t", "$1"), labels("", "4", "5", "7")},
		{"artifacts", access.DocumentClause("t", "$1"), labels("", "4", "5")},
		{"comments", access.ItemOwnerClause("t.issue_key", "t.artifact_id", "$1"), labels("", "4", "5")},
		{"asks", access.ItemOwnerClause("t.issue_key", "t.artifact_id", "$1"), labels("", "4", "5")},
	} {
		if got := readCopyTexts(t, ctx, database, "select right(t.id::text, 1) from "+quoteIdent(c.table)+" t where "+c.clause, access.VisibilityArgument(reader)); !slices.Equal(got, c.seen) {
			t.Fatalf("production shows a member outside the conversations %s %q, want %q", c.table, got, c.seen)
		}
	}

	hiddenMessages, shownMessages := labels("", "1", "2", "3", "6"), labels("", "4", "5", "7")
	hiddenFiles, shownFiles := labels("", "1", "2", "3"), labels("", "4", "5")
	for _, c := range []struct {
		table, key     string
		private, shown []string
	}{
		{"messages", "right(t.id::text, 1)", hiddenMessages, shownMessages},
		{"message_blocks", "right(t.message_id::text, 1)", hiddenMessages, shownMessages},
		{"message_deliveries", "right(t.message_id::text, 1)", hiddenMessages, shownMessages},
		{"artifacts", "right(t.id::text, 1)", hiddenFiles, shownFiles},
		{"artifact_versions", "right(t.artifact_id::text, 1)", hiddenFiles, shownFiles},
		{"artifact_version_forms", "right(t.version_id::text, 1)", hiddenFiles, shownFiles},
		{"comments", "right(t.id::text, 1)", hiddenFiles, shownFiles},
		{"comment_blocks", "right(t.comment_id::text, 1)", hiddenFiles, shownFiles},
		{"comment_block_texts", "right(t.comment_id::text, 1)", hiddenFiles, shownFiles},
		{"comment_deliveries", "right(t.comment_id::text, 1)", hiddenFiles, shownFiles},
		{"asks", "right(t.id::text, 1)", hiddenFiles, shownFiles},
		{"ask_blocks", "right(t.ask_id::text, 1)", hiddenFiles, shownFiles},
		{"ask_block_texts", "right(t.ask_id::text, 1)", hiddenFiles, shownFiles},
		{"post_body_history", "case when t.comment_id is null then 'message' else 'comment' end || ' ' || right(coalesce(t.comment_id, t.message_id)::text, 1)",
			slices.Concat(labels("comment", "1", "2", "3"), labels("message", "1", "2", "3", "6")),
			slices.Concat(labels("comment", "4", "5"), labels("message", "4", "5", "7"))},
		{"graph_nodes", "t.kind || ' ' || right(t.id, 1)",
			slices.Concat(labels("artifact", "1", "2", "3"), labels("ask", "1", "2", "3"), labels("comment", "1", "2", "3"), labels("message", "1", "2", "3")),
			slices.Concat(labels("artifact", "4", "5"), labels("ask", "4", "5"), labels("comment", "4", "5", "8"), labels("message", "4", "5", "7"))},
		{"events", "t.type || ' ' || right(coalesce(t.artifact_id::text, t.payload->>'message_id', t.payload->>'id', t.payload->>'session_id'), 1)",
			slices.Concat(labels("artifact.created", "1", "2", "3"), labels("message.created", "1", "2", "3", "6"), labels("message.delivery", "1", "2", "3", "6"), labels("user_agent_state.updated", "1", "2", "3")),
			slices.Concat(labels("artifact.created", "4", "5"), labels("message.created", "4", "5", "7"), labels("message.delivery", "4", "5", "7"), labels("user_agent_state.updated", "4", "5"))},
		{"refs", "t.from_kind || ' ' || right(t.from_id, 1)",
			slices.Concat(labels("ask", "1", "2", "3"), labels("comment", "1", "2", "3"), labels("message", "1", "2", "3", "6")),
			slices.Concat(labels("ask", "4", "5"), labels("comment", "4", "5"), labels("message", "4", "5", "7"))},
		{"embeddings", "t.kind || ' ' || right(split_part(t.id, '#', 1), 1)",
			slices.Concat(labels("ask_part", "1", "2", "3"), labels("comment_block", "1", "2", "3"), labels("message_block", "1", "2", "3", "6")),
			slices.Concat(labels("ask_part", "4", "5"), labels("comment_block", "4", "5"), labels("message_block", "4", "5", "7"))},
		{"search_records", "t.result_kinds[1] || ' ' || right(t.result_ids[1], 1)",
			slices.Concat(labels("ask", "1", "2", "3"), labels("comment", "1", "2", "3")), slices.Concat(labels("ask", "4", "5"), labels("comment", "4", "5"))},
	} {
		where, err := scrubWhereClause(copyRules[c.table])
		if err != nil {
			t.Fatalf("%s: %v", c.table, err)
		}
		of := "select " + c.key + " from " + quoteIdent(c.table) + " t where "
		if c.table == "graph_nodes" {
			of += "t.kind in ('artifact', 'ask', 'comment', 'message') and "
		}
		if got := readCopyTexts(t, ctx, database, of+where, []string{"SHUT"}); !slices.Equal(got, c.private) {
			t.Errorf("the scrub of %s selects %q, want %q", c.table, got, c.private)
		}
		if got := readCopyTexts(t, ctx, database, of+"not coalesce("+where+", false)", []string{"SHUT"}); !slices.Equal(got, c.shown) {
			t.Errorf("the scrub of %s leaves %q, want %q", c.table, got, c.shown)
		}
		if got := readCopyTexts(t, ctx, database, of+where, []string{}); len(got) != 0 {
			t.Errorf("the scrub of %s selects %q where no project is private", c.table, got)
		}
	}
}

// TestTheScrubKeepsOnlyTheNamedPathsOfAMessagesEvent holds that the target and the author's id,
// which the ID stage renames, are the only texts of a message's event that the text stage leaves,
// and that no other event type names a path inside a field.
func TestTheScrubKeepsOnlyTheNamedPathsOfAMessagesEvent(t *testing.T) {
	t.Parallel()
	for _, eventType := range slices.Sorted(maps.Keys(copyEventPaths)) {
		for _, name := range slices.Sorted(maps.Keys(copyEventPaths[eventType])) {
			if strings.Contains(name, ".") && (eventType != "message.created" || name != "author.id") {
				t.Errorf("%s keeps the path %s inside a field", eventType, name)
			}
		}
	}
	const target, login = "session:ses-tidewrack", "wrenfold@example.com"
	raw := fmt.Sprintf(`{
		"body": "wrenfold wrote it", "target": %[1]q,
		"author": {"kind": "user", "id": %[2]q, "name": "Wren wrenfold", "team": {"id": "wrenfold"}},
		"reply_block": {"target": %[1]q, "author": {"kind": "user", "id": %[2]q}}
	}`, target, login)
	scrubbed, err := replacePrivateJSON([]byte(raw), 3, nil, copyKept{paths: copyEventPaths["message.created"]})
	if err != nil {
		t.Fatal(err)
	}
	type person struct {
		Kind, ID, Name string
		Team           struct{ ID string }
	}
	var got struct {
		Body, Target string
		Author       person
		ReplyBlock   struct {
			Target string
			Author person
		} `json:"reply_block"`
	}
	if err := json.Unmarshal(scrubbed, &got); err != nil {
		t.Fatal(err)
	}
	if got.Target != target || got.Author.ID != login {
		t.Errorf("the event's target and author became %q and %q, want %q and %q", got.Target, got.Author.ID, target, login)
	}
	for name, text := range map[string]string{
		"body": got.Body, "author.kind": got.Author.Kind, "author.name": got.Author.Name, "author.team.id": got.Author.Team.ID,
		"reply_block.target": got.ReplyBlock.Target, "reply_block.author.id": got.ReplyBlock.Author.ID,
	} {
		if text == "" || text == "user" || strings.Contains(text, "wrenfold") || strings.Contains(text, "tidewrack") {
			t.Errorf("%s became %q, want made-up text", name, text)
		}
	}
}

// TestTheScrubRenamesTheNamedPathsOfAMessagesEvent holds that the ID stage reads the words of a
// message's event at the named paths alone and gives them the names every other column gets.
func TestTheScrubRenamesTheNamedPathsOfAMessagesEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`); err != nil {
		t.Fatalf("write the projects: %v", err)
	}
	for _, project := range []string{"SHUT", "OPEN"} {
		if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify) values ($1, 1, 'message.created', '{"kind":"user","id":"wrenfold@example.com"}',
			'{"body":"brindlemoor","target":"session:ses-tidewrack","author":{"kind":"user","id":"wrenfold@example.com","name":"wrenfold"}}', false)`, project); err != nil {
			t.Fatalf("write the event of %s: %v", project, err)
		}
	}
	if got, want := readCopyTexts(t, ctx, database, "select distinct "+copyEventIDText("t")+" from events t"), []string{`["wrenfold@example.com"] ["session:ses-tidewrack"]`}; !slices.Equal(got, want) {
		t.Errorf("the ID stage reads %q in the events, want %q", got, want)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids := &copyPrivateIDs{words: map[string]string{"wrenfold": "fernhollow", "tidewrack": "millstone", "brindlemoor": "ashcombe"}}
	if err := ids.rewriteEventReferences(ctx, tx, []string{"SHUT"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := readCopyTexts(t, ctx, database, `select concat_ws(' ', project_key, payload->>'target', payload#>>'{author,kind}', payload#>>'{author,id}', payload#>>'{author,name}', payload->>'body') from events`)
	want := []string{
		"OPEN session:ses-tidewrack user wrenfold@example.com wrenfold brindlemoor",
		"SHUT session:ses-millstone user fernhollow@example.com wrenfold brindlemoor",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the events became %q, want %q", got, want)
	}
}

// TestTheScrubLeavesAConversationThatOnlyTheRosterShows scrubs a message to a session that no
// project names but the listener's roster lists in a public project alone, beside a private project.
// Production shows that conversation, and the copy empties the roster, so each stage of the scrub
// must judge the conversation while the roster stands.
func TestTheScrubLeavesAConversationThatOnlyTheRosterShows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const id, author = "30000000-0000-4000-8000-000000000004", `'{"kind":"user","id":"quillon@example.com"}'::jsonb`
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[{"session_id":"ses-larchwood","projects":["OPEN"]}]', now(), now() + interval '1 hour')`,
		`insert into messages (id, author, body, target) values ('` + id + `', ` + author + `, 'Look at the gorsebeck.', 'session:ses-larchwood')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, requested_by) values ('` + id + `', 1, 'steer', 'ses-larchwood', 'failed', 'The hollinfirth.', ` + author + `)`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ('message', '` + id + `', 'message', 'project', 'live', now(), ` + author + `, 0, '{person:quillon@example.com,session:ses-larchwood}')`,
		`insert into events (seq, type, actor, payload, notify) values (1, 'message.created', ` + author + `, jsonb_build_object('id', '` + id + `', 'body', 'Look at the gorsebeck.', 'target', 'session:ses-larchwood', 'author', ` + author + `), false)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	const rows = `
		select 'messages ' || to_jsonb(t)::text from messages t
		union all select 'message_deliveries ' || to_jsonb(t)::text from message_deliveries t
		union all select 'graph_nodes ' || to_jsonb(t)::text from graph_nodes t where t.kind = 'message'
		union all select 'events ' || to_jsonb(t)::text from events t`
	before := readCopyTexts(t, ctx, database, rows)
	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if after := readCopyTexts(t, ctx, database, rows); !slices.Equal(after, before) {
		t.Errorf("the conversation became %q, want %q", after, before)
	}
	if left := readCopyTexts(t, ctx, database, `select 'route_roster' from route_roster union all select 'route_roster_session_projects' from route_roster_session_projects`); len(left) != 0 {
		t.Errorf("the copy keeps rows of %q", left)
	}
}
