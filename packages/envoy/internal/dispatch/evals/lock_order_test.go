package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The registry's writes and the refresher's record their changes in the change log's outbox
// (delivery_changes_pending, migration 20261117100001) and take no change log lock: each write's
// drain moves a batch of them into the log in a short transaction of its own after it commits
// (delivery.DrainPendingBatch). A writer that took the change log's lock (6900) in a trigger in
// the middle of its transaction would wait on another in a cycle. The tests below run two writers
// at once in the orders that would deadlock so, each through the registry's or the refresher's
// call, with the first writer paused, by a trigger of the test's own database, at the step after
// which a writer holding the change log's lock would wait on the second.

// pauseKey is the advisory lock a paused insert waits for (pauseInserts).
const pauseKey = int64(6900_4815)

// pauseInserts makes every insert into table of a row when holds wait, before the row is written,
// for a lock the answered transaction holds: the test commits it to let the insert on. The
// trigger is the test database's alone.
func pauseInserts(t *testing.T, r rig, table, when string) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`create or replace function evals_test_pause() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(tg_argv[0]::bigint);
			return new;
		end $$`,
		fmt.Sprintf(`create trigger evals_test_pause_%s before insert on %s for each row when (%s)
			execute function evals_test_pause('%d')`, table, table, when, pauseKey),
	} {
		if _, err := r.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("pause the inserts into %s: %v", table, err)
		}
	}
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pause: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, pauseKey); err != nil {
		t.Fatalf("take the pause's lock: %v", err)
	}
	return holder
}

// leaveGaps deletes every zero row of the rig's project, the rows its readings writes left after
// their readings' days (writeLoggedZeros), so the days after a reading hold no row again for a race
// to write.
func leaveGaps(t *testing.T, r rig) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `delete from eval_days where project_key = $1 and n = 0`, r.project); err != nil {
		t.Fatalf("delete the zero rows the readings writes left: %v", err)
	}
}

// race runs first until it waits on the pause holder holds, then second until it waits too,
// behind the pause or behind first, or answers, then lets first on and answers both writers'
// errors. A second writer that needs no lock first holds answers at once: in the old orders it
// waited on the change log's lock, which no eval writer takes any more. Each writer runs under
// testwait.Context(t), so a wait that never ends fails by name before the test binary's deadline.
// Each of whileWaiting runs once the second writer waits or answered, before first is let on: what
// a test observes of the two writers' waits.
func race(t *testing.T, holder pgx.Tx, first, second func(ctx context.Context) error, whileWaiting ...func()) (error, error) {
	t.Helper()
	ctx := testwait.Context(t)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first(ctx) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	go func() { secondDone <- second(ctx) }()
	var secondErr error
	secondAnswered := false
	testwait.UntilPolling(t, 10*time.Millisecond, "the second writer to wait, behind the pause or the first writer, or to answer (the writers waiting, last read)", func() (int, bool) {
		select {
		case secondErr = <-secondDone:
			secondAnswered = true
			return 0, true
		default:
		}
		waiting, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= 2
	})
	for _, observe := range whileWaiting {
		observe()
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("let the first writer on: %v", err)
	}
	if !secondAnswered {
		secondErr = testwait.Receive(t, "the second writer's answer once the first is let on", secondDone)
	}
	return testwait.Receive(t, "the first writer's answer once it is let on", firstDone), secondErr
}

// requireNoDeadlock fails the test where err is not nil, saying where it is Postgres's deadlock.
func requireNoDeadlock(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == "40P01":
		t.Errorf("%s deadlocked (SQLSTATE 40P01): %v", what, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

// TestAReadingsWriteAndTheZeroFillOfItsDayNeverDeadlock: a reading of a logged eval on a day that
// holds no row of its series yet, and the refresher's fill of that eval's zero rows through the
// same day, at once. The readings write is paused at its first day row's insert. Red where its
// readings' insert, which precedes that pause, takes the change log's lock: the fill then
// inserts the day's zero row and waits for that lock, and the readings write, let on, waits for
// the fill's uncommitted row: a deadlock. The zero rows the first reading's write left are taken
// away (leaveGaps), so the days after it hold no row. Both land: the day holds the reading, and
// the days around it zero rows.
func TestAReadingsWriteAndTheZeroFillOfItsDayNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	slug := "fill-race"
	evalID := EvalID(r.project, slug)
	r.write(t, slug, alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 2, "measured_at": at(4, 9, 0)}))
	leaveGaps(t, r)
	holder := pauseInserts(t, r, "eval_days", "new.built_by = 'readings-race'")
	readingsErr, fillErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: "readings-race",
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "b", "value": 5, "measured_at": at(6, 9, 0)})}})
			return err
		},
		func(ctx context.Context) error {
			return r.registry.newRefresh("fill-race", at(7, 12, 0), walkBatch).fillLogged(ctx, r.project)
		},
		func() { requireQueuedOnTheEvalLock(t, holder, evalID, "the zero fill") })
	requireNoDeadlock(t, "the readings write", readingsErr)
	requireNoDeadlock(t, "the zero fill", fillErr)
	if t.Failed() {
		return
	}
	for _, want := range []struct {
		day time.Time
		n   int
	}{{at(4, 0, 0), 1}, {at(5, 0, 0), 0}, {at(6, 0, 0), 1}, {at(7, 0, 0), 0}} {
		if got := r.day(t, evalID, "minutes", "", want.day); got.N != want.n {
			t.Errorf("the row of %s holds n %d, want %d", want.day.Format(time.DateOnly), got.N, want.n)
		}
	}
}

// collateSeriesAsADeploymentDoes holds eval_days' series under ICU's en-US collation, which is
// what this deployment's server collates text by (prioritystore's rankKey), so the test sees two
// orders apart whatever collation the server it runs against was created with: under it `latency`
// sorts before `Queue`, and their bytes put `Queue` first.
func collateSeriesAsADeploymentDoes(t *testing.T, r rig) {
	t.Helper()
	ctx := t.Context()
	// A PostgreSQL built with ICU carries ICU collations of its own and one built without ICU
	// carries none, so this count is the server's own answer to whether the collation below can
	// be made. An error from the read itself ends the test.
	var icu bool
	if err := r.database.Pool.QueryRow(ctx, `select count(*) > 0 from pg_collation where collprovider = 'i'`).Scan(&icu); err != nil {
		t.Fatalf("ask whether this Postgres was built with ICU: %v", err)
	}
	if !icu {
		t.Skip("a PostgreSQL built with ICU must serve this test: ICU is what holds two series names in an order their bytes do not follow")
	}
	for _, statement := range []string{
		`create collation deployment_text (provider = icu, locale = 'en-US')`,
		`alter table eval_days alter column series type text collate deployment_text`,
	} {
		// The server has ICU, so a statement it refuses here is a permission or a schema problem
		// rather than an absence to pass over, and the test says so rather than skips.
		if _, err := r.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold the series under a deployment's own collation (%s): %v", statement, err)
		}
	}
	var apart bool
	if err := r.database.Pool.QueryRow(ctx, `
		select 'latency' collate deployment_text < 'Queue' collate deployment_text and 'Queue' collate "C" < 'latency' collate "C"
	`).Scan(&apart); err != nil {
		t.Fatalf("compare the two series under the collation and by bytes: %v", err)
	}
	if !apart {
		t.Fatal("this server's en-US collation does not sort `latency` before `Queue`, so the orders the test races would be one order")
	}
}

