package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStoreReportsEachSessionEndedForSittingIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	watcher := openEmptyTestStore(t)
	ended := make(chan EndedSession, 1)
	database, err := Open(ctx, watcher.Pool.Config().ConnString(), WithIdleSessionEnded(func(session EndedSession) { ended <- session }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	rooms, err := database.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := database.Pool.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	registryConfig, err := database.Pool.RegistryConfig()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := pgxpool.NewWithConfig(ctx, registryConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(registry.Close)
	for _, end := range []struct {
		name string
		pool interface {
			Begin(context.Context) (pgx.Tx, error)
		}
		stop     func(t *testing.T, tx pgx.Tx, pid uint32)
		code     string
		reported bool
	}{
		{"shared", database.Pool, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"rooms", rooms, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"outbox", outbox, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"registry", registry, sitIdle, pgerrcode.IdleInTransactionSessionTimeout, true},
		{"shared, ended by an operator", database.Pool, func(t *testing.T, _ pgx.Tx, pid uint32) {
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
		want := EndedSession{Pool: end.name, PID: tx.Conn().PgConn().PID()}
		end.stop(t, tx, want.PID)
		testwait.Until(t, "the session of "+end.name+" to end", func() (int, bool) {
			var live int
			if err := watcher.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = $1`, int64(want.PID)).Scan(&live); err != nil {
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
			if want.Place = got.Place; !end.reported || got != want || got.Place == "" {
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

func TestAWaitingTransactionMaySitIdleForTheWorksLimitAnd15Seconds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openEmptyTestStore(t).Pool
	for _, own := range []string{"0", "7s"} {
		t.Run("from a bound of "+own, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(ctx) })
			if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = '`+own+`'`); err != nil {
				t.Fatal(err)
			}
			requireBound := func(when, want string) {
				t.Helper()
				var bound string
				if err := tx.QueryRow(ctx, `select current_setting('idle_in_transaction_session_timeout')`).Scan(&bound); err != nil {
					t.Fatal(err)
				}
				if bound != want {
					t.Errorf("%s, the transaction may sit idle for %s, want %s", when, bound, want)
				}
			}
			if err := AllowIdleDuring(ctx, tx, 5*time.Second, func() { requireBound("in a wait of 5s", "20s") }); err != nil {
				t.Fatal(err)
			}
			requireBound("after the wait", own)
			if err := AllowIdle(ctx, tx, time.Minute); err != nil {
				t.Fatal(err)
			}
			requireBound("after AllowIdle for 1m", "75s")
		})
	}
}

// A caller past its own limit still leaves its transaction IdleTransactionTimeout to sit idle.
// PostgreSQL reads a bound of 0 as no bound, and refuses one below it.
func TestAnIdleBoundPastItsLimitIsTheTimeoutAlone(t *testing.T) {
	t.Parallel()
	for limit, want := range map[time.Duration]string{
		time.Minute:                 "75000",
		0:                           "15000",
		-IdleTransactionTimeout:     "15000",
		-4 * IdleTransactionTimeout: "15000",
	} {
		if got := AllowIdleSetting(limit); got != "set local idle_in_transaction_session_timeout = "+want {
			t.Errorf("with %s left the setting is %q, want a bound of %s ms", limit, got, want)
		}
	}
}
