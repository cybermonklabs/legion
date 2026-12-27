package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// movedPostsBeforeTheCopy answers a database migrated through the base, holding one post of each
// shape storetest.SeedMessageShapes writes, then through every migration of this release, with no
// batch of the copy (store.CopyMovedPosts) run, and the shapes' ids.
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
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations: %v", err)
	}
	return database, shapes
}

// movedOldestRoot writes, as the base writes a post on MOVED-1, a root older than every post of
// the shapes, so the copy of the messages' comments reads it first. Under the guard no mirror
// carries it, as a base write before the arm leaves it; otherwise the mirror carries it whole.
func movedOldestRoot(t *testing.T, ctx context.Context, database *store.Store, guarded bool) string {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's oldest root: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if guarded {
		if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
			t.Fatalf("set the mirroring guard: %v", err)
		}
	}
	var id string
	if err := tx.QueryRow(ctx, `
		insert into messages (issue_key, author, body, created_at)
		values ('MOVED-1', '{"kind":"user","id":"alice"}', 'The oldest root.', '2000-01-01T00:00:00Z')
		returning id::text`).Scan(&id); err != nil {
		t.Fatalf("write the base's oldest root: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's oldest root: %v", err)
	}
	return id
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
			insert into comments (id, issue_key, author, body, created_at, direct_session_id, moved, send_key_form,
			                      attempt_import_target, attempt_import_through)
			select m.id, m.issue_key, m.author, m.body, m.created_at,
			       case when m.issue_key is null then substring(m.target from 9) end, true, 'message', m.target,
			       coalesce((select max(d.attempt) from message_deliveries d where d.message_id = m.id), 0)
			from messages m where m.id = $1
			on conflict (id) do nothing`, []any{id}}
	}
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"carry the issue message before its edit", `
			insert into comments (id, issue_key, author, body, created_at, moved, send_key_form)
			select id, issue_key, author, 'The body before its edit.', created_at, false, 'message' from messages where id = $1`,
			[]any{issueMessage}},
		carried(targeted),
		guardedStatement{"carry the original attempt's fixed pair", `
			select public.import_post_attempt($1, 1)`, []any{targeted}},
		guardedStatement{"retain the attempt before its failure", `
			update comment_deliveries set state = 'pending'
			where comment_id = $1 and post_attempt = 1`, []any{targeted}},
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

	storetest.CopyMovedPosts(t, database)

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

func TestTheCopyFreezesTheOriginalTargetAndAttemptRange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	through := queryOne[int](t, ctx, database, "the original legacy maximum",
		`select max(attempt) from message_deliveries where message_id = $1`, id)
	if through < 2 {
		t.Fatalf("the targeted fixture has %d attempts, want at least two", through)
	}

	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 1)

	var target *string
	var frozen int
	if err := database.Pool.QueryRow(ctx, `select attempt_import_target, attempt_import_through from comments where id = $1`, id).
		Scan(&target, &frozen); err != nil {
		t.Fatalf("read the frozen original import metadata: %v", err)
	}
	if target == nil || *target != "session:s-moved-one" || frozen != through {
		t.Errorf("the copy froze target %v and legacy maximum %d, want session:s-moved-one and %d", movedText(target), frozen, through)
	}
	execUnderTheGuard(t, ctx, database, guardedStatement{"change the target after the frozen capture",
		`update messages set target = 'session:s-moved-gone' where id = $1`, []any{id}})
	storetest.CopyMovedPosts(t, database)
	if err := database.Pool.QueryRow(ctx, `select attempt_import_target, attempt_import_through from comments where id = $1`, id).
		Scan(&target, &frozen); err != nil {
		t.Fatalf("reread the frozen original import metadata: %v", err)
	}
	if target == nil || *target != "session:s-moved-one" || frozen != through {
		t.Errorf("a later copy batch replaced the frozen metadata with target %v and maximum %d, want session:s-moved-one and %d", movedText(target), frozen, through)
	}
}

func TestTheRootlessCopyFreezesTheOriginalTargetAndAttemptRange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	originalThrough := queryOne[int](t, ctx, database, "the rootless original legacy maximum",
		`select max(attempt) from message_deliveries where message_id = $1`, id)
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"make the original rootless", `update messages set in_reply_to = id where id = $1`, []any{id}},
	)

	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comments_without_root"), 0, 0)

	var target *string
	var through int
	if err := database.Pool.QueryRow(ctx, `select attempt_import_target, attempt_import_through from comments where id = $1`, id).
		Scan(&target, &through); err != nil {
		t.Fatalf("read the rootless original import metadata: %v", err)
	}
	if target == nil || *target != "session:s-moved-one" || through != originalThrough {
		t.Errorf("the rootless copy froze target %v and legacy maximum %d, want session:s-moved-one and %d", movedText(target), through, originalThrough)
	}
}

func TestTheCopyImportsOriginalAttemptsAtTheirFrozenAddresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 0)
	execUnderTheGuard(t, ctx, database, guardedStatement{"change the current target after capture",
		`update messages set target = 'session:s-moved-two' where id = $1`, []any{id}})

	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comment_deliveries"), 0, 1)

	got := queryOne[string](t, ctx, database, "the imported original addresses", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from comment_deliveries where comment_id = $1`, id)
	want := "session:s-moved-one:1=1,session:s-moved-one:2=2,session:s-moved-one:3=3,session:s-moved-one:4=4,session:s-moved-one:5=5,session:s-moved-one:6=6"
	if got != want {
		t.Errorf("imported original addresses = %q, want %q", got, want)
	}
	witnesses := queryOne[string](t, ctx, database, "the independent original witnesses", `
		select string_agg(attempt || '=' || comment_target || ':' || comment_attempt, ',' order by attempt)
		from message_deliveries where message_id = $1`, id)
	if want := "1=session:s-moved-one:1,2=session:s-moved-one:2,3=session:s-moved-one:3,4=session:s-moved-one:4,5=session:s-moved-one:5,6=session:s-moved-one:6"; witnesses != want {
		t.Errorf("imported original witnesses = %q, want %q", witnesses, want)
	}
}