// TestAReadingsWriteAndTheZeroFillOfTwoSeriesNeverDeadlock: the race above over two series of one
// logged eval whose byte order and collation order differ, `Queue` and `latency`, held under the
// deployment's collation. Each has a row on the 4th and none after it (leaveGaps); the readings
// write carries a reading of each on the 6th, and the fill writes each series' zero rows through
// the 7th. The readings write is paused at its insert of latency's row of the 6th, having inserted
// Queue's, since it takes the rows by their bytes.
//
// It pins that the two never deadlock, by either of two guards. Every writer of an eval's day rows
// takes the eval's lock first (lockEval, lockEvals), so the fill waits for the readings write to
// commit before it reads or inserts a row; and every statement that inserts or locks those rows
// takes them in the byte order of their keys (writeDays), so two writers that did run side by side
// would take them in one order. With the lock taken the second guard is never reached, so the
// deadlock this test looks for happens only where both are gone: the fill, taking its rows in the
// collation's order, would insert latency's rows of the 5th to the 7th, then Queue's of the 5th,
// and wait for the readings write's uncommitted Queue row of the 6th, and the readings write, let
// on, would wait for the fill's latency row of the 6th. What it observes of the first guard alone
// is that the fill waited on the eval's advisory lock while the paused readings write held it
// (requireQueuedOnTheEvalLock), which fails once the fill stops taking the lock. Both land: each
// series holds its readings on the 4th and the 6th and zero rows on the 5th and the 7th.
func TestAReadingsWriteAndTheZeroFillOfTwoSeriesNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	collateSeriesAsADeploymentDoes(t, r)
	slug := "fill-order"
	evalID := EvalID(r.project, slug)
	reading := func(series, key string, value float64, day int) json.RawMessage {
		return row(t, map[string]any{"series": series, "row_kind": "run", "row_key": key, "value": value, "measured_at": at(day, 9, 0)})
	}
	r.write(t, slug, alice, reading("Queue", "a", 1, 4), reading("latency", "a", 2, 4))
	leaveGaps(t, r)
	holder := pauseInserts(t, r, "eval_days", "new.built_by = 'readings-race' and new.series = 'latency'")
	readingsErr, fillErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: "readings-race",
				Rows: []json.RawMessage{reading("Queue", "b", 3, 6), reading("latency", "b", 4, 6)}})
			return err
		},
		func(ctx context.Context) error {
			return r.registry.newRefresh("fill-race", at(7, 12, 0), walkBatch).fillLogged(ctx, r.project)
		},
		func() { requireQueuedOnTheEvalLock(t, holder, evalID, "the zero fill") })
	requireNoDeadlock(t, "the readings write", readingsErr)
	requireNoDeadlock(t, "the zero fill", fillErr)
	if t.Failed() {
		return
	}
	for _, series := range []string{"Queue", "latency"} {
		for _, want := range []struct {
			day time.Time
			n   int
		}{{at(4, 0, 0), 1}, {at(5, 0, 0), 0}, {at(6, 0, 0), 1}, {at(7, 0, 0), 0}} {
			if got := r.day(t, evalID, series, "", want.day); got.N != want.n {
				t.Errorf("the row of %s on %s holds n %d, want %d", series, want.day.Format(time.DateOnly), got.N, want.n)
			}
		}
	}
}

// requireQueuedOnTheEvalLock fails the test unless a backend waits, not granted, on the advisory
// lock of evalID (the key lockEvals takes, hashtext('eval:' || id) as a bigint, which pg_locks
// shows as its high half in classid, its low half in objid and objsubid 1) behind a backend that
// holds it and itself waits behind holder: a race's second writer, what names, queued on the eval's
// lock behind the paused first. It reads pg_locks through holder's own connection, as
// storetest.WaitForLockWaiters does.
func requireQueuedOnTheEvalLock(t *testing.T, holder pgx.Tx, evalID, what string) {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), `
		select exists (
			select 1
			from pg_locks waiter
			join pg_locks held on held.locktype = waiter.locktype and held.database = waiter.database
			  and held.classid = waiter.classid and held.objid = waiter.objid and held.objsubid = waiter.objsubid
			where waiter.locktype = 'advisory' and not waiter.granted and held.granted
			  and waiter.database = (select oid from pg_database where datname = current_database())
			  and waiter.classid = ((hashtext('eval:' || $1)::bigint >> 32) & 4294967295)::oid
			  and waiter.objid = (hashtext('eval:' || $1)::bigint & 4294967295)::oid
			  and waiter.objsubid = 1
			  and held.pid = any(pg_blocking_pids(waiter.pid))
			  and pg_backend_pid() = any(pg_blocking_pids(held.pid)))
	`, evalID).Scan(&queued); err != nil {
		t.Fatalf("read the waits on the lock of %s: %v", evalID, err)
	}
	if !queued {
		t.Errorf("%s did not wait on the advisory lock of %s while the paused writer held it", what, evalID)
	}
}

// A register write that lists or unlists a logged eval's series writes the new listing into every
// day row the series holds (relistDays), and every other writer of those rows takes the eval's
// lock before it reads the listing it writes into them, so none writes the listing the register
// write replaced once that write has committed. The two tests below pause such a writer after its
// read of the listing while a register write unlists the series. A paused writer that held no lock
// of the eval would let the register write unlist the stored rows and commit beside it, and, let
// on, would write the replaced listing into the rows it wrote, which a window would then fold.

// listDepth is a register write that lists or unlists the depth series of slug.
func listDepth(r rig, slug string, listed bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild,
			Series: []SeriesChange{{Series: "depth", Listed: Set(listed)}}})
		return err
	}
}

// requireDepthRows fails the test unless the depth series of slug holds want day rows, every one
// of them unlisted.
func requireDepthRows(t *testing.T, r rig, slug string, want int) {
	t.Helper()
	evalID := EvalID(r.project, slug)
	rows := r.count(t, `select count(*) from eval_days where eval_id = $1 and series = 'depth'`, evalID)
	listed := r.count(t, `select count(*) from eval_days where eval_id = $1 and series = 'depth' and listed`, evalID)
	if rows != want || listed != 0 {
		t.Errorf("depth holds %d day rows, %d of them listed, after the register write unlisted it; want %d, none listed", rows, listed, want)
	}
}

// TestARegisterWriteThatUnlistsASeriesBesideAReadingsWriteUnlistsEveryRow: a readings write of a
// listed series, one reading on a day that holds rows of it and one on a day that holds none (the
// zero rows the first write left taken away, leaveGaps), each counted in the project's row and its
// repository's, is paused at its readings' insert, after it read the series, while a register write
// unlists the series. The register write now waits for the readings write and then unlists every
// row, the ones the readings write made among them: its rows of the 6th and its zero rows of every
// day after it through today.
func TestARegisterWriteThatUnlistsASeriesBesideAReadingsWriteUnlistsEveryRow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	slug := "queue-depth"
	depth := func(key string, day int) json.RawMessage {
		return row(t, map[string]any{"series": "depth", "row_kind": "queue", "row_key": key, "value": float64(day), "measured_at": at(day, 9, 0),
			"attributes": map[string]any{"repo": "acme/web"}})
	}
	r.write(t, slug, alice, depth("a", 4), depth("b", 5))
	leaveGaps(t, r)
	holder := pauseInserts(t, r, "eval_readings", "new.row_key = 'paused'")
	readingsErr, registerErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{depth("paused", 4), depth("c", 6)}})
			return err
		},
		listDepth(r, slug, false))
	requireNoDeadlock(t, "the readings write", readingsErr)
	requireNoDeadlock(t, "the register write", registerErr)
	if t.Failed() {
		return
	}
	var clock time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&clock); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	requireDepthRows(t, r, slug, 6+int(measures.Midnight(clock).Sub(at(6, 0, 0)).Hours()/24))
	if day := r.day(t, EvalID(r.project, slug), "depth", "", at(4, 0, 0)); day.N != 2 {
		t.Errorf("the 4th holds n %d, want both its readings", day.N)
	}
}

