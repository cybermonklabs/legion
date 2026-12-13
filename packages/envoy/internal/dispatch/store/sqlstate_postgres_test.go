package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadSQLStateReadsWhatPostgresAnswers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const lock = "select pg_advisory_xact_lock(hashtext('infra7398/sqlstate-lock-test'), $1::int)"
	rows := []struct {
		name      string
		setup     []string
		statement string
		code      string
		want      sqlstate.Cancellation
	}{
		{"statement timeout", []string{"set local statement_timeout = 50"}, "select pg_sleep(1)", pgerrcode.QueryCanceled, sqlstate.TimedOut},
		{"invalid UUID", nil, "select 'x'::uuid", pgerrcode.InvalidTextRepresentation, sqlstate.NotCanceled},
		{"missing table", nil, "select * from no_such_table_infra7398", pgerrcode.UndefinedTable, sqlstate.NotCanceled},
		{"unique violation", []string{"create temp table sqlstate_unique (id int unique)", "insert into sqlstate_unique values (1)"}, "insert into sqlstate_unique values (1)", pgerrcode.UniqueViolation, sqlstate.NotCanceled},
		{"lock timeout", []string{"set local lock_timeout = 50"}, lock, pgerrcode.LockNotAvailable, sqlstate.NotCanceled},
		{"caller canceled", nil, "select pg_sleep(5)", pgerrcode.QueryCanceled, sqlstate.CallerLeft},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			for _, query := range tt.setup {
				if _, err := tx.Exec(ctx, query); err != nil {
					t.Fatalf("set up with %q: %v", query, err)
				}
			}
			var args []any
			if tt.statement == lock {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin lock holder transaction: %v", err)
				}
				defer holder.Rollback(ctx)
				var pid int32
				if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
					t.Fatalf("read lock holder backend PID: %v", err)
				}
				args = []any{pid}
				if _, err := holder.Exec(ctx, lock, args...); err != nil {
					t.Fatalf("take the advisory lock: %v", err)
				}
			}
			statementCtx := ctx
			if tt.want == sqlstate.CallerLeft {
				caller, cancel := context.WithCancel(ctx)
				defer cancel()
				stop := time.AfterFunc(50*time.Millisecond, cancel)
				defer stop.Stop()
				statementCtx = caller
			}
			_, err = tx.Exec(statementCtx, tt.statement, args...)
			if err == nil {
				t.Fatalf("%s succeeded, want an error", tt.statement)
			}
			text := err.Error()
			t.Logf("pgx error: %s", text)
			s := sqlstate.ReadSQLState(err)
			wantCode, wantCancellation := tt.code, tt.want
			if tt.want == sqlstate.CallerLeft && s.PgError() == nil {
				// With pgx's default deadline watcher, the canceled caller usually gets a context error.
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceling the caller returned %v, want a context cancellation or a query_canceled error", err)
				}
				wantCode, wantCancellation = "", sqlstate.NotCanceled
			}
			if wantCode != "" && (s.PgError() == nil || !s.Is(wantCode)) {
				t.Errorf("ReadSQLState(%v) did not read %s", err, wantCode)
			}
			for _, row := range rows {
				if got, want := sqlstate.TextNamesSQLState(text, row.code), row.code == wantCode; got != want {
					t.Errorf("TextNamesSQLState(%q, %s) = %v, want %v", text, row.code, got, want)
				}
			}
			if got := sqlstate.ReadCancellation(statementCtx, err); got != wantCancellation {
				t.Errorf("ReadCancellation(%v) = %v, want %v", err, got, wantCancellation)
			}
		})
	}
}
