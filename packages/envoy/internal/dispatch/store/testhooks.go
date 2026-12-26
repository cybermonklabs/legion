package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

// WithTransactionInstrumentForTest returns ctx naming wrap as the instrument of every transaction
// the pool (Pool.Begin, Pool.BeginTx) or BeginOn begins under it. wrap is handed the driver
// transaction right after its BEGIN, and the transaction it returns stands between the store's
// transaction and the driver: every statement the store's transaction sends from then on reaches
// the driver through it, the graph protocol's open, lazy lock and seal and the COMMIT or ROLLBACK
// included. The store's transaction stays the one the caller holds and hands to the code under
// test, with its own graph state, BeforeCommit step, hold mark and commit path, so an opened graph
// transaction still seals as the last statement before COMMIT. The instrument delegates to the
// driver transaction whatever it does not change. A test fails a statement before it runs with it,
// which a pgx tracer cannot: a tracer answers no error. A wrap that returns nil instruments
// nothing. A test passes ctx to the Begin it instruments alone, not to the code under test, whose
// own transactions it would instrument too. No production code calls it.
func WithTransactionInstrumentForTest(ctx context.Context, wrap func(driver pgx.Tx) pgx.Tx) context.Context {
	return context.WithValue(ctx, transactionInstrumentKey{}, wrap)
}

// WriteBatchStatementsForTest returns the SQL of batch's queued statements, in queue order.
// It neither builds arguments nor sends a statement or claims a successful transaction. The
// marking-rule digest reads the statements its real producer queued with it; its fixture rows
// need not be valid database writes. No production code calls it.
func WriteBatchStatementsForTest(batch *WriteBatch) []string {
	statements := make([]string, len(batch.batch.QueuedQueries))
	for index, query := range batch.batch.QueuedQueries {
		statements[index] = query.SQL
	}
	return statements
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }
