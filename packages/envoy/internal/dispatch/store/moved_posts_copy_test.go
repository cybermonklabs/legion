package store_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const movedFirstPost = "00000000-0000-0000-0000-000000000001"

func movedPostsBeforeTheCopy(t *testing.T) (*store.Store, storetest.MessageShapes) {
	t.Helper()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into messages (id, issue_key, author, body)
			values ('` + movedFirstPost + `', 'MOVED-1', '{"kind":"user","id":"alice"}', 'The first post.')`,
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

func queryOne[T any](t *testing.T, ctx context.Context, database *store.Store, what, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return value
}

func recordsTheCursor(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "update moved_posts_copy set step")
}

const projectKeysOfAttempts = `'{project_key,owner,parties,target_project_keys,target_owner_required,target_parties,copied_project_keys,copied_owner_required,copied_parties}'::text[]`

const copiedDifferences = `
	select coalesce(array_agg(m.id || ' ' || field order by m.id, field), '{}') from messages m
	left join comments c on c.id = m.id
	cross join lateral (values
		('issue', c.issue_key is not distinct from m.issue_key),
		('author', c.author = m.author),
		('text', c.body = m.body),
		('times', (c.created_at, c.edited_at, c.deleted_at) is not distinct from (m.created_at, m.edited_at, m.deleted_at)),
		('who deleted it', c.deleted_by is not distinct from m.deleted_by),
		('the post it answers', c.answers is not distinct from m.in_reply_to),
		('the target it answers', c.answer_target is not distinct from
			case when m.in_reply_to is not null and m.author->>'kind' = 'session' then m.target end),
		('broadcast', (c.broadcast_id, c.broadcast_position) is not distinct from (m.broadcast_id, m.broadcast_position)),
		('mark', c.moved),
		('mention', m.target is null or not exists (select from message_deliveries d where d.message_id = m.id)
			or exists (select from comment_mentions n where n.comment_id = m.id and n.target = m.target and n.added_at is null)),
		('attempts', (select jsonb_agg(to_jsonb(d) - ('{message_id}'::text[] || ` + projectKeysOfAttempts + `) || jsonb_build_object('session_id', nullif(d.session_id, '')) order by d.attempt)
				from message_deliveries d where d.message_id = m.id)
			is not distinct from (select jsonb_agg(to_jsonb(d) - ('{comment_id,target,resolve_error,queues_unknown_session}'::text[] || ` + projectKeysOfAttempts + `) order by d.attempt)
				from comment_deliveries d where d.comment_id = m.id and d.target = m.target)),
		('take', exists (select from message_deliveries d where d.message_id = m.id and d.accepted_at is not null)
			= exists (select from comment_acceptances a where a.comment_id = m.id)),
		('history', (select jsonb_agg(jsonb_build_array(h.body, h.edited_by, h.edited_at) order by h.id) from post_body_history h where h.message_id = m.id)
			is not distinct from (select jsonb_agg(jsonb_build_array(h.body, h.edited_by, h.edited_at) order by h.id) from post_body_history h where h.comment_id = m.id)),
		('blocks', (select jsonb_agg(jsonb_build_array(b.block_id, replace(b.node_id, 'message/', 'comment/'), b.position, b.type, b.text_sha256, b.excerpt, b.removed_at) order by b.block_id)
				from message_blocks b where b.message_id = m.id)
			is not distinct from (select jsonb_agg(jsonb_build_array(b.block_id, b.node_id, b.position, b.type, b.text_sha256, b.excerpt, b.removed_at) order by b.block_id)
				from comment_blocks b where b.comment_id = m.id)),
		('index', (select jsonb_build_array(s.body_sha256, s.owed_at) from message_block_state s where s.message_id = m.id)
			is not distinct from (select jsonb_build_array(s.body_sha256, s.owed_at) from comment_block_state s where s.comment_id = m.id)),
		('block references', m.issue_key is null or (select jsonb_agg(jsonb_build_array(r.block_id, r.to_kind, r.to_id, r.kind) order by r.block_id, r.to_id) from message_block_refs r where r.message_id = m.id)
			is not distinct from (select jsonb_agg(jsonb_build_array(r.block_id, r.to_kind, r.to_id, r.kind) order by r.block_id, r.to_id) from comment_block_refs r where r.comment_id = m.id)),
		('references', m.issue_key is null or (select jsonb_agg(jsonb_build_array(r.to_kind, r.to_id, r.kind) order by r.to_id) from refs r where r.from_kind = 'message' and r.from_id = m.id::text)
			is not distinct from (select jsonb_agg(jsonb_build_array(r.to_kind, r.to_id, r.kind) order by r.to_id) from refs r where r.from_kind = 'comment' and r.from_id = m.id::text)),
		('persons', (select jsonb_agg(p.login order by p.login) from item_person_mentions p where p.message_id = m.id)
			is not distinct from (select jsonb_agg(p.login order by p.login) from item_person_mentions p where p.comment_id = m.id)),
		('dismissals', (select jsonb_agg(jsonb_build_array(d.login, d.dismissed_at)) from user_agent_thread_dismissed d where d.message_id = m.id)
			is not distinct from (select jsonb_agg(jsonb_build_array(d.login, d.dismissed_at)) from user_agent_comment_thread_dismissed d where d.comment_id = m.id)),
		('send key', (select k.send_request_key from message_send_request_keys k where k.message_id = m.id)
			is not distinct from (select k.send_request_key from comment_send_request_keys k where k.comment_id = m.id)),
		('going request', (select jsonb_agg(g.request_id) from going_request_posts g where g.message_id = m.id)
			is not distinct from (select jsonb_agg(g.request_id) from going_request_posts g where g.comment_id = m.id)),
		('rewrite', not exists (select from ask_rewrites a where a.question_message = m.id and a.question_comment is distinct from m.id)),
		('word question', not exists (select from word_questions q where q.answers = 'message:' || m.id)),
		('no windows owed', not exists (select from comment_block_state s where s.comment_id = m.id and s.windows_owed_at is not null))
	) held (field, same)
	where held.same is not true`

// If this test fails because it is brittle, delete it.
func TestTheCopyMakesTheCommentOfEachShapeOfAMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, shapes := movedPostsBeforeTheCopy(t)
	if before := queryOne[int](t, ctx, database, "the comments before the copy", `select count(*) from comments`); before != 0 {
		t.Fatalf("%d comments stand before the copy, want none", before)
	}
	storetest.CopyMovedPosts(t, database)
	for _, difference := range queryOne[[]string](t, ctx, database, "the differences", copiedDifferences) {
		var id string
		_, _ = fmt.Sscan(difference, &id)
		shape, _ := shapes.ShapeOf(id)
		t.Errorf("the comment of %q differs from its message: %s", shape, difference)
	}
	marks := `select count(*) from (select kind, id from block_grammar_owed union all select kind, id from refs_grammar_owed
		union all select kind, id from refs_forms_owed union all select kind, id from refs_decisions_forms_owed
		union all select kind, id from refs_decisions_forms_seed_owed union all select kind, id from refs_result_forms_owed
		union all select kind, id from refs_store_forms_owed union all select kind, id from refs_one_source_owed
		union all select kind, id from refs_one_source_seed_owed) owed where kind = 'comment' and id = $1`
	if owed := queryOne[int](t, ctx, database, "the owed marks", marks, shapes[storetest.ShapeOwedMark][0]); owed != 9 {
		t.Errorf("%d queues owe the comment of the message every queue owes, want 9", owed)
	}
	thread := shapes[storetest.ShapeReplyToAReply]
	for _, want := range []struct{ what, sql, id, want string }{
		{"the thread of a reply to a reply", `select reply_to::text from comments where id = $1`, thread[2], thread[0]},
		{"the thread of the first post", `select coalesce(reply_to::text, '') from comments where id = $1`, thread[0], ""},
		{"the session of a direct post", `select direct_session_id from comments where id = $1`, shapes[storetest.ShapeDirectFollowUp][1], "s-moved-one"},
		{"the owner and the target of an issue's post to a role", `select concat_ws(' ', c.issue_key, c.direct_session_id, m.target)
			from comments c join comment_mentions m on m.comment_id = c.id where c.id = $1`, shapes[storetest.ShapeKeptExpiry][0], "MOVED-1 role:moved-role"},
		{"the session of an issue's post", `select coalesce(direct_session_id, '') from comments where id = $1`, shapes[storetest.ShapeTargetedAttempts][0], ""},
		{"the texts it owes", `select string_agg(e->>'block_id', ' ' order by e->>'block_id') from comment_block_texts_owed, jsonb_array_elements(blocks) e where comment_id = $1`,
			shapes[storetest.ShapeCitedBlock][0], "b1 b2"},
	} {
		if got := queryOne[string](t, ctx, database, want.what, want.sql, want.id); got != want.want {
			t.Errorf("%s: %q, want %q", want.what, got, want.want)
		}
	}
}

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

// TestACopyBatchHoldsNoBaseRowPastItsCommit runs the copy of the messages one to a batch, and once
// the first batch has committed (AfterBatch) a probe, a base edit under a lock_timeout of 1 s,
// changes the message that batch copied. The edit commits, and after the copy the comment holds
// it. Production change that fails it: the step run as one transaction, whose comment the probe's
// edit then waits for until it times out.
func TestACopyBatchHoldsNoBaseRowPastItsCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	const edit = "The first post, edited between two batches."
	probed := false
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		StopAt:    store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments},
		AfterBatch: func(ctx context.Context, step store.MovedPostsCopyStep, batches, _ int) error {
			if batches != 1 {
				return nil
			}
			probed = true
			if err := movedProbe(ctx, database, "1s", `update messages set body = $2, edited_at = now() where id = $1`, movedFirstPost, edit); err != nil {
				return fmt.Errorf("the probe's edit of the message the first batch copied: %w", err)
			}
			var copied string
			if err := database.Pool.QueryRow(ctx, `select cursor[1] from moved_posts_copy`).Scan(&copied); err != nil {
				return fmt.Errorf("read the last key the first batch recorded: %w", err)
			}
			if copied != movedFirstPost {
				return fmt.Errorf("the first batch copied %s, not the first post %s", copied, movedFirstPost)
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("run the copy one message to a batch: %v", err)
	}
	if !probed {
		t.Fatal("no batch of the copy committed, so no probe ran")
	}
	storetest.CopyMovedPosts(t, database)
	if body := queryOne[string](t, ctx, database, "the first post's comment", `select body from comments where id = $1`, movedFirstPost); body != edit {
		t.Errorf("after the copy the first post's comment reads %q, want the probe's edit %q", body, edit)
	}
}

// TestAWriteOfTheReleaseBeforeWaitsForOneBatchOfProductionsSize runs the copy as production does, each
// batch of the size its step gives it, over more messages than two batches read. Once the first
// batch has made its comments, and before it commits, an edit of the release before changes a message
// of that batch. The edit waits for the batch, past the copy's target hold (movedPostsCopyHold) on
// the database's clock, and commits before the second batch begins. A timed-out attempt halves
// the size, and a committed batch held past the target halves the next within its floor.
//
// The test holds no wait to a second, since a slow machine breaks that limit with a right copy. It
// holds the copy to what keeps a wait at about a second: a write waits for one batch alone, the target
// is below a second, and a batch that held its rows past the target halves the next.
//
// Production changes that fail it: a copy in one transaction, whose first batch the edit waits for
// with no end; and a copy whose batches keep their size after a long hold.
func TestAWriteOfTheReleaseBeforeWaitsForOneBatchOfProductionsSize(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := movedPostsBeforeTheCopy(t)
	first, target := store.MovedPostsCopyFirstBatchForTest(), store.MovedPostsCopyHoldForTest
	if target >= time.Second {
		t.Errorf("a batch of the copy is to hold its rows for %s, want less than the second a write of the release before may wait", target)
	}
	for _, statement := range []string{
		`alter table messages disable trigger write_comment_of_message`,
		fmt.Sprintf(`insert into messages (issue_key, author, body)
			select 'MOVED-1', '{"kind":"user","id":"alice"}', 'Message ' || n || '.' from generate_series(1, %d) n`, 2*first),
		`alter table messages enable trigger write_comment_of_message`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the messages of two batches: %v", err)
		}
	}
	if made := queryOne[int](t, ctx, database, "the comments before the copy", `select count(*) from comments`); made != 0 {
		t.Fatalf("%d comments stand before the copy, want none", made)
	}

	writer, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the release before: %v", err)
	}
	defer writer.Close(context.Background())
	writerPID := int32(writer.PgConn().PID())
	const edit = "The first post, edited while its batch was open."
	edited := make(chan error, 1)
	gate := storetest.NewStatementGate()
	gate.Arm(recordsTheCursor, func(_ context.Context, batch *pgx.Conn) {
		go func() {
			_, err := writer.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1`, movedFirstPost, edit)
			edited <- err
		}()
		waited := testwait.UntilBeforeAnswer(t, fmt.Sprintf("the edit to wait longer than %s for the open batch", target), "the edit", edited, func() (time.Duration, bool) {
			waited := queryOne[time.Duration](t, ctx, database, "the edit's wait for the batch", `
				select coalesce(max(clock_timestamp() - waitstart), interval '0') from pg_locks
				where pid = $1 and not granted and $2 = any(pg_blocking_pids(pid))`, writerPID, int32(batch.PgConn().PID()))
			return waited, waited > target
		})
		t.Logf("the edit had waited %s when the batch went on to its commit", waited)
	})
	var sizes []int
	var attemptsPerBatch []int
	copied := 0
	if _, err := store.CopyMovedPosts(ctx, storetest.Traced(t, database.Pool, gate, nil), store.MovedPostsCopy{
		StopAt: store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: 2},
		AfterBatch: func(_ context.Context, _ store.MovedPostsCopyStep, batches, attempts int) error {
			if batches == 1 {
				if err := testwait.Receive(t, "the edit to end after the first batch, before the second begins", edited); err != nil {
					return fmt.Errorf("the edit of a message of the open batch: %w", err)
				}
			}
			before := copied
			copied = queryOne[int](t, ctx, database, "the messages read so far",
				`select count(*) from messages m, moved_posts_copy c where m.id <= c.cursor[1]::uuid`)
			sizes = append(sizes, copied-before)
			attemptsPerBatch = append(attemptsPerBatch, attempts)
			return nil
		},
	}); err != nil {
		t.Fatalf("run two batches of the copy: %v", err)
	}
	expected := first
	for index, got := range sizes {
		for retry := 1; retry < attemptsPerBatch[index]; retry++ {
			expected = max(expected/2, 1)
		}
		if got != expected {
			t.Errorf("batch %d read %d messages after %d attempts, want %d", index+1, got, attemptsPerBatch[index], expected)
		}
		expected = max(expected/2, min(expected, first/16))
	}
	storetest.CopyMovedPosts(t, database)
	if body := queryOne[string](t, ctx, database, "the first post's comment", `select body from comments where id = $1`, movedFirstPost); body != edit {
		t.Errorf("after the copy the first post's comment reads %q, want the edit %q", body, edit)
	}
}

type movedBatch struct {
	step              store.MovedPostsCopyStep
	batches, attempts int
}

// TestACopyBatchRetriesALockCycle has a probe, a base edit of the first post, make that post's
// comment and stay open; the copy, one message to a batch, then waits in its first batch for that
// comment, and the probe waits for the copy's record, which that batch holds: a lock cycle, which
// the batch's lock_timeout ends as a lock timeout (55P03) before either deadlock_timeout runs out.
// The probe then commits, and the batch runs again from the copy's last commit and commits:
// AfterBatch receives 2 attempts for that batch and 1 for every other, and the comment holds the
// probe's text. Production change that fails it: a batch whose lock timeout or deadlock fails the
// copy instead of running the batch again.
func TestACopyBatchRetriesALockCycle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := movedPostsBeforeTheCopy(t)
	const edit = "The first post, edited in a lock cycle with the copy."
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(ctx) }()
	var probePID int
	if err := probe.QueryRow(ctx, `select pg_backend_pid() from set_config('lock_timeout', '10s', true)`).Scan(&probePID); err != nil {
		t.Fatalf("read the probe's backend: %v", err)
	}
	if _, err := probe.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1`, movedFirstPost, edit); err != nil {
		t.Fatalf("the base's edit of the first post: %v", err)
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
	testwait.Until(t, "the copy's first batch to wait for the probe", func() (bool, bool) {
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
	if body := queryOne[string](t, ctx, database, "the first post's comment", `select body from comments where id = $1`, movedFirstPost); body != edit {
		t.Errorf("after the copy the first post's comment reads %q, want the base's edit %q", body, edit)
	}
}

// TestACopyRunResumesWhereItStopped stops a run of the copy, one message to a batch, once its first
// batch has committed (StopAt), and runs the copy again: the record names the step and the first
// message, and the second run starts at the step's second batch and records each later message in
// order. It makes no comment that the first run made. Production change that fails it: a run that
// starts its step again from the first batch.
func TestACopyRunResumesWhereItStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	run := func(batches int) []string {
		t.Helper()
		var reached []string
		if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
			BatchRows: 1,
			StopAt:    store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: batches},
			AfterBatch: func(ctx context.Context, _ store.MovedPostsCopyStep, _, _ int) error {
				if last := queryOne[*string](t, ctx, database, "the record's last message", `select cursor[1] from moved_posts_copy`); last != nil {
					reached = append(reached, *last)
				}
				return nil
			},
		}); err != nil {
			t.Fatalf("run the copy: %v", err)
		}
		return reached
	}
	order := queryOne[[]string](t, ctx, database, "the messages in the copy's order", `select array_agg(id::text order by id) from messages`)
	if first := run(1); len(order) < 3 || !slices.Equal(first, order[:1]) {
		t.Fatalf("the stopped run reached %q of %q, want its first message alone, of at least three", first, order)
	}
	if step := queryOne[string](t, ctx, database, "the record's step", `select step from moved_posts_copy`); step != string(store.MovedPostsCopyComments) {
		t.Fatalf("the stopped run left the record at step %q, want %q", step, store.MovedPostsCopyComments)
	}
	made := queryOne[string](t, ctx, database, "the first comment's row", `select xmin::text from comments where id = $1`, movedFirstPost)
	if second := run(0); !slices.Equal(second, order[1:]) {
		t.Errorf("the second run reached %q, want the messages the first did not reach, in order: %q", second, order[1:])
	}
	if after := queryOne[string](t, ctx, database, "the first comment's row", `select xmin::text from comments where id = $1`, movedFirstPost); after != made {
		t.Errorf("the second run wrote the comment of the first message again")
	}
	storetest.CopyMovedPosts(t, database)
	if missing := queryOne[int](t, ctx, database, "the messages with no comment",
		`select count(*) from messages m where not exists (select from comments c where c.id = m.id)`); missing != 0 {
		t.Errorf("after the copy %d messages have no comment", missing)
	}
}

// TestTheReleasePassLeavesNoRowOfAMessageInSearchItems writes the search_items rows of messages as
// the base's worker does. Before the copy it takes an edited and a deleted message, whose comments
// the bridge has made, and neither keeps a row, so no old word is found; a message the copy has not
// reached keeps its row. After the copy it writes no row, the copy is not done while one stands, and
// the pass gives the rest to their comments over several batches, so the project's counts hold the
// words of each post once.
func TestTheReleasePassLeavesNoRowOfAMessageInSearchItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const id = `('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))`
	worker := func(what, text string, from, to int) {
		t.Helper()
		exec(what, `
			insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			select 'message', `+id+`, 'MOVED', now(), 'message', `+id+`, $1, to_tsvector('english', $1) from generate_series($2::int, $3::int) n
			on conflict (kind, id) do update set text = excluded.text, search = excluded.search`, text, from, to)
	}
	counted := func(when, want string) {
		t.Helper()
		if got := queryOne[string](t, ctx, database, "MOVED's word counts", `
			select (select count(*) from search_items where kind = 'message') || ' rows, ' ||
				coalesce((select items from search_word_projects where project_key = 'MOVED'), 0) || ' counted' ||
				coalesce((select string_agg(' ' || word || '=' || items, '' order by word) from search_word_counts where project_key = 'MOVED'), '')`); got != want {
			t.Errorf("%s the messages have %q, want %q", when, got, want)
		}
	}
	const edited, deleted, waiting, late, held = 1, 2, 3, 4, 9
	exec("list the project", `insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`)
	exec("list the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-1', 'MOVED', 1, 'A survey', '{"kind":"user","id":"alice"}', 'U0001')`)
	exec("the base's messages", `insert into messages (id, issue_key, author, body)
		select `+id+`::uuid, 'MOVED-1', '{"kind":"user","id":"alice"}', 'fathom' from generate_series(1, $1::int) n`, held)
	worker("the base's rows of them", "fathom", 1, held)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations: %v", err)
	}

	exec("the base's edit", `update messages set body = 'gannet', edited_at = now() where id::text = (select `+id+` from (values ($1::int)) v(n))`, edited)
	worker("the base's row of the edited message", "gannet", edited, edited)
	exec("the base's delete", `update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		where id::text = (select `+id+` from (values ($1::int)) v(n))`, deleted)
	worker("the base's row of the deleted message", "", deleted, deleted)
	worker("the base's row of a message the copy has not reached", "heron", waiting, waiting)
	counted("before the copy", "7 rows, 7 counted fathom=6 heron=1")

	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{}); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
	worker("the base's row of a message the copy has reached", "petrel", late, late)
	counted("after the copy", "6 rows, 6 counted fathom=5 heron=1")
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err == nil {
		t.Error("the copy is marked done while rows of messages stand in search_items")
	}
	if filed, err := database.FileMovedPosts(ctx); err != nil || filed != 6 {
		t.Fatalf("the pass gives %d rows to their comments, %v; want 6", filed, err)
	}
	worker("the base's rows again", "petrel", 1, held)
	counted("after the pass", "0 rows, 6 counted fathom=6")
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
		t.Errorf("mark the copy done after the pass: %v", err)
	}
}