func TestTheCopyKeepsAssignedAddressesInsteadOfEqualLocalNumbers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeIssueMessage][0]
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 0)
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"inject assigned pairs without carrying their comment twins", `set local session_replication_role = replica`, nil},
		guardedStatement{"set the current presentation target", `update messages set target = 'session:s-moved-two' where id = $1`, []any{id}},
		guardedStatement{"write independently assigned historical witnesses", `
			insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at)
			values ($1, 7, 'session:s-moved-one', 2, 'steer', 's-moved-one', 'sent', '2001-01-01'),
			       ($1, 8, 'session:s-moved-two', 1, 'btw', 's-moved-two', 'sent', '2001-01-02')`, []any{id}},
	)

	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comment_deliveries"), 0, 1)

	got := queryOne[string](t, ctx, database, "the exact assigned comment addresses", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from comment_deliveries where comment_id = $1`, id)
	if want := "session:s-moved-one:2=7,session:s-moved-two:1=8"; got != want {
		t.Errorf("assigned comment addresses = %q, want %q", got, want)
	}
}

func TestTheCopyDoesNotPruneAnAssignedAttemptWithAMissingTwin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comment_deliveries"), 0, 0)
	execUnderTheGuard(t, ctx, database,
		guardedStatement{"inject a lost physical twin", `set local session_replication_role = replica`, nil},
		guardedStatement{"retain the originating comment address", `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state)
			values ($1, 'session:s-moved-one', 20, 20, 'steer', 'sent')`, []any{id}},
	)
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{}); err != nil {
		t.Fatalf("finish the copy without pruning injected loss: %v", err)
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err == nil {
		t.Error("a moved attempt with no physical twin allowed copy completion")
	}
	if kept := queryOne[int](t, ctx, database, "the retained originating address", `
		select count(*) from comment_deliveries
		where comment_id = $1 and target = 'session:s-moved-one' and attempt = 20 and post_attempt = 20`, id); kept != 1 {
		t.Errorf("copy retained %d rows of the originating address, want one", kept)
	}
	if done := queryOne[bool](t, ctx, database, "completion after a missing twin", `select done from moved_posts_copy`); done {
		t.Error("copy recorded done with a missing physical twin")
	}
}

func TestTheCopyKeepsTheWinningFrozenImportMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	execUnderTheGuard(t, ctx, database, guardedStatement{"insert the winning comment-first origin", `
		insert into comments (id, issue_key, author, body, created_at)
		select id, issue_key, author, body, created_at from messages where id = $1`, []any{id}})

	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 0)

	var target *string
	var through int
	if err := database.Pool.QueryRow(ctx, `select attempt_import_target, attempt_import_through from comments where id = $1`, id).
		Scan(&target, &through); err != nil {
		t.Fatalf("read the winning frozen metadata: %v", err)
	}
	if target != nil || through != 0 {
		t.Errorf("copy replaced winning comment-first metadata with (%v,%d), want (null,0)", movedText(target), through)
	}
}

func TestTheCopyResumesWithoutUsingReservedOriginalNumbers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	id := shapes[storetest.ShapeTargetedAttempts][0]
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 0)
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comment_deliveries"), 1, 1)
	tx := postAttemptBegin(t, database)
	postAttemptEntry(t, tx, id)
	postAttemptReserve(t, tx, id, "session:s-moved-one", 7, 7)
	postAttemptInsert(t, tx, id, "session:s-moved-one", 7, 7, 7)
	postAttemptExec(t, tx, `insert into message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 7, 'session:s-moved-one', 7, 'steer', '', 'pending')`, id)
	postAttemptReserve(t, tx, id, "role:second", 8, 1)
	postAttemptInsert(t, tx, id, "role:second", 1, 8, 8)
	postAttemptExec(t, tx, `insert into message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 8, 'role:second', 1, 'steer', '', 'pending')`, id)
	postAttemptCommit(t, tx)

	storetest.CopyMovedPosts(t, database)

	got := queryOne[string](t, ctx, database, "the resumed original and new addresses", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from comment_deliveries where comment_id = $1`, id)
	want := "session:s-moved-one:1=1,session:s-moved-one:2=2,session:s-moved-one:3=3,session:s-moved-one:4=4,session:s-moved-one:5=5,session:s-moved-one:6=6,session:s-moved-one:7=7,role:second:1=8"
	if got != want {
		t.Errorf("resumed original and new addresses = %q, want %q", got, want)
	}
}

