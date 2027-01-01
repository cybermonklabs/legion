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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const keyFillShrinks = 13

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
			pids = append(pids, BackendPID(tx))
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
	if err == nil || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !strings.Contains(err.Error(), "one row") || !strings.Contains(err.Error(), "unfit_block") || !strings.Contains(err.Error(), "deadlock_timeout") {
		t.Fatalf("unfit single-row batch returned %v, want a plain report naming its table and bound", err)
	}
	if want := keyFillShrinks + keyFillRowTries; attempts != want {
		t.Fatalf("unfit fill tried %d batches, want %d: 64,32,16,8,4,2,1 blocks, then as many rows, once each but the one row %d times", attempts, want, keyFillRowTries)
	}
}

// Each loop first runs for a caller that stays, which gets the report of the row and shows how many tries that takes. Then
// the caller leaves while a statement of the last try runs.
//
//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestAFillWhoseCallerLeavesInTheLastTryOfARowReportsNoRow(t *testing.T) {
	for _, loop := range []struct {
		name string
		run  func(context.Context, *Store, aroundBatch) error
	}{
		{"the blocks of a table", func(ctx context.Context, database *Store, around aroundBatch) error {
			return database.walkBlocks(ctx, blockWalk{over: "projects", around: around})
		}},
		{"the pages of followers", func(ctx context.Context, database *Store, around aroundBatch) error {
			return database.fillFollowers(ctx, keyFill{table: "messages", around: around}, nil, "", followerStatements{}, []string{"a source"}, "")
		}},
		{"the entries of a session", func(ctx context.Context, database *Store, around aroundBatch) error {
			return database.PlaceSessions(ctx, []string{"a session"}, around, nil)
		}},
	} {
		t.Run(loop.name, func(t *testing.T) {
			database := openTestStore(t)
			fillClock(t, database)
			tries := 0
			if err := loop.run(t.Context(), database, func(context.Context, func() (bool, error)) (bool, error) {
				tries++
				return false, errKeyFillOutOfTime
			}); err == nil || !strings.Contains(err.Error(), "one row of") {
				t.Fatalf("a fill of which no try finishes answered %v after %d tries, want a report of its row", err, tries)
			}
			const marker = "the last try of a fill"
			request := aborttest.Serve(t, func(ctx context.Context) error {
				left := tries
				return loop.run(ctx, database, func(ctx context.Context, _ func() (bool, error)) (bool, error) {
					if left--; left != 0 {
						return false, errKeyFillOutOfTime
					}
					_, err := database.Pool.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 60)
					if !cancelRequested(err) {
						t.Errorf("the statement answered %v, want the 57014 of a cancel request, or this test shows nothing", err)
					}
					return false, err
				})
			})
			awaitRunning(t, database.Pool, marker, false, 1, request)
			request.End()
			if err := request.Answer(t, "the fill"); !errors.Is(err, context.Canceled) {
				t.Errorf("a fill whose caller left in its last try answered %v, want the caller's cancel", err)
			}
		})
	}
}

//nolint:paralleltest // the cancel must reach the database inside AbortedStatementBound, which the parallel tests' load could pass.
func TestARowsOwnFillIsNotTriedAgainForACallerThatLeft(t *testing.T) {
	database := openTestStore(t)
	const marker = "the fill of one row"
	request := aborttest.Serve(t, func(ctx context.Context) error {
		return database.fillOne(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local transaction_timeout = 0; set local statement_timeout = 0`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "select pg_sleep($1::float8) /* "+marker+" */", 60)
			return err
		})
	})
	awaitRunning(t, database.Pool, marker, false, 1, request)
	request.End()
	if err := request.Answer(t, "the fill"); !cancelRequested(err) {
		t.Errorf("the fill of a row whose caller left answered %v, want the cancel of its first try", err)
	}
}

func TestAKeyFillGivesWayToARouteAlreadyWaitingForItsRow(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = "4s"
	})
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
					childLocked <- BackendPID(tx)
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

const slowFirstRunLock = 99410

func slowFirstRun(t *testing.T, database *Store, table, when string) {
	t.Helper()
	changeRow(t, database, fmt.Sprintf(`create sequence slow_first_runs;
		create function slow_first_run() returns trigger language plpgsql as $$
		begin
			if not exists (select from pg_locks where locktype = 'advisory' and pid = pg_backend_pid() and objid = %[1]d) then
				perform pg_advisory_lock_shared(%[1]d), nextval('slow_first_runs');
				perform pg_sleep(%[2]f);
			end if;
			return new;
		end $$;
		create trigger slow_first_run before insert or update on %[3]s for each row when (%[4]s) execute function slow_first_run()`,
		slowFirstRunLock, keyFillDeadlockTimeout(t, database).Seconds()*3/5, table, when))
	database.Pool.pool.Reset()
}

func requireSlowFirstRun(t *testing.T, database *Store) {
	t.Helper()
	var slow int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(pg_sequence_last_value('slow_first_runs'), 0)`).Scan(&slow); err != nil || slow == 0 {
		t.Fatalf("%d first runs were slow (%v), want one or more, or the limit was never met", slow, err)
	}
}

func TestAKeyFillEndsWhereOnlyTheFirstRunOfAConnectionOutlastsItsLimit(t *testing.T) {
	t.Parallel()
	quoting := manyChildrenCases[1]
	quoting.children = 3
	for _, each := range []struct {
		name, table, when string
		store             func(*testing.T, *Store)
	}{
		{"in the walk", "handoffs", "true", func(t *testing.T, database *Store) {
			plant(t, database, "handoffs", map[string]any{"issue_key": "KEYCASE-1", "phase": "first", "version": 1})
		}},
		{"in the pages of followers", "messages", "new.in_reply_to is not null", func(t *testing.T, database *Store) {
			quoting.store(t, database, true)
			changeRow(t, database, `update messages set project_key = project_key where in_reply_to is not null`)
		}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fillClock(t, database)
			seedContentProjects(t, database)
			each.store(t, database)
			slowFirstRun(t, database, each.table, each.when)
			classes := classesThatJudge(each.table, "slow_first_run", "it waits and returns the row as it is")
			if err := database.fillKeys(testwait.Context(t), discardLog, classes, []keyFill{{table: each.table}}); err != nil {
				t.Fatalf("the fill gave up, want a later try on the same connection to finish: %v", err)
			}
			requireSlowFirstRun(t, database)
			requireRowSecurityExpectedKeys(t, database, []string{each.table})
		})
	}
}

func TestAWriterGetsItsTurnAfterEachTryOfARowThatCannotFit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	deadlock := keyFillDeadlockTimeout(t, database)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	clock := clocktest.New(time.Unix(0, 0))
	database.locking.Clock = clock
	changeRow(t, database, `create table turn_fill(id int primary key, turns int not null); insert into turn_fill values (1, 0);
		create function turn_fill_times_out() returns void language plpgsql as $$
		begin
			raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
		end $$`)
	holds, filled, stopped := make(chan struct{}), make(chan error, 1), make(chan struct{})
	go func() {
		defer close(stopped)
		tries := 0
		filled <- database.walkBlocks(ctx, blockWalk{
			over: "turn_fill",
			load: func(context.Context, pgx.Tx) (blockPlace, error) { return blockPlace{}, nil },
			run: func(ctx context.Context, tx pgx.Tx, _, _ string) (int64, error) {
				if tries++; tries <= keyFillShrinks {
					_, err := tx.Exec(ctx, `select turn_fill_times_out()`)
					return 0, err
				}
				if _, err := tx.Exec(ctx, `update turn_fill set turns = turns where id = 1`); err != nil {
					return 0, err
				}
				select {
				case holds <- struct{}{}:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
				_, err := tx.Exec(ctx, `select pg_sleep($1)`, deadlock.Seconds()*3/5)
				return 0, err
			},
		})
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	pause := func() {
		clock.AwaitArmed(t, "the fill to pause after a try that did not finish", 1)
		clock.Advance(keyFillPause)
	}
	for range keyFillShrinks {
		pause()
	}
	for try := range keyFillRowTries {
		testwait.Receive(t, "a try to hold the row", holds)
		wrote := make(chan error, 1)
		go func() {
			_, err := database.Pool.Exec(ctx, `update turn_fill set turns = turns + 1 where id = 1`)
			wrote <- err
		}()
		if err := testwait.Receive(t, "the writer to get the row while the fill pauses", wrote); err != nil {
			t.Fatalf("a writer that came in during try %d of the row: %v", try+1, err)
		}
		if try+1 < keyFillRowTries {
			pause()
		}
	}
	if err := testwait.Receive(t, "the fill to leave the row for its next pass", filled); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !strings.Contains(err.Error(), "one row of turn_fill") {
		t.Fatalf("the fill answered %v, want an error that names the row", err)
	}
	var turns int
	if err := database.Pool.QueryRow(ctx, `select turns from turn_fill`).Scan(&turns); err != nil || turns != keyFillRowTries {
		t.Fatalf("the row holds %d turns (%v), want one after each of %d tries", turns, err, keyFillRowTries)
	}
}

// TestAPreparationOfTheKeyFillThatTakesTooLongKeepsItsConnection holds the table's lock, which the server takes to parse
// a statement, so the preparation alone outlasts the transaction.
func TestAPreparationOfTheKeyFillThatTakesTooLongKeepsItsConnection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table slow_to_parse (id int)`)
	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(t.Context(), `lock table slow_to_parse in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), keyFillSettings+`; set local lock_timeout = 0; set local transaction_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if err := prepareBounded(t.Context(), tx, `select id from slow_to_parse`); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the preparation ended with %v, want the server to cancel it before the transaction ends", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(t.Context(), `select 1`).Scan(new(int)); err != nil {
		t.Errorf("after the cancelled preparation the connection answers %v, want it open for the next try", err)
	}
}

func TestARowThatIsHeldLateInATransactionOfTheKeyFillCountsAsHeld(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table held_late (id int); insert into held_late values (1)`)
	hold, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	const take = `select id from held_late for update`
	if _, err := hold.Exec(t.Context(), take); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []struct{ limit, state string }{
		{"5s", pgerrcode.LockNotAvailable},
		{"0", pgerrcode.QueryCanceled},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(t.Context(), `set local lock_timeout = '`+wait.limit+`'; set local transaction_timeout = '1500ms'`); err != nil {
			t.Fatal(err)
		}
		if err := boundStatement(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), take); !ReadSQLState(err).Is(wait.state) {
			t.Errorf("with a lock_timeout of %s a wait that outlasts the transaction ends with %v, want SQLSTATE %s", wait.limit, err, wait.state)
		}
	}
}

func TestAStatementOfTheKeyFillIsBoundedByWhatItsTransactionHasLeft(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	read := func(from interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) (seconds float64) {
		t.Helper()
		if err := from.QueryRow(t.Context(), `select extract(epoch from current_setting('statement_timeout')::interval)::float8`).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		return seconds
	}
	before := read(conn)
	for _, each := range []struct {
		name, begin string
		bounded     bool
	}{
		{"with most of its time left", `set local transaction_timeout = '20s'`, true},
		{"with none left", `select pg_sleep(0.6); set local transaction_timeout = '600ms'`, false},
	} {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), each.begin); err != nil {
			t.Fatal(err)
		}
		err = boundStatement(t.Context(), tx)
		switch limit := read(tx); {
		case each.bounded && (err != nil || limit <= 0 || limit > 18):
			t.Errorf("%s: the next statement has %gs of 20s and %v, want at most 18s and never 0, which is no limit", each.name, limit, err)
		case !each.bounded && (!ReadSQLState(err).Is(pgerrcode.QueryCanceled) || limit != before):
			t.Errorf("%s: the next statement has %gs and %v, want the try ended with no limit set", each.name, limit, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := read(conn); after != before {
			t.Errorf("%s: the connection keeps a statement_timeout of %gs, want its own %gs", each.name, after, before)
		}
	}
}
