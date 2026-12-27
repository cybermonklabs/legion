package embedqueue

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keyMoveDocument      = "a1000000-0000-4000-8000-000000000001"
	keyMoveOtherDocument = "f1000000-0000-4000-8000-000000000001"
	keyMoveRowOrder      = "order by e.kind, e.id "
)

func keyMoveRows() []pendingRow {
	rows := []pendingRow{
		{id: keyMoveDocument + "#b2", text: "The second window"},
		{id: keyMoveOtherDocument + "#b1", text: "The window of another document"},
		{id: keyMoveDocument + "#b1", text: "The first window"},
	}
	for index := range rows {
		rows[index].kind = "document_block"
		rows[index].contentHash = fmt.Sprintf("%x", sha256.Sum256([]byte(rows[index].text)))
	}
	return rows
}

func seedKeyMoveRows(t *testing.T, database *store.Store, rows []pendingRow) {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('MOVEA', 'From', 'alice'), ('MOVEB', 'To', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'MOVEA', 'moved', 'Moved', 'doc', '{"kind":"user","id":"alice"}'),
		       ($2::uuid, 'MOVEA', 'other', 'Other', 'doc', '{"kind":"user","id":"alice"}')`, keyMoveDocument, keyMoveOtherDocument)
	for _, row := range rows {
		owner, block, _ := strings.Cut(row.id, "#")
		enqueueWindow(t, database.Pool, row.kind, owner, block, row.text, block)
	}
}

type queueRowsWrite struct {
	name  string
	run   func(ctx context.Context, deps Deps, rows []pendingRow) error
	wrote string
}

var queueRowsWrites = []queueRowsWrite{
	{"renew the claim", extendClaim, `next_attempt_at > pending_since + interval '1 minute'`},
	{"commit the vectors", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		_, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)))
		return err
	}, `embedded_hash = content_hash`},
	{"schedule the retry", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		if retryRows(ctx, deps, rows, false) {
			return errors.New("the retry was not written")
		}
		return nil
	}, `attempt_count = 1`},
}

type sentBatches struct{ sentRecorder }

func (r *sentBatches) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		r.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (r *sentBatches) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *sentBatches) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func withoutKeyMoveRowOrder(t *testing.T, statement string) string {
	t.Helper()
	if strings.Count(statement, keyMoveRowOrder) != 1 {
		t.Fatalf("the statement does not lock its rows once in the order %q: %s", keyMoveRowOrder, statement)
	}
	return strings.Replace(statement, keyMoveRowOrder, "", 1)
}

// The rows are not stored yet, so this run of the queue's own write sends its statement and changes nothing.
func sentWithoutRows(t *testing.T, database *store.Store, write queueRowsWrite, rows []pendingRow) sentStatement {
	t.Helper()
	recorder := &sentBatches{}
	deps := Deps{Store: storetest.TracedStore(t, database, recorder), Embedder: &fakeEmbedder{}}
	if err := write.run(testwait.Context(t), deps, rows); err != nil {
		t.Fatalf("%s for rows that are not stored: %v", write.name, err)
	}
	writes := slices.DeleteFunc(recorder.take(), func(sent sentStatement) bool { return !strings.Contains(sent.sql, "update embeddings") })
	if len(writes) != 1 {
		t.Fatalf("%s sent %d updates of embeddings, want 1", write.name, len(writes))
	}
	return writes[0]
}

func startInBackground(t *testing.T, ctx context.Context, what string, work func(ctx context.Context) error) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		answered <- work(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, what+" to return", joined)
	})
	return answered
}

func beginForTest(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func holdWindow(t *testing.T, ctx context.Context, database *store.Store, id string) pgx.Tx {
	t.Helper()
	holder := beginForTest(t, ctx, database)
	tag, err := holder.Exec(ctx, `select from embeddings where kind = 'document_block' and id = $1 for no key update`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the window %s: %d rows, %v", id, tag.RowsAffected(), err)
	}
	return holder
}

func queueBackend(t *testing.T, ctx context.Context, database *store.Store) (*store.Store, uint32) {
	t.Helper()
	queue := storetest.SingleConnection(t, database)
	var pid uint32
	if err := queue.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the queue's backend: %v", err)
	}
	return queue, pid
}

func startKeyMoveOfDocument(t *testing.T, ctx context.Context, database *store.Store) (<-chan error, uint32) {
	t.Helper()
	mover := beginForTest(t, ctx, database)
	pid := mover.Conn().PgConn().PID()
	return startInBackground(t, ctx, "the key move", func(ctx context.Context) error {
		if _, err := mover.Exec(ctx, `update artifacts set project_key = 'MOVEB' where id = $1::uuid`, keyMoveDocument); err != nil {
			return err
		}
		return mover.Commit(ctx)
	}), pid
}

func raceQueueWriteFirst(t *testing.T, ctx context.Context, database *store.Store, write func(ctx context.Context, queue *store.Store) error) (writeErr, moveErr error) {
	t.Helper()
	holder := holdWindow(t, ctx, database, keyMoveOtherDocument+"#b1")
	queue, queuePID := queueBackend(t, ctx, database)
	written := startInBackground(t, ctx, "the queue's write", func(ctx context.Context) error { return write(ctx, queue) })
	if err, early := storetest.WaitForQueuedBehind(t, holder, queuePID, written); early {
		t.Fatalf("the queue's write did not wait for the held window: %v", err)
	}
	moved, movePID := startKeyMoveOfDocument(t, ctx, database)
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, queuePID, movePID, moved); early {
		t.Fatalf("the key move did not wait for the queue's write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held window: %v", err)
	}
	return testwait.Receive(t, "the queue's write after the held window is free", written), testwait.Receive(t, "the key move after the queue's write", moved)
}

func raceKeyMoveFirst(t *testing.T, ctx context.Context, database *store.Store, write func(ctx context.Context, queue *store.Store) error) (writeErr, moveErr error) {
	t.Helper()
	holder := holdWindow(t, ctx, database, keyMoveDocument+"#b2")
	moved, movePID := startKeyMoveOfDocument(t, ctx, database)
	if err, early := storetest.WaitForQueuedBehind(t, holder, movePID, moved); early {
		t.Fatalf("the key move did not wait for the held window: %v", err)
	}
	queue, queuePID := queueBackend(t, ctx, database)
	written := startInBackground(t, ctx, "the queue's write", func(ctx context.Context) error { return write(ctx, queue) })
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, movePID, queuePID, written); early {
		t.Fatalf("the queue's write did not wait for the key move: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held window: %v", err)
	}
	return testwait.Receive(t, "the queue's write after the key move", written), testwait.Receive(t, "the key move after the held window is free", moved)
}

func TestAKeyMoveAndAQueueWriteOfTheSameWindowsBothFinish(t *testing.T) {
	t.Parallel()
	for _, write := range queueRowsWrites {
		for _, start := range []struct {
			name string
			race func(*testing.T, context.Context, *store.Store, func(context.Context, *store.Store) error) (error, error)
		}{
			{"the write first", raceQueueWriteFirst},
			{"the key move first", raceKeyMoveFirst},
		} {
			t.Run(write.name+"/"+start.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database, rows := storetest.Open(t), keyMoveRows()
				seedKeyMoveRows(t, database, rows)
				writeErr, moveErr := start.race(t, ctx, database, func(ctx context.Context, queue *store.Store) error {
					return write.run(ctx, Deps{Store: queue, Embedder: &fakeEmbedder{}}, rows)
				})
				if writeErr != nil || moveErr != nil {
					t.Fatalf("the two cannot both finish: the queue's write %v, the key move %v", writeErr, moveErr)
				}
				var stored, written int
				if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where `+write.wrote+`
						and project_key = case when id = $1 then 'MOVEA' else 'MOVEB' end)
					from embeddings where kind = 'document_block'`, keyMoveOtherDocument+"#b1").Scan(&stored, &written); err != nil {
					t.Fatalf("read the windows: %v", err)
				}
				if stored != len(rows) || written != len(rows) {
					t.Errorf("%d of %d windows hold both the queue's write and their document's project, want %d of %d", written, stored, len(rows), len(rows))
				}
			})
		}
	}
}

