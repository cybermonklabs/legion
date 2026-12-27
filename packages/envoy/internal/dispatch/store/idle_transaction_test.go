package store

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoreReportsEachSessionEndedForSittingIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	watcher := openEmptyTestStore(t)
	var ended atomic.Int64
	database, err := Open(ctx, watcher.Pool.Config().ConnString(), WithIdleSessionEnded(func() { ended.Add(1) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	rooms, err := database.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	for _, end := range []struct {
		name string
		pool interface {
			Begin(context.Context) (pgx.Tx, error)
		}
		stop  func(t *testing.T, tx pgx.Tx, pid uint32)
		code  string
		count int64
	}{
		{"the shared pool's, for sitting idle", database.Pool, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, 1},
		{"the rooms pool's, for sitting idle", rooms, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, 1},
		{"the shared pool's, by an operator", database.Pool, func(t *testing.T, _ pgx.Tx, pid uint32) {
			t.Helper()
			if _, err := watcher.Pool.Exec(ctx, `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Fatal(err)
			}
		}, pgerrcode.AdminShutdown, 0},
	} {
		before := ended.Load()
		tx, err := end.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", end.name, err)
		}
		pid := tx.Conn().PgConn().PID()
		end.stop(t, tx, pid)
		testwait.Until(t, "the session "+end.name+" to end", func() (int, bool) {
			var live int
			if err := watcher.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = $1`, int64(pid)).Scan(&live); err != nil {
				t.Fatal(err)
			}
			return live, live == 0
		})
		if _, err := tx.Exec(ctx, `select 1`); !ReadSQLState(err).Is(end.code) {
			t.Errorf("%s: the next statement = %v, want %s", end.name, err, end.code)
		}
		_ = tx.Rollback(ctx)
		if got := ended.Load() - before; got != end.count {
			t.Errorf("%s: reported %d sessions ended for sitting idle, want %d", end.name, got, end.count)
		}
	}
}

func sitIdle(t *testing.T, tx pgx.Tx, _ uint32) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `set local idle_in_transaction_session_timeout = 100`); err != nil {
		t.Fatal(err)
	}
}
