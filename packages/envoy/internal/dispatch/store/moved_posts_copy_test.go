package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The copy's migrations, each of one pair, in the order they apply: the messages copy first, the
// embeddings mirror right after it, and the copy of message_block_state after both.
const (
	movedCommentsCopyMigration   = 20261223091200
	movedBlockStateCopyMigration = 20261223091206
	movedCopyLastMigration       = 20261223091227
)

// movedPostsBeforeTheCopy answers a database migrated through the base, holding one post of each
// shape storetest.SeedMessageShapes writes, then through every mirror migration of this release
// that comes before the copy, and the shapes' ids.
func movedPostsBeforeTheCopy(t *testing.T) (*store.Store, storetest.MessageShapes) {
	t.Helper()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the issue the shapes are posted on: %v", err)
		}
	}
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1",
		Login:    "alice",
		Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"},
		Role:     "moved-role",
	})
	if err := database.MigrateThrough(ctx, migrationBelow(t, movedCommentsCopyMigration)); err != nil {
		t.Fatalf("apply this release's migrations before the copy: %v", err)
	}
	return database, shapes
}

// migrationBelow is the newest embedded migration whose version is below version.
func migrationBelow(t *testing.T, version int) int {
	t.Helper()
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	below := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		if number < version && number > below {
			below = number
		}
	}
	if below == 0 {
		t.Fatalf("no embedded migration is below %d", version)
	}
	return below
}

// execUnderTheGuard runs statements in one transaction with the mirroring guard on, as a trigger
// of this release writes, so no pair function carries them to the other side.
func execUnderTheGuard(t *testing.T, ctx context.Context, database *store.Store, statements ...guardedStatement) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write under the guard: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		t.Fatalf("set the mirroring guard: %v", err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write under the guard: %v", err)
	}
}

type guardedStatement struct {
	what string
	sql  string
	args []any
}

func queryOne[T any](t *testing.T, ctx context.Context, database *store.Store, what, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return value
}

