package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type attemptQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error)
}

const (
	attemptWrite          = `insert into attempt_items (note) values ('written')`
	conflictInTheSecond   = `select conflict_at(n) from generate_series(1, 3) n`
	conflictInTheOnlyRow  = `select conflict_at(2)`
	conflictingNote       = "refused"
	noteRefusedAtItsClose = "refused at commit"
	noteEndingItsSession  = "ends its session at commit"
)

func openAttemptStore(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `
		create table attempt_items (note text not null);
		create function conflict_at(n integer) returns integer language plpgsql as $$
		begin
			if n = 2 then raise exception using errcode = '40001'; end if;
			return n;
		end $$;
		create function refuse_attempt_item() returns trigger language plpgsql as $$
		begin raise exception using errcode = '40P01'; end $$;
		create trigger refuse_attempt_item before insert on attempt_items for each row
			when (new.note = '`+conflictingNote+`') execute function refuse_attempt_item();
		create constraint trigger refuse_attempt_commit after insert on attempt_items
			deferrable initially deferred for each row
			when (new.note = '`+noteRefusedAtItsClose+`') execute function refuse_attempt_item();
		create function end_attempt_session() returns trigger language plpgsql as $$
		begin perform pg_terminate_backend(pg_backend_pid()); return null; end $$;
		create constraint trigger end_attempt_session after insert on attempt_items
			deferrable initially deferred for each row
			when (new.note = '`+noteEndingItsSession+`') execute function end_attempt_session()`); err != nil {
		t.Fatal(err)
	}
	return database
}

type scannedNumber struct{ value int32 }

func (n *scannedNumber) ScanRow(rows pgx.Rows) error { return rows.Scan(&n.value) }

func batchItem(ctx context.Context, q attemptQuerier, sql string, read func(pgx.BatchResults) error) error {
	var batch pgx.Batch
	batch.Queue(sql)
	results := q.SendBatch(ctx, &batch)
	defer results.Close()
	return read(results)
}

func collectNumbers(rows pgx.Rows, err error) error {
	if err != nil {
		return err
	}
	_, err = pgx.CollectRows(rows, pgx.RowTo[int32])
	return err
}

func batchWith(sql string) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(sql)
	return batch
}

func inAReadSnapshot(pool *store.Pool, run func(context.Context, *store.ReadSnapshot) error) func(context.Context) error {
	return func(ctx context.Context) error {
		snapshot, err := pool.ReadSnapshot(ctx, batchWith(`select 1`))
		if err != nil {
			return err
		}
		defer snapshot.Rollback(ctx)
		return run(ctx, snapshot)
	}
}

