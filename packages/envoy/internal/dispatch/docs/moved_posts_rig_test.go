package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedIssue is the issue every moved post of these tests is posted on, in project MOVED.
const movedIssue = "MOVED-1"

// twoSections is a body of two sections, so its windows are two: one at each heading.
const twoSections = "# One\n\nThe first section.\n\n# Two\n\nThe second section."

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

// movedID is the uuid of the n-th moved post of a test, so the posts sort by n as the moved posts'
// tick walks them.
func movedID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// writeBaseMessage writes message id on MOVED-1 as the base writes a post, with body.
func writeBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	movedExec(t, database.Pool, `
		insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
		id, movedIssue, body)
}

// writeIndexedBaseMessage writes message id with body as the base writes a post and indexes and
// windows it as the base's tick does (indexBaseMessage), giving each window a vector as the
// base's scan commits one.
func writeIndexedBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	writeBaseMessage(t, database, id, body)
	indexBaseMessage(t, database, id, true)
	embedBaseWindows(t, database, id)
}

// embedBaseWindows gives each window of message id a vector at its current text, as the base's scan
// commits one.
func embedBaseWindows(t *testing.T, database *store.Store, id string) {
	t.Helper()
	movedExec(t, database.Pool, `
		update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = 'base-model',
		       embedded_hash = content_hash, embedded_at = clock_timestamp()
		where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, id)
}

// inMovedTransaction runs write in a transaction of its own and commits it, failing t on its error.
func inMovedTransaction(t *testing.T, database *store.Store, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write of a moved post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(ctx, tx); err != nil {
		t.Fatalf("write a moved post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a write of a moved post: %v", err)
	}
}

// indexBaseMessage indexes message id from the body its row holds, in a transaction of its own,
// as the base's route or block-index drain indexes it (storetest.IndexBaseMessage), and with
// windows writes its windows as the base's window arm does (storetest.WindowBaseMessage).
func indexBaseMessage(t *testing.T, database *store.Store, id string, windows bool) {
	t.Helper()
	inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error {
		if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), testOrigins); err != nil || !windows {
			return err
		}
		return storetest.WindowBaseMessage(ctx, tx, id)
	})
}

// postWindow is one window of a post: its suffix, its text, and whether it holds a vector of its
// current text.
type postWindow struct {
	Suffix, Text string
	Embedded     bool
}

// postWindowsOf is the windows of post id on kind's side ("message" or "comment"), in suffix order.
func postWindowsOf(t *testing.T, q store.Queryer, kind, id string) []postWindow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select split_part(id, '#', 2), text_snapshot, embedding is not null and embedded_hash is not distinct from content_hash
		from embeddings where kind = $1 || '_block' and split_part(id, '#', 1) = $1 || '/' || $2
		order by id`, kind, id)
	if err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	windows, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (postWindow, error) {
		var window postWindow
		err := row.Scan(&window.Suffix, &window.Text, &window.Embedded)
		return window, err
	})
	if err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	return windows
}

// embedPendingBatch runs one batch of the embedding queue over embedder and answers how many rows
// it settled.
func embedPendingBatch(t *testing.T, database *store.Store, embedder *countedEmbedder) int {
	t.Helper()
	succeeded, failed, _, _, err := embedqueue.ProcessBatch(context.Background(), embedqueue.Deps{Store: database, Embedder: embedder})
	if err != nil || failed != 0 {
		t.Fatalf("embed the pending windows: %d failed (%v)", failed, err)
	}
	return succeeded
}
