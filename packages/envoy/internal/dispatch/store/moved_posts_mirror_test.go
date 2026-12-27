package store_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mirrorTriggersMigration is the arm of this release's mirror (mirror_carry_arm): a database
// migrated through it holds every mirror trigger, armed, and no copy, as a deployment does until
// its release pass runs the copy (store.CopyMovedPosts). A restamp moves it with the migration.
const mirrorTriggersMigration = 20261227170109

// mirrorPairsOfTheWindows are the windows pairs, embeddings and its window states, which the window
// tests write and compare and the step tables here leave out: a carry of a message whole writes no
// window, and a windows mirror writes a twin only under an owner whose moved comment stands, so a
// window fixture first gives its owner that comment, by a base write once armed or by the copy.
var mirrorPairsOfTheWindows = []string{"embeddings", "embedding_window_states"}

// mirrorPairKey names a pair of storetest.MovedPairs by its two tables, which no two pairs share.
func mirrorPairKey(pair storetest.MovedPair) string {
	return pair.MessageTable + " to " + pair.CommentTable
}

// mirrorWorld is one database the mirror tests write on as both builds do: an issue, the
// actors who write, the uuid each name of a step's SQL stands for, and an audit trigger on every
// table of a pair that records each write and whether the mirroring guard covered it.
type mirrorWorld struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	catalog  map[string]map[string]bool
	names    *strings.Replacer
	ids      map[string]string
}

// mirrorNames are the posts and rows the mirror tests write, each a uuid of its own.
var mirrorNames = []string{
	"M1", "M2", "MX", "MQ", "DM", "Q1", "Q2", "P", "H", "A1", "A2", "A3",
	"R1", "R0", "R2", "RA", "RF", "G", "ASK1", "ASK2",
}

func newMirrorWorld(t *testing.T, database *store.Store) *mirrorWorld {
	t.Helper()
	w := &mirrorWorld{t: t, ctx: context.Background(), database: database, ids: map[string]string{}}
	replacements := []string{
		"{issue}", "MIRROR-1",
		"{alice}", `{"kind":"user","id":"alice"}`,
		"{bob}", `{"kind":"user","id":"bob"}`,
		"{s1}", `{"kind":"session","id":"s1"}`,
	}
	for index, name := range mirrorNames {
		w.ids[name] = fmt.Sprintf("00000000-0000-4000-8000-%012x", index+1)
		replacements = append(replacements, "{"+name+"}", w.ids[name])
	}
	w.names = strings.NewReplacer(replacements...)
	w.exec("write the issue", `insert into projects (key, name, default_assignee) values ('MIRROR', 'Mirror', 'alice')`)
	w.exec("write the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('MIRROR-1', 'MIRROR', 1, 'Mirror', '{alice}', 'U0001')`)
	w.exec("install the audit", `create table mirror_audit (id bigserial primary key, tbl text not null, op text not null, mirrored boolean not null)`)
	w.exec("install the audit", `create function mirror_audit() returns trigger language plpgsql as $$
		begin
		  insert into mirror_audit (tbl, op, mirrored)
		  values (tg_table_name, tg_op, coalesce(current_setting('dispatch.mirroring', true), '') = 'on');
		  return null;
		end $$`)
	tables := map[string]bool{}
	for _, pair := range storetest.MovedPairs {
		tables[pair.MessageTable], tables[pair.CommentTable] = true, true
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		w.exec("install the audit on "+table, `create trigger zz_mirror_audit after insert or update or delete on `+table+`
			for each row execute function mirror_audit()`)
	}
	w.catalog = readMovedCatalog(t, database)
	return w
}

// sql is statement with each name of the world written as its value.
func (w *mirrorWorld) sql(statement string) string {
	return w.names.Replace(statement)
}

func (w *mirrorWorld) exec(what, statement string) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.ctx, w.sql(statement)); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

// value reads the one value query answers, as text, or "<none>" where it answers no row.
func (w *mirrorWorld) value(t *testing.T, query string) string {
	t.Helper()
	var value *string
	rows, err := w.database.Pool.Query(w.ctx, w.sql(query))
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			t.Fatalf("read %q: %v", query, err)
		}
		return "<none>"
	}
	if err := rows.Scan(&value); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	if value == nil {
		return "<null>"
	}
	return *value
}