func onAJudgedConn(pool *store.Pool, run func(context.Context, *store.JudgedConn) error) func(context.Context) error {
	return func(ctx context.Context) error {
		conn, err := pool.AcquireJudged(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		return run(ctx, conn)
	}
}

func TestAnAttemptHoldsItsConflictWhereverItsCallerReadsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := openAttemptStore(t).Pool
	reads := []struct {
		name  string
		place store.RefusalPlace
		read  func(ctx context.Context, q attemptQuerier) error
	}{
		{"a statement", store.AtStatement, func(ctx context.Context, q attemptQuerier) error {
			_, err := q.Exec(ctx, conflictInTheSecond)
			return err
		}},
		{"rows read to their end", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			rows, err := q.Query(ctx, conflictInTheSecond)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		}},
		{"rows closed before their end", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			rows, err := q.Query(ctx, conflictInTheSecond)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"rows collected", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			return collectNumbers(q.Query(ctx, conflictInTheSecond))
		}},
		{"one row", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			return q.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(int32))
		}},
		{"one row that a scanner reads", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			return q.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(scannedNumber))
		}},
		{"the result of a batch item", store.AtBatchItem, func(ctx context.Context, q attemptQuerier) error {
			return batchItem(ctx, q, conflictInTheSecond, func(results pgx.BatchResults) error {
				_, err := results.Exec()
				return err
			})
		}},
		{"the rows of a batch item", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			return batchItem(ctx, q, conflictInTheSecond, func(results pgx.BatchResults) error { return collectNumbers(results.Query()) })
		}},
		{"the row of a batch item", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			return batchItem(ctx, q, conflictInTheOnlyRow, func(results pgx.BatchResults) error { return results.QueryRow().Scan(new(int32)) })
		}},
		{"a batch closed unread", store.AtBatchItem, func(ctx context.Context, q attemptQuerier) error {
			return batchItem(ctx, q, conflictInTheSecond, pgx.BatchResults.Close)
		}},
		{"a batch item that its callback reads", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			var batch pgx.Batch
			batch.Queue(conflictInTheOnlyRow).QueryRow(func(row pgx.Row) error { return row.Scan(new(int32)) })
			return q.SendBatch(ctx, &batch).Close()
		}},
		{"a copy", store.AtStatement, func(ctx context.Context, q attemptQuerier) error {
			_, err := q.CopyFrom(ctx, pgx.Identifier{"attempt_items"}, []string{"note"}, pgx.CopyFromRows([][]any{{conflictingNote}}))
			return err
		}},
		{"a batch sent in one trip", store.AtRowRead, func(ctx context.Context, q attemptQuerier) error {
			var batch pgx.Batch
			batch.Queue(conflictInTheOnlyRow).QueryRow(func(row pgx.Row) error { return row.Scan(new(int32)) })
			if tx, ok := q.(pgx.Tx); ok {
				return pool.SendTxBatchInOneTrip(ctx, tx, &batch).Close()
			}
			return pool.SendBatchInOneTrip(ctx, &batch).Close()
		}},
	}
	places := []struct {
		name string
		run  func(ctx context.Context, read func(context.Context, attemptQuerier) error) error
	}{
		{"on the pool", func(ctx context.Context, read func(context.Context, attemptQuerier) error) error {
			return read(ctx, pool)
		}},
		{"in a transaction", func(ctx context.Context, read func(context.Context, attemptQuerier) error) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			return read(ctx, tx)
		}},
		{"in a savepoint", func(ctx context.Context, read func(context.Context, attemptQuerier) error) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return read(ctx, savepoint)
		}},
	}
	for _, place := range places {
		for _, read := range reads {
			if place.name == "in a savepoint" && read.name == "a batch sent in one trip" {
				continue
			}
			t.Run(read.name+" "+place.name, func(t *testing.T) {
				attemptCtx, attempt := store.WithAttempt(ctx)
				err := place.run(attemptCtx, read.read)
				if held := attempt.Refusals(); !attempt.RefusedWith(fmt.Errorf("the caller's words: %w", err)) || len(held) != 1 || held[0].Place != read.place {
					t.Errorf("the attempt holds %+v after its caller read %v, want that one refusal, at %q", held, err, read.place)
				}
				if beside := place.run(store.AsideFromRequest(attemptCtx), read.read); beside == nil || attempt.RefusedWith(beside) {
					t.Errorf("a conflict beside the attempt (%v) is held as the attempt's own", beside)
				}
			})
		}
	}
	t.Run("a commit", func(t *testing.T) {
		attemptCtx, attempt := store.WithAttempt(ctx)
		err := pgx.BeginFunc(attemptCtx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(attemptCtx, `insert into attempt_items (note) values ($1)`, noteRefusedAtItsClose)
			return err
		})
		if held := attempt.Refusals(); !attempt.RefusedWith(err) || len(held) != 1 || held[0].Place != store.AtCommit || held[0].SQLState != "40P01" {
			t.Errorf("the attempt holds %+v after its commit answered %v, want that refusal at the commit", held, err)
		}
		if reasons := attempt.Durable(); len(reasons) != 0 {
			t.Errorf("a refused commit made the attempt durable: %q", reasons)
		}
	})
	for _, read := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"the first batch of a read snapshot", func(ctx context.Context) error {
			snapshot, err := pool.ReadSnapshot(ctx, batchWith(conflictInTheOnlyRow))
			if err == nil {
				snapshot.Rollback(ctx)
			}
			return err
		}},
		{"a row of a read snapshot", inAReadSnapshot(pool, func(ctx context.Context, snapshot *store.ReadSnapshot) error {
			return snapshot.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(int32))
		})},
		{"the last batch of a read snapshot", inAReadSnapshot(pool, func(ctx context.Context, snapshot *store.ReadSnapshot) error {
			return snapshot.Commit(ctx, batchWith(conflictInTheOnlyRow))
		})},
		{"a statement on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			_, err := conn.Exec(ctx, conflictInTheOnlyRow)
			return err
		})},
		{"a row on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			return conn.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(int32))
		})},
		{"the rows of a query on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			return collectNumbers(conn.Query(ctx, conflictInTheSecond))
		})},
	} {
		t.Run(read.name, func(t *testing.T) {
			attemptCtx, attempt := store.WithAttempt(ctx)
			err := read.run(attemptCtx)
			if held := attempt.Refusals(); !attempt.RefusedWith(err) || len(held) != 1 {
				t.Errorf("the attempt holds %+v after its caller read %v, want that one refusal", held, err)
			}
			if beside := read.run(store.AsideFromRequest(attemptCtx)); beside == nil || attempt.RefusedWith(beside) {
				t.Errorf("a conflict beside the attempt (%v) is held as the attempt's own", beside)
			}
		})
	}
}