func TestTheCopyCannotCompleteWithAMissingAliasOrWitness(t *testing.T) {
	t.Parallel()
	for _, damage := range []struct {
		name, sql string
	}{
		{"alias", `update comment_deliveries set post_attempt = null where comment_id = $1 and attempt = 1`},
		{"witness", `update message_deliveries set comment_target = null, comment_attempt = null where message_id = $1 and attempt = 1`},
		{"comment twin", `delete from comment_deliveries where comment_id = $1 and attempt = 1`},
	} {
		t.Run(damage.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, shapes := movedPostsBeforeTheCopy(t)
			if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{}); err != nil {
				t.Fatalf("run the copy before injecting missing %s: %v", damage.name, err)
			}
			id := shapes[storetest.ShapeTargetedAttempts][0]
			execUnderTheGuard(t, ctx, database,
				guardedStatement{"inject missing " + damage.name, `set local session_replication_role = replica`, nil},
				guardedStatement{"remove the exact " + damage.name, damage.sql, []any{id}},
			)

			if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err == nil {
				t.Errorf("copy completion accepted a missing %s", damage.name)
			}
			if done := queryOne[bool](t, ctx, database, "the incomplete identity record", `select done from moved_posts_copy`); done {
				t.Errorf("copy recorded done with a missing %s", damage.name)
			}
		})
	}
}

func TestTheCopyInitiallyOwesCommentOnlyAliases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ALIASES', 'Old comment aliases', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('ALIASES-1', 'ALIASES', 1, 'Old comment aliases', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into comments (id, issue_key, author, body)
			values ('ca000000-0000-4000-8000-000000000001', 'ALIASES-1', '{"kind":"user","id":"alice"}', 'An old comment.')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state)
			values ('ca000000-0000-4000-8000-000000000001', 'session:old', 1, 'steer', 'sent')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed a comment-only original: %v", err)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the comment-only original: %v", err)
	}

	if done := queryOne[bool](t, ctx, database, "the initial comment-only copy obligation", `select done from moved_posts_copy`); done {
		t.Error("copy started done while a comment-only original still lacks its legacy alias")
	}
}

func TestTheCopyBoundsCommentAliasBackfillTo32PostsPerBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('BACKFILL', 'Alias backfill', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('BACKFILL-1', 'BACKFILL', 1, 'Alias backfill', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into comments (id, issue_key, author, body)
			select ('bf000000-0000-4000-8000-' || lpad(to_hex(n), 12, '0'))::uuid, 'BACKFILL-1', '{"kind":"user","id":"alice"}', 'Post ' || n
			from generate_series(1, 35) as n`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at)
			select ('bf000000-0000-4000-8000-' || lpad(to_hex(p), 12, '0'))::uuid, t.target, t.attempt, 'steer', 'sent', t.at
			from generate_series(1, 35) as p
			cross join (values
				('session:b', 1, timestamptz '2001-01-01T00:00:01Z'),
				('session:a', 1, timestamptz '2001-01-01T00:00:01Z'),
				('session:b', 2, timestamptz '2001-01-01T00:00:00Z')
			) as t(target, attempt, at)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed 35 unaliased comment-only posts: %v", err)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the 35 unaliased comment-only posts: %v", err)
	}

	var firstBatchPosts int
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		AfterBatch: func(ctx context.Context, step store.MovedPostsCopyStep, batches, _ int) error {
			if step != store.MovedPostsCopyStep("comment_delivery_aliases") || batches != 1 {
				return nil
			}
			firstBatchPosts = queryOne[int](t, ctx, database, "posts aliased in the first backfill batch", `
				select count(distinct comment_id) from comment_deliveries where post_attempt is not null`)
			return nil
		},
	}); err != nil {
		t.Fatalf("run comment-only alias backfill: %v", err)
	}
	if firstBatchPosts != 32 {
		t.Errorf("first comment-only alias backfill batch aliased %d distinct posts, want 32", firstBatchPosts)
	}
	order := queryOne[string](t, ctx, database, "deterministic alias order on the first post", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from comment_deliveries where comment_id = 'bf000000-0000-4000-8000-000000000001'`)
	if want := "session:b:2=1,session:a:1=2,session:b:1=3"; order != want {
		t.Errorf("deterministic comment-only aliases = %q, want %q", order, want)
	}
}

