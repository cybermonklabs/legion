package docs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// movedIssue is the issue every moved post of these tests is posted on, in project MOVED.
const movedIssue = "MOVED-1"

// openMovedPostsBase is a database as the base release this one stands on leaves it, migrated
// through its newest migration (storetest.MovedPostsBaseMigration), holding project MOVED and its
// issue MOVED-1. A test writes the base's rows, then migrates it (migrateMovedPosts) as the next
// boot does.
func openMovedPostsBase(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MovedPostsBaseMigration
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (docs' openMovedPostsBase)", base), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, base)
	})
	movedExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`)
	return database
}

// migrateMovedPosts applies this release's migrations over database and runs its copy of the moved
// posts, as the next boot does.
func migrateMovedPosts(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("apply this release's migrations over the base's rows: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
}

// movedExecer is what the moved posts' fixtures write through: a pool, a transaction or a
// connection.
type movedExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// movedExec runs sql on q, failing t on its error.
func movedExec(t *testing.T, q movedExecer, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// movedID is the uuid of the n-th moved post of a test, so the posts sort by n as the vector copy
// walks them.
func movedID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// writeBaseMessage writes message id on MOVED-1 as the base writes a post, with body.
func writeBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	movedExec(t, database.Pool, `
		insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
		id, movedIssue, body)
}

// writeBaseWindow writes window suffix of message id with text as the base's tick writes one, through
// embeddings_enqueue_window of message_block with the owner's state stamped beside it, and, where
// vector is not zero, gives it the vector of that value in every dimension as the base's scan
// commits one, at the window's current text.
func writeBaseWindow(t *testing.T, q movedExecer, id, suffix, text string, vector float32) {
	t.Helper()
	owner := "message/" + id
	movedExec(t, q, `
		with stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			values ('message_block', $1, 'base', now())
			on conflict (kind, owner_key) do update set written_at = excluded.written_at
		)
		select embeddings_enqueue_window('message_block', $1 || '#' || $2, $3, array[$2])`, owner, suffix, text)
	if vector != 0 {
		movedExec(t, q, `
			update embeddings set embedding = array_fill($2::real, array[1536])::vector, model = 'base-model',
			       embedded_hash = content_hash, embedded_at = clock_timestamp(), attempt_count = 0
			where kind = 'message_block' and id = $1`, owner+"#"+suffix, vector)
	}
}