// expect fails t where query answers other than want.
func (w *mirrorWorld) expect(t *testing.T, what, query, want string) {
	t.Helper()
	if got := w.value(t, query); got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// mirrorStep is one write a build makes on one side of the pairs it names, in a transaction of
// its own, and what the mirror makes of it: twin is the table the mirror writes, writes the number
// of rows it writes there under the guard (-1 where the step counts none), and check reads what the
// step must leave. A step with no pair writes the world a later step needs.
type mirrorStep struct {
	name   string
	pairs  []string
	side   string
	source string
	twin   string
	writes int
	sql    []string
	check  func(t *testing.T, w *mirrorWorld)
}

func (w *mirrorWorld) attemptEntry(t *testing.T, tx pgx.Tx, statements []string) {
	t.Helper()
	var posts []string
	for _, statement := range statements {
		if !strings.Contains(statement, "reserve_post_attempt") {
			continue
		}
		for name, id := range w.ids {
			if strings.Contains(statement, "{"+name+"}") {
				posts = append(posts, id)
			}
		}
	}
	slices.Sort(posts)
	postAttemptEntry(t, tx, slices.Compact(posts)...)
}

// run writes step's statements in one transaction, then holds the mirror to the step's counts, its
// check, and every pair of storetest.MovedPairs but the windows' to its rules, row by row.
func (w *mirrorWorld) run(step mirrorStep) {
	w.t.Helper()
	w.t.Run(step.name, func(t *testing.T) {
		w.exec("clear the audit", `truncate mirror_audit`)
		tx, err := w.database.Pool.Begin(w.ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		w.attemptEntry(t, tx, step.sql)
		for _, statement := range step.sql {
			if _, err := tx.Exec(w.ctx, w.sql(statement)); err != nil {
				_ = tx.Rollback(w.ctx)
				t.Fatalf("write %q: %v", statement, err)
			}
		}
		if err := tx.Commit(w.ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if step.twin != "" && step.writes >= 0 {
			w.expect(t, "rows the mirror wrote on "+step.twin,
				`select count(*)::text from mirror_audit where mirrored and tbl = '`+step.twin+`'`, fmt.Sprint(step.writes))
		}
		if step.source != "" && step.source != step.twin {
			w.expect(t, "rows the mirror wrote back on "+step.source+", an echo",
				`select count(*)::text from mirror_audit where mirrored and tbl = '`+step.source+`'`, "0")
		}
		if step.check != nil {
			step.check(t, w)
		}
		for _, pair := range storetest.MovedPairs {
			if !slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable) {
				compareMovedPair(t, w.ctx, w.database, w.catalog, pair, storetest.MessageShapes{})
			}
		}
	})
}

// mirrorRequestKeysCommentSide is why the request_keys pair has no comment-side step: its twin is
// the comment_id beside a recovery point's message_id, and a point release 1 commits names its post
// as comment_id alone, which no message is the twin of.
const mirrorRequestKeysCommentSide = "a recovery point that names a comment alone is no moved post's"

// TestEveryWriteToAMovedPostReachesTheOtherSide writes, on a database migrated through every
// migration, each insert, update and delete each build makes on each side of each pair of
// storetest.MovedPairs (but the windows', whose tests are the window tests'), and after each write
// holds every pair to its rules row by row; an audit trigger counts the rows the mirror wrote on the
// twin's table, one, or none for a delete of a pair whose delete no trigger carries
// (storetest.MovedPair.UncarriedDelete), and none back on the written table, no echo. It writes
// too the rows the plan names: an attempt to a second target of a moved issue comment, a pending
// attempt to a role with no session yet, a release-1 answer to a carried attempt, a session's
// answer and follow-up post to a moved direct message, a release-1 reply in a moved direct
// conversation and its reference queue rows, a person's release-1 reply on an issue that mentions
// the thread's session, the same reply with a second mention and with that mention deleted, and a
// session's answers in a role thread carried before and after the head takes its owner.
// Production change that fails it: a mirror trigger of this release that misses a write, writes a
// twin that breaks its column's rule, writes it twice or writes the written side back.
func TestEveryWriteToAMovedPostReachesTheOtherSide(t *testing.T) {
	t.Parallel()
	w := newMirrorWorld(t, store.OpenLatestMigratedTestStore(t))
	steps := slices.Concat(mirrorMessageSideSteps(), mirrorCommentSideSteps(), mirrorPlanRows())
	stepped := map[string]map[string]bool{}
	for _, step := range steps {
		w.run(step)
		for _, pair := range step.pairs {
			if stepped[pair] == nil {
				stepped[pair] = map[string]bool{}
			}
			stepped[pair][step.side] = true
		}
	}
	for _, pair := range storetest.MovedPairs {
		key := mirrorPairKey(pair)
		if slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable) {
			continue
		}
		for _, side := range []string{"message", "comment"} {
			if side == "comment" && pair.MessageTable == "request_keys" {
				t.Logf("%s: no comment-side write: %s", key, mirrorRequestKeysCommentSide)
				continue
			}
			if !stepped[key][side] {
				t.Errorf("%s: no step writes its %s side", key, side)
			}
		}
	}
}

// mirrorPair is the key of the pair of the two tables, for a step's pairs.
func mirrorPair(messageTable, commentTable string) string {
	return messageTable + " to " + commentTable
}

// mirroredDeleteWrites is how many rows the mirror writes on the twin of a delete of one row of the
// pair of the two tables: one, or none for a pair whose delete no trigger carries
// (storetest.MovedPair.UncarriedDelete).
func mirroredDeleteWrites(messageTable, commentTable string) int {
	for _, pair := range storetest.MovedPairs {
		if pair.MessageTable == messageTable && pair.CommentTable == commentTable && pair.UncarriedDelete != "" {
			return 0
		}
	}
	return 1
}

// mirrorOwedQueues are the owed-record queues, each a pair of its own rows.
var mirrorOwedQueues = []string{
	"block_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_forms_owed",
	"refs_grammar_owed", "refs_one_source_owed", "refs_one_source_seed_owed", "refs_result_forms_owed", "refs_store_forms_owed",
}

// mirrorMessageSideSteps are the base's writes: each insert, update and delete of each pair's
// message side, by SQL as the base's writers make them.
func mirrorMessageSideSteps() []mirrorStep {
	messages, mentions := mirrorPair("messages", "comments"), mirrorPair("messages", "comment_mentions")
	deliveries := mirrorPair("message_deliveries", "comment_deliveries")
	steps := []mirrorStep{
		{name: "a base message", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, issue_key, author, body, target) values ('{M1}', '{issue}', '{alice}', 'A moved message.', 'session:s1')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the base message's comment is marked moved", `select moved::text from comments where id = '{M1}'`, "true")
			}},
		{name: "a base edit", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`update messages set body = 'The edited message.', edited_at = now() where id = '{M1}'`}},
		{name: "a second base message", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, issue_key, author, body) values ('{M2}', '{issue}', '{alice}', 'Another message.')`}},
		{name: "a base message the base deletes", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, issue_key, author, body) values ('{MX}', '{issue}', '{alice}', 'Gone soon.')`}},
		{name: "a base hard delete of a message", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`delete from messages where id = '{MX}'`}},
		{name: "a base attempt opens the mention", pairs: []string{deliveries, mentions}, side: "message", source: "message_deliveries",
			twin: "comment_deliveries", writes: 1,
			sql: []string{`insert into message_deliveries
				(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
				select '{M1}', post_attempt, 'session:s1', comment_attempt, 'steer', 's1', 'pending'
				from public.reserve_post_attempt('{M1}', 'session:s1')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the mention the first attempt opens", `select delivery || ' ' || resolved_session_id from comment_mentions
					where comment_id = '{M1}' and target = 'session:s1'`, "steer s1")
			}},
		{name: "a base send of the attempt", pairs: []string{deliveries}, side: "message", source: "message_deliveries",
			twin: "comment_deliveries", writes: 1,
			sql: []string{`update message_deliveries set state = 'sent', envelope_id = 'env-m1-1', claimed_at = now()
				where message_id = '{M1}' and attempt = 1`}},
		{name: "a base write that leaves the envelope of a kept send", pairs: []string{deliveries}, side: "message",
			source: "message_deliveries", twin: "comment_deliveries", writes: 1,
			sql: []string{`update comment_deliveries set kept_sequence = 7 where comment_id = '{M1}' and post_attempt = 1`,
				`update message_deliveries set claimed_at = claimed_at + interval '1 second' where message_id = '{M1}' and attempt = 1`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the kept send's sequence", `select kept_sequence::text from comment_deliveries
					where comment_id = '{M1}' and post_attempt = 1`, "7")
			}},
		{name: "a base write of another envelope beside a kept send's sequence", pairs: []string{deliveries}, side: "message",
			source: "message_deliveries", twin: "comment_deliveries", writes: 1,
			sql: []string{`update message_deliveries set envelope_id = 'env-m1-1-again' where message_id = '{M1}' and attempt = 1`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the replaced send's sequence", `select coalesce(kept_sequence::text, 'none') from comment_deliveries
					where comment_id = '{M1}' and post_attempt = 1`, "none")
			}},
		{name: "a base retry", pairs: []string{deliveries}, side: "message", source: "message_deliveries", twin: "comment_deliveries", writes: 1,
			sql: []string{`insert into message_deliveries
				(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
				select '{M1}', post_attempt, 'session:s1', comment_attempt, 'btw', 's1', 'pending'
				from public.reserve_post_attempt('{M1}', 'session:s1')`}},
		{name: "a base soft delete retains the retry", pairs: []string{messages}, side: "message", source: "messages",
			twin: "comments", writes: 1,
			sql: []string{`update messages set deleted_at = now(), deleted_by = '{alice}' where id = '{M1}'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the base retry's retained addresses", `select attempt || '=' || comment_target || ':' || comment_attempt
					from message_deliveries where message_id = '{M1}' and attempt = 2`, "2=session:s1:2")
				w.expect(t, "the comment twin of the retained retry", `select target || ':' || attempt || '=' || post_attempt
					from comment_deliveries where comment_id = '{M1}' and post_attempt = 2`, "session:s1:2=2")
			}},
		{name: "a base restore of the post", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`update messages set deleted_at = null, deleted_by = null where id = '{M1}'`}},
		{name: "a base index writes a block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "message",
			source: "message_blocks", twin: "comment_blocks", writes: 1,
			sql: []string{`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				values ('{M1}', 'b1', 'message/{M1}#b1', 0, 'paragraph', 'sha-1', 'The edited message.', now(), now())`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the carried block's revision", `select changed_revision::text from comment_blocks where comment_id = '{M1}' and block_id = 'b1'`, "1")
				w.expect(t, "the revision the carried index made", `select revision::text || ' ' || next_block::text from comment_block_state where comment_id = '{M1}'`, "1 2")
				w.expect(t, "the revision's queued texts", `select blocks::text from comment_block_texts_owed where comment_id = '{M1}' and revision = 1`,
					`[{"block_id": "b1", "text_sha256": "sha-1"}]`)
			}},
		{name: "a base excerpt clear of the block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "message",
			source: "message_blocks", twin: "comment_blocks", writes: 1,
			sql: []string{`update message_blocks set excerpt = 'The edited' where message_id = '{M1}' and block_id = 'b1'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "a write of the excerpt alone bumps no revision", `select revision::text from comment_block_state where comment_id = '{M1}'`, "1")
			}},
		{name: "a base index changes the block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "message",
			source: "message_blocks", twin: "comment_blocks", writes: 1,
			sql: []string{`update message_blocks set text_sha256 = 'sha-1b', changed_at = now() where message_id = '{M1}' and block_id = 'b1'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the changed block's revision", `select changed_revision::text from comment_blocks where comment_id = '{M1}' and block_id = 'b1'`, "2")
				w.expect(t, "the revision's queued texts", `select blocks::text from comment_block_texts_owed where comment_id = '{M1}' and revision = 2`,
					`[{"block_id": "b1", "text_sha256": "sha-1b"}]`)
			}},
		{name: "a base delete of the block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "message",
			source: "message_blocks", twin: "comment_blocks", writes: 1,
			sql: []string{`delete from message_blocks where message_id = '{M1}' and block_id = 'b1'`}},
		{name: "a base index records the body", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "message",
			source: "message_block_state", twin: "comment_block_state", writes: 1,
			sql: []string{`update message_block_state set body_sha256 = 'sum-1', owed_at = null where message_id = '{M1}'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the body's revision", `select revision::text || ' ' || body_sha256 || ' ' || (owed_at is null)::text
					from comment_block_state where comment_id = '{M1}'`, "3 sum-1 true")
			}},
		{name: "a base window settle", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "message",
			source: "message_block_state", twin: "comment_block_state", writes: 1,
			sql: []string{`update message_block_state set windows_owed_at = null where message_id = '{M1}'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "a settle bumps no revision", `select revision::text from comment_block_state where comment_id = '{M1}'`, "3")
			}},
		{name: "a base delete of the block state", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "message",
			source: "message_block_state", twin: "comment_block_state", writes: 1,
			sql: []string{`delete from message_block_state where message_id = '{M1}'`}},
		{name: "a base insert of the block state", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "message",
			source: "message_block_state", twin: "comment_block_state", writes: 1,
			sql: []string{`insert into message_block_state (message_id, owed_at, windows_owed_at) values ('{M1}', now(), now())`}},
		{name: "a base block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "message",
			source: "message_block_refs", twin: "comment_block_refs", writes: 1,
			sql: []string{`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ('{M1}', 'b1', 'message/{M1}#b1', 'issue', '{issue}')`}},
		{name: "a base stamp of the block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "message",
			source: "message_block_refs", twin: "comment_block_refs", writes: 1,
			sql: []string{`update message_block_refs set source_seq = 7 where message_id = '{M1}'`}},
		{name: "a base delete of the block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "message",
			source: "message_block_refs", twin: "comment_block_refs", writes: 1,
			sql: []string{`delete from message_block_refs where message_id = '{M1}'`}},
		{name: "a base history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "message",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`insert into post_body_history (message_id, body, edited_by, edited_at) values ('{M1}', 'A moved message.', '{alice}', '2026-12-01T00:00:00Z')`}},
		{name: "a base rewrite of the history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "message",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`update post_body_history set body = 'A moved message!' where message_id = '{M1}'`}},
		{name: "a base delete of the history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "message",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`delete from post_body_history where message_id = '{M1}'`}},
		{name: "a going request", sql: []string{`insert into going_requests (id, author, project, words, ends_at)
			values ('{G}', '{alice}', 'MIRROR', 'words', now() + interval '1 day')`}},
		{name: "a base going post", pairs: []string{mirrorPair("going_request_posts", "going_request_posts")}, side: "message",
			source: "going_request_posts", twin: "going_request_posts", writes: 1,
			sql: []string{`insert into going_request_posts (request_id, message_id) values ('{G}', '{M1}')`}},
		{name: "a base delete of the going post", pairs: []string{mirrorPair("going_request_posts", "going_request_posts")}, side: "message",
			source: "going_request_posts", twin: "going_request_posts", writes: 1,
			sql: []string{`delete from going_request_posts where message_id = '{M1}'`}},
		{name: "a base mention of a person", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "message",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`insert into item_person_mentions (message_id, login, writer) values ('{M1}', 'carol', '{alice}')`}},
		{name: "a base rewrite of the person's writer", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "message",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`update item_person_mentions set writer = '{bob}' where message_id = '{M1}' and login = 'carol'`}},
		{name: "a base delete of the person mention", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "message",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`delete from item_person_mentions where message_id = '{M1}' and login = 'carol'`}},
		{name: "a base direct message", pairs: []string{messages, deliveries, mentions}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{
				`insert into messages (id, author, body, target) values ('{DM}', '{alice}', 'A direct message.', 'session:s1')`,
				`insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, envelope_id, state)
					select '{DM}', post_attempt, 'session:s1', comment_attempt, 'steer', 's1', 'env-dm-1', 'sent'
					from public.reserve_post_attempt('{DM}', 'session:s1')`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the direct message's owner", `select direct_session_id from comments where id = '{DM}'`, "s1")
			}},
		{name: "a base dismissal", pairs: []string{mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")}, side: "message",
			source: "user_agent_thread_dismissed", twin: "user_agent_comment_thread_dismissed", writes: 1,
			sql: []string{`insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', '{DM}', now())`}},
		{name: "a base dismissal again", pairs: []string{mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")}, side: "message",
			source: "user_agent_thread_dismissed", twin: "user_agent_comment_thread_dismissed", writes: 1,
			sql: []string{`update user_agent_thread_dismissed set dismissed_at = now() + interval '1 second' where message_id = '{DM}'`}},
		{name: "a base session's reply clears the dismissal", pairs: []string{messages, mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")},
			side: "message", source: "user_agent_thread_dismissed", twin: "user_agent_comment_thread_dismissed", writes: 1,
			sql: []string{`insert into messages (id, author, body, target, in_reply_to) values ('{A2}', '{s1}', 'The session answers.', 'session:s1', '{DM}')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the comment side's dismissal", `select count(*)::text from user_agent_comment_thread_dismissed where comment_id = '{DM}'`, "0")
			}},
		{name: "a base Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "message",
			source: "message_send_request_keys", twin: "comment_send_request_keys", writes: 1,
			sql: []string{`insert into message_send_request_keys (message_id, send_request_key) values ('{M1}', 'send-1')`}},
		{name: "a base rewrite of the Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "message",
			source: "message_send_request_keys", twin: "comment_send_request_keys", writes: 1,
			sql: []string{`update message_send_request_keys set send_request_key = 'send-2' where message_id = '{M1}'`}},
		{name: "a base delete of the Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "message",
			source: "message_send_request_keys", twin: "comment_send_request_keys", writes: 1,
			sql: []string{`delete from message_send_request_keys where message_id = '{M1}'`}},
		{name: "the asks and their side questions", sql: []string{
			`insert into asks (id, issue_key, author, question) values ('{ASK1}', '{issue}', '{s1}', 'Ship it?'), ('{ASK2}', '{issue}', '{s1}', 'Ship that?')`,
			`insert into messages (id, author, body, target) values ('{Q1}', '{alice}', 'What does it mean?', 'session:s1'),
				('{Q2}', '{alice}', 'And that?', 'session:s1')`,
		}},
		{name: "a base ask rewrite", pairs: []string{mirrorPair("ask_rewrites", "ask_rewrites")}, side: "message",
			source: "ask_rewrites", twin: "ask_rewrites", writes: 1,
			sql: []string{`insert into ask_rewrites (ask_id, run, state, asked_by, original, question_message)
				values ('{ASK1}', gen_random_uuid(), 'rewriting', '{s1}', '{}', '{Q1}')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the rewrite's comment column", `select question_comment::text from ask_rewrites where ask_id = '{ASK1}'`, w.ids["Q1"])
			}},
		{name: "a base ask rewrite's second question", pairs: []string{mirrorPair("ask_rewrites", "ask_rewrites")}, side: "message",
			source: "ask_rewrites", twin: "ask_rewrites", writes: 1,
			sql: []string{`update ask_rewrites set question_message = '{Q2}' where ask_id = '{ASK1}'`}},
		{name: "a base role-undelivered note", pairs: []string{mirrorPair("outbox_role_undelivered_notes", "outbox_role_undelivered_notes")}, side: "message",
			source: "outbox_role_undelivered_notes", twin: "outbox_role_undelivered_notes", writes: 1,
			sql: []string{`insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at, posted_at, message_id)
				values (900001, 'moved-role', '{issue}', 'comment.created', 1, 'expired', now(), now(), '{M1}')`}},
		{name: "a base note's other post", pairs: []string{mirrorPair("outbox_role_undelivered_notes", "outbox_role_undelivered_notes")}, side: "message",
			source: "outbox_role_undelivered_notes", twin: "outbox_role_undelivered_notes", writes: 1,
			sql: []string{`update outbox_role_undelivered_notes set message_id = '{M2}' where event_id = 900001`}},
		{name: "a base kept expiry", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "message",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: 1,
			sql: []string{`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env-k', 'moved-role', 'message', '{M1}')`}},
		{name: "a base kept expiry's forward", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "message",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: 1,
			sql: []string{`update kept_delivery_expiries set forward_unconfirmed = true where post_kind = 'message' and post_id = '{M1}'`}},
		{name: "a base prune of the kept expiry", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "message",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: mirroredDeleteWrites("kept_delivery_expiries", "kept_delivery_expiries"),
			sql: []string{`delete from kept_delivery_expiries where post_kind = 'message' and post_id = '{M1}'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the comment-kind record the base's prune leaves",
					`select forward_unconfirmed::text from kept_delivery_expiries where envelope_id = 'env-k' and post_kind = 'comment' and post_id = '{M1}'`, "true")
			}},
		{name: "a base keyed message write", pairs: []string{mirrorPair("request_keys", "request_keys")}, side: "message",
			source: "request_keys", twin: "request_keys", writes: 1,
			sql: []string{`insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, recovery, committed_at)
				values ('alice', 'mirror-1', 'digest', 'POST', '/api/v1/issues/{issue}/messages', null, 201,
				        jsonb_build_object('message_id', '{M1}', 'delivery', ''), now())`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the recovery point's comment", `select recovery->>'comment_id' from request_keys where idempotency_key = 'mirror-1'`, w.ids["M1"])
			}},
		{name: "a base recovery point rewritten", pairs: []string{mirrorPair("request_keys", "request_keys")}, side: "message",
			source: "request_keys", twin: "request_keys", writes: 1,
			sql: []string{`update request_keys set recovery = jsonb_build_object('message_id', '{M2}', 'delivery', '') where idempotency_key = 'mirror-1'`}},
		{name: "a base reference", pairs: []string{mirrorPair("refs", "refs")}, side: "message", source: "refs", twin: "refs", writes: 1,
			sql: []string{`insert into refs (from_kind, from_id, to_kind, to_id) values ('message', '{M1}', 'issue', '{issue}')`}},
		{name: "a base reference's excerpt", pairs: []string{mirrorPair("refs", "refs")}, side: "message", source: "refs", twin: "refs", writes: 1,
			sql: []string{`update refs set excerpt_text = 'The edited' where from_kind = 'message' and from_id = '{M1}'`}},
		{name: "a base delete of the reference", pairs: []string{mirrorPair("refs", "refs")}, side: "message", source: "refs", twin: "refs", writes: 1,
			sql: []string{`delete from refs where from_kind = 'message' and from_id = '{M1}'`}},
		{name: "a base pin", pairs: []string{mirrorPair("user_issue_state", "user_issue_state")}, side: "message",
			source: "user_issue_state", twin: "user_issue_state", writes: 1,
			sql: []string{`insert into user_issue_state (login, issue_key, dismissed) values ('alice', '{issue}', jsonb_build_array('pinned_items:message:{M1}'))`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the pins", `select dismissed::text from user_issue_state where login = 'alice'`,
					fmt.Sprintf(`["pinned_items:message:%s", "pinned_items:comment:%[1]s"]`, w.ids["M1"]))
			}},
		{name: "a base second pin", pairs: []string{mirrorPair("user_issue_state", "user_issue_state")}, side: "message",
			source: "user_issue_state", twin: "user_issue_state", writes: 1,
			sql: []string{`update user_issue_state set dismissed = dismissed || jsonb_build_array('pinned_items:message:{M2}') where login = 'alice'`}},
		{name: "a base unpin", pairs: []string{mirrorPair("user_issue_state", "user_issue_state")}, side: "message",
			source: "user_issue_state", twin: "user_issue_state", writes: 1,
			sql: []string{`update user_issue_state set dismissed = dismissed - 'pinned_items:message:{M1}' where login = 'alice'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the pins", `select dismissed::text from user_issue_state where login = 'alice'`,
					fmt.Sprintf(`["pinned_items:message:%s", "pinned_items:comment:%[1]s"]`, w.ids["M2"]))
			}},
		{name: "a base question answered by a message", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "message",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`insert into word_questions (source, text_key, person, project, written_at, day, answers, state)
				values ('define', 'define:mirror-1', 'alice', 'MIRROR', now(), current_date, 'message:{M1}', 'pending')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the twin question", `select answers from word_questions where text_key = 'define:mirror-1:comment'`, "comment:"+w.ids["M1"])
			}},
		{name: "a base verdict on the question", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "message",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`update word_questions set state = 'done', verdict = 'none' where text_key = 'define:mirror-1'`}},
		{name: "a base delete of the question", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "message",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`delete from word_questions where text_key = 'define:mirror-1'`}},
		{name: "a base message the queues owe", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, issue_key, author, body) values ('{MQ}', '{issue}', '{alice}', 'Owed by every queue.')`}},
	}
	for _, queue := range mirrorOwedQueues {
		pair := mirrorPair(queue, queue)
		steps = append(steps,
			mirrorStep{name: "a base mark of " + queue, pairs: []string{pair}, side: "message", source: queue, twin: queue, writes: 1,
				sql: []string{`insert into ` + queue + ` (kind, id, enqueued_at) values ('message', '{MQ}', now() - interval '1 hour')
					on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at`}},
			mirrorStep{name: "a base mark of " + queue + " again", pairs: []string{pair}, side: "message", source: queue, twin: queue, writes: 1,
				sql: []string{`update ` + queue + ` set enqueued_at = now() where kind = 'message' and id = '{MQ}'`}},
			mirrorStep{name: "a base settle of " + queue, pairs: []string{pair}, side: "message", source: queue, twin: queue, writes: 1,
				sql: []string{`delete from ` + queue + ` where kind = 'message' and id = '{MQ}'`}},
		)
	}
	return steps
}

