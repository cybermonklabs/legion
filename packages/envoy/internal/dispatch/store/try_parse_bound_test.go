package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// tryOwnLockTimeout is the lock_timeout the transaction of each try of the parse test keeps as its
// own, and the deadline of each try sent outside a transaction: a statement parsed outside the
// try's bound waits that long for the table's holder.
const tryOwnLockTimeout = 2 * time.Second

// tryParseRefusedWithin is the longest a refused try of the parse test may take: its bound's round
// trip and its statement's, each answered at once, far under tryOwnLockTimeout.
const tryParseRefusedWithin = 200 * time.Millisecond

// tryWaitHeld is how long the parse test of the waits holds its table once a wait queues behind
// it: past one SessionLockTry and tryWaitTransactionBound, so a wait whose parse no try's bound
// ends is seen with its transaction open past that bound.
const tryWaitHeld = SessionLockTry + 750*time.Millisecond

// tryWaitTransactionBound is the longest a try of a wait may keep its transaction open: one
// SessionLockTry, which ends the try, and 250 ms for the server and the sampler around it.
const tryWaitTransactionBound = SessionLockTry + 250*time.Millisecond

// holdTables begins a transaction on a connection of its own that holds tables in access exclusive
// mode, as a migration does, until the caller or t's end rolls it back.
func holdTables(t *testing.T, s *Store, tables string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := connectApart(t, s).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table `+tables+` in access exclusive mode`); err != nil {
		t.Fatalf("hold %s: %v", tables, err)
	}
	return holder
}

// A try's 1 ms bound is in force when its statement is parsed. While another session holds a
// table in access exclusive mode, a try of a statement its connection has never prepared, whose
// parse takes the table's lock, is refused with 55P03 within tryParseRefusedWithin, not after
// waiting at its parse for the transaction's own lock_timeout, or for the session's where it runs
// outside any transaction: pgx describes such a statement in a round trip before the batch that
// runs it. Each way a try is sent is held to it: TryWrite, TryRow and a WriteBatch's QueueTry inside
// a transaction, which answer ErrRowsBusy carrying the refused statement for the probe, a run of
// two QueueTry tries sharing one bound, whose second is the one refused at its parse, and
// Pool.TryExec, Pool.TryQueryRow and the owner repair's read of its owner's partition
// (meaningVectorOwnerPartition) as transactions of their own.
func TestATryOfAStatementItsConnectionNeverPreparedIsRefusedAtItsParse(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `create table try_parsed (id int primary key); create table try_parsed_free (id int primary key)`); err != nil {
		t.Fatalf("make the tables: %v", err)
	}
	holdTables(t, s, "try_parsed, meaning_vectors_owner_repairs")
	inTransaction := func(run func(tx pgx.Tx, statement string) error) func(string) error {
		return func(statement string) error {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the try's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = '%dms'`, tryOwnLockTimeout.Milliseconds())); err != nil {
				t.Fatalf("set the transaction's own lock_timeout: %v", err)
			}
			return run(tx, statement)
		}
	}
	outside := func(run func(ctx context.Context, statement string) error) func(string) error {
		return func(statement string) error {
			ctx, cancel := context.WithTimeout(ctx, tryOwnLockTimeout)
			defer cancel()
			return run(ctx, statement)
		}
	}
	fresh := time.Now().UnixNano()
	for _, try := range []struct {
		name, statement string
		busy            bool
		run             func(statement string) error
	}{
		{"TryWrite", `insert into try_parsed (id) values (1) /* fresh %d */`, true, inTransaction(func(tx pgx.Tx, statement string) error {
			_, err := TryWrite(ctx, tx, statement)
			return err
		})},
		{"TryRow", `select count(*) from try_parsed /* fresh %d */`, true, inTransaction(func(tx pgx.Tx, statement string) error {
			return TryRow(ctx, tx, func(row pgx.Row) error {
				var count int
				return row.Scan(&count)
			}, statement)
		})},
		{"QueueTry", `delete from try_parsed where id = 1 /* fresh %d */`, true, inTransaction(func(tx pgx.Tx, statement string) error {
			return RunWrite(ctx, tx, func(batch *WriteBatch) error {
				batch.QueueTry("", statement)
				return nil
			})
		})},
		{"QueueTry after a try of a table no one holds", `delete from try_parsed where id = 2 /* fresh %d */`, true, inTransaction(func(tx pgx.Tx, statement string) error {
			return RunWrite(ctx, tx, func(batch *WriteBatch) error {
				batch.QueueTry("", fmt.Sprintf(`delete from try_parsed_free where id = 1 /* fresh %d */`, fresh))
				batch.QueueTry("", statement)
				return nil
			})
		})},
		{"TryExec", `update try_parsed set id = id /* fresh %d */`, false, outside(func(ctx context.Context, statement string) error {
			_, err := s.Pool.TryExec(ctx, statement)
			return err
		})},
		{"TryQueryRow", `select max(id) from try_parsed /* fresh %d */`, false, outside(func(ctx context.Context, statement string) error {
			return s.Pool.TryQueryRow(ctx, func(row pgx.Row) error {
				var id *int
				return row.Scan(&id)
			}, statement)
		})},
		{"meaningVectorOwnerPartition", "", false, outside(func(ctx context.Context, _ string) error {
			conn, err := s.Pool.Acquire(ctx)
			if err != nil {
				return err
			}
			defer conn.Release()
			_, _, err = meaningVectorOwnerPartition(ctx, conn, meaningVectorOwnerRepair{id: 1, kind: "issue", owner: "HLD-1"})
			return err
		})},
	} {
		t.Run(try.name, func(t *testing.T) {
			statement := try.statement
			if statement != "" {
				statement = fmt.Sprintf(statement, fresh)
			}
			started := time.Now()
			err := try.run(statement)
			took := time.Since(started)
			if took > tryParseRefusedWithin {
				t.Errorf("the try was refused after %v, want within %v: it waited at its statement's parse outside its bound", took, tryParseRefusedWithin)
			}
			if !IsLockNotAvailable(err) || (try.busy && !errors.Is(err, ErrRowsBusy)) {
				t.Errorf("the try beside the table's holder answered %v, want 55P03 (and ErrRowsBusy: %v)", err, try.busy)
			}
			var busy *busyInsert
			if try.busy && errors.As(err, &busy) && !slices.ContainsFunc(busy.tries, func(held heldTry) bool { return held.statement == statement }) {
				t.Errorf("the refusal carries the tries %v, want the refused statement %q among them for the probe", busy.tries, statement)
			}
		})
	}
}