func TestTheCopyMentionModeUsesItsLiteralTargetWitness(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, shapes := movedPostsBeforeTheCopy(t)
			id := shapes[storetest.ShapeIssueMessage][0]
			storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 0, 0)
			execUnderTheGuard(t, ctx, database,
				guardedStatement{"inject literal-target histories", `set local session_replication_role = replica`, nil},
				guardedStatement{"set current target presentation", `update messages set target = 'role:B' where id = $1`, []any{id}},
				guardedStatement{"write the earliest attempt of each literal target", `
					insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
					values ($1, 7, 'role:A', 1, 'btw', '', 'sent'), ($1, 8, 'role:B', 1, 'steer', '', 'sent')`, []any{id}},
				guardedStatement{"preserve the historical mention", `
					insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:A', 'btw')`, []any{id}},
			)
			if existing {
				execUnderTheGuard(t, ctx, database, guardedStatement{"retain B's existing mention mode", `
					insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:B', 'steer')`, []any{id}})
			}

			storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyStep("comment_mentions"), 0, 0)

			got := queryOne[string](t, ctx, database, "target-qualified mention modes", `
				select string_agg(target || ':' || delivery, ',' order by target)
				from comment_mentions where comment_id = $1`, id)
			if want := "role:A:btw,role:B:steer"; got != want {
				t.Errorf("copied mention modes = %q, want %q", got, want)
			}
		})
	}
}

// movedMessageSideAudits are the triggers TestTheCopyWritesNoMessageSideRow installs: each counts
// a write of a message-side row of a pair into moved_copy_audit, where a message-side row of a
// table that also holds comment-side rows is the one its condition names, and an update counts
// only where it changes what the pair maps.
var movedMessageSideAudits = []struct{ table, events, when string }{
	{"messages", "insert or update or delete", ""},
	{"message_deliveries", "insert or delete", ""},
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
	{"item_person_mentions", "insert", "new.message_id is not null"},
	{"item_person_mentions", "delete", "old.message_id is not null"},
	{"item_person_mentions", "update", "old.message_id is not null or new.message_id is not null"},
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
// commit of each batch of the copy that writes them: the comments copy, the park-and-twin step and
// the copy of the window states.
var movedKeyRecorders = []string{"comments", "embeddings", "embedding_window_states"}

// TestTheCopyWritesNoMessageSideRow counts, with an audit trigger on each message-side table of
// storetest.MovedPairs, every write of a message-side row the copy (store.CopyMovedPosts) makes,
// and finds none but the one-time fill of an original attempt's witness with its frozen target and
// its own number, which changes no other column: each batch runs under the mirroring guard, so no
// pair function carries its comment-side writes back, and the park-and-twin step changes only the
// claim of a parked row, which no pair maps. At the commit of each batch that writes comments,
// embeddings or window states, it reads from pg_locks the message-side meaning_vectors keys the
// batch's backend holds, and finds none: the key triggers return under the guard, so the copy takes
// no key per moved owner. Production change that fails it: a copy that runs with the guard off, that
// rewrites a message-side payload, or that writes a witness other than the frozen original address.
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
		`create function moved_copy_witness_audit() returns trigger language plpgsql as $$
		begin
			if to_jsonb(old) - array['comment_target', 'comment_attempt'] <> to_jsonb(new) - array['comment_target', 'comment_attempt'] then
				insert into moved_copy_audit values (tg_table_name, tg_op, row_to_json(new)::text);
			elsif old.comment_target is null and old.comment_attempt is null
			   and new.comment_attempt = new.attempt
			   and exists (select from comments c where c.id = new.message_id
			               and new.comment_target = c.attempt_import_target and new.attempt <= c.attempt_import_through) then
				return null;
			elsif old.comment_target is null and old.comment_attempt is null
			   and new.comment_target is not null and new.comment_attempt is not null
			   and exists (select from comment_deliveries d where d.comment_id = new.message_id
			               and d.post_attempt = new.attempt and d.target = new.comment_target and d.attempt = new.comment_attempt) then
				return null;
			else
				insert into moved_copy_audit values (tg_table_name, tg_op, row_to_json(new)::text);
			end if;
			return null;
		end $$`,
		`create trigger moved_copy_witness_audit after update on message_deliveries
			for each row execute function moved_copy_witness_audit()`,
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

	storetest.CopyMovedPosts(t, database)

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
			t.Errorf("no batch of the copy wrote %s, so pg_locks was never read at its commit", table)
		}
		if held != 0 {
			t.Errorf("at the commit of a batch of the copy that wrote %s, its backend held %d message-side meaning_vectors keys, want none: a key trigger took its key under the guard", table, held)
		}
	}
}

// movedCopyPauses are the steps of the copy TestAWriteThatCommitsDuringTheCopyIsKept holds inside
// a batch's statement, each by its target table and the advisory key the held statement waits on.
var movedCopyPauses = []struct {
	table string
	key   int64
}{{"comments", 7071}, {"comment_block_state", 7072}}

