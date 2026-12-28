package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lockOrderDocument = "b2000000-0000-4000-8000-000000000001"

type rowsWriter struct {
	name string
	run  func(ctx context.Context, database *store.Store) error
}

type embedderWrite struct {
	name    string
	seed    func(t *testing.T, database *store.Store) []pendingRow
	run     func(ctx context.Context, deps Deps, rows []pendingRow) error
	rewrite string
}

var embedderCommit = embedderWrite{"the commit of the vectors", seedLockOrderWindows,
	func(ctx context.Context, deps Deps, rows []pendingRow) error {
		_, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)))
		return err
	}, rewriteLockOrderWindow}

var embedderWrites = []embedderWrite{
	{"the renewal of the claim", seedLockOrderWindows, extendClaim, rewriteLockOrderWindow},
	embedderCommit,
	{"the schedule of a retry", seedLockOrderWindows, func(ctx context.Context, deps Deps, rows []pendingRow) error {
		if retryRows(ctx, deps, rows, false) {
			return errors.New("the retry was not written")
		}
		return nil
	}, rewriteLockOrderWindow},
	{"the repair of stale issues", seedLockOrderIssues, func(ctx context.Context, deps Deps, _ []pendingRow) error {
		var repaired int64
		step := coverStep{&repaired, repairStaleIssues, []any{issueKind, coverageStatementRows}}
		return step.run(ctx, deps, issueKind)
	}, `update issues set title = 'Rewritten' where key = $2 and $1::text = 'issue'`},
}

const rewriteLockOrderWindow = `select embeddings_enqueue_window($1, $2, 'Rewritten', array['b2'])`

func (w embedderWrite) of(rows []pendingRow) rowsWriter {
	return rowsWriter{w.name, func(ctx context.Context, database *store.Store) error {
		return w.run(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, rows)
	}}
}

// seedLockOrderWindows stores three windows from the last key to the first and answers them in that order, so that a
// statement that takes its rows as it is given or as it finds them does not take them by key.
func seedLockOrderWindows(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ORDER', 'Lock order', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'ORDER', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, lockOrderDocument)
	for _, block := range []string{"b3", "b2", "b1"} {
		enqueueWindow(t, database.Pool, refs.DocumentWindowKind, lockOrderDocument, block, "The window of "+block, block)
	}
	return lockOrderRows(t, database, refs.DocumentWindowKind)
}

// seedLockOrderIssues is seedLockOrderWindows for issues, whose rows hold the hash of an older title.
func seedLockOrderIssues(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	for _, issue := range []string{"ORDER-3", "ORDER-2", "ORDER-1"} {
		seedIssue(t, database, "ORDER", issue, "The title of "+issue)
	}
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = title || ', restored' where project_key = 'ORDER'`)
	})
	return lockOrderRows(t, database, issueKind)
}

func lockOrderRows(t *testing.T, database *store.Store, kind string) []pendingRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, text_snapshot, content_hash from embeddings where kind = $1 order by id desc`, kind)
	if err != nil {
		t.Fatalf("read the seeded rows: %v", err)
	}
	seeded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRow, error) {
		var read pendingRow
		err := row.Scan(&read.kind, &read.id, &read.text, &read.contentHash)
		return read, err
	})
	if err != nil || len(seeded) != 3 {
		t.Fatalf("read %d seeded rows, want 3: %v", len(seeded), err)
	}
	return seeded
}

// writeInKeyOrder locks the rows by their key and then writes them, in one transaction.
func writeInKeyOrder(rows []pendingRow) rowsWriter {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.id
	}
	return rowsWriter{"a write in key order", func(ctx context.Context, database *store.Store) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			for _, statement := range []string{
				`select from embeddings where kind = $1 and id = any($2::text[]) order by kind, id for update`,
				`update embeddings set covers = covers where kind = $1 and id = any($2::text[])`,
			} {
				if _, err := tx.Exec(ctx, statement, rows[0].kind, ids); err != nil {
					return err
				}
			}
			return nil
		})
	}}
}

