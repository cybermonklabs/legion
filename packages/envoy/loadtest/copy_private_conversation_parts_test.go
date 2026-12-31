package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheScrubSelectsEachPartOfAConversationThatProductionHides holds eight direct messages to
// sessions, each under its own last digit, and the file of each of the first five sessions.
// Production hides #1 for its session's private project, #2 for a private project its session
// reached, #3 for an owner of its session who is on a private project, #6 because no party of it is
// recorded, and #8, whose session the listener's roster lists with no project. It shows #4, whose session only the listener's roster names, #5, whose session acted
// in a public project alone, and #7, which only a person is party to. Session #9 has a title and no
// record of a project.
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
		('ses-pair-1', 'alice@example.com'), ('ses-reached-2', 'alice@example.com'), ('ses-owner-3', 'member@example.com'), ('ses-rostered-4', 'alice@example.com'), ('ses-open-5', 'alice@example.com'), ('ses-listed-8', 'alice@example.com')`)
	exec(`insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[{"session_id":"ses-rostered-4","projects":["OPEN"]},{"session_id":"ses-listed-8","projects":[]}]', now(), now() + interval '1 hour')`)

	const author = `'{"kind":"user","id":"alice@example.com"}'::jsonb`
	for _, m := range []struct{ digit, session, parties string }{
		{"1", "ses-pair-1", "person:alice@example.com session:ses-pair-1"},
		{"2", "ses-reached-2", "person:alice@example.com session:ses-reached-2"},
		{"3", "ses-owner-3", "person:alice@example.com session:ses-owner-3"},
		{"4", "ses-rostered-4", "person:alice@example.com session:ses-rostered-4"},
		{"5", "ses-open-5", "person:alice@example.com session:ses-open-5"},
		{"6", "ses-open-5", ""},
		{"7", "ses-open-5", "person:alice@example.com"},
		{"8", "ses-listed-8", "person:alice@example.com session:ses-listed-8"},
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
	exec(`insert into session_titles (session_id, title, titled_at) select session, 'The title.', now() from unnest(array['ses-pair-1', 'ses-reached-2', 'ses-owner-3', 'ses-rostered-4', 'ses-open-5', 'ses-listed-8', 'ses-unplaced-9']) session
		on conflict (session_id) do update set title = excluded.title`)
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

	if got, seen := readCopyTexts(t, ctx, database, "select right(t.session_id, 1) from session_titles t where "+access.SessionClause("t.session_id", "$1"), access.VisibilityArgument(reader)), labels("", "2", "3", "4", "5", "8"); !slices.Equal(got, seen) {
		t.Fatalf("production shows a member outside the conversations the sessions %q, want %q", got, seen)
	}

	hiddenMessages, shownMessages := labels("", "1", "2", "3", "6", "8"), labels("", "4", "5", "7")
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
			slices.Concat(labels("comment", "1", "2", "3"), labels("message", "1", "2", "3", "6", "8")),
			slices.Concat(labels("comment", "4", "5"), labels("message", "4", "5", "7"))},
		{"graph_nodes", "t.kind || ' ' || right(t.id, 1)",
			slices.Concat(labels("artifact", "1", "2", "3"), labels("ask", "1", "2", "3"), labels("comment", "1", "2", "3"), labels("message", "1", "2", "3", "8")),
			slices.Concat(labels("artifact", "4", "5"), labels("ask", "4", "5"), labels("comment", "4", "5", "8"), labels("message", "4", "5", "7"))},
		{"events", "t.type || ' ' || right(coalesce(t.artifact_id::text, t.payload->>'message_id', t.payload->>'id', t.payload->>'session_id'), 1)",
			slices.Concat(labels("artifact.created", "1", "2", "3"), labels("message.created", "1", "2", "3", "6", "8"), labels("message.delivery", "1", "2", "3", "6", "8"), labels("user_agent_state.updated", "1", "2", "3")),
			slices.Concat(labels("artifact.created", "4", "5"), labels("message.created", "4", "5", "7"), labels("message.delivery", "4", "5", "7"), labels("user_agent_state.updated", "4", "5"))},
		{"refs", "t.from_kind || ' ' || right(t.from_id, 1)",
			slices.Concat(labels("ask", "1", "2", "3"), labels("comment", "1", "2", "3"), labels("message", "1", "2", "3", "6", "8")),
			slices.Concat(labels("ask", "4", "5"), labels("comment", "4", "5"), labels("message", "4", "5", "7"))},
		{"embeddings", "t.kind || ' ' || right(split_part(t.id, '#', 1), 1)",
			slices.Concat(labels("ask_part", "1", "2", "3"), labels("comment_block", "1", "2", "3"), labels("message_block", "1", "2", "3", "6", "8")),
			slices.Concat(labels("ask_part", "4", "5"), labels("comment_block", "4", "5"), labels("message_block", "4", "5", "7"))},
		{"session_titles", "right(t.session_id, 1)", labels("", "1", "2", "3", "8", "9"), labels("", "4", "5")},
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

