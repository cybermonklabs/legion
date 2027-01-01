package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fillStartSource  = "fill_start_source"
	fillStartChild   = "fill_start_child"
	fillStartEarlier = "fill_start_earlier"
	fillStartEdge    = "p.id = t.source_id"
	giveSourceItsKey = `update fill_start_source set project_key = 'ALPHA' where id = 1`
)

func openFillStartStore(t *testing.T, lockedFirst bool) (*Store, RowSecurityList) {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `create table fill_start_source (id int primary key, project_key text);
		create table fill_start_child (id int primary key, source_id int, project_key text);
		create table fill_start_earlier (id int primary key, source_id int, project_key text);
		insert into fill_start_source values (1, null);
		insert into fill_start_child values (1, 1, null)`)
	classes := RowSecurityList{
		fillStartSource:  {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 100},
		fillStartEarlier: {Class: RowSecurityProject, Parents: from{rowOf(fillStartSource, fillStartEdge)}, KeyOrder: []string{"id"}, LockOrder: 200},
		fillStartChild:   {Class: RowSecurityProject, Parents: from{rowOf(fillStartSource, fillStartEdge)}, KeyOrder: []string{"id"}, LockOrder: 300},
	}
	statements, err := rowSecuritySQL(classes, []string{fillStartSource, fillStartChild, fillStartEarlier})
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, statements.Stamps)
	if !lockedFirst {
		propagation, err := classes.propagateSQL(fillStartSource, []string{fillStartChild, fillStartEarlier})
		if err != nil {
			t.Fatal(err)
		}
		unlocked := strings.Replace(propagation, "perform 1 from public."+fillStartSource+" held where held.ctid = new.ctid for update;", "", 1)
		if unlocked == propagation {
			t.Fatal("the propagation of the source takes no lock on its own row to remove")
		}
		changeRow(t, database, unlocked)
	}
	return database, classes
}

func openRequestThatSawNoMark(t *testing.T, ctx context.Context, database *Store) (pgx.Tx, uint32) {
	t.Helper()
	request, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := request.Exec(ctx, giveSourceItsKey); err != nil {
		t.Fatal(err)
	}
	var passedOver bool
	if err := request.QueryRow(ctx, `select project_key is null from fill_start_child where id = 1`).Scan(&passedOver); err != nil || !passedOver {
		t.Fatalf("the source's first key passed over a child whose fill has not started: %t (%v), want true", passedOver, err)
	}
	return request, pid
}

type runningKeyFill struct {
	pid   uint32
	clock *clocktest.Fake
	done  chan error
	stop  context.CancelFunc
}

func startKeyFill(t *testing.T, ctx context.Context, database *Store, classes RowSecurityList, tables ...string) *runningKeyFill {
	t.Helper()
	one, pid := singleConnection(t, database)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	one.locking.Clock = fake
	fillCtx, stop := context.WithCancel(ctx)
	run := &runningKeyFill{pid: pid, clock: fake, done: make(chan error, 1), stop: stop}
	fills := make([]keyFill, len(tables))
	for index, table := range tables {
		fills[index] = keyFill{table: table}
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run.done <- one.fillKeys(fillCtx, discardLog, classes, fills)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the key fill to stop", stopped)
	})
	return run
}

func (run *runningKeyFill) waits(t *testing.T) bool {
	t.Helper()
	return testwait.Until(t, "the key fill to wait for older transactions, or to end", func() (bool, bool) {
		if len(run.done) != 0 {
			return false, true
		}
		var polls bool
		run.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			polls = slices.ContainsFunc(armed, now.Add(keyFillXidPoll).Equal)
			return now, false
		})
		return polls, polls
	})
}

func (run *runningKeyFill) step() {
	run.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
}