func TestAnAttemptHoldsTheConflictsOfTheRequestPool(t *testing.T) {
	t.Parallel()
	pool := storetest.Request(t, openAttemptStore(t)).Pool
	viewed := store.WithViewer(t.Context(), store.Viewer{})
	inATransaction := func(sends ...func(context.Context, pgx.Tx) error) func(context.Context) error {
		return func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				for _, send := range sends {
					if err := send(ctx, tx); err != nil {
						return err
					}
				}
				return nil
			})
		}
	}
	inASavepoint := func(ctx context.Context, tx pgx.Tx) error {
		return pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error { return execOf(conflictInTheSecond)(ctx, savepoint) })
	}
	const refusedAtItsClose = `insert into attempt_items (note) values ('` + noteRefusedAtItsClose + `')`
	for _, work := range []struct {
		name string
		run  func(context.Context) error
		at   store.RefusalPlace
	}{
		{"a statement after a write", inATransaction(execOf(attemptWrite), execOf(conflictInTheSecond)), store.AtStatement},
		{"a row after a write", inATransaction(execOf(attemptWrite), func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(int32))
		}), store.AtRowRead},
		{"a batch after a write", inATransaction(execOf(attemptWrite), batchOf(conflictInTheOnlyRow)), store.AtBatchItem},
		{"a savepoint after a write", inATransaction(execOf(attemptWrite), inASavepoint), store.AtStatement},
		{"a commit", inATransaction(execOf(refusedAtItsClose)), store.AtCommit},
		{"a row on the pool itself", func(ctx context.Context) error {
			return pool.QueryRow(ctx, conflictInTheOnlyRow).Scan(new(int32))
		}, store.AtBatchItem},
		{"the rows of a batch on the pool itself", func(ctx context.Context) error {
			return batchItem(ctx, pool, conflictInTheSecond, func(results pgx.BatchResults) error { return collectNumbers(results.Query()) })
		}, store.AtRowRead},
	} {
		t.Run(work.name, func(t *testing.T) {
			ctx, attempt := store.WithAttempt(viewed)
			err := work.run(ctx)
			if held := attempt.Refusals(); !attempt.RefusedWith(err) || len(held) != 1 || held[0].Place != work.at {
				t.Errorf("the attempt holds %+v after its caller read %v, want that one refusal, at %q", held, err, work.at)
			}
			if reasons := attempt.Durable(); len(reasons) != 0 {
				t.Errorf("work that Postgres refused made the attempt durable: %q", reasons)
			}
			if beside := work.run(store.AsideFromRequest(ctx)); beside == nil || attempt.RefusedWith(beside) {
				t.Errorf("a conflict beside the attempt (%v) is held as the attempt's own", beside)
			}
		})
	}
	t.Run("a write that committed", func(t *testing.T) {
		ctx, attempt := store.WithAttempt(viewed)
		if err := inATransaction(execOf(attemptWrite))(ctx); err != nil || len(attempt.Durable()) == 0 {
			t.Errorf("the attempt is durable by %q after its write answered %v, want a stored write that makes it durable", attempt.Durable(), err)
		}
	})
}