var copyConversationPaths = map[string][]string{
	"message.accepted":         {"session_id", "target"},
	"message.answered":         {"author.id", "target"},
	"message.created":          {"author.id", "target"},
	"message.deleted":          {"author.id", "deleted_by.id", "target"},
	"message.delivery":         {"session_id", "target"},
	"message.edited":           {"author.id", "target"},
	"message.withdrawn":        {"session_id", "target"},
	"user_agent_state.updated": {"login", "session_id"},
}

const copyConversationPayload = `{
	"body": "wrenfold wrote it", "target": "session:ses-tidewrack", "session_id": "ses-tidewrack", "login": "wrenfold@example.com", "title": "tidewrack",
	"author": {"kind": "user", "id": "wrenfold@example.com", "name": "Wren wrenfold", "team": {"id": "wrenfold"}},
	"deleted_by": {"kind": "user", "id": "wrenfold@example.com", "owner": "wrenfold"},
	"reply_block": {"target": "session:ses-tidewrack", "session_id": "ses-tidewrack", "author": {"kind": "user", "id": "wrenfold@example.com"}}
}`

func copyPayloadTexts(t *testing.T, payload []byte) map[string]string {
	t.Helper()
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch v := v.(type) {
		case string:
			texts[strings.TrimPrefix(path, ".")] = v
		case map[string]any:
			for name, child := range v {
				walk(child, path+"."+name)
			}
		}
	}
	walk(value, "")
	return texts
}

// TestTheScrubKeepsOnlyTheNamedPathsOfAMessagesEvent holds that an event that names a conversation
// leaves the text stage with the texts at its named paths, which the ID stage renames, and with the
// server's own word for an actor's kind, which the events rule keeps, and with no other text, and
// that no other event type names a path inside a field but the kind of an issue's external link.
func TestTheScrubKeepsOnlyTheNamedPathsOfAMessagesEvent(t *testing.T) {
	t.Parallel()
	for eventType, paths := range copyEventPaths {
		for name := range paths {
			if strings.Contains(name, ".") && !slices.Contains(copyConversationPaths[eventType], name) && (name != "external_links.kind" || !slices.Contains(copyIssueStateTypes, eventType)) {
				t.Errorf("%s keeps the path %s inside a field", eventType, name)
			}
		}
	}
	written := copyPayloadTexts(t, []byte(copyConversationPayload))
	for eventType, named := range copyConversationPaths {
		scrubbed, err := replacePrivateJSON([]byte(copyConversationPayload), 3, nil, copyKept{fields: copyRules["events"].KeptJSONFields, seed: 3, paths: copyEventPaths[eventType]})
		if err != nil {
			t.Fatal(err)
		}
		texts := copyPayloadTexts(t, scrubbed)
		if len(texts) != len(written) {
			t.Errorf("%s holds %d texts, want %d", eventType, len(texts), len(written))
		}
		for path, text := range texts {
			if kept := slices.Contains(named, path) || strings.HasSuffix(path, "kind"); kept && text != written[path] {
				t.Errorf("%s of %s became %q, want %q", path, eventType, text, written[path])
			} else if !kept && (text == "" || strings.Contains(text, "wrenfold") || strings.Contains(text, "tidewrack")) {
				t.Errorf("%s of %s became %q, want made-up text", path, eventType, text)
			}
		}
	}
}