// TestTheCopyMakesARowAnEarlierTriggerCarriedEqual leaves, before the copy, comment-side rows as
// a trigger carried them before a later write it did not see (written under the guard): a moved
// post's comment with an earlier body and no mark, an attempt in an earlier state and the mention
// of its target in an earlier mode, a block state and a block of an earlier index with a block
// reference that index held, and a queue's comment row whose message row a settle deleted. After
// the copy each is equal to its message side, the rows the message side no longer holds are gone,
// a mention the pair does not map stands, and every pair but the windows compares equal by its
// rule. The changed index takes the next revision, and the copy owes the texts of its changed
// blocks at it. Production change that fails it: a copy whose conflict clause leaves a stored
// twin as it is, or that deletes no comment-side row.
func TestTheCopyMakesARowAnEarlierTriggerCarriedEqual(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	issueMessage := shapes[storetest.ShapeIssueMessage][0]
	targeted := shapes[storetest.ShapeTargetedAttempts][0]
	cited := shapes[storetest.ShapeCitedBlock][0]
	owed := shapes[storetest.ShapeOwedMark][0]

	carried := func(id string) guardedStatement {
		return guardedStatement{"carry the comment of message " + id, `
			insert into comments (id, issue_key, author, body, created_at, direct_session_id, moved)
			select id, issue_key, author, body, created_at,
			       case when issue_key is null then substring(target from 9) end, true
			from messages where id = $1
			on conflict (id) do nothing`, []any{id}}
	}
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"carry the issue message before its edit", `
			insert into comments (id, issue_key, author, body, created_at, moved)
			select id, issue_key, author, 'The body before its edit.', created_at, false from messages where id = $1`,
			[]any{issueMessage}},
		carried(targeted),
		guardedStatement{"carry an attempt before its failure", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select message_id, (select target from messages where id = $1), attempt, delivery, session_id, 'pending'
			from message_deliveries where message_id = $1 and attempt = 1`, []any{targeted}},
		guardedStatement{"carry the target's mention in an earlier mode", `
			insert into comment_mentions (comment_id, target, delivery)
			select id, target, 'aside' from messages where id = $1`, []any{targeted}},
		guardedStatement{"mention another session on the comment alone", `
			insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s-moved-two', 'btw')`,
			[]any{targeted}},
		carried(cited),
		guardedStatement{"carry an earlier index's block state", `
			insert into comment_block_state (comment_id, revision, next_block, body_sha256)
			values ($1, 1, 2, 'the sum of an earlier body')`, []any{cited}},
		guardedStatement{"carry an earlier index's block", `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1::text || '#b1', 0, 'paragraph', 'sha-earlier', 'An earlier block.', 1, now())`,
			[]any{cited}},
		guardedStatement{"carry an earlier index's block reference", `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
			values ($1::uuid, 'b1', 'comment/' || $1::text || '#b1', 'issue', 'MOVED-2')`, []any{cited}},
		carried(owed),
		guardedStatement{"carry the grammar pass the message owes", `
			insert into refs_grammar_owed (kind, id, enqueued_at)
			select 'comment', id, enqueued_at from refs_grammar_owed where kind = 'message' and id = $1
			on conflict (kind, id) do nothing`, []any{owed}},
		guardedStatement{"settle the message's grammar pass where no trigger sees it", `
			delete from refs_grammar_owed where kind = 'message' and id = $1`, []any{owed}},
	)

	if err := database.MigrateThrough(ctx, movedCopyLastMigration); err != nil {
		t.Fatalf("apply the copy: %v", err)
	}

	if body, moved := queryOne[string](t, ctx, database, "the edited comment's body",
		`select c.body from comments c where c.id = $1`, issueMessage),
		queryOne[bool](t, ctx, database, "the edited comment's mark", `select moved from comments where id = $1`, issueMessage); body != "An issue message." || !moved {
		t.Errorf("after the copy the comment of the issue message has body %q and moved %v, want the message's body %q and moved true", body, moved, "An issue message.")
	}
	if state := queryOne[string](t, ctx, database, "the carried attempt's state",
		`select state from comment_deliveries where comment_id = $1 and attempt = 1`, targeted); state != "failed" {
		t.Errorf("after the copy attempt 1 of the targeted message is %q on the comment side, want the message side's %q", state, "failed")
	}
	if mode := queryOne[string](t, ctx, database, "the mention of the target",
		`select n.delivery from comment_mentions n join messages m on m.id = n.comment_id and m.target = n.target where n.comment_id = $1`,
		targeted); mode != "btw" {
		t.Errorf("after the copy the mention of the targeted message's target has mode %q, want its first attempt's %q", mode, "btw")
	}
	if others := queryOne[int](t, ctx, database, "the mention the pair does not map",
		`select count(*) from comment_mentions where comment_id = $1 and target = 'session:s-moved-two'`, targeted); others != 1 {
		t.Errorf("after the copy the targeted message's comment holds %d mentions of session:s-moved-two, want its own one: the pair maps the message's target alone", others)
	}
	if refs := queryOne[int](t, ctx, database, "the earlier index's block reference",
		`select count(*) from comment_block_refs where comment_id = $1 and to_id = 'MOVED-2'`, cited); refs != 0 {
		t.Errorf("after the copy the cited message's comment keeps a block reference to MOVED-2, which the message side does not hold")
	}
	if queued := queryOne[int](t, ctx, database, "the settled grammar pass's comment row",
		`select count(*) from refs_grammar_owed where kind = 'comment' and id = $1`, owed); queued != 0 {
		t.Errorf("after the copy refs_grammar_owed still owes the comment of a message whose own row a settle deleted")
	}

	var revision int
	var equal bool
	if err := database.Pool.QueryRow(ctx, `
		select s.revision, s.body_sha256 is not distinct from m.body_sha256
		from comment_block_state s join message_block_state m on m.message_id = s.comment_id
		where s.comment_id = $1`, cited).Scan(&revision, &equal); err != nil {
		t.Fatalf("read the cited message's comment block state: %v", err)
	}
	if !equal {
		t.Errorf("after the copy the cited message's comment block state holds another body sum than its message's")
	}
	if revision != 2 {
		t.Errorf("after the copy changed the earlier index's body the comment's revision is %d, want 2, the next after the carried 1", revision)
	}
	if changed := queryOne[int](t, ctx, database, "the changed block's revision",
		`select changed_revision from comment_blocks where comment_id = $1 and block_id = 'b1'`, cited); changed != revision {
		t.Errorf("after the copy changed block b1 records revision %d, want the copy's %d", changed, revision)
	}
	var owedSum string
	var blocks []byte
	if err := database.Pool.QueryRow(ctx, `
		select body_sha256, blocks from comment_block_texts_owed where comment_id = $1 and revision = $2`, cited, revision).Scan(&owedSum, &blocks); err != nil {
		t.Fatalf("read the texts the copy owes of revision %d of the cited message: %v", revision, err)
	}
	var listed []struct {
		BlockID    string  `json:"block_id"`
		TextSHA256 *string `json:"text_sha256"`
	}
	if err := json.Unmarshal(blocks, &listed); err != nil {
		t.Fatalf("decode the owed blocks %s: %v", blocks, err)
	}
	var ids []string
	for _, block := range listed {
		text := "null"
		if block.TextSHA256 != nil {
			text = *block.TextSHA256
		}
		ids = append(ids, block.BlockID+"="+text)
	}
	slices.Sort(ids)
	if want := []string{"b1=sha-b1", "b2=sha-b2", "b3=null"}; !slices.Equal(ids, want) {
		t.Errorf("the copy owes the texts of blocks %v at revision %d, want %v: the changed b1, the new b2 and the removed b3", ids, revision, want)
	}
	if owedSum != queryOne[string](t, ctx, database, "the cited message's body sum",
		`select encode(sha256(convert_to(body, 'UTF8')), 'hex') from messages where id = $1`, cited) {
		t.Errorf("the owed texts of revision %d hold the body sum %s, not the sum of the body at the copy", revision, owedSum)
	}

	catalog := readMovedCatalog(t, database)
	for _, pair := range storetest.MovedPairs {
		if slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			continue
		}
		compareMovedPair(t, ctx, database, catalog, pair, shapes)
	}
}