func (run *runningKeyFill) finish(t *testing.T) {
	t.Helper()
	if err := testwait.Until(t, "the key fill to end", func() (error, bool) {
		select {
		case err := <-run.done:
			return err, true
		default:
			run.step()
			return nil, false
		}
	}); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

func requireAKeyFillThatOnlyMarked(t *testing.T, database *Store, run *runningKeyFill) {
	t.Helper()
	var marked bool
	var next, filled, locks int64
	if err := database.Pool.QueryRow(t.Context(), `select started_at is not null, next_block, filled, (select count(*) from pg_locks where pid = $2)
		from key_fills where table_name = $1`, fillStartChild, int32(run.pid)).Scan(&marked, &next, &filled, &locks); err != nil {
		t.Fatalf("read the mark of the waiting fill: %v", err)
	}
	if !marked || next != 0 || filled != 0 || locks != 0 {
		t.Errorf("the waiting fill has marked=%t block=%d filled=%d locks=%d, want its mark committed, no block and no lock", marked, next, filled, locks)
	}
}

func requireFillStartKey(t *testing.T, database *Store, id int, want string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, 'no key') from fill_start_child where id = $1`, id).Scan(&held); err != nil || held != want {
		t.Errorf("child %d ends with %q (%v), want %q", id, held, err, want)
	}
}

func TestAKeyFillWaitsForARequestThatSawNoMark(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		tables []string
	}{
		{"the first table", []string{fillStartChild}},
		{"a later table", []string{fillStartEarlier, fillStartChild}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database, classes := openFillStartStore(t, true)
			changeRow(t, database, `create function hold_fill_mark() returns trigger language plpgsql as $$
				begin
					perform pg_advisory_xact_lock(95);
					return null;
				end $$;
				create trigger hold_fill_mark after insert or update of started_at on key_fills
					for each row when (new.table_name = 'fill_start_child') execute function hold_fill_mark()`)
			gate, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(95)`); err != nil {
				t.Fatal(err)
			}
			run := startKeyFill(t, ctx, database, classes, row.tables...)
			testwait.Until(t, "the transaction that marks the child table to stop before its commit", func() (bool, bool) {
				if len(run.done) != 0 {
					t.Fatalf("the fill ended before it recorded the child table: %v", <-run.done)
				}
				run.step()
				held := pidQueuedBehind(t, gate, int32(run.pid))
				return held, held
			})

			older, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := older.Exec(ctx, `select pg_current_xact_id()`); err != nil {
				t.Fatal(err)
			}
			request, _ := openRequestThatSawNoMark(t, ctx, database)
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			waiting := run.waits(t)
			if waiting {
				requireAKeyFillThatOnlyMarked(t, database, run)
			} else {
				t.Error("the fill ended while a request that saw no mark was open")
			}
			if err := older.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if waiting {
				run.step()
				if !run.waits(t) {
					t.Error("the fill went on when an older transaction ended, while the request that saw no mark was open")
				}
			}
			if err := request.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			run.finish(t)
			requireFillStartKey(t, database, 1, "ALPHA")
		})
	}
}

func TestAKeyFillThatFindsItsMarkWaitsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		mark func(*testing.T, context.Context, *Store, RowSecurityList)
	}{
		{"after a stop while it waited", func(t *testing.T, ctx context.Context, database *Store, classes RowSecurityList) {
			stopped := startKeyFill(t, ctx, database, classes, fillStartChild)
			if !stopped.waits(t) {
				t.Fatal("the fill ended while a request that saw no mark was open")
			}
			requireAKeyFillThatOnlyMarked(t, database, stopped)
			stopped.stop()
			if err := testwait.Receive(t, "the stopped fill to end", stopped.done); !errors.Is(err, context.Canceled) {
				t.Fatalf("the stopped fill answers %v, want its context's end", err)
			}
		}},
		{"after a stop before it waited", func(t *testing.T, _ context.Context, database *Store, _ RowSecurityList) {
			changeRow(t, database, `insert into key_fills (table_name, started_at) values ('fill_start_child', now())`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database, classes := openFillStartStore(t, true)
			request, _ := openRequestThatSawNoMark(t, ctx, database)
			row.mark(t, ctx, database, classes)
			run := startKeyFill(t, ctx, database, classes, fillStartChild)
			if run.waits(t) {
				requireAKeyFillThatOnlyMarked(t, database, run)
			} else {
				t.Error("the fill that found its mark ended while a request that saw no mark was open")
			}
			if err := request.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			run.finish(t)
			requireFillStartKey(t, database, 1, "ALPHA")
		})
	}
}

// TestAKeyFillWaitsForNoTransactionOfAnotherDatabase: the control is a prepared transaction of the fill's own database.
func TestAKeyFillWaitsForNoTransactionOfAnotherDatabase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		prepared, own bool
	}{
		{name: "an open one"},
		{name: "a prepared one", prepared: true},
		{name: "control: a prepared one of its own database", prepared: true, own: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database, classes := openFillStartStore(t, true)
			neighbour := database
			if !row.own {
				neighbour = openTestStore(t)
			}
			holder, pid := beginRowSecurityTransaction(t, ctx, neighbour, pgx.TxOptions{})
			var older string
			if err := holder.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&older); err != nil {
				t.Fatal(err)
			}
			end := func() {}
			if row.prepared {
				var allowed int
				if err := neighbour.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::integer`).Scan(&allowed); err != nil {
					t.Fatal(err)
				}
				if allowed == 0 {
					t.Skip("Postgres has prepared transactions disabled")
				}
				name := fmt.Sprintf("key_fill_neighbour_%d", pid)
				if _, err := pgxConnOf(holder).Exec(ctx, `prepare transaction '`+name+`'`); err != nil {
					t.Fatal(err)
				}
				end = sync.OnceFunc(func() {
					execScript(t, context.Background(), neighbour, "end the prepared transaction", `rollback prepared '`+name+`'`)
				})
				t.Cleanup(end)
			}
			run := startKeyFill(t, ctx, database, classes, fillStartChild)
			if row.own {
				if !run.waits(t) {
					t.Fatal("the fill ended beside a prepared transaction of its own database")
				}
				end()
			}
			run.finish(t)
			var open bool
			if err := database.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) <= $1::text::xid8`, older).Scan(&open); err != nil || !row.own && !open {
				t.Errorf("the other database's transaction was open until the fill ended: %t (%v), want true", open, err)
			}
			if record := readKeyFill(t, database, fillStartChild); !record.done {
				t.Errorf("the fill reads %+v, want done", record)
			}
		})
	}
}