// TestARegisterWriteThatUnlistsASeriesBesideTheZeroFillUnlistsEveryRow: the refresher's fill of a
// listed series' zero rows through the 7th, the zero rows the first write left taken away
// (leaveGaps), is paused at its first zero row's insert, after it read the listing of the series'
// newest row, while a register write unlists the series. The fill takes the eval's lock ahead of
// that read, so the register write waits for it and then unlists the zero rows with the rest.
func TestARegisterWriteThatUnlistsASeriesBesideTheZeroFillUnlistsEveryRow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	slug := "queue-depth"
	r.write(t, slug, alice, row(t, map[string]any{"series": "depth", "row_kind": "queue", "row_key": "a", "value": 4, "measured_at": at(4, 9, 0)}))
	leaveGaps(t, r)
	holder := pauseInserts(t, r, "eval_days", "new.built_by = 'fill-race'")
	fillErr, registerErr := race(t, holder,
		func(ctx context.Context) error {
			return r.registry.newRefresh("fill-race", at(7, 12, 0), walkBatch).fillLogged(ctx, r.project)
		},
		listDepth(r, slug, false))
	requireNoDeadlock(t, "the zero fill", fillErr)
	requireNoDeadlock(t, "the register write", registerErr)
	if t.Failed() {
		return
	}
	requireDepthRows(t, r, slug, 4)
}

// TestTheFillOfANewDayWaitsForAFirstReadingItCannotSeeYet: a first reading of a slug, the write that
// registers its eval, paused at its first day row's insert, which it reaches holding the lock of
// the project's evals-md (lockDocument), while the refresher fills the logged evals' zero rows
// through the next day, as the first pass after a midnight does while a write that read the day
// before as its today is running. The fill waits for the write (awaitRegistrations), and then
// fills the new eval's row of the next day, which the write, whose today is the day before, left
// to it. Without the wait the fill would read the project's logged evals before the write
// committed, find no such eval, and leave the new eval no row of the new day until the next
// midnight's fill.
// It runs where the project has no evals-md yet, which the registration creates under the
// project's documents' lock, and where an earlier registration made it.
func TestTheFillOfANewDayWaitsForAFirstReadingItCannotSeeYet(t *testing.T) {
	t.Parallel()
	for _, documented := range []bool{false, true} {
		t.Run(fmt.Sprintf("evals-md stored %t", documented), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if documented {
				r.write(t, "earlier", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1, "measured_at": at(4, 9, 0)}))
			}
			var clock time.Time
			if err := r.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&clock); err != nil {
				t.Fatalf("read the database's clock: %v", err)
			}
			read, next := measures.Midnight(clock).AddDate(0, 0, -2), measures.Midnight(clock).AddDate(0, 0, 1)
			const slug = "new-day"
			holder := pauseInserts(t, r, "eval_days", "new.built_by = 'registering'")
			writeErr, fillErr := race(t, holder,
				func(ctx context.Context) error {
					_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: "registering",
						Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "b", "value": 2, "measured_at": read.Add(9 * time.Hour)})}})
					return err
				},
				func(ctx context.Context) error {
					return r.registry.newRefresh("next-day", next.Add(time.Minute), walkBatch).fillLogged(ctx, r.project)
				})
			requireNoDeadlock(t, "the first reading", writeErr)
			requireNoDeadlock(t, "the fill of the next day", fillErr)
			if t.Failed() {
				return
			}
			if rows := r.count(t, `select count(*) from eval_days where eval_id = $1 and series = 'minutes' and repo = '' and day between $2 and $3`,
				EvalID(r.project, slug), read, next); rows != 4 {
				t.Errorf("the new eval holds %d rows from its reading's day %s through the fill's today %s, want one of each of the 4 days",
					rows, read.Format(time.DateOnly), next.Format(time.DateOnly))
			}
		})
	}
}

// TestAFirstReadingAndARegisterWriteWithDocTextNeverDeadlock: a register write that replaces an
// eval's method and a first reading under another slug of the same project, at once. The register
// write is paused at its version's insert, after it locked the project's evals-md to write the
// method; in the old order the first reading had then taken the change log's lock with its own
// version 1 and waited for evals-md to write its section, and the register write, let on, waited
// for the change log's lock: a deadlock. Both now land, each section in evals-md.
func TestAFirstReadingAndARegisterWriteWithDocTextNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.registry.Register(t.Context(), Registration{Project: r.project, Slug: "review-time", Caller: alice, Name: Set("Review time")}); err != nil {
		t.Fatalf("register review-time: %v", err)
	}
	holder := pauseInserts(t, r, "eval_versions", "new.written_via = 'register'")
	registerErr, readingErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: "review-time", Caller: alice, DocText: Set("Alice's method: time each review.")})
			return err
		},
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			return err
		})
	requireNoDeadlock(t, "the register write", registerErr)
	requireNoDeadlock(t, "the first reading", readingErr)
	if t.Failed() {
		return
	}
	text, _ := r.document(t)
	if headings(text, "review-time") != 1 || headings(text, "deploy-wait") != 1 || !strings.Contains(text, "Alice's method: time each review.") {
		t.Errorf("evals-md does not hold one section of each eval with alice's method:\n%s", text)
	}
}

// TestAFirstReadingAndTheSeedNeverDeadlock: the seed of a project whose evals-md lost one
// catalogue method block, and a first reading under a slug of the same project, at once. The seed
// is paused at its versions' insert, after it locked evals-md to add the missing section; in the
// old order the first reading had then taken the change log's lock with its version 1 and waited
// for evals-md, and the seed, let on, waited for the change log's lock: a deadlock. Both now land:
// deploy-frequency's newest version names the block the seed added, and deploy-wait has its
// section.
func TestAFirstReadingAndTheSeedNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.registry.Ensure(t.Context(), r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	definition, _ := r.currentOf(t, SlugDeployFrequency)
	r.deleteBlock(t, r.documentID(t, r.project), definition.DocBlock)
	holder := pauseInserts(t, r, "eval_versions", "new.written_via = 'seed'")
	seedErr, readingErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.Ensure(ctx, r.project)
			return err
		},
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			return err
		})
	requireNoDeadlock(t, "the seed", seedErr)
	requireNoDeadlock(t, "the first reading", readingErr)
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	restored, _ := r.currentOf(t, SlugDeployFrequency)
	if !hasBlock(blocks, restored.DocBlock) || restored.DocBlock == definition.DocBlock || headings(text, "deploy-wait") != 1 {
		t.Errorf("deploy-frequency's doc_block %s is no block of evals-md, or is the deleted one, or deploy-wait has no one section:\n%s", restored.DocBlock, text)
	}
}

// TestTheSeedAndAMethodWriteTakeEvalLocksBeforeTheDocumentsLock: every registry write that touches
// the project's evals-md takes its eval locks (lockEval, lockEvals) before the document's owner
// lock (lockDocument), and holds no transaction id while it waits on either. While the test holds
// evals-md's owner lock:
//   - the seed of the project (Ensure) takes the catalogue evals' locks first and then waits on
//     the owner lock holding them and no transaction id;
//   - a first reading of a new slug takes that slug's eval lock and waits on the owner lock beside
//     the seed;
//   - a register write replacing deploy-frequency's method (doc_text) takes deploy-frequency's
//     eval lock first and waits on it behind the seed, never on the owner lock.
//
// Reversing the eval-lock and document-lock order in either the seed or the register write makes
// the seed wait holding no eval lock or makes the method write wait on the owner lock rather than
// on deploy-frequency's eval lock. Let go, every write lands.
func TestTheSeedAndAMethodWriteTakeEvalLocksBeforeTheDocumentsLock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	if _, err := r.registry.Ensure(ctx, r.project); err != nil {
		t.Fatalf("seed %s: %v", r.project, err)
	}
	documentID := r.documentID(t, r.project)
	deployID := EvalID(r.project, SlugDeployFrequency)

	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, store.ArtifactOwner(documentID)); err != nil {
		t.Fatalf("hold evals-md's owner lock: %v", err)
	}

	seedDone, methodDone, readingDone := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := r.registry.Ensure(ctx, r.project)
		seedDone <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	go func() {
		_, err := r.registry.Register(ctx, Registration{Project: r.project, Slug: SlugDeployFrequency, Caller: alice, DocText: Set("Alice's method: count the deploys.")})
		methodDone <- err
	}()
	go func() {
		_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "deploy-wait", Caller: alice, BuiltBy: testBuild,
			Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
		readingDone <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 3)
	// The seed and the first reading wait on the owner lock holding their eval locks and no
	// transaction id; the method write waits on deploy-frequency's eval lock behind the seed.
	requireQueuedWithNoTransactionID(t, holder, documentID, 2)
	requireQueuedOnTheEvalLock(t, holder, deployID, "the method write")

	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release evals-md's owner lock: %v", err)
	}
	requireNoDeadlock(t, "the seed", testwait.Receive(t, "the seed's answer once evals-md's lock is let go", seedDone))
	requireNoDeadlock(t, "the method write", testwait.Receive(t, "the method write's answer once evals-md's lock is let go", methodDone))
	requireNoDeadlock(t, "the first reading", testwait.Receive(t, "the first reading's answer once evals-md's lock is let go", readingDone))
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	definition, _ := r.currentOf(t, SlugDeployFrequency)
	if !hasBlock(blocks, definition.DocBlock) || !strings.Contains(text, "Alice's method: count the deploys.") || headings(text, "deploy-wait") != 1 {
		t.Errorf("evals-md does not hold alice's method and deploy-wait's section:\n%s", text)
	}
}

// TestFirstRegistrationsBesideAnEditOfEvalsMdNeitherDeadlockNorLoseASection: five first
// registrations of one project, three by a reading and two by a register write, and a person's
// edit of the project's evals-md, at once. A registration takes its eval's lock, then the
// document's owner lock (lockDocument, store.LockOwner), does the section's document work and
// stores its rows, and its commit sends the document's queued writes; the edit takes the owner
// lock first, as the edit route does (requireOpenOwnerStatus), then the document's other locks in
// the docs package's order (the writer slot, the advisory lock). The first registration is paused
// in its commit, at the insert of the document's version, holding all of them; the edit then
// waits on the owner lock; and the four other registrations each wait on it too, holding their
// eval's lock and no transaction id, so none of them holds back the event horizon while it waits
// (requireQueuedWithNoTransactionID). Each writer runs on a context marked as a route marks its
// request (store.WithTransactionTracking), so a second connection of the pool asked for inside
// its transaction is refused, as the server refuses it. Let on, every write lands: evals-md holds
// the edit's paragraph and one section of each eval, which its doc_block names.
func TestFirstRegistrationsBesideAnEditOfEvalsMdNeitherDeadlockNorLoseASection(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, "deploy-wait", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1, "measured_at": at(4, 9, 0)}))
	documentID := r.documentID(t, r.project)
	firstRegistrations{r: r, documentID: documentID}.run(t, "review-time", "build-minutes", "merge-wait", "flaky-reruns")
}

// TestAFirstRegistrationBesideAnEarlierBuildNeitherDeadlocksNorLosesASection is the race above in
// the owner lock's rollout mode: a process of a build before the owner lock is in the fleet (a
// server_processes row at owner lock protocol 0, registerEarlierBuildProcess), which serialises
// the document's writers on its row alone, so every owner lock of this build takes the document's
// row too, right after the advisory lock (store.LockOwner). The paused registration holds the
// document's row from its read phase, which an earlier build's writer of the document waits on;
// the edit and two other first registrations, a register write and a reading, wait on the
// advisory lock before they take the row, still holding no transaction id. Let on, every write
// lands, none deadlocked, and evals-md holds the edit's paragraph and one section of each eval.
func TestAFirstRegistrationBesideAnEarlierBuildNeitherDeadlocksNorLosesASection(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, "deploy-wait", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1, "measured_at": at(4, 9, 0)}))
	documentID := r.documentID(t, r.project)
	registerEarlierBuildProcess(t, r)
	firstRegistrations{r: r, documentID: documentID, earlierBuild: true}.run(t, "review-time", "build-minutes")
}

