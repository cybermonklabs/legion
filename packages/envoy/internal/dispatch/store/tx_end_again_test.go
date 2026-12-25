package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestASavepointWhoseEndWasCancelledEndsOnceMore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table end_again (id int)`); err != nil {
		t.Fatalf("create the table the savepoint writes: %v", err)
	}
	cancelled := &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
	other := &pgconn.PgError{Code: "22012", Message: "division by zero"}
	for _, row := range []struct {
		name         string
		fail         error
		failures     int
		owed         bool
		ends         int
		ended        bool
		stepsRan     bool
		parentWrites bool
	}{
		{name: "a cancelled end ends on its second", fail: cancelled, failures: 1, ends: 2, ended: true},
		{name: "the parent takes nothing while the end is owed", fail: cancelled, failures: 1, owed: true, ends: 2, ended: true},
		{name: "a second cancelled end is the last", fail: cancelled, failures: 2, ends: 2},
		{name: "an end that failed otherwise is not sent again", fail: other, failures: 1, ends: 1},
		{name: "a second end keeps the parent's own write", fail: cancelled, failures: 1, ends: 2, ended: true, stepsRan: true, parentWrites: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take a connection: %v", err)
			}
			defer conn.Release()
			driver := &cancelledEnds{conn: conn, fail: row.fail, failures: row.failures}
			steps := 0
			stepCtx := WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
				steps++
				return nil
			})
			outer, err := beginTransaction(stepCtx, driver, pgx.TxOptions{}, false)
			if err != nil {
				t.Fatalf("begin the transaction: %v", err)
			}
			defer func() { _ = outer.Rollback(context.Background()) }()
			if row.parentWrites {
				if _, err := outer.Exec(ctx, `insert into end_again values (5)`); err != nil {
					t.Fatalf("write in the outer transaction: %v", err)
				}
			}
			opened, err := outer.Begin(ctx)
			if err != nil {
				t.Fatalf("open the savepoint: %v", err)
			}
			if _, err := opened.Exec(ctx, `insert into end_again values (1)`); err != nil {
				t.Fatalf("write in the savepoint: %v", err)
			}

			if err := RollbackAndRelease(ctx, opened); !errors.Is(err, row.fail) {
				t.Fatalf("the first end answered %v, want the stand-in's %v", err, row.fail)
			}
			if _, err := opened.Exec(ctx, `select 1`); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("a statement on the savepoint whose end failed answered %v, want pgx.ErrTxClosed", err)
			}
			if _, err := driver.Tx.Exec(ctx, `select 1`); !ReadSQLState(err).Is("25P02") {
				t.Fatalf("a statement sent to Postgres after the failed end answered %v, want 25P02: the end's error aborted the savepoint's level", err)
			}
			if row.owed {
				var owed *EndOwedError
				if _, err := outer.Exec(ctx, `insert into end_again values (2)`); !errors.As(err, &owed) {
					t.Fatalf("a write on the outer transaction while the end is owed answered %v, want an EndOwedError", err)
				}
				if _, err := outer.Begin(ctx); !errors.As(err, &owed) {
					t.Fatalf("a savepoint on the outer transaction while the end is owed answered %v, want an EndOwedError", err)
				}
				if err := outer.Commit(ctx); !errors.As(err, &owed) {
					t.Fatalf("a commit of the outer transaction while the end is owed answered %v, want an EndOwedError", err)
				}
			}
			for range 2 {
				_ = RollbackAndRelease(ctx, opened)
			}
			if driver.ends != row.ends {
				t.Fatalf("the stand-in was given %d ends in all, want %d: a savepoint whose end met a cancel is ended once more, and none other",
					driver.ends, row.ends)
			}
			name := opened.(*classedTx).inner.(*savepoint).name
			if !row.ended {
				if _, err := driver.Tx.Exec(ctx, "rollback to savepoint "+name); err != nil {
					t.Fatalf("roll back to the savepoint after its ends: %v, want it still in place", err)
				}
				return
			}
			if _, err := driver.Tx.Exec(ctx, "savepoint probe"); err != nil {
				t.Fatalf("open the probe's savepoint: %v", err)
			}
			if _, err := driver.Tx.Exec(ctx, "release savepoint "+name); !ReadSQLState(err).Is("3B001") {
				t.Fatalf("releasing the savepoint after its ends answered %v, want it gone (3B001)", err)
			}
			if _, err := driver.Tx.Exec(ctx, "rollback to savepoint probe; release savepoint probe"); err != nil {
				t.Fatalf("end the probe's savepoint: %v", err)
			}
			var rows int
			if err := outer.QueryRow(ctx, `select count(*) from end_again where id = 1`).Scan(&rows); err != nil {
				t.Fatalf("count the savepoint's row: %v", err)
			}
			if rows != 0 {
				t.Fatalf("the savepoint's row is still there (%d) after its second end", rows)
			}
			if row.parentWrites {
				if err := outer.QueryRow(ctx, `select count(*) from end_again where id = 5`).Scan(&rows); err != nil {
					t.Fatalf("count the outer transaction's row: %v", err)
				}
				if rows != 1 {
					t.Fatalf("the outer transaction's row is there %d times after the savepoint's second end, want once", rows)
				}
			}
			if err := outer.Commit(ctx); err != nil {
				t.Fatalf("commit after the second end: %v", err)
			}
			if ran := steps != 0; ran != row.stepsRan {
				t.Fatalf("the before-commit steps ran %d times, want them run %t: the record keeps a write only where one stands", steps, row.stepsRan)
			}
		})
	}
}

type cancelledEnds struct {
	pgx.Tx
	conn     *pgxpool.Conn
	fail     error
	failures int
	ends     int
}

func (d *cancelledEnds) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	inner, err := d.conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	d.Tx = inner
	return d, nil
}

func (d *cancelledEnds) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "rollback to savepoint ") {
		d.ends++
		if d.ends <= d.failures {
			_, _ = d.Tx.Exec(ctx, `select 1/0`)
			return pgconn.CommandTag{}, d.fail
		}
	}
	return d.Tx.Exec(ctx, sql, arguments...)
}
