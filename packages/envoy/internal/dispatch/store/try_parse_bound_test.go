package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// tryOwnLockTimeout is the lock_timeout the transaction of each try of the parse test keeps as its
// own: a statement parsed outside the try's bound waits that long for the table's holder.
const tryOwnLockTimeout = 2 * time.Second

// tryParseRefusedWithin is the longest a refused try of the parse test may take: its bound's round
// trip and its statement's, each answered at once, far under tryOwnLockTimeout.
const tryParseRefusedWithin = 200 * time.Millisecond

// A try's 1 ms bound is in force when its statement is parsed. While another session holds a
// table in access exclusive mode, a try of a statement its connection has never prepared, whose
// parse takes the table's lock, is refused with 55P03 (ErrRowsBusy) within
// tryParseRefusedWithin, not after waiting at its parse for the transaction's own lock_timeout:
// pgx describes such a statement in a round trip before the batch that runs it. Each way a try
// is sent is held to it: TryWrite, TryRow and a WriteBatch's QueueTry.
func TestATryOfAStatementItsConnectionNeverPreparedIsRefusedAtItsParse(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `create table try_parsed (id int primary key)`); err != nil {
		t.Fatalf("make the table: %v", err)
	}
	holder, err := connectApart(t, s).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table try_parsed in access exclusive mode`); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
	fresh := time.Now().UnixNano()
	for _, try := range []struct {
		name, statement string
		run             func(tx pgx.Tx, statement string) error
	}{
		{"TryWrite", `insert into try_parsed (id) values (1) /* fresh %d */`, func(tx pgx.Tx, statement string) error {
			_, err := TryWrite(ctx, tx, statement)
			return err
		}},
		{"TryRow", `select count(*) from try_parsed /* fresh %d */`, func(tx pgx.Tx, statement string) error {
			return TryRow(ctx, tx, func(row pgx.Row) error {
				var count int
				return row.Scan(&count)
			}, statement)
		}},
		{"QueueTry", `delete from try_parsed where id = 1 /* fresh %d */`, func(tx pgx.Tx, statement string) error {
			return RunWrite(ctx, tx, func(batch *WriteBatch) error {
				batch.QueueTry("", statement)
				return nil
			})
		}},
	} {
		t.Run(try.name, func(t *testing.T) {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the try's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, fmt.Sprintf(`set local lock_timeout = '%dms'`, tryOwnLockTimeout.Milliseconds())); err != nil {
				t.Fatalf("set the transaction's own lock_timeout: %v", err)
			}
			started := time.Now()
			err = try.run(tx, fmt.Sprintf(try.statement, fresh))
			took := time.Since(started)
			if !errors.Is(err, ErrRowsBusy) || !IsLockNotAvailable(err) {
				t.Fatalf("the try beside the table's holder answered %v, want ErrRowsBusy with 55P03", err)
			}
			if took > tryParseRefusedWithin {
				t.Errorf("the try was refused after %v, want within %v: it waited at its statement's parse under the transaction's own lock_timeout", took, tryParseRefusedWithin)
			}
		})
	}
}
