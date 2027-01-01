//go:build testhooks

package pgmigrate

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const heldWork = "select pg_advisory_xact_lock(7); select work(8)"

type heldOrder struct {
	heldRig
	fake      *clocktest.Fake
	start     time.Time
	forwarder *stallingForwarder
	stop      *tracedStop
	ticks     int
	sent      []string
	answers   chan error
}

func newHeldOrder(t *testing.T, ctx context.Context, onReading func(f *stallingForwarder, n int32)) *heldOrder {
	t.Helper()
	o := &heldOrder{heldRig: newHeldRig(t, ctx), start: time.Unix(0, 0).UTC(), answers: make(chan error, 16)}
	o.fake = clocktest.New(o.start)
	o.forwarder = startForwarder(t, o.url)
	config, err := pgx.ParseConfig(o.url)
	if err != nil {
		t.Fatal(err)
	}
	o.forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	var readings atomic.Int32
	config.Tracer = &watchQueryTracer{
		onStart: func(sql string) {
			o.sent = append(o.sent, sql)
			if sql == heldSaveQuery {
				onReading(o.forwarder, readings.Add(1))
			}
		},
		onEnd: func(sql string, err error) {
			if sql == heldSaveQuery {
				o.answers <- err
			}
		},
	}
	var stopDecided watchOption
	o.stop, stopDecided = newTracedStop()
	o.locking.Clock = o.fake
	o.locking.WatchConn = func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(ctx, config)
		return conn, nil, err
	}
	o.locking.watchOptions = append(o.locking.watchOptions, stopDecided)
	o.locking = o.locking.ForRun()
	return o
}

func (o *heldOrder) awaitTick(t *testing.T) {
	t.Helper()
	o.fake.AwaitArmedAt(t, "the watch's next tick", o.start.Add(time.Duration(o.ticks+1)*o.locking.WatchInterval))
}

func (o *heldOrder) tick(t *testing.T) {
	t.Helper()
	o.awaitTick(t)
	o.ticks++
	o.fake.Advance(o.locking.WatchInterval)
}

func (o *heldOrder) answered(t *testing.T) {
	t.Helper()
	if err := testwait.Receive(t, "the reading to be answered", o.answers); err != nil {
		t.Fatalf("the reading ended with %v, want its row", err)
	}
}

func (o *heldOrder) saveWaits(t *testing.T, ctx context.Context) (waiter uint32, saved <-chan error) {
	t.Helper()
	o.awaitWorking(t, ctx)
	waiter, saved = o.session(t, ctx, "select pg_advisory_xact_lock(7)")
	o.awaitWaited(t, ctx, waiter, heldLimit)
	return waiter, saved
}

func TestHeldOrderTheFileIsCancelledBeforeTheAnswerIsBack(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	o := newHeldOrder(t, ctx, func(f *stallingForwarder, n int32) {
		if n == 2 {
			f.holdResponses()
		}
	})
	applied := o.apply(t, ctx, o.locking, heldWork)
	waiter, saved := o.saveWaits(t, ctx)
	o.tick(t)
	o.answered(t)
	o.tick(t)
	testwait.Receive(t, "the watch to begin its stop, with the answer still held", o.stop.decided)
	o.forwarder.releaseResponses()
	err := testwait.Receive(t, "the file to end", applied)
	var held *HeldSavesError
	if !errors.As(err, &held) || held.Held.PID != waiter {
		t.Fatalf("the file ended with %v, want it broken off for session %d, as the late answer says", err, waiter)
	}
	if err := testwait.Receive(t, "the save to go on", saved); err != nil {
		t.Errorf("the save ended with %v, want none", err)
	}
}

func TestHeldOrderTheFileEndsByItselfWhileTheReadingRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	requests := make(chan (<-chan struct{}), 1)
	o := newHeldOrder(t, ctx, func(f *stallingForwarder, n int32) {
		if n == 2 {
			requests <- f.holdNextRequest()
		}
	})
	applied := o.apply(t, ctx, o.locking, heldWork)
	_, saved := o.saveWaits(t, ctx)
	o.tick(t)
	o.answered(t)
	o.tick(t)
	testwait.Receive(t, "the forwarder to hold the second reading", testwait.Receive(t, "the second reading", requests))
	o.openGate(t, ctx, 8)
	testwait.Receive(t, "the watch to begin its stop, with the reading still held", o.stop.decided)
	o.forwarder.releaseRequest()
	if err := testwait.Receive(t, "the file to end", applied); err != nil {
		t.Fatalf("the file ended with %v, want it applied and committed: it had ended before the reading ran", err)
	}
	o.answered(t)
	if err := testwait.Receive(t, "the save to go on", saved); err != nil {
		t.Errorf("the save ended with %v, want none", err)
	}
}