// registerEarlierBuildProcess writes a server_processes row as a process of a build before the
// owner lock protocol leaves it, as the api package's rollout tests do: no owner_lock_protocol, so
// the column's default 0, which keeps that build in the fleet for store.OwnerLockLegacyWindow.
func registerEarlierBuildProcess(t *testing.T, r rig) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, commit, signing_keys)
		values (gen_random_uuid(), 'earlier0build', '{fingerprint}')`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}

// firstRegistrations is the race of first registrations beside an edit of the project's
// evals-md, documentID, which already holds deploy-wait's section: cache-hits' reading, paused at
// the insert of the document's version, the edit, and a first registration of each slug run is
// given, queued behind the two, alternately a register write and a reading. earlierBuild says a
// process of an earlier build is in the fleet, so the paused registration holds the document's row.
type firstRegistrations struct {
	r            rig
	documentID   string
	earlierBuild bool
}

func (f firstRegistrations) run(t *testing.T, queuedSlugs ...string) {
	t.Helper()
	r := f.r
	reading := func(slug string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			written, err := r.registry.WriteReadings(store.WithTransactionTracking(ctx), Batch{Project: r.project, Slug: slug, Caller: alice, BuiltBy: testBuild,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 3, "measured_at": at(5, 9, 0)})}})
			if err == nil && !written.Registered {
				err = fmt.Errorf("the first reading under %s registered no eval", slug)
			}
			return err
		}
	}
	register := func(slug string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			_, err := r.registry.Register(store.WithTransactionTracking(ctx), Registration{Project: r.project, Slug: slug, Caller: alice, Name: Set("Registered " + slug)})
			return err
		}
	}
	documentID := f.documentID
	const note = "Alice's note: every eval of this project is measured on the main branch."
	edit := func(ctx context.Context) error {
		ctx = store.WithTransactionTracking(ctx)
		tx, err := r.database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		// The document's owner lock, then a read of its row in the next statement, as the edit
		// route takes them (requireOpenOwnerStatus, store.LockOwnerAndRead).
		if err := store.LockOwnerAndRead(ctx, tx, store.ArtifactOwner(documentID), `
			select true from artifacts where id = $1 and issue_key is null
		`, []any{documentID}, new(bool)); err != nil {
			return fmt.Errorf("lock the document's owner: %w", err)
		}
		joined, ledger := r.documents.Join(ctx, tx)
		defer ledger.Discard()
		applied, err := r.documents.ApplyOps(joined, documentID, []model.EditOp{{Op: "insert", After: "end", Markdown: note}}, alice, nil)
		if err != nil {
			return err
		}
		if !applied.Changed {
			return errors.New("the edit changed nothing")
		}
		if _, err := r.documents.SnapshotVersion(joined, documentID, alice); err != nil {
			return err
		}
		return ledger.Commit(ctx)
	}
	type queuedRegistration struct {
		slug  string
		write func(ctx context.Context) error
	}
	queued := make([]queuedRegistration, len(queuedSlugs))
	for index, slug := range queuedSlugs {
		queued[index] = queuedRegistration{slug, register(slug)}
		if index%2 == 1 {
			queued[index].write = reading(slug)
		}
	}
	answers := make(chan error, len(queued))
	holder := pauseInserts(t, r, "artifact_versions", "true")
	firstErr, editErr := race(t, holder, reading("cache-hits"), edit, func() {
		ctx := testwait.Context(t)
		for _, registration := range queued {
			go func() { answers <- registration.write(ctx) }()
		}
		// The paused registration, the edit and every queued registration.
		storetest.WaitForLockWaiters(t, holder, 2+len(queued))
		requireQueuedWithNoTransactionID(t, holder, documentID, len(queued))
		if held := documentRowHeld(t, holder, documentID); held != f.earlierBuild {
			t.Errorf("the paused registration holds evals-md's row: %t; want %t, which an earlier build in the fleet makes every owner lock take (store.LockOwner)", held, f.earlierBuild)
		}
	})
	requireNoDeadlock(t, "the paused registration", firstErr)
	requireNoDeadlock(t, "the edit", editErr)
	for range queued {
		requireNoDeadlock(t, "a queued registration", testwait.Receive(t, "a queued registration's answer once the paused write is let on", answers))
	}
	if t.Failed() {
		return
	}
	text, blocks := r.document(t)
	if !strings.Contains(text, note) {
		t.Errorf("evals-md lost the edit's paragraph:\n%s", text)
	}
	for _, slug := range append([]string{"deploy-wait", "cache-hits"}, queuedSlugs...) {
		definition, _ := r.currentOf(t, slug)
		if headings(text, slug) != 1 || !hasBlock(blocks, definition.DocBlock) {
			t.Errorf("evals-md holds %d sections of %s, and its doc_block %q names a block of it: %t; want one, naming one",
				headings(text, slug), slug, definition.DocBlock, hasBlock(blocks, definition.DocBlock))
		}
	}
}

// requireQueuedWithNoTransactionID fails the test unless want backends that each hold an eval's
// lock (lockEval, a single-key advisory lock, which pg_locks shows with objsubid 1) wait, not
// granted, on the owner lock of the document documentID (store.LockOwner: the two-key advisory
// lock store.OwnerLockNamespace and the hashtext of the owner's lock key, which pg_locks shows as
// classid, objid and objsubid 2), and no backend waiting on it holds a transaction id: a backend
// that has one holds the lock on it, which pg_locks shows as a granted transactionid lock. The
// edit waits on the same lock holding no eval lock, and is not counted. It reads pg_locks through
// holder's own connection, as storetest.WaitForLockWaiters does, and only the test database's.
func requireQueuedWithNoTransactionID(t *testing.T, holder pgx.Tx, documentID string, want int) {
	t.Helper()
	var queued, withID int
	if err := holder.QueryRow(context.Background(), `
		select
			count(*) filter (where exists (
				select 1 from pg_locks own
				where own.pid = waiter.pid and own.locktype = 'advisory' and own.granted and own.objsubid = 1)),
			count(*) filter (where exists (
				select 1 from pg_locks own where own.pid = waiter.pid and own.locktype = 'transactionid' and own.granted))
		from pg_locks waiter
		where waiter.locktype = 'advisory' and not waiter.granted
		  and waiter.database = (select oid from pg_database where datname = current_database())
		  and waiter.classid = ($1::bigint & 4294967295)::oid
		  and waiter.objid = (hashtext($2)::bigint & 4294967295)::oid
		  and waiter.objsubid = 2
	`, int64(store.OwnerLockNamespace), store.ArtifactOwner(documentID).LockKey()).Scan(&queued, &withID); err != nil {
		t.Fatalf("read the waits on the owner lock of evals-md %s: %v", documentID, err)
	}
	if queued != want || withID != 0 {
		t.Errorf("%d writes holding an eval's lock wait on the owner lock of evals-md, and %d waiters on it hold a transaction id; want %d and none",
			queued, withID, want)
	}
}

// documentRowHeld reports whether another transaction holds the row of the document documentID
// locked: a `for no key update skip locked` of it from holder's own connection, which answers no
// row then, and does not wait.
func documentRowHeld(t *testing.T, holder pgx.Tx, documentID string) bool {
	t.Helper()
	rows, err := holder.Query(context.Background(), `select 1 from artifacts where id = $1 for no key update skip locked`, documentID)
	if err != nil {
		t.Fatalf("probe the row of evals-md %s: %v", documentID, err)
	}
	defer rows.Close()
	found := rows.Next()
	if err := rows.Err(); err != nil {
		t.Fatalf("probe the row of evals-md %s: %v", documentID, err)
	}
	return !found
}

// collidingIDs is how many eval ids of the shape P/s<n> the test below searches for two whose
// lock keys collide: the key is a 32-bit hash, so about ten pairs collide among 300,000 ids (12 on
// the server the test was written against, found in under a second).
const collidingIDs = 300_000

// TestTwoWritersLockingEvalsWhoseKeysCollideNeverDeadlock: lockEvals over ids whose lock keys
// (hashtext('eval:' || id)) collide. The test finds two ids, a and c, that share a key, and a
// third, b, between them in byte order under another key. While the test holds the shared key,
// one writer locks a and b and queues on it, and then a second locks b and c and queues too; the
// test then lets them on. Taken in the byte order of the ids, the first took the shared key and
// then b's and the second b's and then the shared key, c's: each waited for the other, and
// Postgres ended one of them with 40P01. Taken in key order, both take the two keys in one order,
// and both land.
func TestTwoWritersLockingEvalsWhoseKeysCollideNeverDeadlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	searched := time.Now()
	var a, b, c string
	var shared, other int32
	if err := database.Pool.QueryRow(ctx, `
		with ids as materialized (
			select 'P/s' || n as id, hashtext('eval:P/s' || n) as key from generate_series(1, $1::integer) n),
		pairs as (
			select min(id collate "C") as a, max(id collate "C") as c, key
			from ids group by key having count(*) = 2)
		select pairs.a, middle.id, pairs.c, pairs.key, middle.key
		from pairs cross join lateral (
			select ids.id, ids.key from ids
			where ids.id collate "C" > pairs.a and ids.id collate "C" < pairs.c and ids.key <> pairs.key
			limit 1) middle
		order by pairs.a
		limit 1
	`, collidingIDs).Scan(&a, &b, &c, &shared, &other); err != nil {
		t.Fatalf("find two of %d eval ids whose lock keys collide, and one between them: %v", collidingIDs, err)
	}
	t.Logf("%s and %s share the key %d and %s between them holds %d, found among %d ids in %s",
		a, c, shared, b, other, collidingIDs, time.Since(searched).Round(time.Millisecond))
	if !(a < b && b < c) {
		t.Fatalf("%s, %s and %s are not in byte order", a, b, c)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := lockEval(ctx, holder, a); err != nil {
		t.Fatalf("hold the key of %s: %v", a, err)
	}
	lock := func(ids ...string) <-chan error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writer of %v: %v", ids, err)
		}
		done := make(chan error, 1)
		go func() {
			if err := lockEvals(ctx, tx, ids); err != nil {
				_ = tx.Rollback(context.Background())
				done <- err
				return
			}
			done <- tx.Commit(ctx)
		}()
		return done
	}
	first := lock(a, b)
	storetest.WaitForLockWaiters(t, holder, 1)
	second := lock(b, c)
	storetest.WaitForLockWaiters(t, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the writers on: %v", err)
	}
	requireNoDeadlock(t, "the writer of "+a+" and "+b, testwait.Receive(t, "the first colliding-key writer", first))
	requireNoDeadlock(t, "the writer of "+b+" and "+c, testwait.Receive(t, "the second colliding-key writer", second))
}

// The writers of a project's stored figures take its figures lock before their first stored row of
// it (lockProjectFigures), and so do the batches of a rebuild's staged figures and every statement
// that queues an end day of the project's figures for the rebuild that is building, so one open
// transaction at a time holds the project's stored rows and queued end days (defaults.go's lock
// order, step 5). The two tests below run, while a rebuild is building, two writers of one
// project's stored figures at once, the first paused at the step after which it holds what the
// second, in an order that breaks the lock order, would hold while it waits for the first.

// beginFiguresRebuild begins, with plain SQL, a rebuild that is building, of r's build, whose
// figures walk of project has folded every end day through through, as the walk stands once it
// is done and before the flip: from then on the triggers of the stored figures queue for it every
// end day a statement writes of the project's figures (eval_rebuild_reverify). It answers the
// rebuild as readRebuild would read it.
func (r *refresherRig) beginFiguresRebuild(t *testing.T, project string, through time.Time) *rebuildState {
	t.Helper()
	var id int64
	if err := r.database.Pool.QueryRow(t.Context(), `insert into eval_rebuilds (reason, built_by) values ($1, $2) returning id`, rebuildRelease, r.build).Scan(&id); err != nil {
		t.Fatalf("begin a rebuild: %v", err)
	}
	next := through.AddDate(0, 0, 1)
	r.exec(t, "record the rebuild's figures walk done", `insert into eval_rebuild_walks (rebuild_id, family, project_key, next_day) values ($1, $2, $3, $4)`,
		id, walkFigures, project, next)
	return &rebuildState{id: id, reason: rebuildRelease, build: r.build, walks: map[walkKey]*time.Time{{family: walkFigures, project: project}: &next}}
}

// requireQueuedOnTheFiguresLock fails the test unless a backend waits, not granted, on project's
// figures lock (lockProjectFigures: the two-key advisory lock whose keys eval_figures_lock_key
// answers, which pg_locks shows as classid, objid and objsubid 2) behind a backend that holds it
// and itself waits behind holder: a race's second writer, what names, queued on the lock behind
// the paused first. It reads pg_locks through holder's own connection, as
// requireQueuedOnTheEvalLock does.
func requireQueuedOnTheFiguresLock(t *testing.T, holder pgx.Tx, project, what string) {
	t.Helper()
	var queued bool
	if err := holder.QueryRow(context.Background(), `
		select exists (
			select 1
			from eval_figures_lock_key($1) lock_keys
			cross join pg_locks waiter
			join pg_locks held on held.locktype = waiter.locktype and held.database = waiter.database
			  and held.classid = waiter.classid and held.objid = waiter.objid and held.objsubid = waiter.objsubid
			where waiter.locktype = 'advisory' and not waiter.granted and held.granted
			  and waiter.database = (select oid from pg_database where datname = current_database())
			  and waiter.classid = (lock_keys.namespace::bigint & 4294967295)::oid
			  and waiter.objid = (lock_keys.project_hash::bigint & 4294967295)::oid
			  and waiter.objsubid = 2
			  and held.pid = any(pg_blocking_pids(waiter.pid))
			  and pg_backend_pid() = any(pg_blocking_pids(held.pid)))
	`, project).Scan(&queued); err != nil {
		t.Fatalf("read the waits on the figures lock of %s: %v", project, err)
	}
	if !queued {
		t.Errorf("%s did not wait on the figures lock of %s while the paused writer held it", what, project)
	}
}

// TestAReadingsWritePastItsInlineBoundAndTheFoldOfAFirstPaintNeverDeadlockDuringARebuild: over
// EVAL's logged review-latency (seedLoggedQuantile), settled at the database's clock, the project's
// own cut marked stale naming review-latency, its first paint owed, and its stored ranges put a
// second older so its fold rewrites them, with a rebuild building whose figures walk of EVAL is
// done: the refresher's fold of that first paint (FoldFirstPaint), and a readings write of the
// logged eval backfill whose days and series pass what a write folds in its own transaction
// (inlineFoldDaySeries), its rows in the project's own cut and acme/web's, at once. The fold is
// paused at its first stored day row, having written its ranges and queued their end days for the
// rebuild; the readings write then waits for EVAL's figures lock behind it
// (requireQueuedOnTheFiguresLock), holding no mark. Both land: the readings write folded the first
// paint of acme/web's cut, whose mark it made, and recorded it with that mark, and left the
// project's own cut, whose mark it merged with review-latency's, owing its first paint; and every
// stored row of each fold's first paint is the fold of the day rows that stand (expectPaintTruth).
// Red where the readings write marks its cuts before it folds their first paints: it holds the
// own cut's mark while it waits for the figures lock, and the fold, let on, waits for that mark to
// record its first paint, a deadlock; and where the queued end days take no lock of their own: the
// readings write then waits on the fold's queued end days, not on the figures lock.
func TestAReadingsWritePastItsInlineBoundAndTheFoldOfAFirstPaintNeverDeadlockDuringARebuild(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	today := r.settleAtTheDatabasesClock(t)
	through := r.figuresFolded(t)[r.project]
	own, web := staleCut{project: r.project}, staleCut{project: r.project, repo: "acme/web"}
	const slug, count = "backfill", 30
	latency, backfill := EvalID(r.project, "review-latency"), EvalID(r.project, slug)
	readings := func(day time.Time) []json.RawMessage {
		rows := make([]json.RawMessage, count)
		for index := range rows {
			fields := map[string]any{"series": fmt.Sprintf("s%02d", index), "row_kind": "run", "row_key": fmt.Sprintf("%s-%d", day.Format(time.DateOnly), index),
				"value": float64(index) + 0.5, "measured_at": day.Add(time.Duration(index) * time.Minute)}
			if index%2 == 0 {
				fields["attributes"] = map[string]any{"repo": web.repo}
			}
			rows[index] = row(t, fields)
		}
		return rows
	}
	r.write(t, slug, alice, readings(today.AddDate(0, 0, -1))...)
	back := today.AddDate(0, 0, -backfillDays)
	spans := daySpans{backfill: {{first: back, last: today.AddDate(0, 0, -2)}}}
	if size := daySeries(spans, r.entries(t, backfill)[0], through); size <= inlineFoldDaySeries {
		t.Fatalf("the backfill's days and series are %d, and the check needs more than the %d a write folds itself", size, inlineFoldDaySeries)
	}
	r.exec(t, "mark the project's own cut stale naming review-latency, its first paint owed", `
		insert into eval_figure_cuts_stale (project_key, repo, generation, evals) values ($1, $2, 1, array[$3::text])`, own.project, own.repo, latency)
	r.exec(t, "put review-latency's stored ranges of the cut a second older", `
		update eval_range_figures set oldest_updated_at = oldest_updated_at - interval '1 second' where project_key = $1 and repo = $2 and eval_id = $3`,
		own.project, own.repo, latency)
	r.beginFiguresRebuild(t, r.project, through)
	holder := pauseInserts(t, r.rig, "eval_day_figures", fmt.Sprintf("new.eval_id = '%s'", latency))
	foldErr, writeErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := FoldFirstPaint(ctx, r.database.Pool, r.build, own.project, own.repo)
			return err
		},
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: slug, Rows: readings(back), Caller: alice, BuiltBy: r.build})
			return err
		},
		func() { requireQueuedOnTheFiguresLock(t, holder, r.project, "the readings write") })
	requireNoDeadlock(t, "the fold of the first paint", foldErr)
	requireNoDeadlock(t, "the readings write", writeErr)
	if t.Failed() {
		return
	}
	marks := r.staleMarks(t)
	if mark := marks[web]; mark.ready == nil || !mark.ready.Equal(through) || !slices.Equal(mark.evals, []string{backfill}) {
		t.Errorf("the readings write left acme/web's cut marked %v, want it naming %s with its first paint through %s folded", mark, backfill, through.Format(time.DateOnly))
	}
	if mark := marks[own]; mark.ready != nil || !slices.Equal(mark.evals, []string{backfill, latency}) {
		t.Errorf("the readings write left the project's own cut marked %v, want it naming %s and %s with its first paint owed", mark, backfill, latency)
	}
	expectPaintTruth(t, "after the fold and the readings write", through, map[staleCut][]string{own: {latency}, web: {backfill}}, r.storedFigures(t), r.truthFigures(t))
}

// TestAReadingsWriteThatDeletesAGoneRangeAndABatchOfAFlipsStagedFiguresNeverDeadlock: over EVAL's
// logged review-latency (seedLoggedQuantile), settled, with a stored day row and a stored 7-day
// range of it under a deploy repository it holds no row of (gone), and a rebuild building whose
// figures walk of EVAL is done and which has staged a new fold of that range and the deletion of
// the stored 7-day range of its rows ending a day after it (staged gone): a readings write of
// review-latency on the day the gone rows hold, whose fold rewrites the staged-gone range and
// deletes the gone one, and the rebuild's flip followed by the batches of its staged figures
// (flipRebuild, refoldStaleCuts), at once. The readings write is paused at its first queued end
// day, once its range upserts are written and before its deletes; the flip's first transaction,
// which writes no stored figure, commits, and its first-paint batch, whose end days hold both
// ranges, then waits for EVAL's figures lock behind the readings write
// (requireQueuedOnTheFiguresLock). Both land: the batches leave the range the readings write moved
// as it stands and write no gone range again, the gone rows are gone, and the stored figures are
// the fold of the rows that stand (expectTruth). Red where a batch takes no figures lock: it
// updates the gone range and waits for the other one to delete it, which the readings write holds,
// and the readings write, let on, waits for the gone range to delete it, a deadlock.
func TestAReadingsWriteThatDeletesAGoneRangeAndABatchOfAFlipsStagedFiguresNeverDeadlock(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	const deployRepo = "gone/deploy"
	latency, through, day := EvalID(r.project, "review-latency"), r.figuresFolded(t)[r.project], refresherToday.AddDate(0, 0, -1)
	gone, stagedGone := day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)
	if paint := firstPaintOf(through); !paint.holds(gone) || !paint.holds(stagedGone) {
		t.Fatalf("the first paint of %s holds no range ending %s or %s, and the check needs its batch to hold both",
			through.Format(time.DateOnly), gone.Format(time.DateOnly), stagedGone.Format(time.DateOnly))
	}
	r.exec(t, "store a day row of a deploy repository review-latency holds no row of", `
		insert into eval_day_figures (project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, built_by)
		values ($1, '', $2, $3, $4, 0, '\x00', 0, 'earlier-build')`, r.project, day, latency, deployRepo)
	r.exec(t, "store a 7-day range of it", `
		insert into eval_range_figures (project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, built_by)
		values ($1, '', 7, $2, $3, $4, 0, '\x00', now(), 'earlier-build')`, r.project, gone, latency, deployRepo)
	rb := r.beginFiguresRebuild(t, r.project, through)
	r.exec(t, "stage a new fold of the gone range and the deletion of the other one", `
		insert into eval_rebuild_range_figures (rebuild_id, op, project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures,
			oldest_updated_at, held, was_fold_key, was_figures, was_oldest_updated_at)
		select $1, case when f.deploy_repo = '' then 'd' else 'u' end, f.project_key, f.repo, f.days, f.end_day, f.eval_id, f.deploy_repo,
			case when f.deploy_repo <> '' then f.fold_key end, case when f.deploy_repo <> '' then '\x01'::bytea end,
			case when f.deploy_repo <> '' then f.oldest_updated_at end, true, f.fold_key, f.figures, f.oldest_updated_at
		from eval_range_figures f
		where f.project_key = $2 and f.repo = '' and f.days = 7 and f.eval_id = $3
			and (f.end_day = $4 and f.deploy_repo = $5 or f.end_day = $6 and f.deploy_repo = '')`,
		rb.id, r.project, latency, gone, deployRepo, stagedGone)
	if staged := r.count(t, `select count(*) from eval_rebuild_range_figures where rebuild_id = $1`, rb.id); staged != 2 {
		t.Fatalf("the rebuild staged %d ranges, and the check needs the gone one and the other one", staged)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	pass.release = &releaseWatch{}
	holder := pauseInserts(t, r.rig, "eval_rebuild_reverify", "new.family = 'figures'")
	writeErr, flipErr := race(t, holder,
		func(ctx context.Context) error {
			_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
				Rows: []json.RawMessage{row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "beside-the-flip", "value": 40,
					"measured_at": day.Add(15 * time.Hour)})}})
			return err
		},
		func(ctx context.Context) error {
			flipped, err := pass.flipRebuild(ctx, rb)
			if err == nil && !flipped {
				err = errors.New("the flip flipped nothing")
			}
			if err != nil {
				return err
			}
			_, err = pass.refoldStaleCuts(ctx)
			return err
		},
		func() { requireQueuedOnTheFiguresLock(t, holder, r.project, "the flip's first-paint batch") })
	requireNoDeadlock(t, "the readings write", writeErr)
	requireNoDeadlock(t, "the flip and its batches", flipErr)
	if t.Failed() {
		return
	}
	stored := r.storedFigures(t)
	if _, held := stored[rangeLine(r.project, "", "", 7, stagedGone, latency)]; !held {
		t.Errorf("a batch of the flip deleted the range the readings write moved, whose deletion the rebuild had staged")
	}
	if figure, held := stored[rangeLine(r.project, "", deployRepo, 7, gone, latency)]; held {
		t.Errorf("a batch of the flip wrote the gone range the readings write deleted, figures %x", figure.figures)
	}
	if marks := r.staleMarks(t); len(marks) != 0 {
		t.Errorf("the batches of the flip left the marks %v", marks)
	}
	expectTruth(t, "after the readings write and the flip", stored, r.truthFigures(t))
}

// figuresLockWaits answers, read on r's pool, the backends that hold project's figures lock
// (lockProjectFigures: the two-key advisory lock whose keys eval_figures_lock_key answers, as
// requireQueuedOnTheFiguresLock reads it) and how many wait for it, not granted.
func figuresLockWaits(t *testing.T, r rig, project string) ([]int32, int) {
	t.Helper()
	var holders []int32
	var waiting int
	if err := r.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(figures_lock.pid) filter (where figures_lock.granted), '{}'),
			count(*) filter (where not figures_lock.granted)
		from eval_figures_lock_key($1) lock_keys
		join pg_locks figures_lock on figures_lock.locktype = 'advisory'
			and figures_lock.database = (select oid from pg_database where datname = current_database())
			and figures_lock.classid = (lock_keys.namespace::bigint & 4294967295)::oid
			and figures_lock.objid = (lock_keys.project_hash::bigint & 4294967295)::oid
			and figures_lock.objsubid = 2
	`, project).Scan(&holders, &waiting); err != nil {
		t.Fatalf("read the figures lock of %s: %v", project, err)
	}
	return holders, waiting
}