// windowSuffixes is the suffixes of the windows of post id on kind's side ("message" or
// "comment"), each with whether it holds a vector, in suffix order.
func windowSuffixes(t *testing.T, q store.Queryer, kind, id string) (suffixes []string, vectors []bool) {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select split_part(id, '#', 2), embedding is not null from embeddings
		where kind = $1 || '_block' and split_part(id, '#', 1) = $1 || '/' || $2
		order by id`, kind, id)
	if err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var suffix string
		var vector bool
		if err := rows.Scan(&suffix, &vector); err != nil {
			t.Fatalf("read a %s window of %s: %v", kind, id, err)
		}
		suffixes, vectors = append(suffixes, suffix), append(vectors, vector)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	return suffixes, vectors
}

// copiedSuffixes is the suffixes of post id's comment-side windows that hold a vector.
func copiedSuffixes(t *testing.T, q store.Queryer, id string) []string {
	t.Helper()
	suffixes, vectors := windowSuffixes(t, q, "comment", id)
	var copied []string
	for index, suffix := range suffixes {
		if vectors[index] {
			copied = append(copied, suffix)
		}
	}
	return copied
}

// requireWindowPairsEqual fails t, naming what, unless each window of each post of ids has its twin
// on the other side, equal on every column the embeddings pair carries.
func requireWindowPairsEqual(t *testing.T, database *store.Store, what string, ids ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		with m as (
			select substr(id, 9) as key, text_snapshot, content_hash, embedded_hash, model, embedding::text as embedding,
			       embedded_at, created_at, dead, dead_model
			from embeddings where kind = 'message_block' and split_part(substr(id, 9), '#', 1) = any($1::text[])
		), c as (
			select substr(id, 9) as key, text_snapshot, content_hash, embedded_hash, model, embedding::text as embedding,
			       embedded_at, created_at, dead, dead_model
			from embeddings where kind = 'comment_block' and split_part(substr(id, 9), '#', 1) = any($1::text[])
		)
		select coalesce(m.key, c.key), m.key is not null, c.key is not null,
		       (m.text_snapshot, m.content_hash, m.embedded_hash, m.model, m.embedding, m.embedded_at, m.created_at, m.dead, m.dead_model)
		       is not distinct from
		       (c.text_snapshot, c.content_hash, c.embedded_hash, c.model, c.embedding, c.embedded_at, c.created_at, c.dead, c.dead_model)
		from m full join c on c.key = m.key
		order by 1`, ids)
	if err != nil {
		t.Fatalf("%s: compare the windows' two sides: %v", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var message, comment, equal bool
		if err := rows.Scan(&key, &message, &comment, &equal); err != nil {
			t.Fatalf("%s: read a compared window: %v", what, err)
		}
		switch {
		case !comment:
			t.Errorf("%s: window %s has no comment_block twin", what, key)
		case !message:
			t.Errorf("%s: comment_block window %s has no message_block row", what, key)
		case !equal:
			t.Errorf("%s: window %s differs between its two sides", what, key)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: compare the windows' two sides: %v", what, err)
	}
}

// copyBatch runs one batch of the vector copy in a transaction of its own and commits it.
func copyBatch(t *testing.T, database *store.Store, what string) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	done, err := CopyMovedEmbeddingsBatch(ctx, tx)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit: %v", what, err)
	}
	return done
}

// copyUntilDone runs the vector copy as the block-index tick runs it, one run a tick, until it
// answers done.
func copyUntilDone(t *testing.T, pool *store.Pool) {
	t.Helper()
	for runs := 1; ; runs++ {
		done, err := CopyMovedEmbeddings(context.Background(), pool)
		if err != nil {
			t.Fatalf("copy the moved posts' windows, run %d: %v", runs, err)
		}
		if done {
			return
		}
		if runs == 100 {
			t.Fatal("the copy of the moved posts' windows is not done after 100 runs")
		}
	}
}

// movedKey is the advisory key of a moved post's windows on kind's side ("message" or "comment"):
// meaning_vectors_sync's key of the owner, which the key triggers take shared on the message side.
func movedKey(kind, id string) string {
	return "meaning_vectors:" + kind + "_block/" + kind + "/" + id
}

// heldKeys is the keys of keys that backend pid holds, granted, in the test's own database.
func heldKeys(t *testing.T, q store.Queryer, pid uint32, keys ...string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select k.key from unnest($2::text[]) as k (key)
		where exists (
			select from pg_locks l
			where l.pid = $1 and l.granted and l.locktype = 'advisory' and l.objsubid = 1
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.classid::bigint = (hashtextextended(k.key, 0) >> 32) & 4294967295
			  and l.objid::bigint = hashtextextended(k.key, 0) & 4294967295)
		order by k.key`, pid, keys)
	if err != nil {
		t.Fatalf("read the advisory keys backend %d holds: %v", pid, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the advisory keys backend %d holds: %v", pid, err)
	}
	return held
}

// waitsOnKey is whether backend pid waits for key, in the test's own database.
func waitsOnKey(t *testing.T, q store.Queryer, pid uint32, key string) bool {
	t.Helper()
	var waits bool
	if err := q.QueryRow(context.Background(), `
		select exists (
			select from pg_locks l
			where l.pid = $1 and not l.granted and l.locktype = 'advisory' and l.objsubid = 1
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.classid::bigint = (hashtextextended($2, 0) >> 32) & 4294967295
			  and l.objid::bigint = hashtextextended($2, 0) & 4294967295)`, pid, key).Scan(&waits); err != nil {
		t.Fatalf("read whether backend %d waits for %s: %v", pid, key, err)
	}
	return waits
}

// oneConnection is one connection of database's pool, held until t ends, and its backend's pid.
func oneConnection(t *testing.T, database *store.Store) (*pgxpool.Conn, uint32) {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	testcleanup.Add(t, conn.Release)
	var pid uint32
	if err := conn.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the connection's backend pid: %v", err)
	}
	return conn, pid
}

// inTransaction runs write in a transaction of its own on conn and commits it, sending what
// failed, or nil, on the channel it returns.
func inTransaction(conn *pgxpool.Conn, write func(ctx context.Context, tx pgx.Tx) error) <-chan error {
	answered := make(chan error, 1)
	go func() {
		ctx := context.Background()
		tx, err := conn.Begin(ctx)
		if err != nil {
			answered <- err
			return
		}
		if err := write(ctx, tx); err != nil {
			_ = tx.Rollback(ctx)
			answered <- err
			return
		}
		answered <- tx.Commit(ctx)
	}()
	return answered
}

// beginHeld begins a transaction on database's pool that the test holds, rolled back when t ends
// unless the test commits it, and answers it with its backend's pid.
func beginHeld(t *testing.T, database *store.Store) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a held transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the held transaction's backend pid: %v", err)
	}
	return tx, pid
}

// TestTheEmbeddingsCopyEndsAndTheGateReadsIt seeds, as the base leaves them, a post of five
// embedded windows and a post of two, migrates, and runs the vector copy a batch at a time: the
// first batch copies the first three windows and ends inside the first post, the second resumes at
// its fourth. A base write between batches rewords a window the copy has not reached, which the
// mirror carries whole; the copy keeps it. Run to its end, the copy leaves both sides equal and
// records done; a run after that reads the record and sends no statement on any embeddings row.
//
// Production change that fails it: a batch of more than three rows, or a cursor that resumes at
// the next owner rather than the next window; a copy that writes over a twin a build wrote; an end
// never recorded; a run past done that reads the message-kind rows again.
func TestTheEmbeddingsCopyEndsAndTheGateReadsIt(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	long, other := movedID(1), movedID(2)
	writeBaseMessage(t, database, long, "A long post.")
	for n := 1; n <= 5; n++ {
		writeBaseWindow(t, database.Pool, long, fmt.Sprintf("b%d", n), fmt.Sprintf("Window %d of the long post.", n), float32(n))
	}
	writeBaseMessage(t, database, other, "Another post.")
	writeBaseWindow(t, database.Pool, other, "b1", "Window 1 of the other post.", 6)
	writeBaseWindow(t, database.Pool, other, "b2", "Window 2 of the other post.", 7)
	migrateMovedPosts(t, database)

	requireCopied := func(what string, wantLong, wantOther []string) {
		t.Helper()
		if got := copiedSuffixes(t, database.Pool, long); !slices.Equal(got, wantLong) {
			t.Errorf("%s: the long post's comment windows holding a vector are %v, want %v", what, got, wantLong)
		}
		if got := copiedSuffixes(t, database.Pool, other); !slices.Equal(got, wantOther) {
			t.Errorf("%s: the other post's comment windows holding a vector are %v, want %v", what, got, wantOther)
		}
	}
	requireCopied("after the migrations", nil, nil)
	if copyBatch(t, database, "the first batch") {
		t.Fatal("the first batch answered done, with four windows left")
	}
	requireCopied("after the first batch", []string{"b1", "b2", "b3"}, nil)
	if copyBatch(t, database, "the second batch") {
		t.Fatal("the second batch answered done, with one window left")
	}
	requireCopied("after the second batch", []string{"b1", "b2", "b3", "b4", "b5"}, []string{"b1"})

	const reworded = "Window 2 of the other post, reworded by the base."
	writeBaseWindow(t, database.Pool, other, "b2", reworded, 0)
	copyUntilDone(t, database.Pool)
	requireWindowPairsEqual(t, database, "after the copy's end", long, other)
	var text string
	if err := database.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind = 'comment_block' and id = $1`,
		"comment/"+other+"#b2").Scan(&text); err != nil {
		t.Fatalf("read the reworded window's twin: %v", err)
	}
	if text != reworded {
		t.Errorf("the twin of the window the base reworded mid-copy holds %q, want the base's %q", text, reworded)
	}

	var ended, done bool
	var before int64
	if err := database.Pool.QueryRow(ctx, `select ended, done, xmin::text::bigint from embeddings_copy`).Scan(&ended, &done, &before); err != nil {
		t.Fatalf("read the copy's record: %v", err)
	}
	if !ended || !done {
		t.Fatalf("the copy's record after its end: ended %t, done %t; want both", ended, done)
	}
	recorder := &storetest.StatementRecorder{}
	traced := storetest.Traced(t, database.Pool, recorder, nil)
	if done, err := CopyMovedEmbeddings(ctx, traced); err != nil || !done {
		t.Fatalf("a run of the copy once it is done answered %t (%v), want done", done, err)
	}
	statements := recorder.Statements()
	namesEmbeddings := regexp.MustCompile(`\bembeddings\b`)
	if len(statements) != 1 || namesEmbeddings.MatchString(statements[0]) {
		t.Errorf("a run of the copy once it is done sent %q; want the one read of its record, naming no embeddings row", statements)
	}
	var after int64
	if err := database.Pool.QueryRow(ctx, `select xmin::text::bigint from embeddings_copy`).Scan(&after); err != nil {
		t.Fatalf("read the copy's record again: %v", err)
	}
	if after != before {
		t.Error("a run of the copy once it is done wrote its record again, want done set once")
	}
}

// TestTheEmbeddingsCopyHoldsAtMostOneBatchOfKeys runs one batch of the vector copy over five posts
// of one embedded window each in a transaction the test holds: it holds the message-side and
// comment-side keys of the first three posts, the owners of the batch's three rows, and no key of
// the other two.
//
// Production change that fails it: a batch of more than three rows, or a pass that copies every
// owner in one transaction, holding a key per moved owner until it commits.
func TestTheEmbeddingsCopyHoldsAtMostOneBatchOfKeys(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	var ids []string
	for n := 11; n <= 15; n++ {
		id := movedID(n)
		ids = append(ids, id)
		writeBaseMessage(t, database, id, fmt.Sprintf("Post %d.", n))
		writeBaseWindow(t, database.Pool, id, "b1", fmt.Sprintf("Post %d's window.", n), float32(n))
	}
	migrateMovedPosts(t, database)

	tx, pid := beginHeld(t, database)
	if done, err := CopyMovedEmbeddingsBatch(context.Background(), tx); err != nil || done {
		t.Fatalf("one batch over five posts answered %t (%v), want not done", done, err)
	}
	var keys, want []string
	for index, id := range ids {
		keys = append(keys, movedKey("comment", id), movedKey("message", id))
		if index < 3 {
			want = append(want, movedKey("comment", id), movedKey("message", id))
		}
	}
	slices.Sort(want)
	if held := heldKeys(t, database.Pool, pid, keys...); !slices.Equal(held, want) {
		t.Errorf("the batch's transaction holds the keys %v, want those of the first three posts alone: %v", held, want)
	}
}

// TestTheEmbeddingsCopySkipsAnOwnerAWriterHolds holds a moved post's message-side key shared, as a
// writer's key trigger holds it, and runs the vector copy: the run ends its batch at once, copies
// nothing and answers not done; once the writer commits, the next run copies the post.
//
// Production change that fails it: a batch that waits for the key (the run does not return while
// the writer holds it), or one that copies the post without the key.
func TestTheEmbeddingsCopySkipsAnOwnerAWriterHolds(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	held, free := movedID(21), movedID(22)
	for _, id := range []string{held, free} {
		writeBaseMessage(t, database, id, "A post.")
		writeBaseWindow(t, database.Pool, id, "b1", "A post's window, "+id+".", 2)
	}
	migrateMovedPosts(t, database)

	writer, _ := beginHeld(t, database)
	movedExec(t, writer, `select pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, movedKey("message", held))
	done, err := CopyMovedEmbeddings(testwait.Context(t), database.Pool)
	if err != nil || done {
		t.Fatalf("the run beside a writer holding a post's key answered %t (%v), want not done", done, err)
	}
	if got := copiedSuffixes(t, database.Pool, held); len(got) != 0 {
		t.Errorf("the run copied the windows %v of the post whose key a writer holds, want none", got)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if done, err := CopyMovedEmbeddings(ctx, database.Pool); err != nil || !done {
		t.Fatalf("the next run answered %t (%v), want done", done, err)
	}
	requireWindowPairsEqual(t, database, "after the next run", held, free)
}

// windowStatement is the one statement the base's and this release's window writers send for an
// owner (refs' writeWindows), for owner of kind with each window of windows (suffix, text): the
// state stamped, every other window of the owner deleted, each of these enqueued.
const windowStatement = `
	with stamped as (
		insert into embedding_window_states (kind, owner_key, block_state, written_at)
		values ($1, $2, 'written', now())
		on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at
	), dropped as (
		delete from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and id <> all(select $2 || '#' || s from unnest($3::text[]) s)
	)
	select embeddings_enqueue_window($1, $2 || '#' || w.suffix, w.text, array[w.suffix])
	from unnest($3::text[], $4::text[]) as w (suffix, text)`

// TestTheKeyTriggersWaitForAHeldBatch holds a batch of the vector copy open after its write, which
// copied the windows of posts D and W, and from other connections deletes D through the comment
// route's statements and writes W's windows as the base does, adding a pending window and dropping
// or rewording none. Each waits on its post's message-side key; once the batch commits, neither
// side holds a window of D, and W's new window has its twin.
//
// Production change that fails it: comments_moved_delete_key dropped (the delete does not wait,
// and its window statement, reading a snapshot from before the batch's commit, leaves the twins
// the batch wrote), or the key-taking of the embeddings and embedding_window_states key triggers
// dropped (the window write does not wait).
func TestTheKeyTriggersWaitForAHeldBatch(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	deleted, written := movedID(31), movedID(32)
	for _, id := range []string{deleted, written} {
		writeBaseMessage(t, database, id, "A post.")
		writeBaseWindow(t, database.Pool, id, "b1", "A post's window, "+id+".", 3)
	}
	migrateMovedPosts(t, database)

	batch, _ := beginHeld(t, database)
	if _, err := CopyMovedEmbeddingsBatch(ctx, batch); err != nil {
		t.Fatalf("the held batch: %v", err)
	}

	deleter, deleterPID := oneConnection(t, database)
	deleting := inTransaction(deleter, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}', body = ''
			where id = $1`, deleted); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, windowStatement, "comment_block", "comment/"+deleted, []string{}, []string{})
		return err
	})
	if answer, early := storetest.WaitForQueuedBehind(t, batch, deleterPID, deleting); early {
		t.Fatalf("the delete of a post the held batch copies answered %v without waiting", answer)
	}
	if !waitsOnKey(t, database.Pool, deleterPID, movedKey("message", deleted)) {
		t.Error("the delete waits behind the batch, but not on its post's message-side key")
	}

	writer, writerPID := oneConnection(t, database)
	writing := inTransaction(writer, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, windowStatement, "message_block", "message/"+written,
			[]string{"b1", "b9"}, []string{"A post's window, " + written + ".", "A new window."})
		return err
	})
	if answer, early := storetest.WaitForQueuedBehind(t, batch, writerPID, writing); early {
		t.Fatalf("the base's window write of a post the held batch copies answered %v without waiting", answer)
	}
	if !waitsOnKey(t, database.Pool, writerPID, movedKey("message", written)) {
		t.Error("the window write waits behind the batch, but not on its post's message-side key")
	}

	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit the held batch: %v", err)
	}
	if err := testwait.Receive(t, "the delete", deleting); err != nil {
		t.Fatalf("the delete: %v", err)
	}
	if err := testwait.Receive(t, "the window write", writing); err != nil {
		t.Fatalf("the window write: %v", err)
	}
	for _, kind := range []string{"message", "comment"} {
		if suffixes, _ := windowSuffixes(t, database.Pool, kind, deleted); len(suffixes) != 0 {
			t.Errorf("the %s side holds the windows %v of the deleted post, want none", kind, suffixes)
		}
	}
	requireWindowPairsEqual(t, database, "after the window write", written)
	if suffixes, _ := windowSuffixes(t, database.Pool, "comment", written); !slices.Equal(suffixes, []string{"b1", "b9"}) {
		t.Errorf("the comment side holds the windows %v of the written post, want b1 and the new b9", suffixes)
	}
}