// TestAWriteThatCommitsDuringTheCopyIsKept holds a batch of the copy of messages, and then one of
// the copy of block states, each of the production size and so over every shape, inside its
// statement, at its first written row: a trigger only the test installs waits there for an
// advisory key the test holds. While the messages' batch waits, a base edit and a base delete of
// two other messages commit; while the block states' batch waits, a base settle of a message's
// block index commits. After the copy each comment stands as the base write left its message.
// Production change that fails it: a copy that reads its source rows without `for share`, so it
// writes the older value its statement's snapshot holds over the mirror's newer one.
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
		// The pause waits with no lock_timeout of its own: the batch's 500 ms would end it while the
		// test writes, and the batch's next try would read the writes from a later snapshot. The
		// function's setting ends with its call, so the batch's own bound stands.
		`create function moved_copy_pause() returns trigger language plpgsql set lock_timeout = 0 as $$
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
	go func() {
		_, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
		migrated <- err
	}()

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
// role, or one no root reaches, or a copy that fails on either.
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
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			t.Fatalf("seed original history before the active validators: %v", err)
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

	storetest.CopyMovedPosts(t, database)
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

// TestTheCopyOwesNoBlockOfAMovedPost runs the copy over the shapes one source row to a batch,
// through the copy of the attempts, the last step before the copy of the block states, and lists
// after each committed batch the comments owed a block index (refs.OwedItemBlocks) and those owed
// windows (refs.ItemsOwedWindows): none is a moved post, so a base tick between two batches
// indexes and re-windows no moved owner. Production change that fails it: a copy of messages that
// runs with the mirroring guard off, so the comments' owed-record triggers owe each inserted
// comment a block index.
func TestTheCopyOwesNoBlockOfAMovedPost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	listed := 0
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		StopAt:    store.MovedPostsCopyStop{Step: store.MovedPostsCopyAttempts},
		AfterBatch: func(ctx context.Context, step store.MovedPostsCopyStep, batches, _ int) error {
			at := fmt.Sprintf("after batch %d of step %s", batches, step)
			owedBlocks, err := refs.OwedItemBlocks(ctx, database.Pool, 1000)
			if err != nil {
				return fmt.Errorf("%s: list the items owed a block index: %w", at, err)
			}
			for _, item := range owedBlocks {
				if shape, moved := shapes.ShapeOf(item.ID); moved && item.Kind == refs.ItemKind("comment") {
					t.Errorf("%s: comment %s (%s) is owed a block index, which the copy of messages must not owe", at, item.ID, shape)
				}
			}
			owedWindows, err := refs.ItemsOwedWindows(ctx, database.Pool, refs.ItemKind("comment"), "", 1000)
			if err != nil {
				return fmt.Errorf("%s: list the comments owed windows: %w", at, err)
			}
			for _, id := range owedWindows {
				if shape, moved := shapes.ShapeOf(id); moved {
					t.Errorf("%s: comment %s (%s) is owed windows, which the copy of messages must not owe", at, id, shape)
				}
			}
			listed++
			return nil
		},
	}); err != nil {
		t.Fatalf("run the copy through the copy of the attempts: %v", err)
	}
	if carried := queryOne[int](t, ctx, database, "the carried comments",
		`select count(*) from comments where id in (select id from messages)`); carried == 0 || listed <= carried {
		t.Fatalf("the copy carried %d messages to comments in %d batches, want some, each in a batch of its own", carried, listed)
	}
}

// movedProbe runs statement in a transaction of its own on database under a lock_timeout of
// bound, as a base write that waits no longer than that for a row the copy holds.
func movedProbe(ctx context.Context, database *store.Store, bound, statement string, args ...any) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, bound); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TestACopyBatchHoldsNoBaseRowPastItsCommit runs the copy of the messages' comments over the
// shapes one message to a batch, and once the first batch has committed (AfterBatch) a probe, a
// base edit under a lock_timeout of 1 s, updates the message that batch copied, the oldest root
// (movedOldestRoot): the edit commits, since the batch's `for share` ended with its commit. After
// the copy the message's comment holds the edit. Production change that fails it: the step run as
// one transaction that holds every message it read `for share` until its end, so the probe's
// edit times out.
func TestACopyBatchHoldsNoBaseRowPastItsCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	oldest := movedOldestRoot(t, ctx, database, true)
	const edit = "The oldest root, edited between two batches."
	probed := false
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		StopAt:    store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments},
		AfterBatch: func(ctx context.Context, step store.MovedPostsCopyStep, batches, _ int) error {
			if step != store.MovedPostsCopyComments || batches != 1 {
				return nil
			}
			probed = true
			if err := movedProbe(ctx, database, "1s", `update messages set body = $2, edited_at = now() where id = $1`, oldest, edit); err != nil {
				return fmt.Errorf("the probe's edit of the message the first batch copied: %w", err)
			}
			var copied string
			if err := database.Pool.QueryRow(ctx, `select cursor[3] from moved_posts_copy`).Scan(&copied); err != nil {
				return fmt.Errorf("read the last key the first batch recorded: %w", err)
			}
			if copied != oldest {
				return fmt.Errorf("the first batch copied %s, not the oldest root %s", copied, oldest)
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("run the copy of the messages' comments one message to a batch: %v", err)
	}
	if !probed {
		t.Fatal("no batch of the copy of the messages' comments committed, so no probe ran")
	}
	storetest.CopyMovedPosts(t, database)
	if body := queryOne[string](t, ctx, database, "the oldest root's comment", `select body from comments where id = $1`, oldest); body != edit {
		t.Errorf("after the copy the oldest root's comment reads %q, want the probe's edit %q", body, edit)
	}
}

// movedBatch is what AfterBatch received for one committed batch of the copy.
type movedBatch struct {
	step              store.MovedPostsCopyStep
	batches, attempts int
}

// TestACopyBatchRetriesALockCycle has a probe, release 1's edit of the comment of the oldest root
// (movedOldestRoot, which the mirror carried), hold that comment and, through the mirror in the
// same statement, its message; the copy, one source row to a batch, then waits in the first batch
// of the messages' comments for that message `for share`, and the probe waits for the copy's record,
// which that batch holds `for update`: a lock cycle, which the batch's lock_timeout ends as a lock
// timeout (55P03) before either deadlock_timeout runs out. The probe then commits, and the batch
// runs again from the copy's last commit and commits: AfterBatch receives 2 attempts for that
// batch and 1 for every other, and each pair of storetest.MovedPairs but the windows compares
// equal, the oldest root's two sides holding the probe's body. Production change that fails it: a
// batch whose lock timeout or deadlock fails the copy instead of running the batch again.
func TestACopyBatchRetriesALockCycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	oldest := movedOldestRoot(t, ctx, database, false)
	const edit = "The oldest root, edited by release 1 in a lock cycle with the copy."
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(ctx) }()
	var probePID int
	if err := probe.QueryRow(ctx, `select pg_backend_pid() from set_config('lock_timeout', '10s', true)`).Scan(&probePID); err != nil {
		t.Fatalf("read the probe's backend: %v", err)
	}
	if _, err := probe.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1`, oldest, edit); err != nil {
		t.Fatalf("release 1's edit of the oldest root's comment: %v", err)
	}

	var committed []movedBatch
	copied := make(chan error, 1)
	go func() {
		_, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
			BatchRows: 1,
			AfterBatch: func(_ context.Context, step store.MovedPostsCopyStep, batches, attempts int) error {
				committed = append(committed, movedBatch{step, batches, attempts})
				return nil
			},
		})
		copied <- err
	}()
	testwait.Until(t, "the copy's first batch of comments to wait for the probe", func() (bool, bool) {
		if len(copied) > 0 {
			return false, true
		}
		blocked := queryOne[bool](t, ctx, database, "the probe's waiters",
			`select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, probePID)
		return blocked, blocked
	})
	if _, err := probe.Exec(ctx, `select from moved_posts_copy for update`); err != nil {
		t.Fatalf("the probe's wait for the copy's record: %v", err)
	}
	if err := probe.Commit(ctx); err != nil {
		t.Fatalf("commit the probe: %v", err)
	}
	if err := testwait.Receive(t, "the copy to end", copied); err != nil {
		t.Fatalf("run the copy over the lock cycle: %v", err)
	}

	var retried []movedBatch
	for _, batch := range committed {
		if batch.attempts != 1 {
			retried = append(retried, batch)
		}
	}
	if want := []movedBatch{{store.MovedPostsCopyComments, 1, 2}}; !slices.Equal(retried, want) {
		t.Errorf("the batches that took more than one attempt are %+v, want the first batch of %s alone, in 2 attempts", retried, store.MovedPostsCopyComments)
	}
	for _, side := range []string{"comments", "messages"} {
		if body := queryOne[string](t, ctx, database, "the oldest root's "+side+" row", `select body from `+side+` where id = $1`, oldest); body != edit {
			t.Errorf("after the copy the oldest root's %s row reads %q, want release 1's edit %q", side, body, edit)
		}
	}
	catalog := readMovedCatalog(t, database)
	for _, pair := range storetest.MovedPairs {
		if !slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			compareMovedPair(t, ctx, database, catalog, pair, shapes)
		}
	}
}

// movedTwoRunnersKey is the advisory key the first runner of TestTwoCopyRunnersTakeDifferentBatches
// waits on inside its first batch of the messages' comments while the test holds it.
const movedTwoRunnersKey = 7073

// TestTwoCopyRunnersTakeDifferentBatches runs two copies at once over the shapes, one source row to
// a batch. The first runner's first batch of the messages' comments holds at its first written row
// (a trigger only the test installs waits there for an advisory key the test holds, with no
// lock_timeout of its own) while the second runner waits for the copy's record, which that batch
// holds; the test lets the first go once the second has waited for it longer than the span of a
// batch's tries (copyBatchRetries tries of a 500 ms lock_timeout and the pauses between them,
// about 9.3 s). Neither runner fails, every batch of either commits in its first attempt, the two
// take different batches (the same trigger records each comment a committed batch offered to
// insert, and none is offered twice; no comment-side row of post_body_history or
// going_request_posts, whose steps insert where none stands, is written twice), and each pair but
// the windows compares equal. Production changes that fail it: a batch that sets its lock_timeout
// before it takes the record, so the second runner's wait for it times out at each attempt and
// fails past copyBatchRetries; and a batch that reads the record without its lock, so both runners
// take the batch past one cursor and offer its comment twice.
func TestTwoCopyRunnersTakeDifferentBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	for _, statement := range []string{
		`create sequence moved_copy_pause_once`,
		`create table moved_copy_offers (id uuid not null)`,
		// The pause waits with no lock_timeout of its own, so only the second runner's wait for the
		// record meets one; the function's setting ends with its call. A batch that rolls back takes
		// its offers with it.
		fmt.Sprintf(`create function moved_copy_pause() returns trigger language plpgsql set lock_timeout = 0 as $$
		begin
			insert into public.moved_copy_offers (id) values (new.id);
			if current_setting('dispatch.mirroring', true) = 'on' and nextval('moved_copy_pause_once') = 1 then
				perform pg_advisory_xact_lock(%d);
			end if;
			return new;
		end $$`, movedTwoRunnersKey),
		`create trigger moved_copy_pause before insert on comments for each row execute function moved_copy_pause()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the first runner's pause: %v\n%s", err, statement)
		}
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the holder of the pause's key: %v", err)
	}
	defer func() { _ = holder.Close(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, movedTwoRunnersKey); err != nil {
		t.Fatalf("hold the pause's key: %v", err)
	}

	run := func(committed *[]movedBatch) <-chan error {
		ended := make(chan error, 1)
		go func() {
			_, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
				BatchRows: 1,
				AfterBatch: func(_ context.Context, step store.MovedPostsCopyStep, batches, attempts int) error {
					*committed = append(*committed, movedBatch{step, batches, attempts})
					return nil
				},
			})
			ended <- err
		}()
		return ended
	}
	var firstBatches, secondBatches []movedBatch
	first := run(&firstBatches)
	testwait.Until(t, "the first runner to hold at its pause", func() (bool, bool) {
		if len(first) > 0 {
			t.Fatalf("the first runner ended before its pause: %v", <-first)
		}
		waiting := queryOne[bool](t, ctx, database, "the pause's waiter", `
			select exists (select from pg_locks where locktype = 'advisory' and not granted and classid = 0 and objid = $1 and objsubid = 1)`,
			movedTwoRunnersKey)
		return waiting, waiting
	})
	second := run(&secondBatches)
	testwait.Until(t, "the second runner to wait for the copy's record past a batch's tries, or to end", func() (string, bool) {
		if len(second) > 0 {
			return "ended", true
		}
		waited := queryOne[bool](t, ctx, database, "the second runner's wait", `
			select exists (select from pg_stat_activity
			               where wait_event_type = 'Lock' and query like '%from moved_posts_copy for update%'
			                 and now() - query_start > interval '10 seconds')`)
		return "waited", waited
	})
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, movedTwoRunnersKey); err != nil {
		t.Fatalf("let the first runner go: %v", err)
	}
	for name, ended := range map[string]<-chan error{"the first runner": first, "the second runner": second} {
		if err := testwait.Receive(t, name+" to end", ended); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if t.Failed() {
		return
	}

	if len(firstBatches) == 0 || len(secondBatches) == 0 {
		t.Errorf("the first runner committed %d batches and the second %d, want each some", len(firstBatches), len(secondBatches))
	}
	for _, batch := range append(firstBatches, secondBatches...) {
		if batch.attempts != 1 {
			t.Errorf("batch %d of step %s took %d attempts, want 1: the second runner's wait for the record met a lock_timeout", batch.batches, batch.step, batch.attempts)
		}
	}
	if offered := queryOne[int](t, ctx, database, "the comments the batches offered", `select count(*) from moved_copy_offers`); offered == 0 {
		t.Error("no batch offered a comment, so nothing shows a batch taken twice")
	}
	if twice := queryOne[[]string](t, ctx, database, "the comments offered twice",
		`select coalesce(array_agg(id::text order by id), '{}') from (select id from moved_copy_offers group by id having count(*) > 1) d`); len(twice) != 0 {
		t.Errorf("committed batches offered the comments %q twice: two runners took one batch", twice)
	}
	for _, twice := range []struct{ what, rows, repeated string }{
		{"post_body_history", `select count(*) from post_body_history where comment_id is not null`,
			`select count(*) from (select from post_body_history where comment_id is not null
			                       group by comment_id, edited_at, edited_by having count(*) > 1) d`},
		{"going_request_posts", `select count(*) from going_request_posts where comment_id is not null`,
			`select count(*) from (select from going_request_posts where comment_id is not null
			                       group by request_id, comment_id having count(*) > 1) d`},
	} {
		if rows := queryOne[int](t, ctx, database, "the comment-side rows of "+twice.what, twice.rows); rows == 0 {
			t.Errorf("the copy wrote no comment-side row of %s, so nothing shows a row written twice", twice.what)
		}
		if repeated := queryOne[int](t, ctx, database, "the repeated comment-side rows of "+twice.what, twice.repeated); repeated != 0 {
			t.Errorf("%d comment-side rows of %s are written twice: two runners took one batch", repeated, twice.what)
		}
	}
	catalog := readMovedCatalog(t, database)
	for _, pair := range storetest.MovedPairs {
		if !slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			compareMovedPair(t, ctx, database, catalog, pair, shapes)
		}
	}
}

