package store_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mirrorEmbeddedMigrations is the version of each embedded migration by its name, and every version
// above the base this release stands on, in the order the runner applies them.
func mirrorEmbeddedMigrations(t *testing.T) (map[string]int, []int) {
	t.Helper()
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	named := map[string]int{}
	var versions []int
	for _, entry := range entries {
		base, up := strings.CutSuffix(entry.Name(), ".up.sql")
		digits, name, _ := strings.Cut(base, "_")
		version, err := strconv.Atoi(digits)
		if !up || err != nil {
			continue
		}
		named[name] = version
		if version > storetest.MovedPostsBaseMigration {
			versions = append(versions, version)
		}
	}
	slices.Sort(versions)
	return named, versions
}

// mirrorArmChangingWrites are the base writes of the message-side tables whose mirror returns
// before its gate on an update that keeps the row's mirrored columns: each changes them, so the
// trigger reaches the gate. $1 is a message: the first three point the row at it, a message the
// base wrote before (a person's pins become the one pin of it, so the row holds no pin the copy
// alone would twin); the windows' two write its id into the row and keep the window pending, since
// an embed takes it out of pending, which the park-and-twin statement no longer twins.
var mirrorArmChangingWrites = map[string]string{
	"ask_rewrites":                  `update ask_rewrites set question_message = $1 where question_message is not null`,
	"outbox_role_undelivered_notes": `update outbox_role_undelivered_notes set message_id = $1 where message_id is not null`,
	"user_issue_state": `update user_issue_state set dismissed = jsonb_build_array('pinned_items:message:' || $1)
		where dismissed::text like '%pinned_items:message:%'`,
	"embeddings": `update embeddings set text_snapshot = 'A window the base rewrote beside ' || $1::text
		where kind = 'message_block' and embedded_hash is distinct from content_hash`,
	"embedding_window_states": `update embedding_window_states set block_state = 'written beside ' || $1::text where kind = 'message_block'`,
}

// mirrorArmBaseWrites writes, as the base does, a new message on MOVED-1 and, on every message-side
// table of storetest.MovedPairs, each row the pair's rules name: an update that keeps the row as it
// is, or for a table in mirrorArmChangingWrites its changing write. It answers the rows each
// table's write reached.
func mirrorArmBaseWrites(t *testing.T, ctx context.Context, database *store.Store, message string) map[string]int64 {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `insert into messages (id, issue_key, author, body)
		values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'A base post.')`, message); err != nil {
		t.Fatalf("the base's message %s: %v", message, err)
	}
	written := map[string]int64{}
	for _, pair := range storetest.MovedPairs {
		write, args := mirrorArmChangingWrites[pair.MessageTable], []any{message}
		if write == "" {
			write, args = fmt.Sprintf(`update %[1]s set %[2]s = %[2]s where %[3]s`, pair.MessageTable, mirrorUpdatedColumn(pair.MessageKey), mirrorArmSourceRows(pair)), nil
		}
		tag, err := database.Pool.Exec(ctx, write, args...)
		if err != nil {
			t.Fatalf("the base's write of %s: %v", pair.MessageTable, err)
		}
		written[pair.MessageTable] += tag.RowsAffected()
	}
	return written
}

// mirrorTwins counts the comments that have a message of the same id.
func mirrorTwins(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	return queryOne[int](t, ctx, database, "the twins", `select count(*)::int from comments c join messages m using (id)`)
}

// mirrorArmCommentSideWrite is a base write of one comment-side table for the twin of message
// {M}, and the read of the message side that its mirror makes answer want.
type mirrorArmCommentSideWrite struct {
	table, write, read, want string
}

// mirrorArmCommentSideWrites are the comment-side writes of row (ii): a comment reply in the moved
// thread, and one write of each table that holds both sides of a pair, the windows' two among them.
func mirrorArmCommentSideWrites() []mirrorArmCommentSideWrite {
	writes := []mirrorArmCommentSideWrite{
		{"comments",
			`insert into comments (id, issue_key, author, body, reply_to) values ('{R}', 'MOVED-1', '{"kind":"user","id":"bob"}', 'A comment reply.', '{M}')`,
			`select coalesce((select in_reply_to::text from messages where id = '{R}'), 'none')`, "{M}"},
		{"comment_mentions",
			`insert into events (issue_key, seq, type, actor, payload, notify)
				values ('MOVED-1', 99001, 'comment.created', '{"kind":"user","id":"bob"}', '{"id":"{R}"}', false);
			 insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ('{R}', 'session:s1', 'steer', 's1')`,
			`select coalesce((select target from messages where id = '{R}'), 'none')`, "session:s1"},
		{"comment_deliveries",
			`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, session_id, state)
			 select '{M}', 'session:s1', comment_attempt, post_attempt, 'steer', 's1', 'pending'
			 from public.reserve_post_attempt('{M}', 'session:s1')`,
			`select coalesce((select state from message_deliveries where message_id = '{M}' and attempt = 2), 'none')`, "pending"},
		{"comment_blocks",
			`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
				values ('{M}', 'b9', 'comment/{M}#b9', 0, 'paragraph', 'sha-arm', 'A block.', null, 1, now())`,
			`select count(*)::text from message_blocks where message_id = '{M}' and block_id = 'b9'`, "1"},
		{"comment_block_state",
			`update comment_block_state set body_sha256 = 'arm-state', owed_at = null where comment_id = '{M}'`,
			`select coalesce(body_sha256, 'none') from message_block_state where message_id = '{M}'`, "arm-state"},
		{"comment_block_refs",
			`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('{M}', 'b9', 'comment/{M}#b9', 'issue', 'MOVED-1')`,
			`select count(*)::text from message_block_refs where message_id = '{M}' and block_id = 'b9'`, "1"},
		{"user_agent_comment_thread_dismissed",
			`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ('{M}', 'carol', now())`,
			`select count(*)::text from user_agent_thread_dismissed where message_id = '{M}' and login = 'carol'`, "1"},
		{"comment_send_request_keys",
			`insert into comment_send_request_keys (comment_id, send_request_key) values ('{M}', 'arm-send')`,
			`select coalesce(send_request_key, 'none') from message_send_request_keys where message_id = '{M}'`, "arm-send"},
		{"post_body_history",
			`insert into post_body_history (comment_id, body, edited_by, edited_at) values ('{M}', 'An earlier body.', '{"kind":"user","id":"bob"}', '2026-12-02T00:00:00Z')`,
			`select count(*)::text from post_body_history where message_id = '{M}' and edited_at = '2026-12-02T00:00:00Z'`, "1"},
		{"going_request_posts",
			`insert into going_request_posts (request_id, comment_id) values ('{G}', '{M}')`,
			`select count(*)::text from going_request_posts where request_id = '{G}' and message_id = '{M}'`, "1"},
		{"item_person_mentions",
			`insert into item_person_mentions (comment_id, login, writer) values ('{M}', 'carol', '{"kind":"user","id":"bob"}')`,
			`select count(*)::text from item_person_mentions where message_id = '{M}' and login = 'carol'`, "1"},
		{"ask_rewrites",
			`insert into ask_rewrites (ask_id, run, state, asked_by, original, question_comment)
				values ('{ASK}', gen_random_uuid(), 'rewriting', '{"kind":"session","id":"s1"}', '{}', '{M}')`,
			`select coalesce(question_message::text, 'none') from ask_rewrites where ask_id = '{ASK}'`, "{M}"},
		{"outbox_role_undelivered_notes",
			`insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at, posted_at, comment_id)
				values (900003, 'moved-role', 'MOVED-1', 'comment.created', 1, 'expired', now(), now(), '{M}')`,
			`select coalesce(message_id::text, 'none') from outbox_role_undelivered_notes where event_id = 900003`, "{M}"},
		{"kept_delivery_expiries",
			`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ('env-arm', 'moved-role', 'comment', '{M}')`,
			`select count(*)::text from kept_delivery_expiries where envelope_id = 'env-arm' and post_kind = 'message' and post_id = '{M}'`, "1"},
		{"refs",
			`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '{M}', 'issue', 'MOVED-1')`,
			`select count(*)::text from refs where from_kind = 'message' and from_id = '{M}' and to_kind = 'issue' and to_id = 'MOVED-1'`, "1"},
		{"user_issue_state",
			`insert into user_issue_state (login, issue_key, dismissed) values ('carol', 'MOVED-1', jsonb_build_array('pinned_items:comment:{M}'))`,
			`select (dismissed ? 'pinned_items:message:{M}')::text from user_issue_state where login = 'carol'`, "true"},
		{"word_questions",
			`insert into word_questions (source, text_key, person, project, written_at, day, answers, state)
				values ('define', 'define:arm', 'bob', 'MOVED', now(), current_date, 'comment:{M}', 'pending')`,
			`select coalesce((select answers from word_questions where text_key = 'define:arm:message'), 'none')`, "message:{M}"},
	}
	for _, queue := range mirrorOwedQueues {
		writes = append(writes, mirrorArmCommentSideWrite{queue,
			`insert into ` + queue + ` (kind, id, enqueued_at) values ('comment', '{M}', '2026-12-01T00:00:00Z')
				on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at`,
			`select coalesce((select enqueued_at = '2026-12-01T00:00:00Z' from ` + queue + ` where kind = 'message' and id = '{M}')::text, 'none')`, "true"})
	}
	return append(writes,
		mirrorArmCommentSideWrite{"embeddings",
			`select embeddings_enqueue_window('comment_block', 'comment/{M}#b9', 'A window the base writes.', array['b9'])`,
			`select count(*)::text from embeddings where kind = 'message_block' and id = 'message/{M}#b9'`, "1"},
		mirrorArmCommentSideWrite{"embedding_window_states",
			`insert into embedding_window_states (kind, owner_key, block_state, written_at) values ('comment_block', 'comment/{M}', 'arm', '2026-12-01T00:00:00Z')
				on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at`,
			`select count(*)::text from embedding_window_states where kind = 'message_block' and owner_key = 'message/{M}' and block_state = 'arm'`, "1"},
	)
}