func TestASourcesFirstKeyReachesATableWhoseFillIsDone(t *testing.T) {
	t.Parallel()
	for _, progress := range []string{"", "fill_start_alias"} {
		t.Run("progress "+progress, func(t *testing.T) {
			database, classes := openFillStartStore(t, true)
			if err := database.fillKeys(testwait.Context(t), discardLog, classes, []keyFill{{table: fillStartChild, progress: progress, unsourced: classes.unsourcedRow(fillStartChild)}}); err != nil {
				t.Fatal(err)
			}
			requireFillStartKey(t, database, 1, "no key")
			contentWant(t, database, `select string_agg(unsourced::text, ' ') from key_fills where done_at is not null`, "1")
			changeRow(t, database, giveSourceItsKey)
			requireFillStartKey(t, database, 1, "ALPHA")
		})
	}
}

// TestARowWrittenBesideItsSourcesFirstKeyIsFilled: the source's writer began before the fill and passes over the row, and
// the row's writer reads the source without its key. The fill finds the row only if it waits for both.
func TestARowWrittenBesideItsSourcesFirstKeyIsFilled(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, classes := openFillStartStore(t, false)
	request, requestPID := openRequestThatSawNoMark(t, ctx, database)
	run := startKeyFill(t, ctx, database, classes, fillStartChild)
	if !run.waits(t) {
		t.Fatal("the fill ended while the source's writer was open")
	}
	child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	inserted := startRowSecurityStatement(t, ctx, child, `insert into fill_start_child (id, source_id) values (2, 1)`)
	if err, early := awaitBlockedBy(t, database, requestPID, childPID, inserted); err != nil || !early {
		t.Fatalf("the row's insert answered beside the open writer of its source: %t (%v), want true", early, err)
	}
	if err := request.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	run.step()
	if !run.waits(t) {
		t.Error("the fill went on while the row that read its source without a key was not committed")
	}
	if err := child.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	run.finish(t)
	requireFillStartKey(t, database, 1, "ALPHA")
	requireFillStartKey(t, database, 2, "ALPHA")
}

// TestEveryStepMarksItsBeginning: a trigger that asks whether a fill has begun leaves rows without keys, or passes none on,
// until the mark is there. A step with a name of its own marks its table's row and its own, and triggers ask for both.
func TestEveryStepMarksItsBeginning(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	var asked, unmarked []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct named[1]), '{}') from pg_proc, lateral regexp_matches(prosrc, $1, 'g') named
		where pronamespace = 'public'::regnamespace`, `table_name = '(\w+)' and \w+\.started_at is not null`).Scan(&asked); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"messages", "events", "session_titles", "search_records", "message_deliveries"} {
		if !slices.Contains(asked, table) {
			t.Errorf("no trigger asks whether the fill of %s has begun, so this test reads too few: %v", table, asked)
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `select array(select distinct step from unnest($1::text[]) step
		where not exists (select from key_fills where table_name = step and started_at is not null) order by step)`, slices.Concat(asked, keyFillSteps())).Scan(&unmarked); err != nil {
		t.Fatal(err)
	}
	if len(unmarked) != 0 {
		t.Errorf("after a whole fill these have no started_at: %v", unmarked)
	}
	for _, fill := range rowSecurityKeyFills() {
		if fill.progress == "" {
			continue
		}
		changeRow(t, database, `delete from key_fills`)
		if fill.waitsFor != nil {
			endStepsBeforeDirectPosts(t, database)
		}
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatal(err)
		}
		if marked := countRowSecurityRows(t, database, "key_fills", "t.started_at is not null and t.table_name in ("+QuoteLiteral(fill.table)+", "+QuoteLiteral(fill.progress)+")"); marked != 2 {
			t.Errorf("the step %s alone marks %d of its row and the row of %s", fill.progress, marked, fill.table)
		}
	}
}