// TestOnlyAMovedPostThatRunsOutOfTimeFailsTheReleasePass runs the pass where one row, which a trigger
// only the test installs ends as the statement_timeout does, is an issue's that waits first in the
// queue, or the third of five moved posts'. In both a search finds every post by one row afterwards.
func TestOnlyAMovedPostThatRunsOutOfTimeFailsTheReleasePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, title, body, rows string
		fails                   bool
	}{
		{"an issue", "A slow survey", "The third reading.", "comment 5", false},
		{"a moved post", "A survey", "The slow reading.", "comment 2, message 3", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`)
			exec(`insert into issues (key, project_key, number, title, created_by, rank)
				values ('MOVED-1', 'MOVED', 1, $1, '{"kind":"user","id":"alice"}', 'U0001')`, row.title)
			exec(`insert into messages (id, issue_key, author, body)
				select ('00000000-0000-4000-8000-00000000000' || n)::uuid, 'MOVED-1', '{"kind":"user","id":"alice"}', body
				from unnest(array['One.', 'Two.', $1, 'Four.', 'Five.']) with ordinality posts(body, n)`, row.body)
			exec(`insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
				select 'message', id::text, 'MOVED', issue_key, created_at, 'message', id::text, body, to_tsvector('english', body) from messages`)
			if first := queryOne[string](t, ctx, database, "the queue's first row", `select kind from search_items_queue order by id limit 1`); first != "issue" {
				t.Fatalf("the queue begins with a row of kind %s, want the issue's", first)
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("apply this release's migrations: %v", err)
			}
			exec(`
				create function limit_ends_a_batch() returns trigger language plpgsql as $$
				begin
					if exists (select from written where text like '%slow%') then
						raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
					end if;
					return null;
				end $$`)
			exec(`create trigger limit_ends_a_batch after insert on search_items
				referencing new table as written for each statement execute function limit_ends_a_batch()`)
			if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{}); err != nil {
				t.Fatalf("copy the moved posts: %v", err)
			}

			if _, err := database.FileMovedPosts(ctx); (err != nil) != row.fails {
				t.Errorf("the pass answers %v, want an error: %t", err, row.fails)
			}
			if rows := queryOne[string](t, ctx, database, "the rows of search_items", `
				select string_agg(kind || ' ' || n, ', ' order by kind) from (select kind, count(*) n from search_items group by kind) k`); rows != row.rows {
				t.Errorf("after the pass the rows are %q, want %q", rows, row.rows)
			}
		})
	}
}

// TestTheCopyLetsGoOfAPostWhileAnotherOfItsBatchIsHeld covers one held owner and four holders, none
// of which holds the copy for the whole of its lock bound. The first post's writer ends before the
// last holder lets go (storetest.ReleaseInTurn), and every post is copied.
func TestTheCopyLetsGoOfAPostWhileAnotherOfItsBatchIsHeld(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, 4} {
		t.Run(fmt.Sprintf("%d holders", count), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice')`)
			var posts []string
			for index := range count + 1 {
				issue, post := fmt.Sprintf("MOVED-%d", index+1), fmt.Sprintf("00000000-0000-0000-0000-%012d", index+1)
				posts = append(posts, post)
				exec(`insert into issues (key, project_key, number, title, created_by, rank)
					values ($1, 'MOVED', $2, 'Moved posts', '{"kind":"user","id":"alice"}', $3)`,
					issue, index+1, fmt.Sprintf("U%04d", index+1))
				exec(`insert into messages (id, issue_key, author, body)
					values ($1, $2, '{"kind":"user","id":"alice"}', 'A post.')`, post, issue)
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			holders := make([]pgx.Tx, count)
			for index := range holders {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(ctx) }()
				if _, err := holder.Exec(ctx, `select from issues where key = $1 for update`, fmt.Sprintf("MOVED-%d", index+2)); err != nil {
					t.Fatal(err)
				}
				holders[index] = holder
			}
			copied := make(chan error, 1)
			go func() {
				_, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
				copied <- err
			}()
			storetest.WaitForLockWaiters(t, holders[0], 1)
			writer := make(chan error, 1)
			go func() {
				writer <- movedProbe(ctx, database, "0", `update messages set body = 'Edited.' where id = $1`, posts[0])
			}()
			storetest.ReleaseInTurn(t, holders, store.MovedPostsLockBound*3/4, writer)
			if err := testwait.Receive(t, "the copy to end", copied); err != nil {
				t.Fatal(err)
			}
			if missing := queryOne[int](t, ctx, database, "posts without comments",
				`select count(*) from messages m where not exists (select from comments c where c.id = m.id)`); missing != 0 {
				t.Errorf("%d posts have no comment after the copy", missing)
			}
		})
	}
}