// TestTheScrubRenamesTheNamedPathsOfAMessagesEvent holds that the ID stage reads the words of an
// event that names a conversation at the named paths alone and gives them the names every other
// column gets, and that it leaves the same event of a public project, whose session production shows.
func TestTheScrubRenamesTheNamedPathsOfAMessagesEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into session_projects (session_id, project_key) values ('ses-tidewrack', 'OPEN')`,
		`insert into session_owners (session_id, login) values ('ses-tidewrack', 'wrenfold@example.com')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	written, eventTypes := copyPayloadTexts(t, []byte(copyConversationPayload)), slices.Sorted(maps.Keys(copyConversationPaths))
	for i, eventType := range eventTypes {
		if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify)
			select project, $1, $2, '{"kind":"user","id":"wrenfold@example.com"}', $3::jsonb, false from unnest(array['OPEN', 'SHUT']) project`, i+1, eventType, copyConversationPayload); err != nil {
			t.Fatalf("write the events of %s: %v", eventType, err)
		}
		var words []string
		for _, path := range copyConversationPaths[eventType] {
			words = append(words, fmt.Sprintf("[%q]", written[path]))
		}
		if got, want := readCopyTexts(t, ctx, database, "select distinct "+copyEventIDText("t")+" from events t where t.type = $1", eventType), []string{strings.Join(words, " ")}; !slices.Equal(got, want) {
			t.Errorf("the ID stage reads %q in %s, want %q", got, eventType, want)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids := &copyPrivateIDs{words: map[string]string{"wrenfold": "fernhollow", "tidewrack": "millstone"}}
	if err := ids.rewriteEventReferences(ctx, tx, []string{"SHUT"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	renamed := strings.NewReplacer("wrenfold", "fernhollow", "tidewrack", "millstone")
	for _, project := range []string{"OPEN", "SHUT"} {
		for _, eventType := range eventTypes {
			payload := readCopyTexts(t, ctx, database, "select payload::text from events where project_key = $1 and type = $2", project, eventType)[0]
			for path, text := range copyPayloadTexts(t, []byte(payload)) {
				want := written[path]
				if project == "SHUT" && slices.Contains(copyConversationPaths[eventType], path) {
					want = renamed.Replace(want)
				}
				if text != want {
					t.Errorf("%s of %s in %s became %q, want %q", path, eventType, project, text, want)
				}
			}
		}
	}
}

// TestTheScrubRenamesACallersWordInAnEventAsInItsRow holds that the kind of an issue's external link
// and a step's type of work, which a caller words freely, leave the text stage as they were, and
// that the ID stage reads each from its event and gives it the name it gives the word in its row.
func TestTheScrubRenamesACallersWordInAnEventAsInItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('SHUT', 'Shut', 'keeper@example.com', 'private')`); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	const (
		issue = `{"title": "Brindlemoor", "external_links": [{"url": "https://example.com/1", "kind": "Brindlemoor merger memo"}, {"url": "https://example.com/2", "kind": "github_issue"}, {"url": "https://example.com/3"}]}`
		links = `payload->'external_links'->0->>'kind' || '; ' || (payload->'external_links'->1->>'kind') || '; ' || (payload->'external_links'->2 ? 'kind')`
	)
	type event struct{ name, payload, read, text, before, after string }
	events := []event{{"step.recorded", `{"rating_reason": "Brindlemoor", "type": "brindlemoor", "changed": ["type"]}`, `payload->>'type'`, `["brindlemoor"]`, "brindlemoor", "fernhollow"}}
	for _, eventType := range copyIssueStateTypes {
		events = append(events, event{eventType, issue, links, `["Brindlemoor merger memo", "github_issue"]`, "Brindlemoor merger memo; github_issue; false", "Fernhollow orchard tide; github_issue; false"})
	}
	ids := &copyPrivateIDs{words: map[string]string{"Brindlemoor": "Fernhollow", "brindlemoor": "fernhollow", "merger": "orchard", "memo": "tide"}}
	for _, row := range []struct {
		column        copyRepoColumn
		before, after string
	}{
		{copyRepoColumn{table: "issue_external_links", name: "kind", typ: "text"}, "Brindlemoor merger memo", "Fernhollow orchard tide"},
		{copyRepoColumn{table: "issue_external_links", name: "kind", typ: "text"}, "github_issue", "github_issue"},
		{copyRepoColumn{table: "workflow_nodes", name: "attributes", typ: "jsonb"}, `{"type":"brindlemoor"}`, `{"type":"fernhollow"}`},
	} {
		if got, _, err := ids.value(row.column, row.before); err != nil || got != row.after {
			t.Fatalf("the ID stage gives %s of %s the value %v, %v, want %s", row.column.name, row.column.table, got, err, row.after)
		}
	}
	for i, e := range events {
		scrubbed, err := replacePrivateJSON([]byte(e.payload), 3, copyIssueReferences, copyKept{fields: copyRules["events"].KeptJSONFields, seed: 3, paths: copyEventPaths[e.name]})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(scrubbed), `:"Brindlemoor"`) {
			t.Errorf("the text stage leaves prose in %s: %s", e.name, scrubbed)
		}
		if _, err := database.Pool.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify) values ('SHUT', $1, $2, '{"kind":"user","id":"alice@example.com"}', $3::jsonb, false)`, i+1, e.name, string(scrubbed)); err != nil {
			t.Fatalf("write the event %s: %v", e.name, err)
		}
		if got := readCopyTexts(t, ctx, database, "select "+e.read+" from events t where t.type = $1", e.name); !slices.Equal(got, []string{e.before}) {
			t.Errorf("the text stage leaves %q in %s, want %q", got, e.name, e.before)
		}
		if got := readCopyTexts(t, ctx, database, "select "+copyEventIDText("t")+" from events t where t.type = $1", e.name); len(got) != 1 || !strings.Contains(got[0], e.text) {
			t.Errorf("the ID stage reads %q in %s, want %s", got, e.name, e.text)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ids.rewriteEventReferences(ctx, tx, []string{"SHUT"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if got := readCopyTexts(t, ctx, database, "select "+e.read+" from events t where t.type = $1", e.name); !slices.Equal(got, []string{e.after}) {
			t.Errorf("the ID stage leaves %q in %s, want %q", got, e.name, e.after)
		}
	}
}

// TestTheScrubGivesTheKindOfAnExternalLinkOneName scrubs an issue of a private project whose links'
// kinds are a caller's words and the server's: no caller's word stays, and each event of the issue
// names the kinds that its rows hold.
func TestTheScrubGivesTheKindOfAnExternalLinkOneName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) select project || '-1', project, 1, 'The title', 'todo', '{"kind":"user","id":"alice@example.com"}', project from unnest(array['OPEN', 'SHUT']) project`,
		`insert into issue_external_links (issue_key, url, kind) values
			('OPEN-1', 'https://example.com/1', 'github_issue'), ('SHUT-1', 'https://example.com/2', 'github_issue'), ('SHUT-1', 'https://example.com/3', 'Brindlemoor merger memo')`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			select i.key, t.ordinality, t.type, i.created_by, jsonb_build_object('key', i.key, 'title', i.title, 'external_links', (select jsonb_agg(jsonb_build_object('url', l.url, 'kind', l.kind) order by l.url) from issue_external_links l where l.issue_key = i.key)), false
			from issues i, unnest(array['issue.created', 'issue.updated', 'issue.closed']) with ordinality t(type, ordinality)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	const kinds = `select l.issue_key || ' ' || l.kind from issue_external_links l where l.issue_key %s 'OPEN-1'`
	const named = `select distinct e.issue_key || ' ' || (link->>'kind') from events e, jsonb_array_elements(e.payload->'external_links') link where e.issue_key %s 'OPEN-1' and e.type = $1`
	public := readCopyTexts(t, ctx, database, fmt.Sprintf(kinds, "="))
	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	private := readCopyTexts(t, ctx, database, fmt.Sprintf(kinds, "<>"))
	if len(private) != 2 {
		t.Fatalf("the copy holds the links %q of the private issue, want two", private)
	}
	if got := readCopyTexts(t, ctx, database, fmt.Sprintf(kinds, "=")); !slices.Equal(got, public) {
		t.Errorf("the public issue's links became %q, want %q", got, public)
	}
	for _, eventType := range copyIssueStateTypes {
		if got := readCopyTexts(t, ctx, database, fmt.Sprintf(named, "<>"), eventType); !slices.Equal(got, private) {
			t.Errorf("%s names the links %q, and the rows hold %q", eventType, got, private)
		}
		if got := readCopyTexts(t, ctx, database, fmt.Sprintf(named, "="), eventType); !slices.Equal(got, public) {
			t.Errorf("the public issue's %s names the links %q, want %q", eventType, got, public)
		}
	}
	for line := range strings.SplitSeq(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.Contains(strings.ToLower(line), "brindlemoor") {
			t.Errorf("the copy still holds a caller's word: %s", line)
		}
	}
}

