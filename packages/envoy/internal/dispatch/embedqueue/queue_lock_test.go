package embedqueue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type queueRowsWrite struct {
	name string
	run  func(ctx context.Context, deps Deps, rows []pendingRow) error
}

var queueRowsWrites = []queueRowsWrite{
	{"renew the claim", extendClaim},
	{"commit the vectors", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		_, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)))
		return err
	}},
	{"schedule the retry", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		if retryRows(ctx, deps, rows, false) {
			return errors.New("the retry was not written")
		}
		return nil
	}},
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
				statement = withoutWindowLockClause(t, statement, windowLockOrder)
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