// TestOnePostsWorkCanOutlastTheLockBound copies a post whose trigger takes longer than the
// shared lock bound without waiting for a lock. Its next attempt must complete that one post.
func TestOnePostsWorkCanOutlastTheLockBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := movedPostsBeforeTheCopy(t)
	for _, sql := range []string{
		`create function slow_one_copied_post() returns trigger language plpgsql as $$
		begin perform pg_sleep(0.7); return new; end; $$`,
		`create trigger slow_one_copied_post before insert on comments
			for each row when (new.id = '` + movedFirstPost + `'::uuid) execute function slow_one_copied_post()`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var attempts int
	if _, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{
		BatchRows: 1,
		StopAt:    store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: 1},
		AfterBatch: func(_ context.Context, _ store.MovedPostsCopyStep, _, tried int) error {
			attempts = tried
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Errorf("the slow single post took %d attempts, want the bounded attempt and its retry", attempts)
	}
	if body := queryOne[string](t, ctx, database, "the slow post's comment", `select body from comments where id = $1`, movedFirstPost); body != "The first post." {
		t.Errorf("the slow post reads %q, want its complete body", body)
	}
}

// TestTheCopyReadsNoOtherOwnersVectors runs a batch of the copy over embeddings of which one row in
// eight has its vector. For each new comment a trigger asks whether the comment has a vector
// (meaning_vectors_queue_owner_if_source). PostgreSQL expects embeddings_vector_model to hold few of
// these rows, so the custom plan of that question fetches every row that has a vector, and
// plan_cache_mode = auto keeps that plan too, since it expects the generic one to cost more. The
// generic plan looks the comment up by its id. Of the other rows it reads at most their entries in
// that index, hundreds to a page, and fetches none. The test counts the pages of embeddings and of
// its indexes that the batch read for each comment. Before the copy it has the custom plan read them
// all: where it no longer does, the copy needs no generic plan, and this test can go.
//
// Production change that fails it: a copy whose triggers plan under force_custom_plan or auto.
func TestTheCopyReadsNoOtherOwnersVectors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := movedPostsBeforeTheCopy(t)
	const vectors, pagesOfAComment = 200, 50
	const pagesRead = `
		select sum(pg_stat_get_xact_blocks_fetched(read.id))::bigint from (
			select 'embeddings'::regclass::oid union all select indexrelid from pg_index where indrelid = 'embeddings'::regclass
		) read (id)`
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding)
				select 'comment_block', 'comment/' || md5(n::text)::uuid || '#b1', repeat('A survey of the harbour. ', 40), 'v1',
					case when n %% 8 = 0 then 'a model' end, case when n %% 8 = 0 then array_fill(0.01::real, array[1536])::vector end
				from generate_series(1, %d) n`, 8*vectors),
			`analyze embeddings`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the embeddings of other comments: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var before, after int
		if err := tx.QueryRow(ctx, pagesRead).Scan(&before); err != nil {
			return err
		}
		for _, statement := range []string{
			`set local plan_cache_mode = force_custom_plan`,
			`select meaning_vectors_queue_owner_if_source('comment_block', 'comment/` + movedFirstPost + `')`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, pagesRead).Scan(&after); err != nil {
			return err
		}
		if after-before < vectors {
			t.Errorf("the custom plan read %d pages for one comment, want one or more for each of the %d rows with a vector", after-before, vectors)
		}
		return nil
	}); err != nil {
		t.Fatalf("ask for one comment's vector under a custom plan: %v", err)
	}

	var made, pages int
	gate := storetest.NewStatementGate()
	gate.Arm(recordsTheCursor, func(ctx context.Context, batch *pgx.Conn) {
		if err := batch.QueryRow(ctx, `select (select count(*) from comments), (`+pagesRead+`)`).Scan(&made, &pages); err != nil {
			t.Errorf("count the pages that the batch read: %v", err)
		}
	})
	if _, err := store.CopyMovedPosts(ctx, storetest.Traced(t, database.Pool, gate, nil), store.MovedPostsCopy{
		StopAt: store.MovedPostsCopyStop{Step: store.MovedPostsCopyComments, Batches: 1},
	}); err != nil {
		t.Fatalf("run a batch of the copy: %v", err)
	}
	t.Logf("the batch made %d comments and read %d pages of embeddings", made, pages)
	if made == 0 || pages < made {
		t.Fatalf("the batch made %d comments and read %d pages of embeddings, want some comments and a page or more for each", made, pages)
	}
	if pages > made*pagesOfAComment {
		t.Errorf("the batch read %d pages of embeddings for %d comments, want %d at most for each", pages, made, pagesOfAComment)
	}
}

// TestAStuckSinglePostNamesItsOwnerAndResumes leaves its owner's row held past the copy's
// patience, then releases it and resumes the copy without skipping the post.
func TestAStuckSinglePostNamesItsOwnerAndResumes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := movedPostsBeforeTheCopy(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select from issues where key = 'MOVED-1' for update`); err != nil {
		t.Fatal(err)
	}
	_, err = store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{BatchRows: 1, Patience: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), movedFirstPost) || !strings.Contains(err.Error(), "issue:MOVED-1") {
		t.Errorf("the stuck post's error is %v, want post %s and owner issue:MOVED-1", err, movedFirstPost)
	}
	if cursor := queryOne[*string](t, ctx, database, "the copy's unchanged cursor", `select cursor[1] from moved_posts_copy`); cursor != nil {
		t.Errorf("the failed copy advanced its cursor to %s", *cursor)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.CopyMovedPosts(t, database)
	if made := queryOne[bool](t, ctx, database, "the resumed post", `select exists (select from comments where id = $1)`, movedFirstPost); !made {
		t.Error("the resumed copy skipped the post")
	}
}