func seedCopyBroadcasts(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const author = `'{"kind":"user","id":"alice@example.com"}'::jsonb`
	exec(`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'alice@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`)
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('keeper@example.com', 'full'), ('reader@example.com', 'full')`)
	exec(`insert into session_projects_filled default values on conflict do nothing`)
	exec(`insert into session_projects (session_id, project_key) values ('ses-quarrystone', 'SHUT'), ('ses-openfield', 'OPEN')`)
	exec(`insert into session_owners (session_id, login) values ('ses-quarrystone', 'alice@example.com'), ('ses-openfield', 'alice@example.com')`)
	message := func(id, session, body, fault string, broadcast, parent any) {
		t.Helper()
		exec(`insert into messages (id, author, body, target, broadcast_id, in_reply_to) values ($1, `+author+`, $2, 'session:' || $3::text, $4, $5)`, id, body, session, broadcast, parent)
		exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, requested_by) values ($1, 1, 'steer', $2, 'failed', $3, `+author+`)`, id, session, fault)
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ('message', $1, 'message', 'project', 'live', now(), `+author+`, 0, array['person:alice@example.com', 'session:' || $2::text])`, id, session)
		exec(`insert into events (seq, type, actor, payload, notify) values (1, 'message.created', `+author+`, jsonb_build_object('id', $1::text, 'body', $2::text, 'target', 'session:' || $3::text, 'author', `+author+`), false)`, id, body, session)
	}
	for _, b := range []struct {
		digit, word     string
		hidden, visible bool
	}{{"1", "brackenmoor", true, false}, {"2", "yewbarrow", true, true}, {"3", "thornwater", true, true}, {"4", "larkrigg", false, true}, {"5", "hazelgill", false, false}} {
		id, body := "60000000-0000-4000-8000-00000000000"+b.digit, "The "+b.word+" notice."
		exec(`insert into broadcasts (id, author, body, delivery) values ($1, `+author+`, $2, 'steer')`, id, body)
		if b.hidden {
			message("61000000-0000-4000-8000-00000000000"+b.digit, "ses-quarrystone", body, "The "+b.word+"fault.", id, nil)
		}
		if b.visible {
			message("62000000-0000-4000-8000-00000000000"+b.digit, "ses-openfield", body, "The hollinfirth.", id, nil)
		}
	}
	message("63000000-0000-4000-8000-000000000002", "ses-openfield", "The coldwell answer.", "The hollinfirth.", nil, "62000000-0000-4000-8000-000000000002")
	exec(`update messages set body = '', deleted_at = now(), deleted_by = author where id = '62000000-0000-4000-8000-000000000003'`)
	exec(`update events set payload = payload || '{"body":""}' where payload->>'id' = '62000000-0000-4000-8000-000000000003'`)
}

// copyBroadcastClause is true of a broadcast that a reader may see whole: one that the reader sent, or
// that a reader of everything asks for, with no copy to a session closed to the reader. The scrub's rule
// is held against it, since package access has no clause for a broadcast.
func copyBroadcastClause(alias, viewerParam string) string {
	return fmt.Sprintf(`((%[2]s or (%[1]s.author->>'kind' = 'user' and %[1]s.author->>'id' = %[3]s))
		and not exists (select 1 from messages copied where copied.broadcast_id = %[1]s.id and not %[4]s))`,
		alias, access.ViewerFlag(viewerParam, "open"), access.ViewerPerson(viewerParam),
		access.SessionClause("substr(copied.target, 9)", viewerParam))
}

// TestTheScrubSelectsABroadcastWithNoVisibleCopyThatStands holds five broadcasts: #1 went to a
// hidden session alone, #2 to a hidden and a visible one, #3 to both with its visible copy deleted,
// #4 to a visible one alone and #5 to none. A visible message answers the visible copy of #2, which
// the ownership check must pass; it refuses the copy once a visible message answers the deleted copy
// of #3.
func TestTheScrubSelectsABroadcastWithNoVisibleCopyThatStands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyBroadcasts(t, ctx, database)
	reader, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: "reader@example.com", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		table, clause        string
		seen, private, shown []string
	}{
		{"messages", access.MessageClause("t", "$1"), []string{"62 2", "62 3", "62 4", "63 2"}, []string{"61 1", "61 2", "61 3"}, []string{"62 2", "62 3", "62 4", "63 2"}},
		{"broadcasts", copyBroadcastClause("t", "$1"), []string{"60 4", "60 5"}, []string{"60 1", "60 3"}, []string{"60 2", "60 4", "60 5"}},
	} {
		of := "select left(t.id::text, 2) || ' ' || right(t.id::text, 1) from " + quoteIdent(c.table) + " t where "
		if got := readCopyTexts(t, ctx, database, of+c.clause, access.VisibilityArgument(reader)); !slices.Equal(got, c.seen) {
			t.Fatalf("production shows a member outside the conversations %s %q, want %q", c.table, got, c.seen)
		}
		where, err := scrubWhereClause(copyRules[c.table])
		if err != nil {
			t.Errorf("the scrub selects no row of %s: %v", c.table, err)
			continue
		}
		if got := readCopyTexts(t, ctx, database, of+where, []string{"SHUT"}); !slices.Equal(got, c.private) {
			t.Errorf("the scrub of %s selects %q, want %q", c.table, got, c.private)
		}
		if got := readCopyTexts(t, ctx, database, of+"not coalesce("+where+", false)", []string{"SHUT"}); !slices.Equal(got, c.shown) {
			t.Errorf("the scrub of %s leaves %q, want %q", c.table, got, c.shown)
		}
	}
	schema, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.validateOwnership(ctx, database.Pool, []string{"SHUT"}); err != nil {
		t.Errorf("the copy refuses an answer to a visible copy of a broadcast: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into messages (id, author, body, target, in_reply_to) values ('63000000-0000-4000-8000-000000000003', '{"kind":"user","id":"alice@example.com"}', 'The late answer.', 'session:ses-openfield', '62000000-0000-4000-8000-000000000003')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ('message', '63000000-0000-4000-8000-000000000003', 'message', 'project', 'live', now(), '{"kind":"user","id":"alice@example.com"}', 0, '{person:alice@example.com,session:ses-openfield}')`); err != nil {
		t.Fatal(err)
	}
	if err := schema.validateOwnership(ctx, database.Pool, []string{"SHUT"}); err == nil || !strings.Contains(err.Error(), "messages(in_reply_to) -> messages(id): 1 candidate-public rows reference candidate-private parents") {
		t.Errorf("the ownership check of an answer to a deleted copy of a private broadcast says %v, want its refusal", err)
	}
}

