package pgmigrate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAConcurrentCancellationUsesTheEffectiveStatementBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		build       bool
		before      string
		cancel      bool
		early       bool
		beforeWait  bool
		afterWait   bool
		restoreWait bool
	}{
		{name: "bounded drop cancelled early", cancel: true, early: true},
		{name: "unbounded build cancelled early", build: true, cancel: true, early: true},
		{name: "Before removes the drop bound", before: "0", cancel: true, early: true},
		{name: "Before shortens the drop bound", before: "100ms"},
		{name: "Before bounds the build", build: true, before: "100ms"},
		{name: "Before time is not statement time", before: "2s", cancel: true, early: true, beforeWait: true},
		{name: "answer callback time is not statement time", build: true, before: "2s", cancel: true, early: true, afterWait: true},
		{name: "restore time is not statement time", before: "2s", cancel: true, early: true, restoreWait: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testpg.URL(t)
			observer := connect(t, ctx, url)
			var callbackErr error
			var delayConn *pgx.Conn
			if row.afterWait || row.restoreWait {
				delayConn = connect(t, ctx, url)
			}
			migration := indexMigration()
			if !row.build {
				migration = dropMigration()
			}
			var restoreTracer *delayCancellationRestore
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatal(err)
			}
			if row.restoreWait {
				restoreTracer = &delayCancellationRestore{statement: migration.SQL, delay: func() {
					_, callbackErr = delayConn.Exec(ctx, "select pg_sleep(2.1)")
				}}
				config.Tracer = restoreTracer
			}
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
				t.Fatal(err)
			}
			if !row.build {
				if _, err := conn.Exec(ctx, "create index things_kind on things (kind)"); err != nil {
					t.Fatal(err)
				}
			}
			holder := connect(t, ctx, url)
			tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := tx.Exec(ctx, "select count(*) from things"); err != nil {
				t.Fatal(err)
			}
			var effective int64
			var statementStarted, statementEnded time.Time
			var answer error
			options := ExecOptions{Before: func(ctx context.Context, on *pgx.Conn) error {
				if row.beforeWait {
					if _, err := on.Exec(ctx, "select pg_sleep(2.1)"); err != nil {
						return err
					}
				}
				if row.before != "" {
					if _, err := on.Exec(ctx, "select set_config('statement_timeout', $1, false)", row.before); err != nil {
						return err
					}
				}
				if err := on.QueryRow(ctx, "select setting::bigint from pg_settings where name = 'statement_timeout'").Scan(&effective); err != nil {
					return err
				}
				statementStarted = time.Now()
				return nil
			}}
			if row.build {
				options.Answered = func(err error) {
					statementEnded = time.Now()
					answer = err
					if row.afterWait {
						_, callbackErr = delayConn.Exec(ctx, "select pg_sleep(2.1)")
					}
				}
			}
			locking := Locking{StatementTimeout: 10 * time.Second, IndexBuildTimeout: 10 * time.Second, Clock: clocktest.New(time.Unix(0, 0).UTC())}
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return locking.ExecNonTransactionalWith(ctx, conn, migration, nil, options)
			})
			if row.cancel {
				testwait.UntilBeforeAnswer(t, "the concurrent statement to wait on the old transaction", "ExecNonTransactionalWith", done, func() (bool, bool) {
					var waiting bool
					if err := observer.QueryRow(ctx, "select exists (select from pg_locks where pid = $1 and locktype = 'virtualxid' and not granted)", conn.PgConn().PID()).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting
				})
				var cancelled bool
				if err := observer.QueryRow(ctx, "select pg_cancel_backend($1)", conn.PgConn().PID()).Scan(&cancelled); err != nil || !cancelled {
					t.Fatalf("pg_cancel_backend = %t, %v", cancelled, err)
				}
			}
			err = testwait.Receive(t, "the concurrent cancellation's answer", done)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
				t.Fatalf("concurrent statement = %v, want the original SQLSTATE 57014", err)
			}
			var evidence interface {
				error
				CanceledBeforeBound() bool
			}
			if !errors.As(err, &evidence) || evidence.CanceledBeforeBound() != row.early {
				t.Fatalf("concurrent cancellation = %v, want positive early evidence %t", err, row.early)
			}
			if callbackErr != nil {
				t.Fatal(callbackErr)
			}
			if row.restoreWait && !restoreTracer.delayed {
				t.Fatal("the settings restore was not delayed")
			}
			if (row.restoreWait || row.afterWait) && time.Since(statementStarted) <= time.Duration(effective)*time.Millisecond {
				t.Fatal("the completed call did not outlast the statement's effective bound")
			}
			if row.build {
				var answeredPgErr *pgconn.PgError
				if !errors.As(answer, &answeredPgErr) || answeredPgErr != pgErr {
					t.Fatalf("Answered = %v, want the same PostgreSQL error as %v", answer, err)
				}
				if row.afterWait && statementEnded.Sub(statementStarted) >= time.Duration(effective)*time.Millisecond {
					t.Fatalf("the statement itself ran for %s, not before its %dms bound", statementEnded.Sub(statementStarted), effective)
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := locking.ExecNonTransactional(ctx, conn, migration, nil); err != nil {
				t.Fatalf("the next attempt after the old transaction ended: %v", err)
			}
		})
	}
}

type delayCancellationRestore struct {
	statement   string
	inStatement bool
	finished    bool
	delayed     bool
	delay       func()
}

func (d *delayCancellationRestore) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if d.finished && !d.delayed && data.SQL == "select set_config($1, $2, false)" && len(data.Args) == 2 && data.Args[0] == "session_authorization" {
		d.delayed = true
		d.delay()
	}
	d.inStatement = data.SQL == d.statement
	return ctx
}

func (d *delayCancellationRestore) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if d.inStatement {
		d.finished = true
	}
}
