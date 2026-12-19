package store

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

// CountedArgumentBytesForTest is how many of arg's bytes argumentReleaser counts toward
// largeArgumentBytes (knownArgumentBytes), 0 for a kind it does not count. A test in package api
// reads every large write's arguments with it, so it holds those writes to the kinds the release
// counts and not to a copy of that list.
func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

// ErrNotInstrumentableForTest refuses InstrumentTransactionForTest a transaction whose every
// statement the instrument could not see: one that is not a top-level transaction Pool.Begin,
// Pool.BeginTx or BeginOn returned (a transaction under a cut, a savepoint, another pool's or a
// raw connection's own, or nil), one that has already sent a statement past its BEGIN, handed out
// its raw connection or ended, and one already enabled as a graph transaction.
var ErrNotInstrumentableForTest = errors.New("store: only a top-level transaction of this package that has sent nothing and enabled nothing can be instrumented")

// InstrumentTransactionForTest puts the transaction wrap returns between tx and its driver
// transaction, which wrap is handed: every statement tx sends from then on reaches the driver
// through it, the graph protocol's open, lazy lock and seal and the COMMIT or ROLLBACK included.
// tx stays the transaction its caller holds and hands to the code under test, with its own graph
// state, BeforeCommit step, hold mark and commit path, so an opened graph transaction still seals
// as the last statement before COMMIT. The wrapper delegates to the driver transaction whatever it
// does not change, Commit, Rollback and Conn among them. A test fails a statement before it runs
// with it, which a pgx tracer cannot: a tracer answers no error. It refuses, changing nothing, a
// transaction the instrument would not see whole (ErrNotInstrumentableForTest), and a wrap that
// returns nil. No production code calls it.
func InstrumentTransactionForTest(tx pgx.Tx, wrap func(driver pgx.Tx) pgx.Tx) error {
	tracked, ok := tx.(*trackedTx)
	if !ok || tracked == nil || wrap == nil || tracked.sent.Load() || tracked.graph.enabled || tracked.graph.identity != "" || tracked.graph.sealed {
		return ErrNotInstrumentableForTest
	}
	instrument := wrap(tracked.Tx)
	if instrument == nil {
		return ErrNotInstrumentableForTest
	}
	tracked.Tx = instrument
	return nil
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

// SetLockingDeadlineForTest sets the Deadline of s's lock discipline (locking) to d
// (pgmigrate.Locking.Deadline). A test-support package outside this one cannot reach the field, so
// storetest sets it through this call on each store it makes. It changes s alone: every other Store
// keeps its own Deadline, and a Store Open returns keeps the zero value, production's. The field
// has no lock, so the caller sets it before s runs anything that reads it.
func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }
