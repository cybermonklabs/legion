package duty_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stoppedTake stops a take's caller once the database has committed the take. The take then gets its
// answer, or none, by answers.
type stoppedTake struct {
	duty.Holds
	stop    context.CancelFunc
	answers bool
}

func (s stoppedTake) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := s.Holds.QueryRow(context.WithoutCancel(ctx), sql, args...)
	if sql != duty.TakeHold {
		return row
	}
	return stoppedRow{Row: row, take: s, ctx: ctx}
}

type stoppedRow struct {
	pgx.Row
	take stoppedTake
	ctx  context.Context
}

func (r stoppedRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	r.take.stop()
	if !r.take.answers {
		<-r.ctx.Done()
	}
	return r.ctx.Err()
}

type unansweredConn struct {
	net.Conn
	stop context.CancelFunc
	lost atomic.Bool
}

func (c *unansweredConn) Read(into []byte) (int, error) {
	for {
		n, err := c.Conn.Read(into)
		if bytes.Contains(into[:n], []byte("INSERT 0 1")) {
			c.lost.Store(true)
			c.stop()
		}
		if err != nil || !c.lost.Load() {
			return n, err
		}
	}
}

func unansweredTake(t *testing.T, database *store.Store, stop context.CancelFunc) duty.Holds {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &unansweredConn{Conn: conn, stop: stop}, nil
		}
	}).Pool
}

func TestATakeWhoseCallerStopsKeepsNobodyFromTheName(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]bool{"its answer comes after the stop": true, "no answer comes": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			second := storetest.SecondProcess(t, database)
			opts := duty.HoldOptions{TTL: testwait.PastTheRun, Renew: 5 * time.Second, Margin: 2 * time.Second, Token: "deliver.pending start=7"}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			db := duty.Holds(stoppedTake{Holds: database.Pool, stop: stop, answers: true})
			if !answers {
				db = unansweredTake(t, database, stop)
			}

			hold, err := duty.TryHold(ctx, db, holdName, uuid.New(), opts)
			if ctx.Err() == nil {
				t.Fatalf("control: the take ended (%v) before its caller stopped", err)
			}
			if answered := hold != nil; answered != answers {
				t.Fatalf("a take that got its answer after the stop: %t; it returned a hold: %t, error %v", answers, answered, err)
			}
			if hold != nil {
				if err := hold.Lapse(context.Background()); err != nil {
					t.Fatalf("lapse the hold as its caller's stop does: %v", err)
				}
			}

			requireNameFree(t, database.Pool, second.Pool, opts, "a take whose caller stopped")
		})
	}
}

// overtakenTake runs overtake before the statement that lapses the row of a take without an answer.
type overtakenTake struct {
	duty.Holds
	overtake func()
}

func (o overtakenTake) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == duty.LapseTake {
		o.overtake()
	}
	return o.Holds.Exec(ctx, sql, args...)
}

func TestATakeWithoutAnAnswerLeavesALaterHoldAlone(t *testing.T) {
	t.Parallel()
	for name, sameHolder := range map[string]bool{"another holder's": false, "its own holder's": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			holder, later := uuid.New(), uuid.New()
			if sameHolder {
				later = holder
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			overtaken := false
			db := overtakenTake{Holds: stoppedTake{Holds: database.Pool, stop: stop}, overtake: func() {
				overtaken = true
				lapsedExpiry(t, database)
				mustTakeHold(t, database.Pool, later, tokenHoldOptions("later"))
			}}

			if _, err := duty.TryHold(ctx, db, holdName, holder, tokenHoldOptions("unanswered")); err == nil || !overtaken {
				t.Fatalf("control: the take ended with %v, and a later hold came before its row was lapsed: %t; want an error and true", err, overtaken)
			}
			requireLiveHold(t, database.Pool, later, "later")
		})
	}
}

func TestATakeThatNeverLandsLeavesItsHoldersLiveHoldAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holder := uuid.New()
	mustTakeHold(t, database.Pool, holder, tokenHoldOptions("live"))
	db := newLateStatement(t, database.Pool, duty.TakeHold)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		_, err := duty.TryHold(ctx, db, holdName, holder, tokenHoldOptions("never landed"))
		ended <- err
	}()
	testwait.Receive(t, "the second take to reach the wrapper", db.reached)
	stop()
	if err := testwait.Receive(t, "the second take to end", ended); err == nil {
		t.Fatal("control: the take that never landed answered no error")
	}
	requireLiveHold(t, database.Pool, holder, "live")
}

type countedLapses struct {
	duty.Holds
	lapses int
}

func (c *countedLapses) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == duty.LapseTake {
		c.lapses++
	}
	return c.Holds.Exec(ctx, sql, args...)
}

type stoppedBeforeTake struct {
	duty.Holds
	stop context.CancelFunc
}

func (s stoppedBeforeTake) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == duty.TakeHold {
		s.stop()
	}
	return s.Holds.QueryRow(ctx, sql, args...)
}

func TestATakeWithoutAConnectionSendsNoLapse(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) duty.Holds{
		"no database answers": func(t *testing.T) duty.Holds {
			pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			return pool
		},
		"the store's pool has none free": func(t *testing.T) duty.Holds {
			pool := storetest.SingleConnection(t, storetest.Open(t)).Pool
			lendOut(t, pool, 1)
			return pool
		},
		"the lease pool has none free": func(t *testing.T) duty.Holds {
			pool := storetest.Open(t).Pool
			leases := storetest.RawLeases(t, pool)
			lendOut(t, leases, storetest.OpenedLeases(t, storetest.Leases(t, pool)).Config().MaxConns)
			return leases
		},
		"the store closed before its lease pool opened": func(t *testing.T) duty.Holds {
			pool := storetest.Open(t).Pool
			callers, err := pool.Leases()
			if err != nil {
				t.Fatal(err)
			}
			leases, err := callers.ForAll(holdName)
			if err != nil {
				t.Fatal(err)
			}
			pool.Close()
			return leases
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			db := &countedLapses{Holds: stoppedBeforeTake{Holds: open(t), stop: stop}}
			var lines bytes.Buffer
			opts := tokenHoldOptions("never sent")
			opts.Logger = slog.New(slog.NewTextHandler(&lines, nil))

			if hold, err := duty.TryHold(ctx, db, holdName, uuid.New(), opts); err == nil {
				t.Fatalf("control: a take without a connection answered %v and no error", hold)
			}
			if db.lapses != 0 || lines.Len() != 0 {
				t.Fatalf("a take that no connection carried sent %d lapses and logged %q; want neither", db.lapses, lines.String())
			}
		})
	}
}

func lendOut(t *testing.T, pool interface {
	Acquire(context.Context) (*pgxpool.Conn, error)
}, connections int32) {
	t.Helper()
	for range connections {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
	}
}

func requireLiveHold(t *testing.T, db duty.Holds, holder uuid.UUID, token string) {
	t.Helper()
	_, left, err := duty.HoldToken(context.Background(), db, holdName)
	if err != nil {
		t.Fatal(err)
	}
	if got, recorded, _ := holdRow(t, db); got != holder || recorded != token || left <= 0 {
		t.Fatalf("the row holds %q for %s with %s left; want %q for %s, live", recorded, got, left, token, holder)
	}
}
