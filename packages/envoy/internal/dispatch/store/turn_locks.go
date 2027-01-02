package store

import (
	"context"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// LockAdvisory takes lock for tx's transaction. It waits as ExecLockWait does, and only tries while
// BeginInTurn opens the transaction.
func LockAdvisory(ctx context.Context, tx pgx.Tx, lock AdvisoryLock) error {
	return lockAdvisories(ctx, tx, []turnLock{{advisory: lock}}, turnExclusive, false)
}

// LockAdvisoryShared takes lock as LockAdvisory does, and stands beside each other write that shares it.
func LockAdvisoryShared(ctx context.Context, tx pgx.Tx, lock AdvisoryLock) error {
	return lockAdvisories(ctx, tx, []turnLock{{advisory: lock}}, turnShared, false)
}

// LockAdvisories takes the lock of each of args under one key, as LockAdvisory takes one. Those that
// it waits for, it takes in the order of their keys.
func LockAdvisories(ctx context.Context, tx pgx.Tx, key string, args []string) error {
	return lockAdvisories(ctx, tx, advisoriesOf(AdvisoryLock{Key: key}, args), turnExclusive, true)
}

// LockAdvisoriesAndRead takes the locks as LockAdvisories does and then scans the one row of read into
// dest. While BeginInTurn opens the transaction, both go in one round trip.
func LockAdvisoriesAndRead(ctx context.Context, tx pgx.Tx, key string, args []string, read string, readArgs []any, dest ...any) error {
	locks := advisoriesOf(AdvisoryLock{Key: key}, args)
	if turn := openingTurn(tx); turn != nil && len(locks) != 0 {
		return turn.take(ctx, tx, locks, turnExclusive, true, &guardedRead{sql: read, args: readArgs, dest: dest})
	}
	if err := lockAdvisories(ctx, tx, locks, turnExclusive, true); err != nil {
		return err
	}
	return tx.QueryRow(ctx, read, readArgs...).Scan(dest...)
}

// LockAdvisoriesShared takes the locks as LockAdvisories does, and stands beside each other write that
// shares them.
func LockAdvisoriesShared(ctx context.Context, tx pgx.Tx, key string, args []string) error {
	return lockAdvisories(ctx, tx, advisoriesOf(AdvisoryLock{Key: key}, args), turnShared, true)
}

func advisoriesOf(lock AdvisoryLock, args []string) []turnLock {
	locks := make([]turnLock, len(args))
	for index, arg := range args {
		lock.Arg = arg
		locks[index] = turnLock{advisory: lock}
	}
	return locks
}

func lockAdvisories(ctx context.Context, tx pgx.Tx, locks []turnLock, mode turnMode, listed bool) error {
	if len(locks) == 0 {
		return nil
	}
	if turn := openingTurn(tx); turn != nil {
		return turn.take(ctx, tx, locks, mode, listed, nil)
	}
	statement, args := turnStatement(locks, mode)
	return ExecLockWait(ctx, tx, statement, args...)
}

// LockRows runs sql, a statement that ends with the clause of its row lock (for update, for share),
// and answers its command tag. It waits as ExecLockWaitTag does. While BeginInTurn opens the
// transaction it only tries, so a row that another transaction has ends the opening, which runs again
// some milliseconds later.
func LockRows(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgconn.CommandTag, error) {
	turn := openingTurn(tx)
	if turn == nil {
		return ExecLockWaitTag(ctx, tx, sql, args...)
	}
	var tag pgconn.CommandTag
	err := turn.tryRows(func() (err error) {
		tag, err = tx.Exec(ctx, sql+onlyTried, args...)
		return err
	})
	return tag, err
}

// AwaitRows waits in an opening as LockRows does and keeps none of the rows. It is for a write that
// takes them only after its work on a document: where another write has them for long, the write waits
// without a connection and without the locks of its opening. Outside an opening it does nothing.
func AwaitRows(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	turn := openingTurn(tx)
	if turn == nil {
		return nil
	}
	return turn.tryRows(func() error {
		batch := &pgx.Batch{}
		batch.Queue(`savepoint awaited_rows`)
		batch.Queue(sql+onlyTried, args...)
		batch.Queue(`rollback to savepoint awaited_rows`)
		batch.Queue(`release savepoint awaited_rows`)
		return tx.SendBatch(ctx, batch).Close()
	})
}

// ReadLockedRows is LockRows for a statement that reads the rows it locks. It calls read for each.
func ReadLockedRows(ctx context.Context, tx pgx.Tx, read func(pgx.CollectableRow) error, sql string, args ...any) error {
	collect := func(rows pgx.Rows) error {
		_, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) { return struct{}{}, read(row) })
		return err
	}
	if turn := openingTurn(tx); turn != nil {
		batch := &pgx.Batch{}
		batch.Queue(sql+onlyTried, args...).Query(collect)
		return turn.tryRows(func() error { return tx.SendBatch(ctx, batch).Close() })
	}
	batch := &LockBatch{}
	QueueLockWait(batch, "", sql, args...).Query(collect)
	return SendBatch(ctx, tx, batch)
}

const onlyTried = " nowait"

func (t *turnTx) tryRows(try func() error) error {
	if t.busy {
		return errTurnBusy
	}
	err := try()
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.busy, t.elsewhere = true, turnLock{rows: true}
		t.writer.queue.noteFound(t.writer.turn, t.elsewhere)
		return errTurnBusy
	}
	if err == nil {
		t.writer.noteHeld()
	}
	return err
}

// LockRow is LockRows for one row that sql reads into dest, for duty.CheckFence: this package
// imports duty, which finds the method on its transaction.
func (t *turnTx) LockRow(ctx context.Context, sql string, args []any, dest ...any) error {
	return t.lockRow(ctx, t.Tx, sql, args, dest)
}

// LockRow is the method of the transaction that s is a savepoint of.
func (s *turnSavepoint) LockRow(ctx context.Context, sql string, args []any, dest ...any) error {
	return s.root.lockRow(ctx, s.Tx, sql, args, dest)
}

func (t *turnTx) lockRow(ctx context.Context, tx pgx.Tx, sql string, args, dest []any) error {
	if !t.opening {
		return tx.QueryRow(ctx, sql, args...).Scan(dest...)
	}
	return t.tryRows(func() error { return tx.QueryRow(ctx, sql+onlyTried, args...).Scan(dest...) })
}