// mirrorArmMessage is the new message of a pair's case: the one the selected write of messages to
// comments inserts, or the one the base writes first for a write that points rows at it.
const mirrorArmMessage = "00000000-0000-4000-8000-0000000000e1"

// mirrorArmPointsAtTheMessage reports whether pair's selected write points rows at
// mirrorArmMessage, which the base then writes first, in a committed transaction of its own.
func mirrorArmPointsAtTheMessage(pair storetest.MovedPair) bool {
	_, changing := mirrorArmChangingWrites[pair.MessageTable]
	return changing && !slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable)
}

func mirrorArmSourceRows(pair storetest.MovedPair) string {
	if mirrorPairKey(pair) == "messages to comment_mentions" {
		return `target is not null and exists (select from message_deliveries d where d.message_id = messages.id)`
	}
	return pair.Rows.Message
}

// mirrorArmSelectedWrite is the one statement a case of (iii), (iii-b) and (iv) makes in its
// measured transaction, on pair's message side alone: for messages to comments an insert of
// mirrorArmMessage, for a table of mirrorArmChangingWrites its changing write, and otherwise an
// update that keeps each row the pair's rules name as it is. It returns the key of each row it
// wrote, as the comparison of the pair keys the row (mirrorArmKeyOf).
func mirrorArmSelectedWrite(pair storetest.MovedPair) string {
	write, changing := mirrorArmChangingWrites[pair.MessageTable]
	switch {
	case mirrorPairKey(pair) == "messages to comments":
		write = `insert into messages (id, issue_key, author, body) values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'A base post.')`
	case !changing:
		write = fmt.Sprintf(`update %[1]s set %[2]s = %[2]s where %[3]s`, pair.MessageTable, mirrorUpdatedColumn(pair.MessageKey), mirrorArmSourceRows(pair))
	}
	return write + ` returning ` + mirrorArmKeyOf(pair.MessageKey)
}

// mirrorArmKeyOf is a row's key expressions as one text, which a written row returns and the
// comparison of its pair selects the row and its twin by.
func mirrorArmKeyOf(key []string) string {
	return `array_to_string(array[` + movedKeyText(key) + `]::text[], '|', '')`
}