// TestTheScrubReplacesABroadcastWithNoVisibleCopyThatStands scrubs the broadcasts of the test
// above: of the hidden session, and of a broadcast that no visible copy shows, no word stays, and
// each visible copy, its broadcast and the answer to it stay as they were.
func TestTheScrubReplacesABroadcastWithNoVisibleCopyThatStands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyBroadcasts(t, ctx, database)
	shown := `
		select 'broadcasts ' || ` + rowBesideKeys("broadcasts") + `::text from broadcasts t where right(t.id::text, 1) in ('2', '4', '5')
		union all select 'messages ' || ` + rowBesideKeys("messages") + `::text from messages t where t.id::text ~ '^6[23].*[24]$'
		union all select 'message_deliveries ' || ` + rowBesideKeys("message_deliveries") + `::text from message_deliveries t where t.message_id::text ~ '^6[23].*[24]$'
		union all select 'graph_nodes ' || to_jsonb(t)::text from graph_nodes t where t.id ~ '^6[23].*[24]$'
		union all select 'events ' || ` + rowBesideKeys("events") + `::text from events t where t.payload->>'id' ~ '^6[23].*[24]$'`
	before := readCopyTexts(t, ctx, database, shown)
	if len(before) != 15 {
		t.Fatalf("the fixture shows %d rows, want 15", len(before))
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	table := ""
	for line := range strings.SplitSeq(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.HasPrefix(line, "COPY ") {
			table = line
		}
		for _, word := range []string{"quarrystone", "brackenmoor", "thornwater", "yewbarrowfault"} {
			if strings.Contains(line, word) {
				t.Errorf("%s still holds %q of a hidden conversation: %s", table, word, line)
			}
		}
	}
	if after := readCopyTexts(t, ctx, database, shown); !slices.Equal(after, before) {
		t.Errorf("the rows that production shows became %q, want %q", after, before)
	}
}