// movedMessageSideAudits are the triggers TestTheCopyWritesNoMessageSideRow installs: each counts
// a write of a message-side row of a pair into moved_copy_audit, where a message-side row of a
// table that also holds comment-side rows is the one its condition names, and an update counts
// only where it changes what the pair maps.
var movedMessageSideAudits = []struct{ table, events, when string }{
	{"messages", "insert or update or delete", ""},
	{"message_deliveries", "insert or update or delete", ""},
	{"message_blocks", "insert or update or delete", ""},
	{"message_block_state", "insert or update or delete", ""},
	{"message_block_refs", "insert or update or delete", ""},
	{"message_send_request_keys", "insert or update or delete", ""},
	{"user_agent_thread_dismissed", "insert or update or delete", ""},
	{"post_body_history", "insert", "new.message_id is not null"},
	{"post_body_history", "delete", "old.message_id is not null"},
	{"post_body_history", "update", "old.message_id is not null or new.message_id is not null"},
	{"going_request_posts", "insert", "new.message_id is not null"},
	{"going_request_posts", "delete", "old.message_id is not null"},
	{"going_request_posts", "update", "old.message_id is not null or new.message_id is not null"},
	{"ask_rewrites", "update", "old.question_message is distinct from new.question_message"},
	{"outbox_role_undelivered_notes", "update", "old.message_id is distinct from new.message_id"},
	{"kept_delivery_expiries", "insert", "new.post_kind = 'message'"},
	{"kept_delivery_expiries", "delete", "old.post_kind = 'message'"},
	{"kept_delivery_expiries", "update", "old.post_kind = 'message' or new.post_kind = 'message'"},
	{"request_keys", "update", "old.recovery->'message_id' is distinct from new.recovery->'message_id'"},
	{"refs", "insert", "new.from_kind = 'message'"},
	{"refs", "delete", "old.from_kind = 'message'"},
	{"refs", "update", "old.from_kind = 'message' or new.from_kind = 'message'"},
	{"user_issue_state", "update", "moved_copy_message_pins(old.dismissed) is distinct from moved_copy_message_pins(new.dismissed)"},
	{"word_questions", "insert", "new.answers like 'message:%'"},
	{"word_questions", "delete", "old.answers like 'message:%'"},
	{"word_questions", "update", "old.answers like 'message:%' or new.answers like 'message:%'"},
	{"embeddings", "insert", "new.kind in ('message_block', 'message')"},
	{"embeddings", "delete", "old.kind in ('message_block', 'message')"},
	{"embeddings", "update", `old.kind in ('message_block', 'message') and
		(old.text_snapshot, old.content_hash, old.covers, old.embedding, old.model, old.embedded_hash, old.embedded_at, old.dead, old.dead_model)
		is distinct from
		(new.text_snapshot, new.content_hash, new.covers, new.embedding, new.model, new.embedded_hash, new.embedded_at, new.dead, new.dead_model)`},
	{"embedding_window_states", "insert", "new.kind = 'message_block'"},
	{"embedding_window_states", "delete", "old.kind = 'message_block'"},
	{"embedding_window_states", "update", "old.kind = 'message_block' or new.kind = 'message_block'"},
}

