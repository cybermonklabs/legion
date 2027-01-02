package store

import (
	"context"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// LockAdvisory takes the lock of take, a take of the lock registry, in its mode, Exclusive or Shared,
// for tx's transaction: the registry's wait over its key (advisorystore.WaitKeys), which waits as
// ExecLockWait does. While BeginInTurn opens the transaction it only tries the key, with the row's
// try in that mode (advisorystore.TryKeys), and it panics for a row that lists no such try
// (advisorystore.Row.Tries).
func LockAdvisory(ctx context.Context, tx pgx.Tx, take advisorystore.Take) error {
	return lockAdvisories(ctx, tx, []advisorystore.Take{take}, false, nil)
}

// LockAdvisories takes the keys of takes, takes of one row in one mode, each key once, as
// LockAdvisory takes one. Those that it waits for, it takes in the order of their keys.
func LockAdvisories(ctx context.Context, tx pgx.Tx, takes ...advisorystore.Take) error {
	return lockAdvisories(ctx, tx, takes, true, nil)
}

// LockAdvisoriesAndRead takes the keys as LockAdvisories does and then scans the one row of read into
// dest. While BeginInTurn opens the transaction, both go in one round trip; elsewhere the read goes
// after the wait, under the statement_timeout that the wait gave back.
func LockAdvisoriesAndRead(ctx context.Context, tx pgx.Tx, takes []advisorystore.Take, read string, readArgs []any, dest ...any) error {
	return lockAdvisories(ctx, tx, takes, true, &guardedRead{sql: read, args: readArgs, dest: dest})
}

func advisoriesOf(lock AdvisoryLock, args []string) []turnLock {
	locks := make([]turnLock, len(args))
	for index, arg := range args {
		lock.Arg = arg
		locks[index] = turnLock{advisory: lock}
	}
	return locks
}

func lockAdvisories(ctx context.Context, tx pgx.Tx, takes []advisorystore.Take, listed bool, read *guardedRead) error {
	var keys []advisorystore.TakeKey
	if len(takes) == 1 {
		keys = takes[0].Keys()
	} else {
		seen := make(map[string]bool, len(takes))
		for _, take := range takes {
			for _, key := range take.Keys() {
				if !seen[key.Text] {
					seen[key.Text] = true
					keys = append(keys, key)
				}
			}
		}
	}
	if len(keys) == 0 {
		if read == nil {
			return nil
		}
		return tx.QueryRow(ctx, read.sql, read.args...).Scan(read.dest...)
	}
	mode := turnModeOf(takes[0].Mode())
	if row := keys[0].Row(); !row.Tries(mode.registry()) {
		panic("store: " + row.Name + " lists no try in the mode in which it is taken")
	}
	if turn := openingTurn(tx); turn != nil {
		return turn.take(ctx, tx, turn.writer.keyLocks(keys), mode, listed, read)
	}
	if _, err := sendKeysWait(ctx, tx, keys, mode.each(len(keys)), nil); err != nil || read == nil {
		return err
	}
	return tx.QueryRow(ctx, read.sql, read.args...).Scan(read.dest...)
}

func sendKeysWait(ctx context.Context, tx pgx.Tx, keys []advisorystore.TakeKey, modes []advisorystore.Mode, read *guardedRead) (readStarted bool, err error) {
	batch := &LockBatch{}
	if len(keys) > 0 {
		restore := queueLiftDefaultStatementTimeout(&batch.batch)
		batch.QueueKeys(advisorystore.WaitKeys(keys, modes))
		restore()
	}
	var readErr error
	if read != nil {
		batch.Queue(read.sql, read.args...).Query(func(rows pgx.Rows) error {
			readStarted = true
			readErr = (batchRow{rows: rows}).Scan(read.dest...)
			if readErr == pgx.ErrNoRows {
				return nil
			}
			return readErr
		})
	}
	if err := SendBatch(ctx, tx, batch); err != nil {
		return readStarted, err
	}
	return readStarted, readErr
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