// writeIndexedBaseMessage writes message id with body as the base writes a post and indexes and
// windows it as the base's tick does (indexBaseMessage), giving each window a vector as the
// base's scan commits one.
func writeIndexedBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	writeBaseMessage(t, database, id, body)
	indexBaseMessage(t, database, id, true)
	movedExec(t, database.Pool, `
		update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = 'base-model',
		       embedded_hash = content_hash, embedded_at = clock_timestamp()
		where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, id)
}

// indexBaseMessage indexes message id from the body its row holds, in a transaction of its own,
// as the base's route or block-index drain indexes it (storetest.IndexBaseMessage), and with
// windows writes its windows as the base's window arm does (storetest.WindowBaseMessage).
func indexBaseMessage(t *testing.T, database *store.Store, id string, windows bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's index of message %s: %v", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), testOrigins); err != nil {
		t.Fatal(err)
	}
	if windows {
		if err := storetest.WindowBaseMessage(ctx, tx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's index of message %s: %v", id, err)
	}
}

// windowItem writes the windows of item id of kind as the window arm does, in a transaction of its
// own.
func windowItem(t *testing.T, database *store.Store, kind refs.ItemKind, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the window write of %s %s: %v", kind, id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if written, err := refs.WriteItemWindows(ctx, tx, kind, id); err != nil || !written {
		t.Fatalf("write the windows of %s %s: %t (%v)", kind, id, written, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the window write of %s %s: %v", kind, id, err)
	}
}

// editMovedPost edits moved post id's comment to body as this release's comment route does, and
// indexes its blocks as the block-index tick does, which leaves its windows owed.
func editMovedPost(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	movedExec(t, database.Pool, `update comments set body = $2, edited_at = now() where id = $1`, id, body)
	if indexed, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool,
		refs.OwedItemBlock{Kind: refs.ItemComment, ID: id}, testOrigins); err != nil || !indexed {
		t.Fatalf("index the edited moved post %s: %t (%v)", id, indexed, err)
	}
}

// twoSections is a body of two sections, so its windows are two: one at each heading.
const twoSections = "# One\n\nThe first section.\n\n# Two\n\nThe second section."

// TestTheVectorPassBringsBackNoRemovedWindow seeds moved post X with two windows the base indexed
// and embedded, migrates, and has this release edit X to drop its second section and window it
// before the vector copy reaches X; the copy then runs to its end, and both sides hold this
// release's one window alone.
//
// Production change that fails it: the window-state mirror without its delete of the other side's
// windows the writer's set lacks (the base's second window stays, and the copy brings its twin
// back), or a copy that inserts a twin the comment side removed.
func TestTheVectorPassBringsBackNoRemovedWindow(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	moved := movedID(41)
	writeIndexedBaseMessage(t, database, moved, twoSections)
	if suffixes, _ := windowSuffixes(t, database.Pool, "message", moved); len(suffixes) != 2 {
		t.Fatalf("the base windowed the post as %v, want two windows", suffixes)
	}
	migrateMovedPosts(t, database)

	editMovedPost(t, database, moved, "# One\n\nThe first section.")
	windowItem(t, database, refs.ItemComment, moved)
	copyUntilDone(t, database.Pool)
	for _, kind := range []string{"message", "comment"} {
		if suffixes, _ := windowSuffixes(t, database.Pool, kind, moved); !slices.Equal(suffixes, []string{"b1"}) {
			t.Errorf("after the copy the %s side holds the windows %v, want this release's b1 alone", kind, suffixes)
		}
	}
}

// TestAWindowWriteRacingABatchKeepsNoDroppedWindow races the vector copy's batch with a writer of a
// moved post on two orders. A writer that takes the post's owner lock first, as a comment-route
// delete or a window write does, makes the batch end at once holding no key of the post, and the
// writer's window write then finishes. A batch that copies the post first makes this release's
// window arm, rewriting the edited post's windows to drop one, wait for the owner lock until the
// batch commits; after both, neither side holds the dropped window.
//
// Production change that fails it: the batch taking its owner locks with store.LockOwner after its
// key statement (it holds the key while it waits for the writer's owner lock, and the writer's key
// trigger waits for that key: PostgreSQL reports a deadlock); the batch without its owner-lock try
// (the window statement waits inside its key trigger on a snapshot from before the batch's commit,
// and the dropped window comes back on both sides).
func TestAWindowWriteRacingABatchKeepsNoDroppedWindow(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	first, edited := movedID(51), movedID(52)
	writeBaseMessage(t, database, first, "A post.")
	writeBaseWindow(t, database.Pool, first, "b1", "A post's window.", 4)
	writeIndexedBaseMessage(t, database, edited, twoSections)
	migrateMovedPosts(t, database)

	writer, _ := beginHeld(t, database)
	if err := store.LockOwner(ctx, writer, store.IssueOwner(movedIssue)); err != nil {
		t.Fatalf("take the owner lock of %s as a writer does: %v", movedIssue, err)
	}
	batch, batchPID := beginHeld(t, database)
	if done, err := CopyMovedEmbeddingsBatch(testwait.Context(t), batch); err != nil || done {
		t.Fatalf("the batch beside a writer holding the owner lock answered %t (%v), want not done", done, err)
	}
	if held := heldKeys(t, database.Pool, batchPID, movedKey("message", first), movedKey("comment", first)); len(held) != 0 {
		t.Errorf("the batch that ended beside the writer holds the keys %v of its post, want none", held)
	}
	movedExec(t, writer, windowStatement, "comment_block", "comment/"+first,
		[]string{"b1", "b7"}, []string{"A post's window.", "A window the writer adds."})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("the writer's window write beside the ended batch: %v", err)
	}
	if err := batch.Rollback(ctx); err != nil {
		t.Fatalf("end the batch that copied nothing: %v", err)
	}

	editMovedPost(t, database, edited, "# One\n\nThe first section.")
	batch, _ = beginHeld(t, database)
	if _, err := CopyMovedEmbeddingsBatch(ctx, batch); err != nil {
		t.Fatalf("the held batch: %v", err)
	}
	if copied := copiedSuffixes(t, batch, edited); !slices.Equal(copied, []string{"b1", "b3"}) {
		t.Fatalf("the held batch copied the edited post's windows %v, want both of the base's, b1 and b3", copied)
	}
	arm, armPID := oneConnection(t, database)
	windowing := inTransaction(arm, func(ctx context.Context, tx pgx.Tx) error {
		_, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, edited)
		return err
	})
	if answer, early := storetest.WaitForQueuedBehind(t, batch, armPID, windowing); early {
		t.Fatalf("the window arm answered %v without waiting for the batch's owner lock", answer)
	}
	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit the held batch: %v", err)
	}
	if err := testwait.Receive(t, "the window arm's write", windowing); err != nil {
		t.Fatalf("the window arm's write: %v", err)
	}
	for _, kind := range []string{"message", "comment"} {
		if suffixes, _ := windowSuffixes(t, database.Pool, kind, edited); !slices.Equal(suffixes, []string{"b1"}) {
			t.Errorf("after the batch and the window write the %s side holds the windows %v, want b1 alone", kind, suffixes)
		}
	}
}