// movedKeyRecorders are the tables TestTheCopyWritesNoMessageSideRow reads pg_locks from at the
// commit of each copy migration that writes them: the comments copy, the park-and-twin statement
// and the copy of the window states.
var movedKeyRecorders = []string{"comments", "embeddings", "embedding_window_states"}

// TestTheCopyWritesNoMessageSideRow counts, with an audit trigger on each message-side table of
// storetest.MovedPairs, every write of a message-side row the copy migrations make, and finds
// none: each copy runs under the mirroring guard, so no pair function carries its comment-side
// writes back, and the park-and-twin statement changes only the claim of a parked row, which no
// pair maps. At the commit of each copy migration that writes comments, embeddings or window
// states, it reads from pg_locks the message-side meaning_vectors keys the migration's backend
// holds, and finds none: the key triggers return under the guard, so the copy takes no key per
// moved owner. Production change that fails it: a copy that runs with the guard off, or a key
// trigger that takes its key under the guard.
func TestTheCopyWritesNoMessageSideRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	if _, err := database.Pool.Exec(ctx, `
		select embeddings_enqueue_window('message_block', 'message/' || id || '#b1', 'A pending window before the copy.',
		                                 array['message/' || id || '#b1'])
		from messages where issue_key is not null`); err != nil {
		t.Fatalf("write the windows the base leaves pending: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embedding_window_states (kind, owner_key, block_state)
		select 'message_block', 'message/' || id, 'a block state' from messages where issue_key is not null
		on conflict (kind, owner_key) do nothing`); err != nil {
		t.Fatalf("write the window states the base leaves: %v", err)
	}

	setup := []string{
		`create table moved_copy_audit (tbl text not null, op text not null, row_text text)`,
		`create function moved_copy_message_pins(p jsonb) returns text[] language sql immutable as $$
			select array_agg(v order by v) from jsonb_array_elements_text(p) v where v like 'pinned_items:message:%'
		$$`,
		`create function moved_copy_audit() returns trigger language plpgsql as $$
		begin
			insert into moved_copy_audit values (tg_table_name, tg_op,
				case when tg_op = 'DELETE' then row_to_json(old)::text else row_to_json(new)::text end);
			return null;
		end $$`,
		`create table moved_copy_keys (tbl text not null, held integer not null)`,
		`create function moved_copy_keys() returns trigger language plpgsql as $$
		begin
			insert into moved_copy_keys
			select tg_table_name, count(*)::integer
			from pg_locks l
			join (select hashtextextended('meaning_vectors:message_block/message/' || id::text, 0) as k from messages) m
			  on l.classid::bigint = ((m.k >> 32) & 4294967295) and l.objid::bigint = (m.k & 4294967295) and l.objsubid = 1
			where l.locktype = 'advisory' and l.pid = pg_backend_pid();
			return null;
		end $$`,
	}
	for index, audit := range movedMessageSideAudits {
		when := ""
		if audit.when != "" {
			when = "when (" + audit.when + ")"
		}
		setup = append(setup, fmt.Sprintf(`create trigger moved_copy_audit_%d after %s on %s for each row %s execute function moved_copy_audit()`,
			index, audit.events, audit.table, when))
	}
	for _, table := range movedKeyRecorders {
		setup = append(setup, fmt.Sprintf(`create constraint trigger moved_copy_keys_%[1]s after insert or update on %[1]s
			deferrable initially deferred for each row execute function moved_copy_keys()`, table))
	}
	for _, statement := range setup {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the copy's audit: %v\n%s", err, statement)
		}
	}

	if err := database.MigrateThrough(ctx, movedCopyLastMigration); err != nil {
		t.Fatalf("apply the copy: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `select tbl, op, row_text from moved_copy_audit order by tbl, op`)
	if err != nil {
		t.Fatalf("read the audit of message-side writes: %v", err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var table, op, text string
		err := row.Scan(&table, &op, &text)
		return op + " " + table + " " + text, err
	})
	if err != nil {
		t.Fatalf("read the audit of message-side writes: %v", err)
	}
	for _, write := range written {
		t.Errorf("the copy wrote a message-side row: %s", write)
	}

	for _, table := range movedKeyRecorders {
		var recorded, held int
		if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(max(held), 0) from moved_copy_keys where tbl = $1`, table).Scan(&recorded, &held); err != nil {
			t.Fatalf("read the keys held at the commit of the copy of %s: %v", table, err)
		}
		if recorded == 0 {
			t.Errorf("no copy migration wrote %s, so pg_locks was never read at its commit", table)
		}
		if held != 0 {
			t.Errorf("at the commit of a copy migration that wrote %s, its backend held %d message-side meaning_vectors keys, want none: a key trigger took its key under the guard", table, held)
		}
	}
}

// movedCopyPauses are the copy migrations TestAWriteThatCommitsDuringTheCopyIsKept holds inside
// their copy statement, each by its target table and the advisory key the held statement waits on.
var movedCopyPauses = []struct {
	table string
	key   int64
}{{"comments", 7071}, {"comment_block_state", 7072}}

// TestAWriteThatCommitsDuringTheCopyIsKept holds the messages copy, and then the block-state copy,
// inside its copy statement, at its first written row: a trigger only the test installs waits
// there for an advisory key the test holds. While the messages copy waits, a base edit and a base
// delete of two other messages commit; while the block-state copy waits, a base settle of a
// message's block index commits. After the copy each comment stands as the base write left its
// message. Production change that fails it: a copy that reads its source rows without `for
// share`, so it writes the older value its statement's snapshot holds over the mirror's newer one.
func TestAWriteThatCommitsDuringTheCopyIsKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	edited := shapes[storetest.ShapeEdited][0]
	deleted := shapes[storetest.ShapePinned][0]
	settled := shapes[storetest.ShapeGoingPost][0]
	if owes := queryOne[bool](t, ctx, database, "whether the settled message owes its block index",
		`select owed_at is not null from message_block_state where message_id = $1`, settled); !owes {
		t.Fatalf("message %s owes no block index before the copy, so no settle of it can commit during the copy", settled)
	}

	setup := []string{
		`create table moved_copy_pause (tbl text primary key, armed boolean not null)`,
		`create function moved_copy_pause() returns trigger language plpgsql as $$
		declare
			v_key bigint;
		begin
			select (tg_argv[0])::bigint into v_key from moved_copy_pause
			 where tbl = tg_table_name and armed and current_setting('dispatch.mirroring', true) = 'on'
			 for update skip locked;
			if found then
				update moved_copy_pause set armed = false where tbl = tg_table_name;
				perform pg_advisory_xact_lock(v_key);
			end if;
			return new;
		end $$`,
	}
	for _, pause := range movedCopyPauses {
		setup = append(setup,
			fmt.Sprintf(`insert into moved_copy_pause values ('%s', true)`, pause.table),
			fmt.Sprintf(`create trigger moved_copy_pause before insert or update on %s for each row execute function moved_copy_pause('%d')`,
				pause.table, pause.key))
	}
	for _, statement := range setup {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the copy's pause: %v\n%s", err, statement)
		}
	}

	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder of the pauses' keys: %v", err)
	}
	defer func() { _ = holder.Close(ctx) }()
	for _, pause := range movedCopyPauses {
		if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, pause.key); err != nil {
			t.Fatalf("hold the key of the %s copy's pause: %v", pause.table, err)
		}
	}

	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateThrough(ctx, movedCopyLastMigration) }()

	// baseWrite sends a base write on a connection of its own while the copy statement waits at
	// its pause, and answers once the write has committed or waits on a lock the copy holds, which
	// it then takes once the copy commits; the channel carries the write's end.
	var writes []<-chan error
	baseWrite := func(what, sql string, args ...any) {
		t.Helper()
		writer, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect the writer of %s: %v", what, err)
		}
		t.Cleanup(func() { _ = writer.Close(context.Background()) })
		written := make(chan error, 1)
		go func() {
			_, err := writer.Exec(ctx, sql, args...)
			if err != nil {
				err = fmt.Errorf("%s: %w", what, err)
			}
			written <- err
		}()
		writes = append(writes, written)
		pid := writer.PgConn().PID()
		testwait.Until(t, what+" to commit or to wait for the copy", func() (string, bool) {
			if len(written) > 0 {
				return "committed", true
			}
			var wait string
			err := database.Pool.QueryRow(ctx, `select coalesce(wait_event_type, '') from pg_stat_activity where pid = $1`, pid).Scan(&wait)
			return wait, err == nil && wait == "Lock"
		})
	}
	for index, pause := range movedCopyPauses {
		testwait.Until(t, "the "+pause.table+" copy to wait at its pause", func() (bool, bool) {
			var waiting bool
			err := database.Pool.QueryRow(ctx, `
				select exists (select from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = $1 and objsubid = 1)`,
				pause.key).Scan(&waiting)
			return waiting, err == nil && waiting
		})
		if index == 0 {
			baseWrite("the base's edit", `
				with history as (insert into post_body_history (message_id, body, edited_by)
				                 select id, body, author from messages where id = $1)
				update messages set body = 'The text edited during the copy.', edited_at = now() where id = $1`, edited)
			baseWrite("the base's delete", `
				with history as (insert into post_body_history (message_id, body, edited_by)
				                 select id, body, author from messages where id = $1)
				update messages set body = '', deleted_at = now(), deleted_by = author where id = $1`, deleted)
		} else {
			baseWrite("the base's settle", `update message_block_state set owed_at = null where message_id = $1`, settled)
		}
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, pause.key); err != nil {
			t.Fatalf("release the %s copy's pause: %v", pause.table, err)
		}
	}
	if err := testwait.Receive(t, "the copy to commit", migrated); err != nil {
		t.Fatalf("apply the copy: %v", err)
	}
	for _, written := range writes {
		if err := testwait.Receive(t, "a base write to commit", written); err != nil {
			t.Fatalf("commit a base write during the copy: %v", err)
		}
	}

	if body := queryOne[string](t, ctx, database, "the edited comment's body", `select body from comments where id = $1`, edited); body != "The text edited during the copy." {
		t.Errorf("after the copy the comment of the message edited during it reads %q, want the edit's text", body)
	}
	if gone := queryOne[bool](t, ctx, database, "the deleted comment's mark",
		`select deleted_at is not null and body = '' from comments where id = $1`, deleted); !gone {
		t.Errorf("after the copy the comment of the message deleted during it is not deleted")
	}
	if owes := queryOne[bool](t, ctx, database, "the settled comment's block state",
		`select owed_at is not null from comment_block_state where comment_id = $1`, settled); owes {
		t.Errorf("after the copy the comment of the message whose block index was settled during it still owes one")
	}
}

// TestTheCopyCarriesEveryMessage writes, before the copy, messages no writer of the base makes but
// the schema admits: a message with no issue whose target names no session or role, with an attempt
// that reached a session; a message that replies to itself; and two messages that reply to each
// other. After the copy each has its comment: the first with no owner and its raw target as
// carried_role, the others with their answers and no reply_to, since no head starts their thread.
// Production change that fails it: a copy that skips a message the owner rule gives no session or
// role, or one no root reaches, or a copy that fails the boot on either.
func TestTheCopyCarriesEveryMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	// Each write runs under the guard, as a base write before the mirror migrations, so the copy
	// and no mirror carries it.
	write := func(what, sql string, args ...any) string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", what, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var id string
		if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
			t.Fatalf("set the mirroring guard: %v", err)
		}
		if err := tx.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", what, err)
		}
		return id
	}
	unrouted := write("the message to no session or role", `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'To nobody a reader knows.', 'seed-target')
		returning id::text`)
	write("the unrouted message's attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'steer', 's-moved-one', 'sent')
		returning message_id::text`, unrouted)
	self := write("the message that replies to itself", `
		with id as (select gen_random_uuid() as id)
		insert into messages (id, issue_key, author, body, in_reply_to)
		select id.id, 'MOVED-1', '{"kind":"user","id":"alice"}', 'I answer myself.', id.id from id
		returning id::text`)
	first := write("the first of two messages that reply to each other", `
		insert into messages (issue_key, author, body) values ('MOVED-1', '{"kind":"user","id":"alice"}', 'The first of a cycle.')
		returning id::text`)
	second := write("the second of two messages that reply to each other", `
		insert into messages (issue_key, author, body, in_reply_to) values ('MOVED-1', '{"kind":"user","id":"alice"}', 'The second of a cycle.', $1)
		returning id::text`, first)
	write("the cycle's close", `update messages set in_reply_to = $2 where id = $1 returning id::text`, first, second)

	if err := database.MigrateThrough(ctx, movedCopyLastMigration); err != nil {
		t.Fatalf("apply the copy over messages no writer of the base makes: %v", err)
	}
	if missing := queryOne[int](t, ctx, database, "the messages with no comment",
		`select count(*) from messages m where not exists (select from comments c where c.id = m.id)`); missing != 0 {
		t.Errorf("after the copy %d messages have no comment of the same id, want none", missing)
	}
	type carried struct {
		owner, role, answers, replyTo *string
	}
	read := func(id string) carried {
		t.Helper()
		var c carried
		if err := database.Pool.QueryRow(ctx, `
			select direct_session_id, carried_role, answers::text, reply_to::text from comments where id = $1`, id).
			Scan(&c.owner, &c.role, &c.answers, &c.replyTo); err != nil {
			t.Fatalf("read the comment of %s: %v", id, err)
		}
		return c
	}
	if c := read(unrouted); c.owner != nil || c.role == nil || *c.role != "seed-target" {
		t.Errorf("the unrouted message's comment has owner %v and carried_role %v, want no owner and carried_role seed-target",
			movedText(c.owner), movedText(c.role))
	}
	for id, parent := range map[string]string{self: self, first: second, second: first} {
		if c := read(id); c.answers == nil || *c.answers != parent || c.replyTo != nil {
			t.Errorf("the comment of %s in a reply cycle answers %v with reply_to %v, want answers %s and no reply_to",
				id, movedText(c.answers), movedText(c.replyTo), parent)
		}
	}
}

// TestTheCopyOwesNoBlockOfAMovedPost applies the copy of messages, and then every migration
// before the copy of message_block_state, over the shapes, and lists after each the comments
// owed a block index (refs.OwedItemBlocks) and those owed windows (refs.ItemsOwedWindows): none is
// a moved post, so a base tick between the two copies indexes and re-windows no moved owner.
// Production change that fails it: a messages copy that runs with the mirroring guard off, so the
// comments' owed-record triggers owe each inserted comment a block index.
func TestTheCopyOwesNoBlockOfAMovedPost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	for _, through := range []int{movedCommentsCopyMigration, migrationBelow(t, movedBlockStateCopyMigration)} {
		if err := database.MigrateThrough(ctx, through); err != nil {
			t.Fatalf("apply the migrations through %d: %v", through, err)
		}
		owedBlocks, err := refs.OwedItemBlocks(ctx, database.Pool, 1000)
		if err != nil {
			t.Fatalf("list the items owed a block index: %v", err)
		}
		for _, item := range owedBlocks {
			if shape, moved := shapes.ShapeOf(item.ID); moved && item.Kind == refs.ItemKind("comment") {
				t.Errorf("through %d: comment %s (%s) is owed a block index, which the copy of messages must not owe", through, item.ID, shape)
			}
		}
		owedWindows, err := refs.ItemsOwedWindows(ctx, database.Pool, refs.ItemKind("comment"), "", 1000)
		if err != nil {
			t.Fatalf("list the comments owed windows: %v", err)
		}
		for _, id := range owedWindows {
			if shape, moved := shapes.ShapeOf(id); moved {
				t.Errorf("through %d: comment %s (%s) is owed windows, which the copy of messages must not owe", through, id, shape)
			}
		}
		if carried := queryOne[int](t, ctx, database, "the carried comments",
			`select count(*) from comments where id in (select id from messages)`); carried == 0 {
			t.Fatalf("through %d no message is carried to a comment, so nothing shows what the copy owes", through)
		}
	}
}