// A wait outside any transaction that sends its statement in bounded tries has each try's bound in
// force when the statement is parsed. While another session holds the table in access exclusive
// mode for tryWaitHeld, the tries of a statement the waiter's connection has never prepared each end
// at their bound, so no transaction of the waiter is seen open past tryWaitTransactionBound, and the
// wait answers once the holder lets go. A wait whose bound went in its statement's batch would wait
// at that statement's parse, in the implicit transaction of pgx's describe, for the whole hold. Each
// wait is held to it: RunHolding's row wait (waitForHeldRows), the owner row wait
// (waitForOwnerRow) and the probe of a refused insert (probeHeldInsert).
func TestAWaitOutsideATransactionEndsEachTryAtItsBoundWhileItsStatementIsParsed(t *testing.T) {
	// Not parallel: it holds each try's transaction to tryWaitTransactionBound.
	s, _ := heldStore(t)
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `create table try_waited (id int primary key); insert into try_waited values (1)`); err != nil {
		t.Fatalf("make the table: %v", err)
	}
	fresh := time.Now().UnixNano()
	for _, wait := range []struct {
		name, statement string
		run             func(conn *pgxpool.Conn, statement string) error
	}{
		{"waitForHeldRows", `select 1 from try_waited where id = $1 for update /* fresh %d */`, func(conn *pgxpool.Conn, statement string) error {
			return waitForHeldRows(ctx, conn, "", rowWait{wait: statement, args: []any{1}})
		}},
		{"waitForOwnerRow", `select 1 from try_waited where id::text = any($1::text[]) for no key update /* fresh %d */`, func(conn *pgxpool.Conn, statement string) error {
			return waitForOwnerRow(ctx, conn, "", ownerRowLock{statement: statement, keys: []string{"1"}})
		}},
		{"probeHeldInsert", `insert into try_waited (id) values (2) /* fresh %d */`, func(conn *pgxpool.Conn, statement string) error {
			return probeHeldInsert(ctx, conn, "", &busyInsert{tries: []heldTry{{statement: statement}}})
		}},
	} {
		t.Run(wait.name, func(t *testing.T) {
			stop := sampleWaiter(t, s)
			holder := holdTables(t, s, "try_waited")
			conn, err := s.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the waiter's connection: %v", err)
			}
			defer conn.Release()
			pid := conn.Conn().PgConn().PID()
			answered := make(chan error, 1)
			go func() { answered <- wait.run(conn, fmt.Sprintf(wait.statement, fresh)) }()
			testwait.Until(t, wait.name+" to wait behind the table's holder", func() (bool, bool) {
				waits := backendWaits(t, s, pid)
				return waits, waits
			})
			testwait.Quiet(t, wait.name+"'s answer while the table is held", answered, tryWaitHeld,
				"the wait answers only once the holder lets go, after this span: no state marks the tries it ends at their bound")
			samples := stop()
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the table go: %v", err)
			}
			if err := testwait.Receive(t, wait.name+"'s answer once the table was let go", answered); err != nil {
				t.Fatalf("%s answered %v once the table was let go, want nil", wait.name, err)
			}
			if samples.longestOther >= tryWaitTransactionBound {
				t.Errorf("a try of %s kept its transaction open %v while the table was held, want under %v: it waited at its statement's parse outside its bound", wait.name, samples.longestOther, tryWaitTransactionBound)
			}
		})
	}
}
