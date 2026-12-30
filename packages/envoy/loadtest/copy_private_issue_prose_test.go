package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type copyPosts struct {
	issue, project, digit, word string
}

func seedCopyPosts(t *testing.T, ctx context.Context, database *store.Store, posts ...copyPosts) {
	t.Helper()
	for i, p := range posts {
		for _, stmt := range []string{
			`insert into projects (key, name, default_assignee, visibility) values ($2, $2, 'alice', case when $2 = 'PRPRIV' then 'private' else 'public' end) on conflict do nothing`,
			`insert into issues (key, project_key, number, title, status, created_by, rank) values ($1, $2, split_part($1, '-', 2)::int, 'Kept title', 'todo', '{"kind":"user","id":"alice"}', $1)`,
			`insert into comments (id, issue_key, author, body) values
				(('10000000-0000-4000-8000-00000000000' || $3)::uuid, $1, '{"kind":"user","id":"alice"}', 'The ' || $4 || 'comment.'),
				(('11000000-0000-4000-8000-00000000000' || $3)::uuid, $1, '{"kind":"user","id":"alice"}', 'The ' || $4 || 'answer.')`,
			`insert into asks (id, issue_key, author, question) values (('20000000-0000-4000-8000-00000000000' || $3)::uuid, $1, '{"kind":"user","id":"alice"}', 'Is the ' || $4 || 'ask right?')`,
			`insert into messages (id, issue_key, author, body, target) values (('30000000-0000-4000-8000-00000000000' || $3)::uuid, $1, '{"kind":"user","id":"alice"}', 'The ' || $4 || 'message.', 'session:ses-copy')`,
			`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
				select id, 'b-1', 'comment/' || id || '#b-1', 0, 'paragraph', repeat('a', 64), 'The ' || $4 || 'commentexcerpt.', now(), 1, now() from comments where id::text = '10000000-0000-4000-8000-00000000000' || $3`,
			`insert into comment_block_texts (comment_id, block_id, revision, text) values (('10000000-0000-4000-8000-00000000000' || $3)::uuid, 'b-1', 1, 'The ' || $4 || 'commenttext.')`,
			`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select comment_id, block_id, node_id, 'issue', $1 from comment_blocks where comment_id::text = '10000000-0000-4000-8000-00000000000' || $3`,
			`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, made_by, changed_revision, changed_at)
				select id, 'b-1', 'ask/' || id || '#b-1', 0, 'paragraph', repeat('b', 64), 'The ' || $4 || 'askexcerpt.', now(), author, 1, now() from asks where id::text = '20000000-0000-4000-8000-00000000000' || $3`,
			`insert into ask_block_texts (ask_id, block_id, revision, text) values (('20000000-0000-4000-8000-00000000000' || $3)::uuid, 'b-1', 1, 'The ' || $4 || 'asktext.')`,
			`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				select id, 'b-1', 'message/' || id || '#b-1', 0, 'paragraph', repeat('c', 64), 'The ' || $4 || 'messageexcerpt.', now(), now() from messages where id::text = '30000000-0000-4000-8000-00000000000' || $3`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, resolve_error, reply_id, requested_by) values
				(('10000000-0000-4000-8000-00000000000' || $3)::uuid, 'session:ses-copy', 1, 'steer', 'ses-copy', 'failed', 'The ' || $4 || 'commenterror.', 'The ' || $4 || 'resolveerror.', ('11000000-0000-4000-8000-00000000000' || $3)::uuid, '{"kind":"user","id":"alice"}')`,
			`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, requested_by) values
				(('30000000-0000-4000-8000-00000000000' || $3)::uuid, 1, 'steer', 'ses-copy', 'failed', 'The ' || $4 || 'messageerror.', '{"kind":"user","id":"alice"}')`,
			`insert into post_body_history (comment_id, body, edited_by) values (('10000000-0000-4000-8000-00000000000' || $3)::uuid, 'The ' || $4 || 'commentbefore.', '{"kind":"user","id":"alice"}')`,
			`insert into post_body_history (message_id, body, edited_by) values (('30000000-0000-4000-8000-00000000000' || $3)::uuid, 'The ' || $4 || 'messagebefore.', '{"kind":"user","id":"alice"}')`,
			`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values
				('comment', '10000000-0000-4000-8000-00000000000' || $3, 'project', $2, 'The ' || $4 || 'commentmention.'),
				('ask', '20000000-0000-4000-8000-00000000000' || $3, 'project', $2, 'The ' || $4 || 'askmention.'),
				('message', '30000000-0000-4000-8000-00000000000' || $3, 'project', $2, 'The ' || $4 || 'messagemention.')`,
			`insert into embeddings (kind, id, text_snapshot, content_hash, project_key) values
				('comment_block', 'comment/10000000-0000-4000-8000-00000000000' || $3 || '#b-1', 'The ' || $4 || 'commentwindow.', 'a', $2),
				('ask_part', 'ask/20000000-0000-4000-8000-00000000000' || $3 || '#b-1', 'The ' || $4 || 'askwindow.', 'b', $2),
				('message_block', 'message/30000000-0000-4000-8000-00000000000' || $3 || '#b-1', 'The ' || $4 || 'messagewindow.', 'c', $2)
				on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, project_key = excluded.project_key`,
		} {
			if _, err := database.Pool.Exec(ctx, "with fixture as (select $1::text, $2::text, $3::text, $4::text) "+stmt, p.issue, p.project, p.digit, p.word); err != nil {
				t.Fatalf("write the posts of issue #%d, %s: %s: %v", i, p.issue, stmt, err)
			}
		}
	}
}

func hideCopyNode(t *testing.T, ctx context.Context, database *store.Store, kind, id string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $1, 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`, kind, id); err != nil {
		t.Fatalf("make %s %s author-only: %v", kind, id, err)
	}
}

func readCopyTexts(t *testing.T, ctx context.Context, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	slices.Sort(texts)
	return texts
}

// TestTheScrubSelectsEachPartOfAnAuthorOnlyIssuesPosts holds five issues with the same posts and
// document: #1 is author-only in a public project, #2 its public twin, #3 of a private project, #4
// public with each post and the document author-only, and #5 public with each block author-only.
func TestTheScrubSelectsEachPartOfAnAuthorOnlyIssuesPosts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyPosts(t, ctx, database,
		copyPosts{"PRPUB-1", "PRPUB", "1", "one"}, copyPosts{"PRPUB-2", "PRPUB", "2", "two"}, copyPosts{"PRPRIV-3", "PRPRIV", "3", "three"},
		copyPosts{"PRPUB-4", "PRPUB", "4", "four"}, copyPosts{"PRPUB-5", "PRPUB", "5", "five"})
	if _, err := database.Pool.Exec(ctx, `
		with documents as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select ('50000000-0000-4000-8000-00000000000' || right(i.key, 1))::uuid, i.key, i.project_key, 'plan-' || right(i.key, 1), 'plan.md', 'doc', i.created_by from issues i
			returning id, project_key, slug, issue_key
		), mentions as (
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text)
			select 'artifact', d.issue_key || '/' || d.slug, 'project', d.project_key, 'The mention.' from documents d
		)
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
		select 'document_block', d.id || '#b-1', 'The window.', 'd', d.project_key from documents d`); err != nil {
		t.Fatalf("write the issues' documents: %v", err)
	}
	hideCopyNode(t, ctx, database, "issue", "PRPUB-1")
	hideCopyNode(t, ctx, database, "artifact", "PRPUB-4/plan-4")
	hideCopyNode(t, ctx, database, "block", "50000000-0000-4000-8000-000000000005#b-1")
	hideCopyNode(t, ctx, database, "comment", "10000000-0000-4000-8000-000000000004")
	hideCopyNode(t, ctx, database, "ask", "20000000-0000-4000-8000-000000000004")
	hideCopyNode(t, ctx, database, "message", "30000000-0000-4000-8000-000000000004")
	hideCopyNode(t, ctx, database, "comment_block", "comment/10000000-0000-4000-8000-000000000005#b-1")
	hideCopyNode(t, ctx, database, "ask_block", "ask/20000000-0000-4000-8000-000000000005#b-1")
	hideCopyNode(t, ctx, database, "message_block", "message/30000000-0000-4000-8000-000000000005#b-1")

	for _, c := range []struct {
		table, key       string
		private, visible []string
	}{
		{"comments", "t.id::text",
			[]string{"10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000003", "10000000-0000-4000-8000-000000000004", "11000000-0000-4000-8000-000000000001", "11000000-0000-4000-8000-000000000003"},
			[]string{"10000000-0000-4000-8000-000000000002", "10000000-0000-4000-8000-000000000005", "11000000-0000-4000-8000-000000000002", "11000000-0000-4000-8000-000000000004", "11000000-0000-4000-8000-000000000005"}},
		{"asks", "t.id::text",
			[]string{"20000000-0000-4000-8000-000000000001", "20000000-0000-4000-8000-000000000003", "20000000-0000-4000-8000-000000000004"},
			[]string{"20000000-0000-4000-8000-000000000002", "20000000-0000-4000-8000-000000000005"}},
		{"messages", "t.id::text",
			[]string{"30000000-0000-4000-8000-000000000001", "30000000-0000-4000-8000-000000000003", "30000000-0000-4000-8000-000000000004"},
			[]string{"30000000-0000-4000-8000-000000000002", "30000000-0000-4000-8000-000000000005"}},
		{"comment_blocks", "t.node_id",
			[]string{"comment/10000000-0000-4000-8000-000000000001#b-1", "comment/10000000-0000-4000-8000-000000000003#b-1", "comment/10000000-0000-4000-8000-000000000004#b-1", "comment/10000000-0000-4000-8000-000000000005#b-1"},
			[]string{"comment/10000000-0000-4000-8000-000000000002#b-1"}},
		{"comment_block_texts", "t.comment_id || ' ' || t.block_id || ' ' || t.revision",
			[]string{"10000000-0000-4000-8000-000000000001 b-1 1", "10000000-0000-4000-8000-000000000003 b-1 1", "10000000-0000-4000-8000-000000000004 b-1 1", "10000000-0000-4000-8000-000000000005 b-1 1"},
			[]string{"10000000-0000-4000-8000-000000000002 b-1 1"}},
		{"ask_blocks", "t.node_id",
			[]string{"ask/20000000-0000-4000-8000-000000000001#b-1", "ask/20000000-0000-4000-8000-000000000003#b-1", "ask/20000000-0000-4000-8000-000000000004#b-1", "ask/20000000-0000-4000-8000-000000000005#b-1"},
			[]string{"ask/20000000-0000-4000-8000-000000000002#b-1"}},
		{"ask_block_texts", "t.ask_id || ' ' || t.block_id || ' ' || t.revision",
			[]string{"20000000-0000-4000-8000-000000000001 b-1 1", "20000000-0000-4000-8000-000000000003 b-1 1", "20000000-0000-4000-8000-000000000004 b-1 1", "20000000-0000-4000-8000-000000000005 b-1 1"},
			[]string{"20000000-0000-4000-8000-000000000002 b-1 1"}},
		{"message_blocks", "t.node_id",
			[]string{"message/30000000-0000-4000-8000-000000000001#b-1", "message/30000000-0000-4000-8000-000000000003#b-1", "message/30000000-0000-4000-8000-000000000004#b-1", "message/30000000-0000-4000-8000-000000000005#b-1"},
			[]string{"message/30000000-0000-4000-8000-000000000002#b-1"}},
		{"comment_deliveries", "t.comment_id || ' ' || t.target || ' ' || t.attempt",
			[]string{"10000000-0000-4000-8000-000000000001 session:ses-copy 1", "10000000-0000-4000-8000-000000000003 session:ses-copy 1", "10000000-0000-4000-8000-000000000004 session:ses-copy 1"},
			[]string{"10000000-0000-4000-8000-000000000002 session:ses-copy 1", "10000000-0000-4000-8000-000000000005 session:ses-copy 1"}},
		{"message_deliveries", "t.message_id || ' ' || t.attempt",
			[]string{"30000000-0000-4000-8000-000000000001 1", "30000000-0000-4000-8000-000000000003 1", "30000000-0000-4000-8000-000000000004 1"},
			[]string{"30000000-0000-4000-8000-000000000002 1", "30000000-0000-4000-8000-000000000005 1"}},
		{"post_body_history", "case when t.comment_id is null then 'message ' || t.message_id else 'comment ' || t.comment_id end",
			[]string{"comment 10000000-0000-4000-8000-000000000001", "comment 10000000-0000-4000-8000-000000000003", "comment 10000000-0000-4000-8000-000000000004",
				"message 30000000-0000-4000-8000-000000000001", "message 30000000-0000-4000-8000-000000000003", "message 30000000-0000-4000-8000-000000000004"},
			[]string{"comment 10000000-0000-4000-8000-000000000002", "comment 10000000-0000-4000-8000-000000000005", "message 30000000-0000-4000-8000-000000000002", "message 30000000-0000-4000-8000-000000000005"}},
		{"refs", "t.from_kind || ' ' || right(t.from_id, 1)",
			[]string{"artifact 1", "artifact 3", "artifact 4", "ask 1", "ask 3", "ask 4", "comment 1", "comment 3", "comment 4", "message 1", "message 3", "message 4"},
			[]string{"artifact 2", "artifact 5", "ask 2", "ask 5", "comment 2", "comment 5", "message 2", "message 5"}},
		{"embeddings", "t.kind || ' ' || right(split_part(t.id, '#', 1), 1)",
			[]string{"ask_part 1", "ask_part 3", "ask_part 4", "ask_part 5", "comment_block 1", "comment_block 3", "comment_block 4", "comment_block 5",
				"document_block 1", "document_block 3", "document_block 4", "document_block 5", "message_block 1", "message_block 3", "message_block 4", "message_block 5"},
			[]string{"ask_part 2", "comment_block 2", "document_block 2", "message_block 2"}},
	} {
		where, err := scrubWhereClause(copyRules[c.table])
		if err != nil {
			t.Fatalf("%s: %v", c.table, err)
		}
		from := "select " + c.key + " from " + quoteIdent(c.table) + " t where "
		if c.table == "embeddings" {
			from += "t.kind <> 'issue' and "
		}
		if got := readCopyTexts(t, ctx, database, from+where, []string{"PRPRIV"}); !slices.Equal(got, c.private) {
			t.Errorf("the scrub of %s selects %q, want %q", c.table, got, c.private)
		}
		if got := readCopyTexts(t, ctx, database, from+"not coalesce("+where+", false)", []string{"PRPRIV"}); !slices.Equal(got, c.visible) {
			t.Errorf("the scrub of %s leaves %q, want %q", c.table, got, c.visible)
		}
	}
}

// TestTheScrubReplacesTheTextOfAnAuthorOnlyIssuesPosts scrubs an author-only issue of a public
// project, with no private project in the store, beside a public issue with the same posts.
func TestTheScrubReplacesTheTextOfAnAuthorOnlyIssuesPosts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedCopyPosts(t, ctx, database, copyPosts{"PRPUB-1", "PRPUB", "1", "wexcombe"}, copyPosts{"PRPUB-2", "PRPUB", "2", "yarmouth"})
	hideCopyNode(t, ctx, database, "issue", "PRPUB-1")
	if _, err := database.Pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		select c.issue_key, 1, 'comment.created', c.author, jsonb_build_object('id', c.id, 'issue_key', c.issue_key, 'body', c.body, 'author', c.author), false
		from comments c where c.id::text like '10000000-%'`); err != nil {
		t.Fatalf("write the comments' events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update comment_block_refs r set source_seq = e.id from events e where e.payload->>'id' = r.comment_id::text`); err != nil {
		t.Fatalf("name each comment's event in its block reference: %v", err)
	}

	tables := []string{"comments", "comment_blocks", "comment_block_texts", "comment_block_refs", "asks", "ask_blocks", "ask_block_texts", "messages", "message_blocks", "comment_deliveries", "message_deliveries", "post_body_history", "events"}
	rowsOf := func(digit string) map[string][]string {
		rows := map[string][]string{}
		for _, table := range tables {
			rows[table] = readCopyTexts(t, ctx, database, "select "+rowBesideKeys(table)+"::text from "+quoteIdent(table)+` t where to_jsonb(t)::text ~ $1`, "[123][01]000000-0000-4000-8000-00000000000"+digit)
			if len(rows[table]) == 0 {
				t.Fatalf("%s holds no row of issue PRPUB-%s", table, digit)
			}
		}
		return rows
	}
	const unchanged = `
		select 'comment block ' || b.comment_id || ' ' || b.type || ' ' || b.position || ' ' || b.changed_revision || ' ' || (b.node_id = 'comment/' || b.comment_id || '#' || b.block_id) || ' ' || (r.from_node = b.node_id) || ' ' || (r.block_id = b.block_id) || ' ' || (r.to_id = c.issue_key) || ' ' || (e.payload->>'id' = c.id::text) || ' ' || (e.issue_key = c.issue_key) || ' ' || (x.block_id = b.block_id)
			from comment_blocks b join comments c on c.id = b.comment_id join comment_block_refs r on r.comment_id = b.comment_id join events e on e.id = r.source_seq join comment_block_texts x on x.comment_id = b.comment_id
		union all select 'ask block ' || b.ask_id || ' ' || b.type || ' ' || b.position || ' ' || b.changed_revision || ' ' || (b.node_id = 'ask/' || b.ask_id || '#' || b.block_id) || ' ' || (b.made_by = k.author) || ' ' || (x.block_id = b.block_id)
			from ask_blocks b join asks k on k.id = b.ask_id join ask_block_texts x on x.ask_id = b.ask_id
		union all select 'message block ' || b.message_id || ' ' || b.type || ' ' || b.position || ' ' || (b.node_id = 'message/' || b.message_id || '#' || b.block_id) from message_blocks b join messages m on m.id = b.message_id
		union all select 'comment delivery ' || d.comment_id || ' ' || d.attempt || ' ' || d.delivery || ' ' || d.state || ' ' || d.reply_id || ' ' || (d.target = 'session:' || d.session_id) || ' ' || (d.requested_by = c.author) from comment_deliveries d join comments c on c.id = d.comment_id
		union all select 'message delivery ' || d.message_id || ' ' || d.attempt || ' ' || d.delivery || ' ' || d.state || ' ' || (m.target = 'session:' || d.session_id) || ' ' || (d.requested_by = m.author) from message_deliveries d join messages m on m.id = d.message_id
		union all select 'history ' || h.id || ' ' || coalesce('comment ' || h.comment_id, 'message ' || h.message_id) from post_body_history h`
	facts := readCopyTexts(t, ctx, database, unchanged)
	if len(facts) != 14 || slices.ContainsFunc(facts, func(fact string) bool { return strings.Contains(fact, "false") }) {
		t.Fatalf("the fixture's structure is %q, want seven coherent rows for each issue", facts)
	}
	public, private := rowsOf("2"), rowsOf("1")

	if _, _, err := scrubPrivateData(ctx, database, nil, 11, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	table := ""
	for line := range strings.SplitSeq(strings.ToLower(dumpDataAsCopy(t, ctx, database)), "\n") {
		if strings.HasPrefix(line, "copy ") {
			table = line
		}
		if strings.Contains(line, "wexcombe") {
			t.Errorf("%s still holds a text of the author-only issue: %s", table, line)
		}
	}
	after := rowsOf("2")
	for _, name := range tables {
		if !slices.Equal(after[name], public[name]) {
			t.Errorf("the public issue's rows of %s became %q, want %q", name, after[name], public[name])
		}
	}
	for name, rows := range rowsOf("1") {
		if len(rows) != len(private[name]) {
			t.Errorf("%s holds %d rows of the author-only issue, want %d", name, len(rows), len(private[name]))
		}
	}
	if got := readCopyTexts(t, ctx, database, unchanged); !slices.Equal(got, facts) {
		t.Errorf("the posts' structure became %q, want %q", got, facts)
	}
}