// mirrorCommentSideSteps are release 1's writes on a moved post: each insert, update and delete of
// each pair's comment side, by SQL as release 1's writers make them.
func mirrorCommentSideSteps() []mirrorStep {
	messages := mirrorPair("messages", "comments")
	deliveries := mirrorPair("message_deliveries", "comment_deliveries")
	created := func(id string) string {
		return `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('{issue}', (select coalesce(max(seq), 0) + 1 from events where issue_key = '{issue}'), 'comment.created', '{bob}',
			        jsonb_build_object('id', '` + id + `'), false)`
	}
	steps := []mirrorStep{
		{name: "a release-1 reply in a moved thread", pairs: []string{messages}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{
				`insert into comments (id, issue_key, author, body, reply_to, answers) values ('{R1}', '{issue}', '{bob}', 'A reply.', '{M1}', '{M1}')`,
				created("{R1}"),
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the reply's mark", `select moved::text from comments where id = '{R1}'`, "true")
				w.expect(t, "the reply's message side", `select in_reply_to::text || ' ' || coalesce(target, '-') from messages where id = '{R1}'`, w.ids["M1"]+" -")
			}},
		{name: "a release-1 edit of the reply", pairs: []string{messages}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{`update comments set body = 'An edited reply.', edited_at = now() where id = '{R1}'`}},
		{name: "a release-1 reply it deletes", pairs: []string{messages}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{`insert into comments (id, issue_key, author, body, reply_to, answers) values ('{R0}', '{issue}', '{bob}', 'Gone soon.', '{M1}', '{M1}')`}},
		{name: "a hard delete of the reply", pairs: []string{messages}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{`delete from comments where id = '{R0}'`}},
		{name: "a release-1 attempt of a carried post", pairs: []string{deliveries}, side: "comment", source: "comment_deliveries",
			twin: "message_deliveries", writes: 1,
			sql: []string{`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
				select '{M1}', 'session:s1', comment_attempt, post_attempt, 'steer', 's1', 'pending'
				from public.reserve_post_attempt('{M1}', 'session:s1')`}},
		{name: "a release-1 send of the attempt", pairs: []string{deliveries}, side: "comment", source: "comment_deliveries",
			twin: "message_deliveries", writes: 1,
			sql: []string{`update comment_deliveries set state = 'sent', envelope_id = 'env-m1-3' where comment_id = '{M1}' and attempt = 3`}},
		{name: "a release-1 soft delete retains the attempt", pairs: []string{messages}, side: "comment", source: "comments",
			twin: "messages", writes: 1,
			sql: []string{`update comments set deleted_at = now(), deleted_by = '{bob}' where id = '{M1}'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the release-1 attempt's retained alias", `select post_attempt::text from comment_deliveries
					where comment_id = '{M1}' and target = 'session:s1' and attempt = 3`, "3")
				w.expect(t, "the retained physical witness", `select comment_target || ':' || comment_attempt from message_deliveries
					where message_id = '{M1}' and attempt = 3`, "session:s1:3")
			}},
		{name: "a release-1 restore of the post", pairs: []string{messages}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{`update comments set deleted_at = null, deleted_by = null where id = '{M1}'`}},
		{name: "a release-1 attempt to a second target of a moved issue comment", pairs: []string{deliveries}, side: "comment",
			source: "comment_deliveries", twin: "message_deliveries", writes: 1,
			sql: []string{`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
				select '{M1}', 'session:s2', comment_attempt, post_attempt, 'steer', 's2', 'pending'
				from public.reserve_post_attempt('{M1}', 'session:s2')`}},
		{name: "a release-1 index writes a block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "comment",
			source: "comment_blocks", twin: "message_blocks", writes: 1,
			sql: []string{
				`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
					values ('{M1}', 'b5', 'comment/{M1}#b5', 0, 'paragraph', 'sha-5', 'Five', null, 4, now())`,
				`update comment_block_state set revision = 4, next_block = 6 where comment_id = '{M1}'`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the message block's made_at", `select (made_at = changed_at)::text from message_blocks where message_id = '{M1}' and block_id = 'b5'`, "true")
			}},
		{name: "a release-1 change of the block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "comment",
			source: "comment_blocks", twin: "message_blocks", writes: 1,
			sql: []string{`update comment_blocks set excerpt = 'Five!', text_sha256 = 'sha-5b' where comment_id = '{M1}' and block_id = 'b5'`}},
		{name: "a release-1 delete of the block", pairs: []string{mirrorPair("message_blocks", "comment_blocks")}, side: "comment",
			source: "comment_blocks", twin: "message_blocks", writes: 1,
			sql: []string{`delete from comment_blocks where comment_id = '{M1}' and block_id = 'b5'`}},
		{name: "a release-1 index records the body", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "comment",
			source: "comment_block_state", twin: "message_block_state", writes: 1,
			sql: []string{`update comment_block_state set body_sha256 = 'sum-5', owed_at = null, revision = 5 where comment_id = '{M1}'`}},
		{name: "a release-1 window settle", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "comment",
			source: "comment_block_state", twin: "message_block_state", writes: 1,
			sql: []string{`update comment_block_state set windows_owed_at = null where comment_id = '{M1}'`}},
		{name: "a release-1 delete of the block state", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "comment",
			source: "comment_block_state", twin: "message_block_state", writes: 1,
			sql: []string{`delete from comment_block_state where comment_id = '{M1}'`}},
		{name: "a release-1 insert of the block state", pairs: []string{mirrorPair("message_block_state", "comment_block_state")}, side: "comment",
			source: "comment_block_state", twin: "message_block_state", writes: 1,
			sql: []string{`insert into comment_block_state (comment_id, owed_at, windows_owed_at) values ('{M1}', now(), now())`}},
		{name: "a release-1 block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "comment",
			source: "comment_block_refs", twin: "message_block_refs", writes: 1,
			sql: []string{`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('{M1}', 'b5', 'comment/{M1}#b5', 'issue', '{issue}')`}},
		{name: "a release-1 stamp of the block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "comment",
			source: "comment_block_refs", twin: "message_block_refs", writes: 1,
			sql: []string{`update comment_block_refs set source_seq = 9 where comment_id = '{M1}'`}},
		{name: "a release-1 delete of the block mention", pairs: []string{mirrorPair("message_block_refs", "comment_block_refs")}, side: "comment",
			source: "comment_block_refs", twin: "message_block_refs", writes: 1,
			sql: []string{`delete from comment_block_refs where comment_id = '{M1}'`}},
		{name: "a release-1 history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "comment",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`insert into post_body_history (comment_id, body, edited_by, edited_at) values ('{M1}', 'The edited message.', '{bob}', '2026-12-02T00:00:00Z')`}},
		{name: "a release-1 rewrite of the history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "comment",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`update post_body_history set body = 'The edited message!' where comment_id = '{M1}'`}},
		{name: "a release-1 delete of the history row", pairs: []string{mirrorPair("post_body_history", "post_body_history")}, side: "comment",
			source: "post_body_history", twin: "post_body_history", writes: 1,
			sql: []string{`delete from post_body_history where comment_id = '{M1}'`}},
		{name: "a release-1 going post", pairs: []string{mirrorPair("going_request_posts", "going_request_posts")}, side: "comment",
			source: "going_request_posts", twin: "going_request_posts", writes: 1,
			sql: []string{`insert into going_request_posts (request_id, comment_id) values ('{G}', '{M1}')`}},
		{name: "a release-1 delete of the going post", pairs: []string{mirrorPair("going_request_posts", "going_request_posts")}, side: "comment",
			source: "going_request_posts", twin: "going_request_posts", writes: 1,
			sql: []string{`delete from going_request_posts where comment_id = '{M1}'`}},
		{name: "a release-1 mention of a person", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "comment",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`insert into item_person_mentions (comment_id, login, writer) values ('{M1}', 'dave', '{bob}')`}},
		{name: "a release-1 rewrite of the person's writer", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "comment",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`update item_person_mentions set writer = '{alice}' where comment_id = '{M1}' and login = 'dave'`}},
		{name: "a release-1 delete of the person mention", pairs: []string{mirrorPair("item_person_mentions", "item_person_mentions")}, side: "comment",
			source: "item_person_mentions", twin: "item_person_mentions", writes: 1,
			sql: []string{`delete from item_person_mentions where comment_id = '{M1}' and login = 'dave'`}},
		{name: "a release-1 dismissal", pairs: []string{mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")}, side: "comment",
			source: "user_agent_comment_thread_dismissed", twin: "user_agent_thread_dismissed", writes: 1,
			sql: []string{`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ('{DM}', 'carol', now())`}},
		{name: "a release-1 dismissal again", pairs: []string{mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")}, side: "comment",
			source: "user_agent_comment_thread_dismissed", twin: "user_agent_thread_dismissed", writes: 1,
			sql: []string{`update user_agent_comment_thread_dismissed set dismissed_at = now() + interval '2 seconds' where comment_id = '{DM}'`}},
		{name: "a release-1 delete of the dismissal", pairs: []string{mirrorPair("user_agent_thread_dismissed", "user_agent_comment_thread_dismissed")}, side: "comment",
			source: "user_agent_comment_thread_dismissed", twin: "user_agent_thread_dismissed", writes: 1,
			sql: []string{`delete from user_agent_comment_thread_dismissed where comment_id = '{DM}'`}},
		{name: "a release-1 Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "comment",
			source: "comment_send_request_keys", twin: "message_send_request_keys", writes: 1,
			sql: []string{`insert into comment_send_request_keys (comment_id, send_request_key) values ('{M1}', 'send-3')`}},
		{name: "a release-1 rewrite of the Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "comment",
			source: "comment_send_request_keys", twin: "message_send_request_keys", writes: 1,
			sql: []string{`update comment_send_request_keys set send_request_key = 'send-4' where comment_id = '{M1}'`}},
		{name: "a release-1 delete of the Send request key", pairs: []string{mirrorPair("message_send_request_keys", "comment_send_request_keys")}, side: "comment",
			source: "comment_send_request_keys", twin: "message_send_request_keys", writes: 1,
			sql: []string{`delete from comment_send_request_keys where comment_id = '{M1}'`}},
		{name: "a release-1 ask rewrite of a moved side question", pairs: []string{mirrorPair("ask_rewrites", "ask_rewrites")}, side: "comment",
			source: "ask_rewrites", twin: "ask_rewrites", writes: 1,
			sql: []string{`insert into ask_rewrites (ask_id, run, state, asked_by, original, question_comment)
				values ('{ASK2}', gen_random_uuid(), 'rewriting', '{s1}', '{}', '{Q1}')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the rewrite's message column", `select question_message::text from ask_rewrites where ask_id = '{ASK2}'`, w.ids["Q1"])
			}},
		{name: "a release-1 note of a moved post", pairs: []string{mirrorPair("outbox_role_undelivered_notes", "outbox_role_undelivered_notes")}, side: "comment",
			source: "outbox_role_undelivered_notes", twin: "outbox_role_undelivered_notes", writes: 1,
			sql: []string{`insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at, posted_at, comment_id)
				values (900002, 'moved-role', '{issue}', 'comment.created', 1, 'expired', now(), now(), '{M2}')`}},
		{name: "a release-1 kept expiry", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "comment",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: 1,
			sql: []string{`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env-c', 'moved-role', 'comment', '{M1}')`}},
		{name: "a release-1 kept expiry's forward", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "comment",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: 1,
			sql: []string{`update kept_delivery_expiries set forward_unconfirmed = true where envelope_id = 'env-c' and post_kind = 'comment' and post_id = '{M1}'`}},
		{name: "a release-1 prune of the kept expiries", pairs: []string{mirrorPair("kept_delivery_expiries", "kept_delivery_expiries")}, side: "comment",
			source: "kept_delivery_expiries", twin: "kept_delivery_expiries", writes: mirroredDeleteWrites("kept_delivery_expiries", "kept_delivery_expiries"),
			sql: []string{
				`delete from kept_delivery_expiries where post_kind = 'comment' and post_id = '{M1}'`,
				`delete from kept_delivery_expiries where post_kind = 'message' and post_id = '{M1}'`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the kept records of the post", `select count(*)::text from kept_delivery_expiries where post_id = '{M1}'`, "0")
			}},
		{name: "a release-1 recovery point names its comment alone", source: "request_keys", twin: "request_keys", writes: 0,
			sql: []string{`insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, recovery, committed_at)
				values ('bob', 'mirror-2', 'digest', 'POST', '/api/v1/comments', null, 201, jsonb_build_object('comment_id', '{R1}'), now())`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the point's message", `select coalesce(recovery->>'message_id', '-') from request_keys where idempotency_key = 'mirror-2'`, "-")
			}},
		{name: "a release-1 reference", pairs: []string{mirrorPair("refs", "refs")}, side: "comment", source: "refs", twin: "refs", writes: 1,
			sql: []string{`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '{M1}', 'issue', '{issue}')`}},
		{name: "a release-1 reference's excerpt", pairs: []string{mirrorPair("refs", "refs")}, side: "comment", source: "refs", twin: "refs", writes: 1,
			sql: []string{`update refs set excerpt_text = 'Five' where from_kind = 'comment' and from_id = '{M1}'`}},
		{name: "a release-1 delete of the reference", pairs: []string{mirrorPair("refs", "refs")}, side: "comment", source: "refs", twin: "refs", writes: 1,
			sql: []string{`delete from refs where from_kind = 'comment' and from_id = '{M1}'`}},
		{name: "a release-1 pin of a moved post", pairs: []string{mirrorPair("user_issue_state", "user_issue_state")}, side: "comment",
			source: "user_issue_state", twin: "user_issue_state", writes: 1,
			sql: []string{`update user_issue_state set dismissed = dismissed || jsonb_build_array('pinned_items:comment:{M1}') where login = 'alice'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the message pin beside it", `select (dismissed ? 'pinned_items:message:{M1}')::text from user_issue_state where login = 'alice'`, "true")
			}},
		{name: "a release-1 unpin of the moved post", pairs: []string{mirrorPair("user_issue_state", "user_issue_state")}, side: "comment",
			source: "user_issue_state", twin: "user_issue_state", writes: 1,
			sql: []string{`update user_issue_state set dismissed = dismissed - 'pinned_items:comment:{M1}' where login = 'alice'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the message pin beside it", `select (dismissed ? 'pinned_items:message:{M1}')::text from user_issue_state where login = 'alice'`, "false")
			}},
		{name: "a release-1 question answered by a moved post", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "comment",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`insert into word_questions (source, text_key, person, project, written_at, day, answers, state)
				values ('define', 'define:mirror-2', 'bob', 'MIRROR', now(), current_date, 'comment:{M1}', 'pending')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the twin question", `select answers from word_questions where text_key = 'define:mirror-2:message'`, "message:"+w.ids["M1"])
			}},
		{name: "a release-1 verdict on the question", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "comment",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`update word_questions set state = 'done', verdict = 'none' where text_key = 'define:mirror-2'`}},
		{name: "a release-1 delete of the question", pairs: []string{mirrorPair("word_questions", "word_questions")}, side: "comment",
			source: "word_questions", twin: "word_questions", writes: 1,
			sql: []string{`delete from word_questions where text_key = 'define:mirror-2'`}},
	}
	for _, queue := range mirrorOwedQueues {
		pair := mirrorPair(queue, queue)
		steps = append(steps,
			mirrorStep{name: "a release-1 mark of " + queue, pairs: []string{pair}, side: "comment", source: queue, twin: queue, writes: 1,
				sql: []string{`insert into ` + queue + ` (kind, id, enqueued_at) values ('comment', '{MQ}', now() - interval '2 hours')
					on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at`}},
			mirrorStep{name: "a release-1 mark of " + queue + " again", pairs: []string{pair}, side: "comment", source: queue, twin: queue, writes: 1,
				sql: []string{`update ` + queue + ` set enqueued_at = now() where kind = 'comment' and id = '{MQ}'`}},
			mirrorStep{name: "a release-1 settle of " + queue, pairs: []string{pair}, side: "comment", source: queue, twin: queue, writes: 1,
				sql: []string{`delete from ` + queue + ` where kind = 'comment' and id = '{MQ}'`}},
		)
	}
	return steps
}

// mirrorPlanRows are the rows of the plan beside each pair's writes: role posts and their owner,
// answers to carried attempts, direct replies, and a reply's mentions deciding its message target.
func mirrorPlanRows() []mirrorStep {
	messages, mentions := mirrorPair("messages", "comments"), mirrorPair("messages", "comment_mentions")
	deliveries := mirrorPair("message_deliveries", "comment_deliveries")
	return []mirrorStep{
		{name: "a base role post no attempt has brought to a session", pairs: []string{messages, deliveries, mentions}, side: "message",
			source: "messages", twin: "comments", writes: 1,
			sql: []string{
				`insert into messages (id, author, body, target) values ('{P}', '{alice}', 'To the role.', 'role:moved-role')`,
				`insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
					select '{P}', post_attempt, 'role:moved-role', comment_attempt, 'steer', '', 'pending'
					from public.reserve_post_attempt('{P}', 'role:moved-role')`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the role post's owner and mark", `select coalesce(direct_session_id, '-') || ' ' || carried_role from comments where id = '{P}'`, "- role:moved-role")
				w.expect(t, "the pending attempt's session", `select coalesce(session_id, '-') from comment_deliveries where comment_id = '{P}' and attempt = 1`, "-")
			}},
		{name: "a release-1 pending attempt to the role with no session yet", pairs: []string{deliveries}, side: "comment",
			source: "comment_deliveries", twin: "message_deliveries", writes: 1,
			sql: []string{`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
				select '{P}', 'role:moved-role', comment_attempt, post_attempt, 'steer', null, 'pending'
				from public.reserve_post_attempt('{P}', 'role:moved-role')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the message side's default session", `select '[' || session_id || ']' from message_deliveries where message_id = '{P}' and attempt = 2`, "[]")
			}},
		{name: "a base role thread's head", pairs: []string{messages}, side: "message", source: "messages", twin: "comments", writes: 1,
			sql: []string{
				`insert into messages (id, author, body, target) values ('{H}', '{alice}', 'Who holds the role?', 'role:moved-role')`,
				`insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
					select '{H}', post_attempt, 'role:moved-role', comment_attempt, 'steer', '', 'pending'
					from public.reserve_post_attempt('{H}', 'role:moved-role')`,
			}},
		{name: "a session's answer in the role thread before the head takes its owner", pairs: []string{messages}, side: "message",
			source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, author, body, target, in_reply_to) values ('{A1}', '{s1}', 'I do.', 'role:moved-role', '{H}')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the early answer's owner and mark", `select coalesce(direct_session_id, '-') || ' ' || carried_role || ' ' || reply_to::text
					from comments where id = '{A1}'`, "- role:moved-role "+w.ids["H"])
			}},
		{name: "the base relay names the head's session", pairs: []string{deliveries}, side: "message", source: "message_deliveries",
			twin: "comment_deliveries", writes: 1,
			sql: []string{`update message_deliveries set session_id = 's1', state = 'sent', envelope_id = 'env-h-1' where message_id = '{H}' and attempt = 1`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the head's and the early answer's owners", `select string_agg(direct_session_id, ' ' order by id) from comments where id in ('{H}', '{A1}')`, "s1 s1")
				w.expect(t, "the owner moves the census restates", `select count(*)::text from comment_owner_moves where comment_id in ('{H}', '{A1}')`, "2")
			}},
		{name: "a session's answer in the role thread after the head takes its owner", pairs: []string{messages}, side: "message",
			source: "messages", twin: "comments", writes: 1,
			sql: []string{`insert into messages (id, author, body, target, in_reply_to) values ('{A3}', '{s1}', 'Done.', 'role:moved-role', '{H}')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the late answer's owner and mark", `select direct_session_id || ' ' || carried_role from comments where id = '{A3}'`, "s1 role:moved-role")
			}},
		{name: "a release-1 answer to a carried attempt", pairs: []string{messages, deliveries}, side: "comment", source: "comments", twin: "messages", writes: 1,
			sql: []string{
				`insert into comments (id, author, body, reply_to, answers, direct_session_id, send_key_form) values ('{RA}', '{s1}', 'Answered.', '{DM}', '{DM}', 's1', 'message')`,
				`update comment_deliveries set reply_id = '{RA}' where comment_id = '{DM}' and attempt = 1`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the answer's message target", `select target from messages where id = '{RA}'`, "session:s1")
				w.expect(t, "the message side's reply", `select reply_id::text from message_deliveries where message_id = '{DM}' and attempt = 1`, w.ids["RA"])
			}},
		{name: "a release-1 follow-up in the moved direct conversation", pairs: []string{messages}, side: "comment", source: "comments",
			twin: "messages", writes: 1,
			sql: []string{`insert into comments (id, author, body, reply_to, direct_session_id, send_key_form) values ('{RF}', '{s1}', 'And one more #b-1 thing.', '{DM}', 's1', 'message')`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the follow-up's message", `select target || ' ' || in_reply_to::text from messages where id = '{RF}'`, "session:s1 "+w.ids["DM"])
				w.expect(t, "the follow-up's reference queues", `select string_agg(kind, ' ' order by kind) from refs_grammar_owed where id = '{RF}'`, "comment")
			}},
		{name: "the follow-up's references stay on the comment side", side: "comment", source: "comment_block_refs",
			twin: "message_block_refs", writes: 0,
			sql: []string{
				`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('{RF}', 'b1', 'comment/{RF}#b1', 'issue', '{issue}')`,
				`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '{RF}', 'issue', '{issue}')`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the follow-up's references on the message side", `select count(*)::text from refs where from_kind = 'message' and from_id = '{RF}'`, "0")
			}},
		{name: "a person's release-1 reply that mentions the thread's session", pairs: []string{messages, deliveries}, side: "comment",
			source: "comments", twin: "messages", writes: -1,
			sql: []string{
				`insert into comments (id, issue_key, author, body, reply_to, answers) values ('{R2}', '{issue}', '{bob}', '@s1 look.', '{M1}', '{M1}')`,
				`insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ('{R2}', 'session:s1', 'steer', 's1')`,
				`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
					select '{R2}', 'session:s1', comment_attempt, post_attempt, 'steer', 's1', 'pending'
					from public.reserve_post_attempt('{R2}', 'session:s1')`,
				`insert into events (issue_key, seq, type, actor, payload, notify)
					values ('{issue}', (select coalesce(max(seq), 0) + 1 from events where issue_key = '{issue}'), 'comment.created', '{bob}',
					        jsonb_build_object('id', '{R2}'), false)`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the reply's message target", `select target from messages where id = '{R2}'`, "session:s1")
				w.expect(t, "the reply's message attempts", `select string_agg(attempt || ' ' || session_id, ',') from message_deliveries where message_id = '{R2}'`, "1 s1")
			}},
		{name: "the same reply with a second session mention", pairs: []string{deliveries, mentions}, side: "comment", source: "comment_mentions",
			twin: "messages", writes: 1,
			sql: []string{
				`insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ('{R2}', 'session:s2', 'steer', 's2')`,
				`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
					select '{R2}', 'session:s2', comment_attempt, post_attempt, 'steer', 's2', 'pending'
					from public.reserve_post_attempt('{R2}', 'session:s2')`,
			},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the reply's message target", `select coalesce(target, '-') from messages where id = '{R2}'`, "-")
				w.expect(t, "the reply's retained message attempts", `select string_agg(attempt || '=' || comment_target || ':' || comment_attempt,
					',' order by attempt) from message_deliveries where message_id = '{R2}'`, "1=session:s1:1,2=session:s2:1")
			}},
		{name: "the second mention deleted", pairs: []string{deliveries, mentions}, side: "comment", source: "comment_mentions", twin: "messages", writes: 1,
			sql: []string{`delete from comment_mentions where comment_id = '{R2}' and target = 'session:s2'`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the reply's message target", `select target from messages where id = '{R2}'`, "session:s1")
				w.expect(t, "the reply's retained message attempts", `select string_agg(attempt || '=' || comment_target || ':' || comment_attempt,
					',' order by attempt) from message_deliveries where message_id = '{R2}'`, "1=session:s1:1,2=session:s2:1")
			}},
		{name: "the same mention added by an edit", side: "comment", source: "comment_mentions", twin: "messages", writes: 0,
			sql: []string{`insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
				values ('{R2}', 'session:s2', 'steer', 's2', now())`},
			check: func(t *testing.T, w *mirrorWorld) {
				w.expect(t, "the reply's message target", `select target from messages where id = '{R2}'`, "session:s1")
			}},
	}
}

