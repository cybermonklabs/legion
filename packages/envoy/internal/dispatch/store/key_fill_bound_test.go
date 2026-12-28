package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyFillBoundsTheWholeBatchAndRetriesFromItsCommittedPlace(t *testing.T) {
	database := openTestStore(t)
	deadlock := keyFillDeadlockTimeout(t, database)
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `create table bounded_fill (id int primary key, touched boolean, padding text);
		alter table bounded_fill alter column padding set storage plain;
		insert into bounded_fill select n, false, repeat('p', 1000) from generate_series(1, 700) n;
		insert into key_fills(table_name) values ('bounded_fill')`)
	var starts, spans []int64
	var pids []uint32
	var firstAttemptPlace keyFillRecord
	err := database.walkBlocks(ctx, blockWalk{
		over: "bounded_fill",
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null from key_fills where table_name = 'bounded_fill' for update`).Scan(&place.next, &place.stale, &place.done)
			return
		},
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
			var low, high int64
			if _, err := fmt.Sscanf(first, "(%d,0)", &low); err != nil {
				return 0, err
			}
			if _, err := fmt.Sscanf(past, "(%d,0)", &high); err != nil {
				return 0, err
			}
			starts, spans = append(starts, low), append(spans, high-low)
			pids = append(pids, tx.Conn().PgConn().PID())
			if len(starts) == 2 {
				firstAttemptPlace = readKeyFill(t, database, "bounded_fill")
			}
			if len(starts) == 1 {
				for range 3 {
					if _, err := tx.Exec(ctx, `select pg_sleep($1)`, deadlock.Seconds()/5); err != nil {
						return 0, err
					}
				}
			}
			var changed int64
			err := tx.QueryRow(ctx, `with changed as (update bounded_fill set touched = true
				where ctid >= $1::tid and ctid < $2::tid and not touched returning 1) select count(*) from changed`, first, past).Scan(&changed)
			return changed, err
		},
		save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
			_, err := tx.Exec(ctx, `update key_fills set next_block = $1, stale = $2, done_at = case when $3 then now() end where table_name = 'bounded_fill'`, reached.next, reached.stale, reached.done)
			return err
		},
	})
	if err != nil {
		t.Fatalf("fill after a batch outlived the server bound: %v", err)
	}
	if len(spans) < 2 || spans[0] != 64 || spans[1] != 32 || starts[0] != starts[1] {
		t.Fatalf("starts=%v spans=%v; want timed-out 64-block batch retried from its committed place with 32", starts, spans)
	}
	if pids[0] == pids[1] {
		t.Fatalf("overrun reused backend %d, want its terminated connection retired", pids[0])
	}
	if firstAttemptPlace.next != 0 || firstAttemptPlace.done {
		t.Fatalf("timed-out batch moved its committed cursor: %+v", firstAttemptPlace)
	}
	var filled int
	if err := database.Pool.QueryRow(ctx, `select count(*) from bounded_fill where touched`).Scan(&filled); err != nil || filled != 700 {
		t.Fatalf("filled=%d err=%v; want every one of 700 rows", filled, err)
	}
}

func TestAKeyFillReportsOneRowThatCannotFit(t *testing.T) {
	database := openTestStore(t)
	deadlock := keyFillDeadlockTimeout(t, database)
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `create table unfit_block(id int); insert into unfit_block values(1)`)
	attempts := 0
	err := database.walkBlocks(ctx, blockWalk{
		over: "unfit_block",
		load: func(context.Context, pgx.Tx) (blockPlace, error) { return blockPlace{}, nil },
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
			attempts++
			_, err := tx.Exec(ctx, `select pg_sleep($1)`, deadlock.Seconds()*3/5)
			return 0, err
		},
	})
	if err == nil || !ReadSQLState(err).Is("25P04") || !strings.Contains(err.Error(), "one row") || !strings.Contains(err.Error(), "unfit_block") || !strings.Contains(err.Error(), "deadlock_timeout") {
		t.Fatalf("unfit single-row batch returned %v, want a plain report naming its table and bound", err)
	}
	if attempts != 14 {
		t.Fatalf("unfit fill tried %d batches, want 64,32,16,8,4,2,1 blocks, then as many rows, once each", attempts)
	}
}

// PostgreSQL runs an immutable function of constants once for each plan, so slow_to_plan costs time only to plan.
func TestAKeyFillPlansItsStatementBeforeItsBound(t *testing.T) {
	database := openTestStore(t)
	ctx := testwait.Context(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, fmt.Sprintf(`create table planned_fill(id int); insert into planned_fill values (1), (2);
		create function slow_to_plan() returns bigint language plpgsql immutable as $$
		begin
			perform pg_sleep(%f);
			return 0;
		end $$`, keyFillDeadlockTimeout(t, database).Seconds()*3/5))
	const statement = `select count(*) * slow_to_plan() from planned_fill where ctid >= $1::text::tid and ctid < $2::text::tid`
	walk := func(planned, run string) error {
		return database.walkBlocks(ctx, blockWalk{
			over:      "planned_fill",
			load:      func(context.Context, pgx.Tx) (blockPlace, error) { return blockPlace{}, nil },
			statement: planned,
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
				err = tx.QueryRow(ctx, run, first, past).Scan(&stale)
				return stale, err
			},
		})
	}
	if err := walk(statement, keyFillStatement); err != nil {
		t.Errorf("a walk whose plan takes longer than its bound: %v", err)
	}
	if err := walk("", statement); !ReadSQLState(err).Is("25P04") {
		t.Errorf("a walk that plans inside its bound returned %v, want it to stop at the bound, or this case would not find the loss", err)
	}
}

func TestAKeyFillLeavesItsConnectionAsItWas(t *testing.T) {
	database := openTestStore(t)
	ctx := testwait.Context(t)
	changeRow(t, database, `create table planned_fill(id int); insert into planned_fill select generate_series(1, 20000)`)
	stopped := errors.New("stop after the first batch")
	for _, end := range []struct {
		name, statement string
		around          aroundBatch
		ends            func(error) bool
	}{
		{"done", `select count(*) - count(*) from planned_fill where ctid >= $1::text::tid and ctid < $2::text::tid`, nil,
			func(err error) bool { return err == nil }},
		{"paused", `select count(*) from planned_fill where ctid >= $1::text::tid and ctid < $2::text::tid`,
			func(_ context.Context, batch func() (bool, error)) (bool, error) {
				_, err := batch()
				return false, errors.Join(err, stopped)
			},
			func(err error) bool { return errors.Is(err, stopped) && !ReadSQLState(err).Is("25P04") }},
		{"refused", `select 1 / (1 - least(count(*), 1)) from planned_fill where ctid >= $1::text::tid and ctid < $2::text::tid`, nil,
			func(err error) bool { return ReadSQLState(err).Is(pgerrcode.DivisionByZero) }},
	} {
		var used uint32
		var place blockPlace
		err := database.walkBlocks(ctx, blockWalk{
			over: "planned_fill", around: end.around, statement: end.statement,
			load: func(_ context.Context, tx pgx.Tx) (blockPlace, error) {
				used = tx.Conn().PgConn().PID()
				return place, nil
			},
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
				err = tx.QueryRow(ctx, keyFillStatement, first, past).Scan(&stale)
				return stale, err
			},
			committed: func(reached blockPlace) { place = reached },
		})
		if !end.ends(err) {
			t.Fatalf("%s: the walk ended with %v", end.name, err)
		}
		var seen bool
		for _, conn := range database.Pool.AcquireAllIdle(ctx) {
			var mode string
			var statements int
			if err := conn.QueryRow(ctx, `select current_setting('plan_cache_mode'), count(*) from pg_prepared_statements where name = $1`,
				keyFillStatement).Scan(&mode, &statements); err != nil {
				t.Error(err)
			}
			seen = seen || conn.Conn().PgConn().PID() == used
			conn.Release()
			if mode != "auto" || statements != 0 {
				t.Errorf("%s: a pooled connection keeps plan_cache_mode=%s and %d statements of the fill, want auto and none", end.name, mode, statements)
			}
		}
		if !seen {
			t.Errorf("%s: the connection of the walk is not in the pool, so nothing was compared", end.name)
		}
	}
}

func TestAKeyFillGivesWayToARouteAlreadyWaitingForItsRow(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	deadlock := keyFillDeadlockTimeout(t, database)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `create table route_fill_parent(id int primary key, touched bool);
		create table route_fill_child(id int primary key, touched bool);
		insert into route_fill_parent values(1, false);
		insert into route_fill_child values(1, false);
		insert into key_fills(table_name) values('route_fill_child')`)
	route, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer route.Rollback(context.Background())
	if _, err := route.Exec(ctx, `update route_fill_parent set touched = true where id = 1`); err != nil {
		t.Fatal(err)
	}
	var routePID int32
	if err := route.QueryRow(ctx, `select pg_backend_pid()`).Scan(&routePID); err != nil {
		t.Fatal(err)
	}
	childLocked := make(chan uint32, 1)
	proceed := make(chan struct{})
	var open sync.Once
	release := func() { open.Do(func() { close(proceed) }) }
	fillCtx, cancelFill := context.WithCancel(ctx)
	fillDone := make(chan error, 1)
	fillStopped := make(chan struct{})
	go func() {
		defer close(fillStopped)
		attempts := 0
		fillDone <- database.walkBlocks(fillCtx, blockWalk{
			over: "route_fill_child",
			load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
				err = tx.QueryRow(ctx, `select next_block, stale, done_at is not null from key_fills where table_name = 'route_fill_child' for update`).Scan(&place.next, &place.stale, &place.done)
				return
			},
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
				attempts++
				if _, err := tx.Exec(ctx, `update route_fill_child set touched = true where id = 1`); err != nil {
					return 0, err
				}
				if attempts == 1 {
					childLocked <- tx.Conn().PgConn().PID()
					select {
					case <-proceed:
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				}
				_, err := tx.Exec(ctx, `select id from route_fill_parent where id = 1 for update`)
				return 0, err
			},
			save: func(ctx context.Context, tx pgx.Tx, reached blockPlace) error {
				_, err := tx.Exec(ctx, `update key_fills set next_block = $1, stale = $2, done_at = case when $3 then now() end where table_name = 'route_fill_child'`, reached.next, reached.stale, reached.done)
				return err
			},
		})
	}()
	defer func() {
		cancelFill()
		release()
		<-fillStopped
	}()
	fillPID := testwait.Receive(t, "the fill to hold its child row", childLocked)
	routeDone := make(chan error, 1)
	go func() {
		_, err := route.Exec(ctx, `update route_fill_child set touched = true where id = 1`)
		if err == nil {
			err = route.Commit(ctx)
		}
		routeDone <- err
	}()
	testwait.Until(t, "the route to wait directly for the fill's child row", func() (string, bool) {
		var blockers []int32
		if err := database.Pool.QueryRow(ctx, `select pg_blocking_pids($1)`, routePID).Scan(&blockers); err != nil {
			t.Fatal(err)
		}
		for _, pid := range blockers {
			if pid == int32(fillPID) {
				return fmt.Sprint(blockers), true
			}
		}
		return fmt.Sprint(blockers), false
	})
	waited := time.Now()
	if _, err := database.Pool.Exec(ctx, `select pg_sleep($1)`, deadlock.Seconds()*3/5); err != nil {
		t.Fatal(err)
	}
	release()
	if err := testwait.Receive(t, "the route to commit while the fill gives way", routeDone); err != nil {
		t.Fatalf("route was aborted instead of the fill giving way: %v", err)
	}
	if elapsed := time.Since(waited); elapsed >= deadlock {
		t.Fatalf("server held the fill's locks for %s after the route began waiting, want less than its %s deadlock check", elapsed, deadlock)
	}
	if err := testwait.Receive(t, "the fill to retry after the route committed", fillDone); err != nil {
		t.Fatalf("fill retry: %v", err)
	}
	if record := readKeyFill(t, database, "route_fill_child"); !record.done {
		t.Fatalf("retried fill did not finish: %+v", record)
	}
}

func keyFillDeadlockTimeout(t *testing.T, database *Store) time.Duration {
	t.Helper()
	var seconds float64
	if err := database.Pool.QueryRow(t.Context(), `select extract(epoch from current_setting('deadlock_timeout')::interval)`).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	return time.Duration(seconds * float64(time.Second))
}