func seedCopyRoster(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const author = `'{"kind":"user","id":"quillon@example.com"}'::jsonb`
	exec(`insert into projects (key, name, default_assignee, visibility) values ('OPEN', 'Open', 'quillon@example.com', 'public'), ('SHUT', 'Shut', 'keeper@example.com', 'private')`)
	exec(`insert into people (email, member_kind) values ('quillon@example.com', 'full'), ('keeper@example.com', 'full')`)
	exec(`insert into session_projects_filled default values on conflict do nothing`)
	exec(`insert into session_owners (session_id, login) values ('ses-rooksmere', 'quillon@example.com')`)
	exec(`insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[{"session_id":"ses-larchwood","projects":["OPEN"]},{"session_id":"ses-rooksmere","projects":[]}]', now() - interval '1 hour', now() + interval '1 hour')`)
	for _, m := range []struct{ id, session, word string }{{"30000000-0000-4000-8000-000000000004", "ses-larchwood", "gorsebeck"}, {"30000000-0000-4000-8000-000000000008", "ses-rooksmere", "whinfell"}} {
		exec(`insert into messages (id, author, body, target) values ($1, `+author+`, 'Look at the ' || $2::text || '.', 'session:' || $3::text)`, m.id, m.word, m.session)
		exec(`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at) values ($1::uuid, 'b-1', 'message/' || $1::text || '#b-1', 0, 'paragraph', repeat('c', 64), 'Look at the ' || $2::text || '.', now(), now())`, m.id, m.word)
		exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, requested_by) values ($1, 1, 'steer', $3, 'failed', 'No ' || $2::text || '.', `+author+`)`, m.id, m.word, m.session)
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties) values ('message', $1, 'message', 'project', 'live', now(), `+author+`, 0, array['person:quillon@example.com', 'session:' || $2::text])`, m.id, m.session)
		exec(`insert into events (seq, type, actor, payload, notify) values (1, 'message.created', `+author+`, jsonb_build_object('id', $1::text, 'body', 'Look at the ' || $2::text || '.', 'target', 'session:' || $3::text, 'author', `+author+`), false)`, m.id, m.word, m.session)
		exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding) values ('message_block', 'message/' || $1::text || '#b-1', 'Look at the ' || $2::text || '.', repeat('e', 64), repeat('e', 64), array_fill(0.5, array[1536])::vector)
			on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, embedded_hash = excluded.embedded_hash, embedding = excluded.embedding`, m.id, m.word)
	}
}

var copyRosterRows = `
	select 'messages ' || ` + rowBesideKeys("messages") + `::text from messages t where t.id::text ~ $1
	union all select 'message_blocks ' || ` + rowBesideKeys("message_blocks") + `::text from message_blocks t where t.message_id::text ~ $1
	union all select 'message_deliveries ' || ` + rowBesideKeys("message_deliveries") + `::text from message_deliveries t where t.message_id::text ~ $1
	union all select 'graph_nodes ' || to_jsonb(t)::text from graph_nodes t where t.kind = 'message' and t.id ~ $1
	union all select 'events ' || ` + rowBesideKeys("events") + `::text from events t where t.payload->>'id' ~ $1
	union all select 'embeddings ' || ` + rowBesideKeys("embeddings") + `::text from embeddings t where split_part(t.id, '#', 1) ~ $1`

func newCopyRosterCheckpoint(t *testing.T, ctx context.Context, database *store.Store, snapshot time.Time) *copyScrubCheckpoint {
	t.Helper()
	checkpoint := &copyScrubCheckpoint{progress: copyProgress{pool: database.Pool, copyID: "copy-roster"}, record: &copyRecord{Schema: copySchema, Source: copySource{SnapshotTime: snapshot}}}
	if err := checkpoint.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	return checkpoint
}

// TestTheScrubReadsTheRosterAsOfTheSnapshot scrubs, after the listener's roster has expired, a
// message to a session the roster lists in a public project, which nothing else shows, and one to a
// session it lists with no project, whose owner alone would show it. Where the roster was live at
// the source's snapshot, production showed the first and hid the second; where it had expired by
// then, the reverse. The copy empties the roster, so each stage of the scrub must judge the
// conversations while it stands.
func TestTheScrubReadsTheRosterAsOfTheSnapshot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                          string
		snapshot                      time.Duration
		shown, hidden, word, madeUpOf string
	}{
		{"live at the snapshot", -10 * time.Minute, "4", "8", "whinfell", "the session listed with no project"},
		{"expired at the snapshot", -time.Minute, "8", "4", "gorsebeck", "the session that only the roster shows"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			seedCopyRoster(t, ctx, database)
			now := time.Now()
			if _, err := database.Pool.Exec(ctx, `update route_roster set expires_at = $1`, now.Add(-5*time.Minute)); err != nil {
				t.Fatal(err)
			}
			shown, hidden := readCopyTexts(t, ctx, database, copyRosterRows, c.shown+"$"), readCopyTexts(t, ctx, database, copyRosterRows, c.hidden+"$")
			if len(shown) != 6 || len(hidden) != 6 {
				t.Fatalf("the fixture holds %d and %d rows, want 6 of each conversation", len(shown), len(hidden))
			}
			if _, _, err := scrubPrivateData(ctx, database, nil, 11, newCopyRosterCheckpoint(t, ctx, database, now.Add(c.snapshot))); err != nil {
				t.Fatalf("scrubPrivateData: %v", err)
			}
			if after := readCopyTexts(t, ctx, database, copyRosterRows, c.shown+"$"); !slices.Equal(after, shown) {
				t.Errorf("the conversation that production showed became %q, want %q", after, shown)
			}
			if after := readCopyTexts(t, ctx, database, copyRosterRows, c.hidden+"$"); len(after) != len(hidden) {
				t.Errorf("the copy holds %d rows of the conversation that production hid, want %d", len(after), len(hidden))
			}
			for line := range strings.SplitSeq(dumpDataAsCopy(t, ctx, database), "\n") {
				if strings.Contains(line, c.word) {
					t.Errorf("the copy still holds a word of a message to %s: %s", c.madeUpOf, line)
				}
			}
			if left := readCopyTexts(t, ctx, database, `select 'route_roster' from route_roster union all select 'route_roster_session_projects' from route_roster_session_projects`); len(left) != 0 {
				t.Errorf("the copy keeps rows of %q", left)
			}
		})
	}
}

// TestTheScrubDoesNotJudgeAgainAfterItEmptiesTheRoster stops a copy between the scrub's last stage
// and the mark that the scrub is complete, and starts it again: the roster that showed a
// conversation is gone by then, and the conversation's embedding must stay as it was.
func TestTheScrubDoesNotJudgeAgainAfterItEmptiesTheRoster(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyRoster(t, ctx, database)
	checkpoint := newCopyRosterCheckpoint(t, ctx, database, time.Now())
	shown := readCopyTexts(t, ctx, database, copyRosterRows, "4$")
	for _, run := range []string{"the first run", "the run after a stop"} {
		if _, _, err := scrubPrivateData(ctx, database, nil, 11, checkpoint); err != nil {
			t.Fatalf("%s: scrubPrivateData: %v", run, err)
		}
		if after := readCopyTexts(t, ctx, database, copyRosterRows, "4$"); !slices.Equal(after, shown) {
			t.Fatalf("%s leaves the conversation that the roster showed as %.2000q, want %.2000q", run, after, shown)
		}
	}
}