// TestACopyRunResumesWhereItStopped stops a run of the copy over the shapes, one source row to a
// batch, once the first batch of the messages' comments has committed (StopAt), and runs the copy
// again: the record names that step and the first post of its order, and the second run starts at
// the step's second batch, the first batch it commits recording the second post, then each later
// post in order. The second run inserts the comment of each post the first batch did not reach
// once and none of that post, and once the copy has ended each pair but the windows compares
// equal. Production change that fails it: a run that starts its step again from the first batch,
// so the second run's first batch copies the first post again.
func TestACopyRunResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	carried := func(into *[]string) func(context.Context, store.MovedPostsCopyStep, int, int) error {
		return func(_ context.Context, step store.MovedPostsCopyStep, _, _ int) error {
			if step != store.MovedPostsCopyComments {
				return nil
			}
			if last := queryOne[*string](t, ctx, database, "the record's last carried post", `select cursor[3] from moved_posts_copy`); last != nil {
				*into = append(*into, *last)
			}
			return nil
		}
	}
	var first, second []string
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows:  1,
		StopAt:     store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: 1},
		AfterBatch: carried(&first),
	}); err != nil {
		t.Fatalf("run the copy to the first batch of the messages' comments: %v", err)
	}
	order := queryOne[[]string](t, ctx, database, "the order of the messages' comments",
		`select array_agg(id::text order by depth, created_at, id) from moved_posts_copy_threads`)
	if len(order) < 3 || !slices.Equal(first, order[:1]) {
		t.Fatalf("the stopped run carried %q of the step's order %q, want its first post alone, of at least three", first, order)
	}
	if step := queryOne[string](t, ctx, database, "the record's step", `select step from moved_posts_copy`); step != string(store.MovedPostsCopyComments) {
		t.Fatalf("the stopped run left the record at step %q, want %q", step, store.MovedPostsCopyComments)
	}
	for _, statement := range []string{
		`create table moved_copy_inserts (id uuid not null)`,
		`create function moved_copy_insert() returns trigger language plpgsql as $$
		begin
			insert into public.moved_copy_inserts (id) values (new.id);
			return new;
		end $$`,
		`create trigger moved_copy_insert after insert on comments for each row execute function moved_copy_insert()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the audit of comment inserts: %v\n%s", err, statement)
		}
	}
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows:  1,
		StopAt:     store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments},
		AfterBatch: carried(&second),
	}); err != nil {
		t.Fatalf("run the copy again to the end of the messages' comments: %v", err)
	}
	if len(second) == 0 || second[0] != order[1] {
		t.Errorf("the second run's first batch carried %q, want the step's second post %s: it did not resume past %s", second[:min(1, len(second))], order[1], order[0])
	}
	if !slices.Equal(second, order[1:]) {
		t.Errorf("the second run carried %q, want the posts the first batch did not reach, in order: %q", second, order[1:])
	}
	inserted := queryOne[map[string]int](t, ctx, database, "the comment inserts of the second run",
		`select coalesce(jsonb_object_agg(id::text, n), '{}') from (select id, count(*) as n from moved_copy_inserts group by id) i`)
	for i, id := range order {
		if want := min(i, 1); inserted[id] != want {
			t.Errorf("the second run inserted the comment of post %d of the step's order (%s) %d times, want %d", i+1, id, inserted[id], want)
		}
	}
	storetest.CopyMovedPosts(t, database)
	catalog := readMovedCatalog(t, database)
	for _, pair := range storetest.MovedPairs {
		if !slices.Contains(movedPairsCopiedLater, pair.MessageTable) {
			compareMovedPair(t, ctx, database, catalog, pair, shapes)
		}
	}
}

// TestTheCopyIsDoneOnlyAfterItsLastBatch runs the copy over the shapes one source row to a batch
// and reads the record's done after each committed batch: false after every one, the last step's
// last included. Once the run has ended the block texts the copy queued still wait and done is
// still false; the release pass then drains them (docs.DrainCopiedBlockTexts) and marks the copy
// (store.MarkMovedPostsCopyDone), and only then is done true. Production change that fails it: a
// last batch that records the copy done as it ends the last step, before the pass's drain.
func TestTheCopyIsDoneOnlyAfterItsLastBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	done := func() bool {
		return queryOne[bool](t, ctx, database, "the record's done", `select done from moved_posts_copy`)
	}
	steps := store.MovedPostsCopyStepNames()
	var batches int
	var last store.MovedPostsCopyStep
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		AfterBatch: func(_ context.Context, step store.MovedPostsCopyStep, _, _ int) error {
			batches++
			last = step
			if done() {
				t.Errorf("after batch %d of the run, of step %s, the copy reads done, want not done before the pass marks it", batches, step)
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("run the copy one source row to a batch: %v", err)
	}
	if last != steps[len(steps)-1] {
		t.Errorf("the run's last batch was of step %s, want the last step %s", last, steps[len(steps)-1])
	}
	if queued := queryOne[int](t, ctx, database, "the block texts the copy queued", `select count(*) from comment_block_texts_owed`); queued == 0 {
		t.Error("the copy queued no block text, so nothing shows the drain runs before the copy is done")
	}
	if done() {
		t.Error("after the run's last batch the copy reads done, want not done before the pass's drain")
	}
	if _, err := docs.DrainCopiedBlockTexts(ctx, database.Pool); err != nil {
		t.Fatalf("drain the block texts the copy queued: %v", err)
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
		t.Fatalf("mark the copy done: %v", err)
	}
	if !done() {
		t.Error("after the pass's drain and mark the copy reads not done")
	}
}
