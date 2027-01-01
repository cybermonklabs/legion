//go:build testhooks

package search_test

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

const unkeyedHandoffs = 600

var unpacedKeyFill = duty.FillPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64}

func startKeyFill(t *testing.T, database *store.Store, c clock.Clock) (returned <-chan struct{}, stop func()) {
	t.Helper()
	leases := apitest.SweepLeases(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		search.RunKeyFillOnForTest(ctx, c, database, leases, 0)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the stopped background key fill to end", ended)
	})
	t.Cleanup(stop)
	return ended, stop
}

func keyFillReturned(t *testing.T, what string, fake *clocktest.Fake, returned <-chan struct{}) bool {
	t.Helper()
	return testwait.Until(t, what+" (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
		}
		armed := fake.Armed()
		if len(armed) == 0 {
			return false, false
		}
		if armed[0].Sub(fake.Now()) >= time.Minute {
			return false, true
		}
		fake.Set(armed[0])
		return false, false
	})
}

func requireKeyFillFinishes(t *testing.T, what string, database *store.Store, fake *clocktest.Fake, returned <-chan struct{}) {
	t.Helper()
	if keyFillReturned(t, what, fake, returned) {
		t.Fatalf("%s: the background fill returned, want it to look again for a step that begins again", what)
	}
	requireKeyFillsDone(t, database, what, true)
}

func setKeyFillPaused(t *testing.T, database *store.Store, paused bool) {
	t.Helper()
	apitest.SeedExec(t, database, "the key fill's pause", `update key_fill_control set paused = $1`, paused)
}

func setKeyFillPace(t *testing.T, database *store.Store, pace duty.FillPacing) {
	t.Helper()
	apitest.SeedExec(t, database, "the key fill's pace", `update key_fill_control set duty = $1, wal_bytes_per_second = $2`, pace.Duty, pace.WALBytesPerSecond)
}

var steppedKeyFill = duty.FillPacing{Duty: 1, WALBytesPerSecond: 1 << 30}

type handoffsPlace struct {
	next, filled int64
	done         bool
}

func handoffsFilled(t *testing.T, database *store.Store) (place handoffsPlace) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(next_block), 0), coalesce(max(filled), 0), coalesce(bool_or(done_at is not null), false)
		from key_fills where table_name = 'handoffs'`).Scan(&place.next, &place.filled, &place.done); err != nil {
		t.Fatal(err)
	}
	return place
}

func keyFillAfterHandoffs(t *testing.T, database *store.Store, fake *clocktest.Fake, returned <-chan struct{}, filled int64) handoffsPlace {
	t.Helper()
	place := testwait.Until(t, "the fill to wait after its next batch of handoffs, or to return", func() (handoffsPlace, bool) {
		select {
		case <-returned:
			return handoffsPlace{}, true
		default:
		}
		armed := fake.Armed()
		if len(armed) == 0 {
			return handoffsPlace{}, false
		}
		if place := handoffsFilled(t, database); place.filled > filled {
			return place, true
		}
		fake.Set(armed[0])
		return handoffsPlace{}, false
	})
	if place.filled == 0 {
		t.Fatalf("the fill returned with %+v of the handoffs filled, want it to wait after a batch of them", handoffsFilled(t, database))
	}
	return place
}

func plantUnkeyedHandoffs(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	apitest.SeedExec(t, database, "a project", `insert into projects (key, name, default_assignee) values ('KFIL', 'Fill', 'alice@d.example')`)
	apitest.SeedExec(t, database, "an issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('KFIL-1', 'KFIL', 1, 'Fill', '{"kind":"user","id":"alice"}', 'A')`)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into handoffs (issue_key, phase, version, body, author)
			select 'KFIL-1', 'plan', n, repeat('x', 1000), '{"kind":"user","id":"alice"}' from generate_series(1, $1::int) n`, unkeyedHandoffs)
		return err
	}); err != nil {
		t.Fatalf("store handoffs with no key: %v", err)
	}
}

func keyedHandoffs(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from handoffs where project_key = 'KFIL'`)
}

func requireKeyFillsDone(t *testing.T, database *store.Store, when string, want bool) {
	t.Helper()
	done, err := database.KeyFillsDone(context.Background())
	if err != nil || done != want {
		t.Fatalf("KeyFillsDone answers %t (%v) %s, want %t", done, err, when, want)
	}
}