// startBehind starts the writer on a connection of its own and returns once it waits for holder, directly or behind
// another writer.
func startBehind(t *testing.T, database *store.Store, holder pgx.Tx, writer rowsWriter) <-chan error {
	t.Helper()
	backend := storetest.SingleConnection(t, database)
	// A merge join reads the rows by key, and would hide that a statement asks for no order.
	mustExec(t, backend.Pool, `set enable_mergejoin = off`)
	var pid uint32
	if err := backend.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s: %v", writer.name, err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered, returned := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(returned)
		answered <- writer.run(ctx, backend)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, writer.name+" to return", returned)
	})
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s did not wait for the held row: %v", writer.name, err)
	}
	return answered
}

func beginHolding(t *testing.T, database *store.Store, statement string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds a row: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if tag, err := holder.Exec(context.Background(), statement, args...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold one row: %d rows, %v", tag.RowsAffected(), err)
	}
	return holder
}

// requireBothFinish makes two writers of the same three rows meet. While the middle row is held, each of them takes the
// row that it takes first and waits for the middle one. Two that begin at different ends each hold what the other needs.
func requireBothFinish(t *testing.T, database *store.Store, middle pendingRow, first, second rowsWriter) {
	t.Helper()
	holder := beginHolding(t, database, `select from embeddings where kind = $1 and id = $2 for update`, middle.kind, middle.id)
	firstAnswer := startBehind(t, database, holder, first)
	secondAnswer := startBehind(t, database, holder, second)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the middle row: %v", err)
	}
	firstErr := testwait.Receive(t, first.name+" once the middle row is free", firstAnswer)
	secondErr := testwait.Receive(t, second.name+" once the middle row is free", secondAnswer)
	if firstErr != nil || secondErr != nil {
		t.Errorf("%s ended with %v and %s with %v, want both to finish", first.name, firstErr, second.name, secondErr)
	}
}

// TestTheEmbedderAndAWriteInKeyOrderBothFinish: Postgres ends one of two transactions that hold a row the other waits
// for, so an embedder that took its rows in no order would lose its write, or cost the other transaction its own.
func TestTheEmbedderAndAWriteInKeyOrderBothFinish(t *testing.T) {
	t.Parallel()
	for _, write := range embedderWrites {
		t.Run(write.name+" first", func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			rows := write.seed(t, database)
			requireBothFinish(t, database, rows[1], write.of(rows), writeInKeyOrder(rows))
		})
		t.Run(write.name+" second", func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			rows := write.seed(t, database)
			requireBothFinish(t, database, rows[1], writeInKeyOrder(rows), write.of(rows))
		})
	}
}

// TestTheEmbedderLeavesARowThatChangedWhileItWaited: each write of the embedder is for the text that it read, so a row
// whose text another transaction changes while the embedder waits for its lock keeps all that this transaction wrote.
func TestTheEmbedderLeavesARowThatChangedWhileItWaited(t *testing.T) {
	t.Parallel()
	for _, write := range embedderWrites {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			rows := write.seed(t, database)
			read := func(q store.Queryer, row pendingRow) string {
				t.Helper()
				var stored string
				if err := q.QueryRow(ctx, `select to_jsonb(e)::text from embeddings e where kind = $1 and id = $2`, row.kind, row.id).Scan(&stored); err != nil {
					t.Fatalf("read the row of %s: %v", row.id, err)
				}
				return stored
			}
			want := map[string]string{}
			for _, row := range rows {
				want[row.id] = read(database.Pool, row)
			}
			rewriter := beginHolding(t, database, write.rewrite, rows[1].kind, rows[1].id)
			rewritten := read(rewriter, rows[1])
			if rewritten == want[rows[1].id] {
				t.Fatalf("the rewrite left the row of %s as it was: %s", rows[1].id, rewritten)
			}
			answered := startBehind(t, database, rewriter, write.of(rows))
			if err := rewriter.Commit(ctx); err != nil {
				t.Fatalf("commit the rewrite: %v", err)
			}
			if err := testwait.Receive(t, fmt.Sprintf("%s after the rewrite", write.name), answered); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			if got := read(database.Pool, rows[1]); got != rewritten {
				t.Errorf("%s changed the row that was rewritten meanwhile\n from %s\n   to %s", write.name, rewritten, got)
			}
			for _, row := range []pendingRow{rows[0], rows[2]} {
				if read(database.Pool, row) == want[row.id] {
					t.Errorf("%s did not write the row of %s, whose text stands", write.name, row.id)
				}
			}
		})
	}
}