// holdFolds makes every fold of a computed eval whose source is source wait, on the goroutine that
// folds it, until the test calls the answered letOn or ends, and answers folding, closed at the
// first such fold. It swaps computedSources, which every fold of a computed eval reads
// (FoldStatistics), for the rest of the test, as withCatalogue swaps the catalogue, so its test
// runs alone, never in parallel with another.
func holdFolds(t *testing.T, source string) (folding <-chan struct{}, letOn func()) {
	t.Helper()
	saved := computedSources
	held, ok := saved[source]
	if !ok {
		t.Fatalf("computedSources holds no fold of %s", source)
	}
	begun, gate := make(chan struct{}), make(chan struct{})
	var first, open sync.Once
	fold := held.fold
	held.fold = func(parts []measures.DayPart, days Range, series []string) map[string]Statistics {
		first.Do(func() { close(begun) })
		<-gate
		return fold(parts, days, series)
	}
	computedSources = maps.Clone(saved)
	computedSources[source] = held
	letOn = func() { open.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		letOn()
		computedSources = saved
	})
	return begun, letOn
}

// TestAReadingsWriteWaitsForNoFoldOfAWriteOfSeveralProjectsFigures: over the delivery and Legion
// histories (seedHistories) and EVAL's logged review-latency (seedLoggedQuantile), settled, with a
// day row of EVAL's logged deploy-wait and one of LEGION's computed legion-work-time moved as a
// build with no figures moves them, one transaction folds both projects' stored figures of those
// days again (foldFiguresInTx), EVAL's first, as the byte order of their keys puts it, and every
// fold of legion-work-time's source waits until the test lets it on (holdFolds). While those folds
// wait, the transaction holds the figures lock of neither project, and a readings write of EVAL's
// review-latency answers, its stored figures folded in its own transaction. Let on, the
// transaction takes both locks and writes, and once it commits every stored figure is the fold of
// the rows that stand (expectTruth). Red where a write takes a project's figures lock before its
// fold, or folds a project after it took the lock of one before it: the transaction then holds
// EVAL's lock while LEGION's folds wait, and the readings write waits for it behind them. Not
// parallel: holdFolds swaps computedSources, which every test's folds read.
func TestAReadingsWriteWaitsForNoFoldOfAWriteOfSeveralProjectsFigures(t *testing.T) {
	r := newRefresherRig(t)
	_, legion := r.seedHistories(t)
	r.seedLoggedQuantile(t)
	r.write(t, "deploy-wait", alice, row(t, map[string]any{"series": "minutes", "row_kind": "run", "row_key": "a", "value": 1,
		"measured_at": refresherToday.AddDate(0, 0, -3).Add(9 * time.Hour)}))
	r.settle(t)
	if r.project >= legion.Project {
		t.Fatalf("%s sorts after %s, and the check needs the readings write's project folded first", r.project, legion.Project)
	}
	waitEval, workEval := EvalID(r.project, "deploy-wait"), EvalID(legion.Project, SlugLegionWorkTime)
	// moved moves the updated_at of project's last day rows of evalID before today, as a build
	// with no figures writes them, and answers their day.
	moved := func(project, evalID string) time.Time {
		t.Helper()
		var day time.Time
		if err := r.database.Pool.QueryRow(t.Context(), `
			select max(day) from eval_days where project_key = $1 and eval_id = $2 and repo = '' and listed and day < $3
		`, project, evalID, refresherToday).Scan(&day); err != nil {
			t.Fatalf("read the last day row of %s before today: %v", evalID, err)
		}
		r.exec(t, "move the day rows of "+evalID, `update eval_days set updated_at = now() where project_key = $1 and eval_id = $2 and repo = '' and day = $3`,
			project, evalID, day)
		return day
	}
	waitDay, workDay := moved(r.project, waitEval), moved(legion.Project, workEval)
	reading := row(t, map[string]any{"series": "minutes", "row_kind": "review", "row_key": "beside-the-held-fold", "value": 40,
		"measured_at": refresherToday.AddDate(0, 0, -2).Add(15 * time.Hour)})

	folding, letOn := holdFolds(t, SourceFoldWorkTime)
	holder, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the held fold's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	// The cleanups run in turn: ctx's end, then the folds let on and both writers' end, then the
	// held transaction's rollback, then computedSources put back.
	var running sync.WaitGroup
	t.Cleanup(func() {
		letOn()
		running.Wait()
	})
	ctx := testwait.Context(t)
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the held fold's backend: %v", err)
	}
	folded := make(chan error, 1)
	running.Go(func() {
		folded <- foldFiguresInTx(ctx, holder, r.build, map[string]map[string]daySpan{
			r.project:      {waitEval: {first: waitDay, last: waitDay}},
			legion.Project: {workEval: {first: workDay, last: workDay}},
		})
	})
	testwait.Receive(t, "the first fold of legion-work-time's stored figures", folding)
	for _, project := range []string{r.project, legion.Project} {
		if holders, _ := figuresLockWaits(t, r.rig, project); slices.Contains(holders, pid) {
			t.Errorf("the transaction whose folds of legion-work-time wait holds %s's figures lock while they wait", project)
		}
	}
	wrote := make(chan error, 1)
	running.Go(func() {
		_, err := r.registry.WriteReadings(ctx, Batch{Project: r.project, Slug: "review-latency", Caller: alice, BuiltBy: r.build,
			Rows: []json.RawMessage{reading}})
		wrote <- err
	})
	var writeErr error
	answered := testwait.Until(t, "the readings write to answer, or to wait on "+r.project+"'s figures lock (answered, last read)", func() (bool, bool) {
		select {
		case writeErr = <-wrote:
			return true, true
		default:
		}
		_, waiting := figuresLockWaits(t, r.rig, r.project)
		return false, waiting > 0
	})
	if !answered {
		t.Errorf("the readings write of %s's review-latency waits on its figures lock behind the waiting folds of %s's legion-work-time", r.project, legion.Project)
	}
	letOn()
	if err := testwait.Receive(t, "the held transaction's fold once it is let on", folded); err != nil {
		t.Errorf("the fold of %s's and %s's stored figures, let on: %v", r.project, legion.Project, err)
	} else {
		for _, project := range []string{r.project, legion.Project} {
			if holders, _ := figuresLockWaits(t, r.rig, project); !slices.Contains(holders, pid) {
				t.Errorf("the transaction, let on, did not take %s's figures lock: it wrote none of its moved figures, or wrote them without it", project)
			}
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the held transaction: %v", err)
	}
	if !answered {
		writeErr = testwait.Receive(t, "the readings write's answer once the held transaction ends", wrote)
	}
	requireNoDeadlock(t, "the readings write", writeErr)
	if t.Failed() {
		return
	}
	expectTruth(t, "after the readings write and the held transaction", r.storedFigures(t), r.truthFigures(t))
}

// secondMarkRead is a tracer (storetest.TracedStore) that calls held at the second read of a stale
// cut's mark it traces (readCutMark), once, before its statement is sent, on the goroutine that
// sends it, which waits for it: with the backend that sends it and the repository of the cut it
// reads.
type secondMarkRead struct {
	reads atomic.Int32
	held  func(pid uint32, repo string)
}

func (s *secondMarkRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from eval_figure_cuts_stale where project_key = $1 and repo = $2") && s.reads.Add(1) == 2 {
		repo, _ := data.Args[1].(string)
		s.held(conn.PgConn().PID(), repo)
	}
	return ctx
}

func (s *secondMarkRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAReadingsWritePastItsBoundHoldsNoFiguresLockWhileItFoldsItsNextCut: over a project whose
// figures are folded through the database's clock's day, a readings write past what a write folds
// in its own transaction (writeBackfill), whose rows reach the project's own cut and acme/web's,
// folds the first paint of each (foldWrittenPaints). A hook on its statements (secondMarkRead)
// holds it at its read of acme/web's mark, once the first cut's first paint is folded and before
// the second's is, and its transaction then holds no figures lock of the project. The write lands,
// each cut marked stale naming the eval with its first paint folded through the last end day. Red
// where the write writes each cut's first paint once it is folded: it took the lock for the first
// cut's, and holds it while it reads and folds the second.
func TestAReadingsWritePastItsBoundHoldsNoFiguresLockWhileItFoldsItsNextCut(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	today := r.settleAtTheDatabasesClock(t)
	var heldAt *string
	hold := &secondMarkRead{held: func(pid uint32, repo string) {
		heldAt = &repo
		if holders, _ := figuresLockWaits(t, r.rig, r.project); slices.Contains(holders, int32(pid)) {
			t.Errorf("the readings write holds %s's figures lock at its read of the mark of its second cut, %q, before it folds that cut's first paint", r.project, repo)
		}
	}}
	plain := r.registry
	r.registry = New(storetest.TracedStore(t, r.database, hold), r.documents, plain.events, plain.attributor)
	evalID := r.writeBackfill(t, today)
	r.registry = plain
	if heldAt == nil || *heldAt != "acme/web" {
		t.Fatalf("the write's second read of a cut's mark was of the cut %v, want acme/web's, after the project's own", heldAt)
	}
	through := r.figuresFolded(t)[r.project]
	marks := r.staleMarks(t)
	for _, cut := range []staleCut{{project: r.project}, {project: r.project, repo: "acme/web"}} {
		if mark, held := marks[cut]; !held || mark.ready == nil || !mark.ready.Equal(through) || !slices.Equal(mark.evals, []string{evalID}) {
			t.Errorf("the write left %s's cut %q marked %t (%v), want it marked naming %s with its first paint through %s folded",
				cut.project, cut.repo, held, mark, evalID, through.Format(time.DateOnly))
		}
	}
}