// mirrorBeforeTheCopy is a database migrated through the base's newest migration that holds the
// issue the moved-post tests post on, ready for the base's writes before this release migrates it.
func mirrorBeforeTheCopy(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write the issue the posts are on: %v", err)
		}
	}
	return database
}

// TestABaseWriteToAMessageTheCopyHasNotReachedCarriesItWholeFirst writes one post of each shape the
// base stores as a message, migrates the database through the mirror triggers but not the copy, as
// a deployment stands while its boot runs the copy, and has the base update each message: each
// update carries the whole message, its attempts and its side records, so every pair of
// storetest.MovedPairs but the windows' holds each shape's rows by its rules, as the copy would have
// left them. Production change that fails it: a mirror that carries only the row a base write
// changed, or that writes the comment of a message whose parent, attempts or history the comment
// side lacks.
func TestABaseWriteToAMessageTheCopyHasNotReachedCarriesItWholeFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	if err := database.MigrateThrough(ctx, mirrorTriggersMigration); err != nil {
		t.Fatalf("apply the mirror triggers alone: %v", err)
	}
	var twins int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comments c join messages m using (id)`).Scan(&twins); err != nil {
		t.Fatalf("count the comments of messages: %v", err)
	}
	if twins != 0 {
		t.Fatalf("before any base write %d messages have a comment, want 0: the triggers alone carry nothing", twins)
	}
	for _, id := range shapes.IDs() {
		if _, err := database.Pool.Exec(ctx, `update messages set edited_at = coalesce(edited_at, now()) where id = $1`, id); err != nil {
			shape, _ := shapes.ShapeOf(id)
			t.Fatalf("the base's update of %s (%s): %v", id, shape, err)
		}
	}
	catalog := readMovedCatalog(t, database)
	for _, pair := range storetest.MovedPairs {
		if !slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable) {
			compareMovedPair(t, ctx, database, catalog, pair, shapes)
		}
	}
}

// TestABaseReplyToAMessageTheCopyHasNotReachedCarriesItsParentFirst writes a thread of the base, a
// root with an attempt and a reply to it, migrates the database through the mirror triggers but not
// the copy, and has the base reply to the reply: the mirror carries the reply's parent and the root
// whole before the reply, so the comment's reply_to and answers name comments that exist, and the
// root's attempt is on the comment side. Production change that fails it: a mirror that writes a
// reply's comment before its parent's, which comments_reply_to_fkey and comments_answers_fkey refuse,
// failing the base's reply.
func TestABaseReplyToAMessageTheCopyHasNotReachedCarriesItsParentFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	const root, first, second = "00000000-0000-4000-8000-0000000000c1", "00000000-0000-4000-8000-0000000000c2", "00000000-0000-4000-8000-0000000000c3"
	for _, statement := range []string{
		`insert into messages (id, issue_key, author, body, target) values ('` + root + `', 'MOVED-1', '{"kind":"user","id":"alice"}', 'The root.', 'session:s1')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state) values ('` + root + `', 1, 'steer', 's1', 'env-root-1', 'sent')`,
		`insert into messages (id, issue_key, author, body, target, in_reply_to)
			values ('` + first + `', 'MOVED-1', '{"kind":"session","id":"s1"}', 'The first reply.', 'session:s1', '` + root + `')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the base's thread: %v", err)
		}
	}
	if err := database.MigrateThrough(ctx, mirrorTriggersMigration); err != nil {
		t.Fatalf("apply the mirror triggers alone: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into messages (id, issue_key, author, body, target, in_reply_to)
		values ('`+second+`', 'MOVED-1', '{"kind":"user","id":"alice"}', 'The reply to the reply.', 'session:s1', '`+first+`')`); err != nil {
		t.Fatalf("the base's reply to a reply the copy has not reached: %v", err)
	}
	for _, check := range []struct{ what, query, want string }{
		{"the reply's comment", `select reply_to::text || ' ' || answers::text from comments where id = '` + second + `'`, root + " " + first},
		{"the parent's comment", `select reply_to::text || ' ' || answers::text from comments where id = '` + first + `'`, root + " " + root},
		{"the root's comment", `select moved::text from comments where id = '` + root + `'`, "true"},
		{"the root's attempt", `select state || ' ' || session_id from comment_deliveries where comment_id = '` + root + `' and attempt = 1`, "sent s1"},
	} {
		var got string
		if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil {
			t.Errorf("%s: %v", check.what, err)
			continue
		}
		if got != check.want {
			t.Errorf("%s: %q, want %q", check.what, got, check.want)
		}
	}
}