func TestAPausedKeyFillWritesNothingUntilItIsStarted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	setKeyFillPaused(t, database, true)
	setKeyFillPace(t, database, unpacedKeyFill)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)

	if keyFillReturned(t, "the paused fill to return, or to wait before it reads the pause again", fake, returned) {
		t.Fatalf("the background fill ran to its end while it was paused and gave %d handoffs their key, want none", keyedHandoffs(t, database))
	}
	if keyed := keyedHandoffs(t, database); keyed != 0 {
		t.Fatalf("the paused fill gave %d handoffs their key, want none", keyed)
	}
	requireKeyFillsDone(t, database, "while the fill is paused", false)

	setKeyFillPaused(t, database, false)
	fake.Set(fake.Armed()[0])
	requireKeyFillFinishes(t, "after the start", database, fake, returned)
	if keyed := keyedHandoffs(t, database); keyed != unkeyedHandoffs {
		t.Errorf("the started fill gave %d handoffs their key, want %d", keyed, unkeyedHandoffs)
	}
}

// TestAFinishedKeyFillRunsStepsThatBeginAgain: the worker that finished the fill finds the steps, without a restart.
func TestAFinishedKeyFillRunsStepsThatBeginAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	setKeyFillPace(t, database, unpacedKeyFill)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	requireKeyFillFinishes(t, "on a new database", database, fake, returned)

	apitest.SeedExec(t, database, "begin steps again",
		`update key_fills set next_block = 0, stale = 0, done_at = null where table_name = any($1)`, store.KeyFillStepsToBeginAgain())
	requireKeyFillsDone(t, database, "before the worker has looked again", false)
	fake.Set(fake.Armed()[0])
	requireKeyFillFinishes(t, "after the steps began again", database, fake, returned)
}

func TestAnUpgradedDatabasesKeyFillStaysPausedAcrossARestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	apitest.SeedExec(t, database, "the schema before the key fill's control",
		`drop table key_fill_control; delete from schema_migrations where version = 20261229080302`)
	for _, start := range []string{"after the upgrade", "after a restart"} {
		if err := database.Migrate(context.Background()); err != nil {
			t.Fatalf("migrate %s: %v", start, err)
		}
		fake := clocktest.New(fillClockStart)
		returned, stop := startKeyFill(t, database, fake)
		if ended := keyFillReturned(t, "the fill "+start+" to return, or to wait before it reads the pause again", fake, returned); ended || keyedHandoffs(t, database) != 0 {
			t.Fatalf("%s the fill returned=%t and gave %d handoffs their key; want it to wait for an operator with none", start, ended, keyedHandoffs(t, database))
		}
		requireKeyFillsDone(t, database, start, false)
		stop()
	}
}

func TestANewDatabasesKeyFillNeedsNoOperator(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	requireKeyFillFinishes(t, "on a new database", database, fake, returned)
	if keyed := keyedHandoffs(t, database); keyed != unkeyedHandoffs {
		t.Errorf("the fill gave %d handoffs their key, want %d", keyed, unkeyedHandoffs)
	}
}

func TestAKeyFillPausedPartWayStopsAtItsBatchAndGoesOnFromThere(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	setKeyFillPace(t, database, steppedKeyFill)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	paused := keyFillAfterHandoffs(t, database, fake, returned, 0)
	setKeyFillPaused(t, database, true)
	ended := keyFillReturned(t, "the fill paused part way to return, or to wait before it reads the pause again", fake, returned)
	if place := handoffsFilled(t, database); ended || place != paused {
		t.Fatalf("the background fill went from %+v to %+v after its pause, and returned=%t; want it to stop where it was", paused, place, ended)
	}
	if keyed := keyedHandoffs(t, database); paused.done || paused.filled >= unkeyedHandoffs || keyed != paused.filled {
		t.Fatalf("the paused fill is at %+v with %d handoffs keyed; want part of the %d, each counted", paused, keyed, unkeyedHandoffs)
	}
	requireKeyFillsDone(t, database, "part way through the paused fill", false)

	setKeyFillPaused(t, database, false)
	fake.Set(fake.Armed()[0])
	if resumed := keyFillAfterHandoffs(t, database, fake, returned, paused.filled); resumed.next != 0 && resumed.next < paused.next {
		t.Errorf("the batch after the pause reached %+v, behind the pause at %+v", resumed, paused)
	}
	requireKeyFillFinishes(t, "after the pause", database, fake, returned)
	if place, keyed := handoffsFilled(t, database), keyedHandoffs(t, database); !place.done || place.filled != unkeyedHandoffs || keyed != unkeyedHandoffs {
		t.Errorf("the resumed fill ends at %+v with %d handoffs keyed; want each of the %d once", place, keyed, unkeyedHandoffs)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAKeyFillWhoseWatchEndsStopsAtItsBatchUntilItIsWatchedAgain(t *testing.T) {
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	setKeyFillPace(t, database, steppedKeyFill)
	watch := func(until string) {
		t.Helper()
		apitest.SeedExec(t, database, "the key fill's watch", `update key_fill_control set watched_until = `+until)
	}
	watch(`now() + interval '30 minutes'`)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	watched := keyFillAfterHandoffs(t, database, fake, returned, 0)
	watch(`now() - interval '1 second'`)
	for try := range 3 {
		if try != 0 {
			fake.Set(fake.Armed()[0])
		}
		ended := keyFillReturned(t, "the fill whose watch ended to return, or to wait before it reads the control again", fake, returned)
		if place := handoffsFilled(t, database); ended || place != watched {
			t.Fatalf("the background fill went from %+v to %+v after the end of its watch, and returned=%t; want it to stop where it was", watched, place, ended)
		}
	}
	said := 0
	for _, record := range records.Records() {
		if strings.Contains(record.Message, "its watch has ended") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("over three reads of the control the fill has said %d times that its watch has ended, want once", said)
	}
	requireKeyFillsDone(t, database, "part way through the fill", false)

	watch(`now() + interval '30 minutes'`)
	fake.Set(fake.Armed()[0])
	requireKeyFillFinishes(t, "once it is watched again", database, fake, returned)
	if keyed := keyedHandoffs(t, database); keyed != unkeyedHandoffs {
		t.Errorf("the fill gave %d handoffs their key once it was watched again, want %d", keyed, unkeyedHandoffs)
	}
	watch(`now() - interval '1 second'`)
	requireKeyFillsDone(t, database, "after the watch of the finished fill has ended", true)
}

func keyFillsFirstWait(t *testing.T, database *store.Store, fake *clocktest.Fake, returned <-chan struct{}) time.Duration {
	t.Helper()
	ended := testwait.Until(t, "the fill to return, or to wait after committing its first mark (whether it returned)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	var marks, blocks, finished int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where started_at is not null and done_at is null), coalesce(sum(next_block), 0)::bigint, count(*) filter (where done_at > started_at) from key_fills`).
		Scan(&marks, &blocks, &finished); err != nil {
		t.Fatal(err)
	}
	if ended || marks != 1 || blocks != 0 || finished != 0 {
		t.Fatalf("the background fill returned=%t with %d marks, %d blocks and %d tables finished before its first wait; want one committed mark and no block", ended, marks, blocks, finished)
	}
	return fake.Armed()[0].Sub(fake.Now())
}

func TestTheKeyFillLeavesTheRestOfTheTimeAfterEachBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "a count of the batches, in a sequence because a batch that writes another table is rolled back", `
		create sequence key_fill_saves;
		create function count_key_fill_save() returns trigger language plpgsql as $$
		begin
			perform nextval('public.key_fill_saves');
			return null;
		end $$;
		create trigger count_key_fill_save after update on key_fills for each row execute function count_key_fill_save()`)
	fake := clocktest.New(fillClockStart)
	var readings atomic.Int64
	oneSecondBatches := clocktest.WithNow(fake, func() time.Time {
		return fillClockStart.Add(time.Duration(readings.Add(1)) * time.Second)
	})
	setKeyFillPace(t, database, duty.FillPacing{Duty: 0.25, WALBytesPerSecond: math.MaxInt64})
	returned, _ := startKeyFill(t, database, oneSecondBatches)
	if wait := keyFillsFirstWait(t, database, fake, returned); wait != 3*time.Second {
		t.Fatalf("after a batch of one second the fill waits %s, want the three seconds that leave it a quarter of the time", wait)
	}
	setKeyFillPace(t, database, duty.FillPacing{Duty: 0.5, WALBytesPerSecond: math.MaxInt64})
	fake.Set(fake.Armed()[0])
	second := testwait.Until(t, "the fill to wait after its second batch", func() (time.Duration, bool) {
		armed := fake.Armed()
		if len(armed) == 0 {
			return 0, false
		}
		return armed[0].Sub(fake.Now()), true
	})
	if second != time.Second {
		t.Fatalf("once its duty is a half the fill waits %s after the next batch of one second, want the one second that leaves it half of the time", second)
	}
	requireKeyFillFinishes(t, "at half of the time", database, fake, returned)
	saves := apitest.CountRows(t, database, `select last_value from key_fill_saves`)
	if waited, want := fake.Now().Sub(fillClockStart), time.Duration(saves+2)*time.Second; saves < 2 || waited < want {
		t.Errorf("the fill waited %s over %d batches of one second, want at least %s: three seconds after the first and one after each later one", waited, saves, want)
	}
}

func TestTheKeyFillWaitsForTheWriteAheadLogItsBatchWrote(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var start string
	if err := database.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(fillClockStart)
	setKeyFillPace(t, database, duty.FillPacing{Duty: 1, WALBytesPerSecond: 1})
	returned, _ := startKeyFill(t, database, fake)
	wait := keyFillsFirstWait(t, database, fake, returned)
	written := time.Duration(apitest.CountRows(t, database, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start)) * time.Second
	if wait <= 0 || wait > written {
		t.Errorf("at one byte a second the fill waits %s after a batch, want more than none and no more than the %s of all the bytes written since it began", wait, written)
	}
	setKeyFillPace(t, database, unpacedKeyFill)
	fake.Set(fake.Armed()[0])
	requireKeyFillFinishes(t, "once its rate has no bound", database, fake, returned)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAPausedKeyFillSaysSoOnceForEachPause(t *testing.T) {
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	setKeyFillPaused(t, database, true)
	setKeyFillPace(t, database, steppedKeyFill)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	requirePauses := func(when string, want int) {
		t.Helper()
		if keyFillReturned(t, "the fill "+when+" to return, or to wait before it reads the pause again", fake, returned) {
			t.Fatalf("the fill %s returned, want it to wait", when)
		}
		said := 0
		for _, record := range records.Records() {
			if strings.HasPrefix(record.Message, "dispatch: the key fill is paused") {
				said++
			}
			if record.Level >= slog.LevelError {
				t.Errorf("the fill %s logs the error %q", when, record.Message)
			}
		}
		if said != want {
			t.Errorf("the fill %s has said %d times that it is paused, want %d", when, said, want)
		}
	}
	for range 3 {
		requirePauses("paused from its start", 1)
		fake.Set(fake.Armed()[0])
	}
	requirePauses("paused from its start", 1)
	setKeyFillPaused(t, database, false)
	fake.Set(fake.Armed()[0])
	keyFillAfterHandoffs(t, database, fake, returned, 0)
	setKeyFillPaused(t, database, true)
	requirePauses("paused again part way", 2)
}

func TestTheKeyFillStopsWithoutItsControl(t *testing.T) {
	t.Parallel()
	for _, gone := range []string{`delete from key_fill_control`, `drop table key_fill_control`} {
		t.Run(gone, func(t *testing.T) {
			database := storetest.Open(t)
			plantUnkeyedHandoffs(t, database)
			apitest.SeedExec(t, database, "no control", gone)
			fake := clocktest.New(fillClockStart)
			returned, _ := startKeyFill(t, database, fake)
			if ended := keyFillReturned(t, "the fill to return, or to wait before another try", fake, returned); !ended || keyedHandoffs(t, database) != 0 {
				t.Errorf("without its control the fill returned=%t and gave %d handoffs their key; want it to stop with none", ended, keyedHandoffs(t, database))
			}
		})
	}
}

func TestADirectKeyFillRunsWhilePausedAndIsNotDone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantUnkeyedHandoffs(t, database)
	setKeyFillPaused(t, database, true)
	if err := database.FillKeys(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the keys directly: %v", err)
	}
	if keyed := keyedHandoffs(t, database); keyed != unkeyedHandoffs {
		t.Fatalf("the direct fill gave %d handoffs their key while the background fill is paused, want %d", keyed, unkeyedHandoffs)
	}
	requireKeyFillsDone(t, database, "while the background fill is paused", false)
	setKeyFillPaused(t, database, false)
	requireKeyFillsDone(t, database, "once the pause is lifted", true)
}

// TestAServersStartNamesEveryStepOfAPausedKeyFill: whoever watches the fill reads from key_fills which steps there are.
// The rows are compared with the ones that a whole fill leaves.
func TestAServersStartNamesEveryStepOfAPausedKeyFill(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	setKeyFillPaused(t, database, true)
	apitest.SeedExec(t, database, "no step", `delete from key_fills where table_name <> 'comments'`)
	apitest.SeedExec(t, database, "a step that has ended", `insert into key_fills (table_name, started_at, done_at, filled) values ('comments', now(), now(), 7)
		on conflict (table_name) do update set started_at = now(), done_at = now(), filled = 7`)
	fake := clocktest.New(fillClockStart)
	returned, _ := startKeyFill(t, database, fake)
	if keyFillReturned(t, "the paused fill to wait", fake, returned) {
		t.Fatal("the paused fill returned, want it to wait")
	}
	read := func() (steps string, begun, filled int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select string_agg(table_name, ' ' order by table_name), count(started_at), coalesce(sum(filled), 0) from key_fills`).Scan(&steps, &begun, &filled); err != nil {
			t.Fatal(err)
		}
		return steps, begun, filled
	}
	named, begun, filled := read()
	if begun != 1 || filled != 7 {
		t.Errorf("beside a paused fill %d steps have begun with %d rows filled, want the one that had ended, as it was: 1, 7", begun, filled)
	}
	if err := database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if steps, _, _ := read(); steps != named {
		t.Errorf("the start names the steps %s, and a whole fill leaves %s", named, steps)
	}
}