func TestAQueueWriteThatLocksItsRowsInNoOrderDeadlocksWithAKeyMove(t *testing.T) {
	t.Parallel()
	for _, write := range queueRowsWrites {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, rows := storetest.Open(t), keyMoveRows()
			sent := sentWithoutRows(t, database, write, rows)
			unordered := withoutKeyMoveRowOrder(t, sent.sql)
			seedKeyMoveRows(t, database, rows)
			writeErr, moveErr := raceQueueWriteFirst(t, ctx, database, func(ctx context.Context, queue *store.Store) error {
				// A merge join would sort the rows by the key and take them in order after all.
				if _, err := queue.Pool.Exec(ctx, `set enable_mergejoin = off`); err != nil {
					return err
				}
				_, err := queue.Pool.Exec(ctx, unordered, sent.args...)
				return err
			})
			if !store.ReadSQLState(writeErr).Is(pgerrcode.DeadlockDetected) && !store.ReadSQLState(moveErr).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the two did not deadlock: the queue's write %v, the key move %v", writeErr, moveErr)
			}
		})
	}
}

func TestTheRepairOfStaleIssuesTakesTheirRowsInKeyOrder(t *testing.T) {
	t.Parallel()
	for _, ordered := range []bool{true, false} {
		t.Run(map[bool]string{true: "as the pass sends it", false: "without its order"}[ordered], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			const first, second = "STALE-1", "STALE-2"
			seedIssue(t, database, "STALE", second, "The second issue")
			seedIssue(t, database, "STALE", first, "The first issue")
			withTableTriggersOff(t, database, "issues", func(q querier) {
				mustExec(t, q, `update issues set title = title || ', restored' where project_key = 'STALE'`)
			})
			editor := beginForTest(t, ctx, database)
			if _, err := editor.Exec(ctx, `update issues set title = 'The first issue, edited' where key = $1`, first); err != nil {
				t.Fatalf("edit the first issue: %v", err)
			}

			statement := repairStaleIssues
			if !ordered {
				statement = withoutKeyMoveRowOrder(t, statement)
			}
			queue, queuePID := queueBackend(t, ctx, database)
			var changed int64
			repaired := startInBackground(t, ctx, "the repair", func(ctx context.Context) error {
				for _, setting := range []string{
					"set enable_indexscan = off",
					"set enable_indexonlyscan = off",
					"set enable_bitmapscan = off",
					"set enable_mergejoin = off",
					"set enable_hashjoin = off",
				} {
					if _, err := queue.Pool.Exec(ctx, setting); err != nil {
						return err
					}
				}
				tag, err := queue.Pool.Exec(ctx, statement, issueKind, coverageStatementRows)
				changed = tag.RowsAffected()
				return err
			})
			if err, early := storetest.WaitForQueuedBehind(t, editor, queuePID, repaired); early {
				t.Fatalf("the repair did not wait for the edited issue's row: %v", err)
			}
			var free bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from embeddings where kind = 'issue' and id = $1 for no key update skip locked)`, second).Scan(&free); err != nil {
				t.Fatalf("probe the second issue's row: %v", err)
			}
			if free != ordered {
				t.Errorf("while the repair waits for the first issue's row, the second's is free: %t, want %t", free, ordered)
			}
			if err := editor.Commit(ctx); err != nil {
				t.Fatalf("commit the edit: %v", err)
			}
			if err := testwait.Receive(t, "the repair after the edit commits", repaired); err != nil {
				t.Fatalf("repair the stale rows: %v", err)
			}
			if changed != 1 {
				t.Errorf("the repair changed %d rows, want the one that no edit wrote meanwhile", changed)
			}
			for issue, want := range map[string]string{first: "The first issue, edited", second: "The second issue, restored"} {
				if text, _ := issueRow(t, database, issue); text != want {
					t.Errorf("the row of %s holds %q, want %q", issue, text, want)
				}
			}
		})
	}
}