func TestHeldOrderAReadingThatRunsLateCancelsNoLaterStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	requests := make(chan (<-chan struct{}), 1)
	o := newHeldOrder(t, ctx, func(f *stallingForwarder, n int32) {
		if n == 2 {
			requests <- f.holdNextRequest()
		}
	})
	locking := o.locking
	locking.run, locking.Deadline = nil, Locking{}.Deadline
	tx, err := o.runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.Exec(ctx, tx, Migration{Version: 2, Name: heldFile, SQL: heldWork}, nil)
	})
	_, saved := o.saveWaits(t, ctx)
	o.tick(t)
	o.answered(t)
	o.tick(t)
	testwait.Receive(t, "the forwarder to hold the second reading", testwait.Receive(t, "the second reading", requests))
	o.openGate(t, ctx, 8)
	if err := testwait.Receive(t, "the file to end although the reading is never answered", applied); err != nil {
		t.Fatalf("the file ended with %v, want none", err)
	}
	if err := testwait.Receive(t, "the reading to end at its own bound", o.answers); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the reading ended with %v, want %v", err, context.DeadlineExceeded)
	}
	testwait.Until(t, "Postgres to close the cancel request that the reading's connection sent as it closed", func() (int, bool) {
		ends := o.forwarder.serverEndsBesideTheHeld()
		return ends, ends > 0
	})
	next := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, "select work(9)")
		return err
	})
	o.awaitWorking(t, ctx)
	o.forwarder.releaseRequest()
	row := testwait.Until(t, "the late reading's answer", func() ([][]byte, bool) {
		return cuttingReadingRow(t, o.forwarder.heldAnswer())
	})
	const columns, signal, pid = 6, 1, 3
	if len(row) != columns || string(row[pid]) == "0" || string(row[signal]) != "f" {
		t.Fatalf("the late reading answered %q, want %d columns, the save that still waits, and no cancel", row, columns)
	}
	o.openGate(t, ctx, 9)
	if err := testwait.Receive(t, "the next statement to end", next); err != nil {
		t.Errorf("the next statement ended with %v, want none", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Error(err)
	}
	if err := testwait.Receive(t, "the save to go on", saved); err != nil {
		t.Errorf("the save ended with %v, want none", err)
	}
}

func TestHeldOrderTheFirstReadingComesBeforeTheFile(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	o := newHeldOrder(t, ctx, func(*stallingForwarder, int32) {})
	begun := make(chan struct{})
	applied := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		bound := LockTimeoutError{Migration: heldFile, Timeout: LockTimeout}
		return o.locking.watchExec(ctx, o.runner, bound, nil, false, func(ctx context.Context) error {
			if _, err := o.runner.Exec(ctx, "select 1"); err != nil {
				return err
			}
			select {
			case <-begun:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := o.runner.Exec(ctx, heldWork)
			return err
		}, withHeldSaves(&heldSaves{limit: heldLimit}))
	})
	o.tick(t)
	o.answered(t)
	close(begun)
	waiter, _ := o.saveWaits(t, ctx)
	for range 2 {
		o.tick(t)
		o.answered(t)
	}
	o.openGate(t, ctx, 8)
	err := testwait.Receive(t, "the file to end", applied)
	var held *HeldSavesError
	if !errors.As(err, &held) || held.Held.PID != waiter {
		t.Errorf("the file ended with %v, want it broken off for session %d by the second reading that saw it", err, waiter)
	}
}

func TestHeldOrderWhereTheLimitDoesNotReachTheWatchSendsOneReadingATick(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		start func(*testing.T, context.Context, *heldOrder) <-chan error
	}{
		{"a file of a run without the limit", func(t *testing.T, ctx context.Context, o *heldOrder) <-chan error {
			o.locking.HoldLimit = 0
			return o.apply(t, ctx, o.locking, heldWork)
		}},
		{"an index build outside a run", func(t *testing.T, ctx context.Context, o *heldOrder) <-chan error {
			o.onAdmin(t, ctx, "insert into others values (1)")
			o.locking.run = nil
			file := Migration{Version: 2, Name: heldFile, SQL: "create index concurrently if not exists others_key on others (holds_key(id))", NonTransactional: true}
			return goUntilCleanup(t, ctx, func(ctx context.Context) error { return o.locking.ExecNonTransactional(ctx, o.runner, file, nil) })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			o := newHeldOrder(t, ctx, func(*stallingForwarder, int32) {})
			applied := c.start(t, ctx, o)
			o.saveWaits(t, ctx)
			for range 3 {
				o.tick(t)
			}
			o.awaitTick(t)
			o.openGate(t, ctx, 8)
			if err := testwait.Receive(t, "the file to end", applied); err != nil {
				t.Fatalf("the file ended with %v, want none", err)
			}
			if want := slices.Repeat([]string{giveWayLockWaitQuery}, 3); !slices.Equal(o.sent, want) {
				t.Errorf("the watch sent %d statements in three ticks: %q, want its reading of the file's own wait at each and nothing else", len(o.sent), o.sent)
			}
		})
	}
}

func TestHeldOrderTheWatchLooksForNoHeldSaveOnceTheBudgetsCutHasCancelledTheWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	_, ended, pid := waitBehindAReader(t, ctx, url, connect(t, ctx, url), alterBehindAReadOf("t"))
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	var sent []string
	config.Tracer = &watchQueryTracer{onStart: func(sql string) { sent = append(sent, sql) }}
	start := time.Unix(0, 0).UTC()
	fake, cut := clocktest.New(start), start.Add(time.Second)
	w := startWatch(ctx, fake, 2*time.Second, handedConnections(t, ctx, config), pid, cut, true, giveUp(t), withHeldSaves(&heldSaves{limit: heldLimit}))
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	fake.AwaitArmedAt(t, "the tick after the cutting reading", cut.Add(deadlineInterval))
	if _, cancelled, err := w.stop(nil); !cancelled || err != nil {
		t.Fatalf("the watch cancelled: %t, and ended with %v; want its cutting reading to cancel the wait", cancelled, err)
	}
	if !slices.Equal(sent, []string{cancelWaitQuery}) {
		t.Errorf("the watch sent %q, want its cutting reading alone, whose cancel already names the reason", sent)
	}
	var pgErr *pgconn.PgError
	if err := testwait.Receive(t, "the statement to be cancelled", ended); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Errorf("the statement ended with %v, want SQLSTATE %s", err, pgerrcode.QueryCanceled)
	}
}