// mirrorArmWrite makes pair's selected write through q, with mirrorArmMessage as $1 where the
// write names it, and answers the key of each row it wrote. It fails no test, so the writer's
// goroutine of (iii-b) calls it.
func mirrorArmWrite(ctx context.Context, q movedQuerier, pair storetest.MovedPair) ([]string, error) {
	write := mirrorArmSelectedWrite(pair)
	var args []any
	if strings.Contains(write, "$1") {
		args = append(args, mirrorArmMessage)
	}
	rows, err := q.Query(ctx, write, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// mirrorArmWrote fails t where pair's selected write failed or changed no row, which fires no
// trigger, and answers the keys it wrote.
func mirrorArmWrote(t *testing.T, pair storetest.MovedPair, keys []string, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatalf("the base's write of %s: %v", pair.MessageTable, err)
	}
	if len(keys) == 0 {
		t.Fatalf("the base's write of %s changed no row, so it fired no trigger", pair.MessageTable)
	}
	return keys
}

// mirrorArmAgrees reads, through q, the rows the selected write wrote, by keys, and holds each with
// its twin to pair's rules (compareMovedPairOn): the mapped effect of the write's entry point.
func mirrorArmAgrees(t *testing.T, ctx context.Context, q movedQuerier, catalog map[string]map[string]bool,
	pair storetest.MovedPair, shapes storetest.MessageShapes, keys []string) {
	t.Helper()
	quoted := make([]string, len(keys))
	for index, key := range keys {
		quoted[index] = "'" + strings.ReplaceAll(key, "'", "''") + "'"
	}
	written := strings.Join(quoted, ", ")
	narrowed := pair
	narrowed.Rows.Message = fmt.Sprintf("(%s) and %s in (%s)", pair.Rows.Message, mirrorArmKeyOf(pair.MessageKey), written)
	narrowed.Rows.Comment = fmt.Sprintf("(%s) and %s in (%s)", pair.Rows.Comment, mirrorArmKeyOf(pair.CommentKey), written)
	rows, err := q.Query(ctx, fmt.Sprintf(`select count(*)::int from %s where %s`, pair.MessageTable, narrowed.Rows.Message))
	if err != nil {
		t.Fatalf("count the written rows of %s: %v", pair.MessageTable, err)
	}
	held, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("count the written rows of %s: %v", pair.MessageTable, err)
	}
	if held != len(keys) {
		t.Errorf("%s: the message side holds %d of the %d rows the base's write wrote, so the comparison misses some", mirrorPairKey(pair), held, len(keys))
	}
	compareMovedPairOn(t, ctx, q, catalog, narrowed, shapes)
}

// mirrorArmCase is the database of one pair's case of (iii), (iii-b) and (iv): the template of the
// migration before the arm, holding the issue, the seeded shapes and, where pair's write points
// rows at it, mirrorArmMessage, each written by the base in a committed transaction while the
// mirror is unarmed.
func mirrorArmCase(t *testing.T, beforeArm int, pair storetest.MovedPair) (*store.Store, storetest.MessageShapes) {
	t.Helper()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, beforeArm)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the issue the posts are on: %v", err)
		}
	}
	shapes := storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	if mirrorArmPointsAtTheMessage(pair) {
		if _, err := database.Pool.Exec(ctx, `insert into messages (id, issue_key, author, body)
			values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'The message the write points at.')`, mirrorArmMessage); err != nil {
			t.Fatalf("the base's message %s: %v", mirrorArmMessage, err)
		}
	}
	return database, shapes
}

// mirrorArmCarryTheOwners has the base write every message once the mirror is armed, which carries
// each whole, so each window's owner has the moved comment a windows mirror writes a twin under.
func mirrorArmCarryTheOwners(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `update messages set id = id`); err != nil {
		t.Fatalf("the base's write that carries every message whole: %v", err)
	}
}

// mirrorCarryArmLockKey is the arm namespace recorded beside the other advisory lock namespaces.
const mirrorCarryArmLockKey = store.MirrorCarryArmNamespace

// mirrorArmKeyHeld reads the modes in which the reader's own transaction holds the arm's key: the
// arm namespace, $1, and its second key, zero.
const mirrorArmKeyHeld = `select coalesce(string_agg(mode, ',' order by mode), 'none') from pg_locks
	where locktype = 'advisory' and objsubid = 2 and classid::bigint = $1::bigint and objid = 0
	and granted and pid = pg_backend_pid()`

// mirrorArmQueuedBehind reports whether a backend queues behind the writer $1.
const mirrorArmQueuedBehind = `select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`

// mirrorArmState reads the arm: armed, or unarmed with a backend queued behind the writer $1,
// which before the arm only the arm migration can be, or unarmed.
const mirrorArmState = `select case when (select armed from mirror_carry_armed) then 'armed'
	when (` + mirrorArmQueuedBehind + `) then 'waiting behind the writer'
	else 'unarmed' end`

// mirrorArmTableLocks reads each lock the reader's own transaction holds on mirror_carry_armed.
const mirrorArmTableLocks = `select coalesce(string_agg(locktype || ' ' || mode, ',' order by locktype, mode), 'none')
	from pg_locks where pid = pg_backend_pid() and relation = 'mirror_carry_armed'::regclass`

