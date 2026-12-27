package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoreReportsEachSessionEndedForSittingIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	watcher := openEmptyTestStore(t)
	type session struct {
		application string
		pid         uint32
	}
	ended := make(chan session, 1)
	database, err := Open(ctx, watcher.Pool.Config().ConnString(), WithIdleSessionEnded(func(application string, pid uint32) { ended <- session{application, pid} }))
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
		stop     func(t *testing.T, tx pgx.Tx, pid uint32)
		code     string
		reported bool
	}{
		{"the shared pool's, for sitting idle", database.Pool, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"the rooms pool's, for sitting idle", rooms, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"the shared pool's, by an operator", database.Pool, func(t *testing.T, _ pgx.Tx, pid uint32) {
			t.Helper()
			if _, err := watcher.Pool.Exec(ctx, `select pg_terminate_backend($1)`, int64(pid)); err != nil {
				t.Fatal(err)
			}
		}, pgerrcode.AdminShutdown, false},
	} {
		tx, err := end.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", end.name, err)
		}
		want := session{pid: tx.Conn().PgConn().PID()}
		if err := tx.QueryRow(ctx, `select current_setting('application_name')`).Scan(&want.application); err != nil {
			t.Fatalf("%s: read its name: %v", end.name, err)
		}
		end.stop(t, tx, want.pid)
		testwait.Until(t, "the session "+end.name+" to end", func() (int, bool) {
			var live int
			if err := watcher.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = $1`, int64(want.pid)).Scan(&live); err != nil {
				t.Fatal(err)
			}
			return live, live == 0
		})
		if _, err := tx.Exec(ctx, `select 1`); !ReadSQLState(err).Is(end.code) {
			t.Errorf("%s: the next statement = %v, want %s", end.name, err, end.code)
		}
		_ = tx.Rollback(ctx)
		select {
		case got := <-ended:
			if !end.reported || got != want {
				t.Errorf("%s: reported %+v ended for sitting idle, want %+v reported: %t", end.name, got, want, end.reported)
			}
		default:
			if end.reported {
				t.Errorf("%s: reported nothing, want %+v", end.name, want)
			}
		}
	}
}

func sitIdle(t *testing.T, tx pgx.Tx, _ uint32) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `set local idle_in_transaction_session_timeout = 100`); err != nil {
		t.Fatal(err)
	}
}