func TestAnAttemptThatStoredAWriteOrMayHaveIsDurable(t *testing.T) {
	t.Parallel()
	database := openAttemptStore(t)
	faulty := func(mode commitfaulttest.Mode, then *pgproto3.ErrorResponse) *store.Pool {
		fault := commitfaulttest.New()
		fault.Then = then
		fault.Arm(mode, "")
		return storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
		}).Pool
	}
	pool, lossy := database.Pool, faulty(commitfaulttest.LostAnswer, nil)
	canceledLate := faulty(commitfaulttest.ErrorAfter, &pgproto3.ErrorResponse{
		Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: pgerrcode.QueryCanceled, Message: "a cancel after the answer to the COMMIT",
	})
	within := func(pool *store.Pool, send func(context.Context, pgx.Tx) error, end func(context.Context, pgx.Tx) error) func(context.Context) error {
		return func(ctx context.Context) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			return errors.Join(send(ctx, tx), end(ctx, tx))
		}
	}
	commit := func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) }
	rollback := func(ctx context.Context, tx pgx.Tx) error { return tx.Rollback(ctx) }
	copyIn := func(ctx context.Context, q attemptQuerier) error {
		_, err := q.CopyFrom(ctx, pgx.Identifier{"attempt_items"}, []string{"note"}, pgx.CopyFromRows([][]any{{"copied"}}))
		return err
	}
	const books = `update request_keys set leased_at = leased_at where idempotency_key = 'no such key'`
	bare := func(sql string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := pool.Exec(ctx, sql)
			return err
		}
	}
	for _, work := range []struct {
		name    string
		run     func(context.Context) error
		durable bool
	}{
		{"a write that committed", within(pool, execOf(attemptWrite), commit), true},
		{"a copy that committed", within(pool, func(ctx context.Context, tx pgx.Tx) error { return copyIn(ctx, tx) }, commit), true},
		{"a batch with a write that committed", within(pool, batchOf(`select 1`, attemptWrite), commit), true},
		{"a write whose commit had no answer", within(lossy, execOf(attemptWrite), commit), true},
		{"a write whose COMMIT was answered before a cancel", within(canceledLate, execOf(attemptWrite), commit), true},
		{"a write whose session ended during its COMMIT", within(pool, execOf(`insert into attempt_items (note) values ('`+noteEndingItsSession+`')`), commit), true},
		{"a write that was refused at its COMMIT", within(pool, execOf(`insert into attempt_items (note) values ('`+noteRefusedAtItsClose+`')`), commit), false},
		{"a write on the pool itself", bare(attemptWrite), true},
		{"a write on the pool itself that was refused", bare(`insert into attempt_items (note) values ('` + conflictingNote + `')`), true},
		{"a batch with a write on the pool itself", func(ctx context.Context) error {
			var batch pgx.Batch
			batch.Queue(attemptWrite)
			return pool.SendBatch(ctx, &batch).Close()
		}, true},
		{"a copy on the pool itself", func(ctx context.Context) error { return copyIn(ctx, pool) }, true},
		{"a write of an attempt inside it", func(ctx context.Context) error {
			inner, _ := store.WithAttempt(ctx)
			return within(pool, execOf(attemptWrite), commit)(inner)
		}, true},
		{"a write that was rolled back", within(pool, execOf(attemptWrite), rollback), false},
		{"a read that committed", within(pool, execOf(`select count(*) from attempt_items`), commit), false},
		{"a row lock that committed", within(pool, execOf(`select note from attempt_items for update`), commit), false},
		{"a write of the request's own books that committed", within(pool, execOf(books), commit), false},
		{"a read on the pool itself", bare(`select count(*) from attempt_items`), false},
		{"a write of the request's own books on the pool itself", bare(books), false},
		{"a write beside the request", func(ctx context.Context) error {
			return within(pool, execOf(attemptWrite), commit)(store.AsideFromRequest(ctx))
		}, false},
		{"a write beside the request whose COMMIT was not sent, since the client had left", func(ctx context.Context) error {
			sent := make(chan struct{})
			request := aborttest.Serve(t, func(client context.Context) error {
				return within(pool, execOf(attemptWrite), func(ctx context.Context, tx pgx.Tx) error {
					close(sent)
					<-ctx.Done()
					return tx.Commit(ctx)
				})(store.AsideFromRequest(client))
			})
			testwait.Receive(t, "the write to be sent", sent)
			request.End()
			err := request.Answer(t, "the write whose client left")
			var unsent *store.CommitNotSentError
			if !errors.As(err, &unsent) {
				t.Errorf("the commit after the client left answered %v, want a CommitNotSentError", err)
			}
			if store.CommitHadNoAnswer(err) {
				store.AttemptFrom(ctx).RecordDurable("its COMMIT had no answer")
			}
			return err
		}, false},
		{"a write that outlives the request", func(ctx context.Context) error {
			return within(pool, execOf(attemptWrite), commit)(store.WithoutAttempt(ctx))
		}, false},
		{"a write on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			_, err := conn.Exec(ctx, attemptWrite)
			return err
		}), true},
		{"a write that returns rows on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			return collectNumbers(conn.Query(ctx, attemptWrite+` returning 1`))
		}), true},
		{"a read on a judged connection", onAJudgedConn(pool, func(ctx context.Context, conn *store.JudgedConn) error {
			_, err := conn.Exec(ctx, `select count(*) from attempt_items`)
			return err
		}), false},
		{"a read snapshot that committed", inAReadSnapshot(pool, func(ctx context.Context, snapshot *store.ReadSnapshot) error {
			return snapshot.Commit(ctx, batchWith(`select 1`))
		}), false},
	} {
		t.Run(work.name, func(t *testing.T) {
			ctx, attempt := store.WithAttempt(t.Context())
			err := work.run(ctx)
			if reasons := attempt.Durable(); (len(reasons) != 0) != work.durable {
				t.Errorf("the attempt is durable by %q (its work answered %v), want durable %v", reasons, err, work.durable)
			}
		})
	}
}