// TestNoMirrorCarriesBeforeItsArm holds the mirror to its arm (mirror_carry_arm), the migration
// before which no mirror makes a twin and at which every mirror trigger stands, and every
// message-side entry point of storetest.MovedPairs to the gate (mirror_armed). (i) It applies this
// release's migrations one at a time through the arm, and after each the base writes a new message
// and every row of every message-side table the pairs name: before the arm no comment has a
// message of its id, at the arm every mirror trigger stands, and the arm's writes make twins. (ii)
// Right after the arm, the base carries a message whole, then writes on the comment side for that
// twin a comment reply in the moved thread and a row of each table that holds both sides of a
// pair: in the writer's transaction each reaches the message side. Each pair, named by
// mirrorPairKey, has a case of its own in each of three schedules, whose measured transaction
// makes that pair's message-side write alone (mirrorArmSelectedWrite): (iii) made while unarmed
// and still open, it holds the arm's key shared and the arm stays unarmed with the arm migration
// queued behind it, and once it commits the copy leaves its rows and their twins equal; (iii-b)
// made while the test holds the arm's key, it queues behind the key, and once the test arms and
// commits it reads the row again and writes the twins; (iv) made once armed, it writes the twins in
// its own transaction, holds no arm key and holds on mirror_carry_armed only the lock of a plain
// read. A windows pair's owner first has its moved comment, since a windows mirror writes no twin
// while the owner has none. Production change that fails it: a mirror function that carries before
// the arm, or an entry point that skips the gate; a mirror trigger whose migration sorts after the
// arm; a gate that takes no shared key (the arm then commits while the write is open, and a
// message the write inserted has no comment after the copy), or does not read the row again
// after it, or that takes the key or a locking read once armed.
func TestNoMirrorCarriesBeforeItsArm(t *testing.T) {
	t.Parallel()
	named, versions := mirrorEmbeddedMigrations(t)
	arm := named["mirror_carry_arm"]
	if arm == 0 {
		t.Fatal("the embedded migrations lack mirror_carry_arm")
	}
	beforeArm := versions[slices.Index(versions, arm)-1]

	t.Run("i", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := mirrorBeforeTheCopy(t)
		storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
			IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
		})
		for index, version := range versions {
			if version > arm {
				break
			}
			if err := database.MigrateThrough(ctx, version); err != nil {
				t.Fatalf("apply migration %d: %v", version, err)
			}
			written := mirrorArmBaseWrites(t, ctx, database, fmt.Sprintf("00000000-0000-4000-8000-%012d", 900+index))
			twins := mirrorTwins(t, ctx, database)
			if version < arm {
				if twins != 0 {
					t.Fatalf("after migration %d, before the arm (%d), the base's writes made %d twins: a mirror carries before its arm", version, arm, twins)
				}
				continue
			}
			for _, table := range slices.Sorted(maps.Keys(written)) {
				if written[table] == 0 {
					t.Errorf("at the arm the base's write of %s reached no row, so it fired no trigger", table)
				}
			}
			if twins == 0 {
				t.Errorf("after the arm (%d) the base's writes made no twin, so the writes before it prove nothing", arm)
			}
			standing := mirrorTriggersOn(t, ctx, database, mirrorWrittenTables())
			for _, name := range slices.Sorted(maps.Keys(mirrorSortedTriggers)) {
				if _, ok := standing[name]; !ok && mirrorSortedTriggers[name].sort == sortedMirror {
					t.Errorf("at the arm (%d) the mirror %s is absent: a base write of its table for a twin made from the arm on is never carried", arm, name)
				}
			}
		}
	})

	t.Run("ii", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := mirrorBeforeTheCopy(t)
		names := strings.NewReplacer(
			"{M}", "00000000-0000-4000-8000-0000000000f1",
			"{R}", "00000000-0000-4000-8000-0000000000f2",
			"{G}", "00000000-0000-4000-8000-0000000000f3",
			"{ASK}", "00000000-0000-4000-8000-0000000000f4",
		)
		for _, statement := range []string{
			`insert into messages (id, issue_key, author, body, target) values ('{M}', 'MOVED-1', '{"kind":"user","id":"alice"}', 'The root.', 'session:s1')`,
			`insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state) values ('{M}', 1, 'steer', 's1', 'env-root-1', 'sent')`,
			`insert into going_requests (id, author, project, words, ends_at) values ('{G}', '{"kind":"user","id":"alice"}', 'MOVED', 'words', now() + interval '1 day')`,
			`insert into asks (id, issue_key, author, question) values ('{ASK}', 'MOVED-1', '{"kind":"session","id":"s1"}', 'Ship it?')`,
		} {
			if _, err := database.Pool.Exec(ctx, names.Replace(statement)); err != nil {
				t.Fatalf("write the base's rows: %v", err)
			}
		}
		if err := database.MigrateThrough(ctx, arm); err != nil {
			t.Fatalf("apply the migrations through the arm (%d): %v", arm, err)
		}
		if _, err := database.Pool.Exec(ctx, names.Replace(`update messages set body = 'The root, edited.', edited_at = now() where id = '{M}'`)); err != nil {
			t.Fatalf("the base's edit of the message: %v", err)
		}
		if !queryOne[bool](t, ctx, database, "the message's twin", names.Replace(`select exists (select from comments where id = '{M}' and moved)`)) {
			t.Fatalf("after the arm (%d) the base's edit of the message made no twin", arm)
		}
		for _, write := range mirrorArmCommentSideWrites() {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			var opens []string
			if write.table == "comment_deliveries" {
				opens = []string{names.Replace("{M}")}
			}
			if active, err := store.EnterPostAttemptWrite(ctx, tx, opens); err != nil || !active {
				_ = tx.Rollback(ctx)
				t.Fatalf("enter the base's write of %s: active %t, %v", write.table, active, err)
			}
			if _, err := tx.Exec(ctx, names.Replace(write.write)); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("the base's write of %s for the twin: %v", write.table, err)
			}
			var got string
			if err := tx.QueryRow(ctx, names.Replace(write.read)).Scan(&got); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read the message side of %s: %v", write.table, err)
			}
			if want := names.Replace(write.want); got != want {
				t.Errorf("right after the arm (%d), the base's write of %s for a twin: the message side in its transaction reads %q, want %q", arm, write.table, got, want)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the write of %s: %v", write.table, err)
			}
		}
	})

	t.Run("iii", func(t *testing.T) {
		t.Parallel()
		for _, pair := range storetest.MovedPairs {
			t.Run(mirrorPairKey(pair), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database, shapes := mirrorArmCase(t, beforeArm, pair)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the base's write: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				keys, err := mirrorArmWrite(ctx, tx, pair)
				keys = mirrorArmWrote(t, pair, keys, err)
				var held string
				var writer int
				if err := tx.QueryRow(ctx, mirrorArmKeyHeld, mirrorCarryArmLockKey).Scan(&held); err != nil {
					t.Fatalf("read the writer's locks: %v", err)
				}
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writer); err != nil {
					t.Fatalf("read the writer's backend: %v", err)
				}
				if held != "ShareLock" {
					t.Errorf("the base's open write of %s made while unarmed holds the arm's key as %q, want ShareLock", pair.MessageTable, held)
				}
				// As envoy-dispatch migrate runs them: the rest of the migrations, then the copy
				// (store.CopyMovedPosts), which runs while the write is open where the arm did not
				// wait for it.
				migrated := make(chan error, 1)
				go func() {
					err := database.Migrate(ctx)
					if err == nil {
						_, err = store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
					}
					migrated <- err
				}()
				state := testwait.Until(t, "the arm migration to queue behind the open write, to arm, or the migrations to end", func() (string, bool) {
					if len(migrated) > 0 {
						return "the migrations ended", true
					}
					var state string
					if err := database.Pool.QueryRow(ctx, mirrorArmState, writer).Scan(&state); err != nil {
						t.Fatalf("read the arm: %v", err)
					}
					return state, state != "unarmed"
				})
				if queryOne[bool](t, ctx, database, "the arm", `select armed from mirror_carry_armed`) {
					t.Errorf("the arm (%d) armed while the base's write of %s made unarmed was open", arm, pair.MessageTable)
				}
				if state != "waiting behind the writer" {
					t.Errorf("while the base's write of %s made unarmed was open, the arm migration (%d) did not queue behind it: %s", pair.MessageTable, arm, state)
				}
				if state == "armed" {
					// The arm did not wait for the open write, so the migrations and the copy run on,
					// as a release's would, until they end or queue behind it: a copy that misses the
					// write shows.
					testwait.Until(t, "the copy to end or to queue behind the open write", func() (bool, bool) {
						if len(migrated) > 0 {
							return true, true
						}
						blocked := queryOne[bool](t, ctx, database, "the copy's blocker", mirrorArmQueuedBehind, writer)
						return blocked, blocked
					})
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the base's write of %s: %v", pair.MessageTable, err)
				}
				if err := testwait.Receive(t, "the arm and the copy", migrated); err != nil {
					t.Fatalf("apply the arm and run the copy: %v", err)
				}
				mirrorArmAgrees(t, ctx, database.Pool, readMovedCatalog(t, database), pair, shapes, keys)
			})
		}
	})

	t.Run("iii-b", func(t *testing.T) {
		t.Parallel()
		for _, pair := range storetest.MovedPairs {
			t.Run(mirrorPairKey(pair), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database, shapes := mirrorArmCase(t, beforeArm, pair)
				if slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable) {
					if err := database.MigrateThrough(ctx, arm); err != nil {
						t.Fatalf("apply the migrations through the arm (%d): %v", arm, err)
					}
					mirrorArmCarryTheOwners(t, ctx, database)
					if _, err := database.Pool.Exec(ctx, `update mirror_carry_armed set armed = false`); err != nil {
						t.Fatalf("unarm the mirror again, as the arm's down migration does: %v", err)
					}
				}
				catalog := readMovedCatalog(t, database)
				writer, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire the base writer: %v", err)
				}
				defer writer.Release()
				armTx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the arm: %v", err)
				}
				defer func() { _ = armTx.Rollback(ctx) }()
				if _, err := armTx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, store.MirrorCarryArmNamespace, store.MirrorCarryArmKey); err != nil {
					t.Fatalf("take the arm's key: %v", err)
				}
				type write struct {
					keys []string
					err  error
				}
				written := make(chan write, 1)
				go func() {
					keys, err := mirrorArmWrite(ctx, writer, pair)
					written <- write{keys, err}
				}()
				if answer, early := storetest.WaitForQueuedBehind(t, armTx, writer.Conn().PgConn().PID(), written); early {
					t.Fatalf("the base's write of %s ended (%d rows, error %v) before it queued behind the arm's key: its entry point skips the gate", pair.MessageTable, len(answer.keys), answer.err)
				}
				if _, err := armTx.Exec(ctx, `update mirror_carry_armed set armed = true`); err != nil {
					t.Fatalf("arm the mirror: %v", err)
				}
				if err := armTx.Commit(ctx); err != nil {
					t.Fatalf("commit the arm: %v", err)
				}
				answer := testwait.Receive(t, "the base's write", written)
				keys := mirrorArmWrote(t, pair, answer.keys, answer.err)
				mirrorArmAgrees(t, ctx, database.Pool, catalog, pair, shapes, keys)
			})
		}
	})

	t.Run("iv", func(t *testing.T) {
		t.Parallel()
		for _, pair := range storetest.MovedPairs {
			t.Run(mirrorPairKey(pair), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database, shapes := mirrorArmCase(t, beforeArm, pair)
				if err := database.MigrateThrough(ctx, arm); err != nil {
					t.Fatalf("apply the migrations through the arm (%d): %v", arm, err)
				}
				if slices.Contains(mirrorPairsOfTheWindows, pair.MessageTable) {
					mirrorArmCarryTheOwners(t, ctx, database)
				}
				catalog := readMovedCatalog(t, database)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the base's write: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				keys, err := mirrorArmWrite(ctx, tx, pair)
				keys = mirrorArmWrote(t, pair, keys, err)
				mirrorArmAgrees(t, ctx, tx, catalog, pair, shapes, keys)
				var held, tableLocks string
				if err := tx.QueryRow(ctx, mirrorArmKeyHeld, mirrorCarryArmLockKey).Scan(&held); err != nil {
					t.Fatalf("read the writer's locks: %v", err)
				}
				if err := tx.QueryRow(ctx, mirrorArmTableLocks).Scan(&tableLocks); err != nil {
					t.Fatalf("read the writer's locks on mirror_carry_armed: %v", err)
				}
				if held != "none" {
					t.Errorf("the base's write of %s once armed holds the arm's key as %q, want no lock", pair.MessageTable, held)
				}
				if tableLocks != "relation AccessShareLock" {
					t.Errorf("the base's write of %s once armed holds %s on mirror_carry_armed, want the lock of a plain read alone (relation AccessShareLock)", pair.MessageTable, tableLocks)
				}
			})
		}
	})
}
