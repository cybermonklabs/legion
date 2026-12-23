package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lockTimeoutSetting is the zero Locking's lock_timeout as Postgres takes it, production's 5000ms.
var lockTimeoutSetting = Locking{}.timeoutSetting()

// The zero Locking is production's discipline: Postgres's lock_timeout at LockTimeout, five
// seconds, which Pin and PinSession set as 5000ms, the first lock's timeout at
// FirstLockTimeout, two seconds (2000ms), a concurrent build's and its drop's at
// IndexBuildLockTimeout, five minutes (300000ms), the retries' budget at LockTimeoutRetryBudget,
// three minutes, the runner's timers on the wall clock, and the lock watch reading every 200 ms, a
// 25th of LockTimeout, and every 12 s on a build, a 25th of IndexBuildLockTimeout, a ratio a
// Locking of its own keeps (20 ms at 500 ms). A Locking's own Timeout leaves the build's bound at
// IndexBuildLockTimeout and its budget at LockTimeoutRetryBudget, its own IndexBuildTimeout leaves
// its Timeout, and its own RetryBudget is the budget it retries within. The pauses between
// attempts are the same for every Locking: 2 s after the first, doubling up to 10 s. A run's
// first cut, before any attempt has spent its budget, falls its budget after ForRun, on its
// Clock, and a Locking without ForRun has none; from a cut on the watch reads every 100 ms at
// most, and the bounds on the way from the cut to a failed attempt's return add up to 8 s.
func TestAZeroLockingIsProductionsDiscipline(t *testing.T) {
	t.Parallel()
	var zero Locking
	if got := zero.timeout(); got != LockTimeout || LockTimeout != 5*time.Second {
		t.Errorf("the zero Locking's timeout is %v and LockTimeout is %v, want both 5s", got, LockTimeout)
	}
	if got := zero.timeoutSetting(); got != "5000ms" {
		t.Errorf("the zero Locking's lock_timeout setting is %q, want 5000ms", got)
	}
	if got := zero.firstLockTimeout(); got != FirstLockTimeout || FirstLockTimeout != 2*time.Second {
		t.Errorf("the zero Locking's first-lock timeout is %v and FirstLockTimeout is %v, want both 2s", got, FirstLockTimeout)
	}
	if got := zero.firstLockTimeoutSetting(); got != "2000ms" {
		t.Errorf("the zero Locking's first-lock lock_timeout setting is %q, want 2000ms", got)
	}
	if got := zero.indexBuildTimeout(); got != IndexBuildLockTimeout || IndexBuildLockTimeout != 5*time.Minute {
		t.Errorf("the zero Locking's index build timeout is %v and IndexBuildLockTimeout is %v, want both 5m0s", got, IndexBuildLockTimeout)
	}
	if got := zero.indexBuildTimeoutSetting(); got != "300000ms" {
		t.Errorf("the zero Locking's index build lock_timeout setting is %q, want 300000ms", got)
	}
	if got := watchInterval(zero.indexBuildTimeout()); got != 12*time.Second {
		t.Errorf("the zero Locking's watch reads a build every %v, want 12s", got)
	}
	if settings := zero.pinSettings(); !slices.Contains(settings, setting{"lock_timeout", "5000ms"}) {
		t.Errorf("the zero Locking's settings %v hold no lock_timeout of 5000ms", settings)
	}
	if got := zero.clock(); got != clock.Real() {
		t.Errorf("the zero Locking's clock is %#v, want clock.Real()", got)
	}
	if got := watchInterval(zero.timeout()); got != 200*time.Millisecond {
		t.Errorf("the zero Locking's watch reads every %v, want 200ms", got)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	own := Locking{Timeout: 500 * time.Millisecond, Clock: fake}
	if got := own.timeoutSetting(); got != "500ms" {
		t.Errorf("a Locking of 500ms has the lock_timeout setting %q, want 500ms", got)
	}
	if got := own.firstLockTimeout(); got != 500*time.Millisecond || own.firstLockTimeoutSetting() != "500ms" {
		t.Errorf("a Locking of 500ms has first-lock timeout %v (%q), want 500ms", got, own.firstLockTimeoutSetting())
	}
	if got := own.indexBuildTimeoutSetting(); got != "300000ms" {
		t.Errorf("a Locking of 500ms has the index build lock_timeout setting %q, want 300000ms: its Timeout does not shorten the build's", got)
	}
	build := Locking{IndexBuildTimeout: 400 * time.Millisecond}
	if got := build.indexBuildTimeoutSetting(); got != "400ms" || build.timeoutSetting() != "5000ms" {
		t.Errorf("a Locking of IndexBuildTimeout 400ms has the index build lock_timeout setting %q and the lock_timeout setting %q, want 400ms and 5000ms", got, build.timeoutSetting())
	}
	if got := watchInterval(own.timeout()); got != 20*time.Millisecond {
		t.Errorf("a Locking of 500ms has its watch read every %v, want 20ms", got)
	}
	if got := own.clock(); got != clock.Clock(fake) {
		t.Errorf("a Locking's clock is %#v, want the Clock it was given", got)
	}
	if got := zero.retryBudget(); got != LockTimeoutRetryBudget || LockTimeoutRetryBudget != 3*time.Minute || own.retryBudget() != LockTimeoutRetryBudget {
		t.Errorf("the zero Locking's and a Locking of 500ms's retry budgets are %v and %v, and LockTimeoutRetryBudget is %v, want all 3m0s", got, own.retryBudget(), LockTimeoutRetryBudget)
	}
	if got := (Locking{RetryBudget: 30 * time.Second}).retryBudget(); got != 30*time.Second {
		t.Errorf("a Locking of RetryBudget 30s has the retry budget %v, want 30s", got)
	}
	if LockTimeoutRetryPause != 2*time.Second || LockTimeoutRetryPauseMax != 10*time.Second {
		t.Errorf("LockTimeoutRetryPause is %v and LockTimeoutRetryPauseMax %v, want 2s and 10s", LockTimeoutRetryPause, LockTimeoutRetryPauseMax)
	}
	if _, ok := zero.budgetCut(); ok {
		t.Error("the zero Locking has a cut, want none without ForRun")
	}
	if cut, ok := own.ForRun().budgetCut(); !ok || !cut.Equal(fake.Now().Add(3*time.Minute)) {
		t.Errorf("a run of a Locking of 500ms has the cut %v (%t), want %v, 3m0s after ForRun on its Clock", cut, ok, fake.Now().Add(3*time.Minute))
	}
	if deadlineInterval != 100*time.Millisecond || deadlineCleanup != 8*time.Second {
		t.Errorf("deadlineInterval is %v and deadlineCleanup %v, want 100ms and 8s", deadlineInterval, deadlineCleanup)
	}
}

// A Locking of any Timeout and any IndexBuildTimeout bounds every lock wait of a migration it
// applies, or refuses to apply it. Postgres takes lock_timeout in whole milliseconds and reads 0
// as no bound at all, so a bound under a millisecond, written as 0ms, would leave the migration
// queued behind a holder for as long as the holder lives, which is what LockTimeout and
// IndexBuildLockTimeout are for; and a bound under 25 ns makes the lock watch's interval, a 25th
// of it, zero, which clock.NewTicker refuses with a panic on the watch's goroutine, ending the
// process. Each such bound is tried as the Timeout, beside an IndexBuildTimeout of 1 ms, and as
// the IndexBuildTimeout, beside a Timeout of 1 ms, so a refusal of either alone shows. For each
// Locking, Pin either refuses it or pins a lock_timeout that is a bound, and Exec of a migration
// that waits on a table another session holds either returns Pin's refusal or gives up with a
// *LockTimeoutError. The Locking's fake clock is never moved, so the lock watch never reads and
// never dials.
//
// Beside those rows are one of 1.5 ms, which lock_timeout would take as 1ms while the errors said
// 1.5ms, and one of 1 ms, which Pin takes. pg_settings shows the lock_timeout that Pin and
// PinSession pin as a whole number of milliseconds. Under a Locking that Pin refuses, PinSession,
// ExecNonTransactional returns the same refusal, not a *LockTimeoutError: PinSession leaves the
// session's lock_timeout as it was and ExecNonTransactional builds no index. Under a Locking that
// Pin takes, PinSession pins the same positive number of milliseconds, and that bound is the one
// the errors name: Exec's *LockTimeoutError holds it as its Timeout, and ExecNonTransactional
// either builds the index or gives up with a
// *LockTimeoutError whose Timeout is the Locking's IndexBuildTimeout, the bound it runs the build
// under.
//
// One more row is a whole number of milliseconds above the largest lock_timeout Postgres takes,
// 2147483647 ms (INT_MAX): a bound of 2147483648 ms is one Postgres cannot take either, so the
// seam refuses it as it refuses the others, before PinSession resets anything of the session: the
// row moves the session's search_path off the value RESET gives it, and a refused PinSession
// leaves it there.
func TestALockingOfAnyTimeoutBoundsTheMigrationsLockWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	holder, err := connect(t, ctx, url).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table held in access share mode"); err != nil {
		t.Fatal(err)
	}
	// lockTimeoutMillis reads the lock_timeout in force as pg_settings shows it, in milliseconds.
	const lockTimeoutMillis = "select setting::int from pg_settings where name = 'lock_timeout'"
	isLockTimeout := func(err error) bool {
		var timedOut *LockTimeoutError
		return errors.As(err, &timedOut)
	}
	type row struct {
		name    string
		locking Locking
	}
	var rows []row
	for _, timeout := range []time.Duration{500 * time.Microsecond, 10 * time.Nanosecond, -time.Nanosecond, 1500 * time.Microsecond, time.Millisecond, 2147483648 * time.Millisecond} {
		rows = append(rows,
			row{"Timeout " + timeout.String(), Locking{Timeout: timeout, IndexBuildTimeout: time.Millisecond}},
			row{"IndexBuildTimeout " + timeout.String(), Locking{Timeout: time.Millisecond, IndexBuildTimeout: timeout}})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			locking := row.locking
			locking.Clock = clocktest.New(time.Unix(0, 0).UTC())
			var pinned string
			var pinnedMillis int
			pinErr := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := locking.Pin(ctx, tx); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, lockTimeoutMillis).Scan(&pinnedMillis); err != nil {
					return err
				}
				return tx.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&pinned)
			})
			if pinErr == nil && pinned == "0" {
				t.Fatalf("a Locking of %s pins lock_timeout %q, which Postgres reads as no bound at all: want a bound, or Pin's refusal", row.name, pinned)
			}
			// pinnedTimeout is the bound Pin gave Postgres, which the errors of a Locking that Pin
			// takes must name.
			pinnedTimeout := time.Duration(pinnedMillis) * time.Millisecond
			session := connect(t, ctx, url)
			// The session's search_path is moved off the value RESET gives it, so a PinSession that
			// resets it before it refuses the Locking shows in the session.
			if _, err := session.Exec(ctx, "set search_path = pg_catalog"); err != nil {
				t.Fatal(err)
			}
			var before, after int
			var pathBefore, pathAfter string
			if err := session.QueryRow(ctx, lockTimeoutMillis).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := session.QueryRow(ctx, "select current_setting('search_path')").Scan(&pathBefore); err != nil {
				t.Fatal(err)
			}
			sessionErr := locking.PinSession(ctx, session)
			if err := session.QueryRow(ctx, lockTimeoutMillis).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if err := session.QueryRow(ctx, "select current_setting('search_path')").Scan(&pathAfter); err != nil {
				t.Fatal(err)
			}
			if pinErr != nil {
				if !errors.Is(pinErr, errUnpinnableTimeout) {
					t.Errorf("Pin under a Locking of %s returned %v, want its refusal of a bound Postgres cannot take", row.name, pinErr)
				}
				if !errors.Is(sessionErr, errUnpinnableTimeout) || after != before || pathAfter != pathBefore {
					t.Errorf("PinSession under a Locking of %s, which Pin refused, returned %v and moved the session's lock_timeout from %d ms to %d ms and its search_path from %q to %q, want that refusal and the session as it was", row.name, sessionErr, before, after, pathBefore, pathAfter)
				}
			} else {
				if pinnedMillis <= 0 {
					t.Errorf("a Locking of %s pins lock_timeout %d ms, want a positive number of milliseconds", row.name, pinnedMillis)
				}
				if sessionErr != nil || after != pinnedMillis {
					t.Errorf("PinSession under a Locking of %s returned %v and pinned %d ms, want %d ms, as Pin pinned", row.name, sessionErr, after, pinnedMillis)
				}
			}
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
					return locking.Exec(ctx, tx, Migration{Name: "0001_note.up.sql", SQL: "alter table held add column note text"}, nil)
				})
			})
			err := testwait.Receive(t, "Exec under a Locking of "+row.name+" to return", done)
			var timedOut *LockTimeoutError
			switch {
			case pinErr != nil && (err == nil || errors.As(err, &timedOut)):
				t.Errorf("Pin refused a Locking of %s (%v), yet Exec under it returned %v, want that refusal", row.name, pinErr, err)
			case pinErr == nil && !errors.As(err, &timedOut):
				t.Errorf("Exec under a Locking of %s, which pins lock_timeout %q, returned %v, want a *LockTimeoutError: the wait on the held table is bounded", row.name, pinned, err)
			}
			if pinErr != nil && !errors.Is(err, errUnpinnableTimeout) {
				t.Errorf("Exec under a Locking of %s, which Pin refused, returned %v, want Pin's refusal of a bound Postgres cannot take", row.name, err)
			}
			if pinErr == nil && timedOut != nil && timedOut.Timeout != pinnedTimeout {
				t.Errorf("Exec under a Locking of %s, which pins lock_timeout %d ms, gave up with a *LockTimeoutError whose Timeout is %v, want %v, the bound Postgres ran under", row.name, pinnedMillis, timedOut.Timeout, pinnedTimeout)
			}
			buildErr := locking.ExecNonTransactional(ctx, conn, indexMigration(), nil)
			if pinErr != nil {
				if !errors.Is(buildErr, errUnpinnableTimeout) || isLockTimeout(buildErr) {
					t.Errorf("ExecNonTransactional under a Locking of %s, which Pin refused, returned %v, want Pin's refusal", row.name, buildErr)
				}
				if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
					t.Errorf("ExecNonTransactional under a Locking of %s, which Pin refused, left things_kind %+v, want no relation of that name", row.name, got)
				}
				return
			}
			// Pin took the Locking, so its IndexBuildTimeout is a whole number of milliseconds,
			// which ExecNonTransactional gives Postgres as it is.
			var buildTimedOut *LockTimeoutError
			switch {
			case buildErr == nil:
				if got := indexState(t, ctx, conn, "things_kind"); got != (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}) {
					t.Errorf("ExecNonTransactional under a Locking of %s returned nil and left things_kind %+v, want a valid index on things", row.name, got)
				}
			case !errors.As(buildErr, &buildTimedOut) || buildTimedOut.Timeout != locking.IndexBuildTimeout:
				t.Errorf("ExecNonTransactional under a Locking of %s returned %v, want the index built or a *LockTimeoutError whose Timeout is %v, its IndexBuildTimeout", row.name, buildErr, locking.IndexBuildTimeout)
			}
			// The next row starts with no index of that name, built or left INVALID.
			if _, err := conn.Exec(ctx, "drop index if exists things_kind"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// RetryLockTimeouts, RetryVersionTableLockTimeouts and RetryTableLockTimeouts pause on their
// Locking's Clock between attempts, doubling from LockTimeoutRetryPause up to
// LockTimeoutRetryPauseMax (2 s, 4 s, 8 s, then 10 s), and go on trying while what the timed-out
// attempts and pauses have spent, plus the next pause, fits within the Locking's RetryBudget, as
// that clock reads it, whatever the attempt's number: after each timed-out attempt but the last,
// the fake holds a pause armed for its span past the moment the attempt ended, and the next
// attempt runs only once the test moves the fake past it. The error that comes back names the
// attempts made and still holds the attempt's timeout. The retries of a runner's step on a table,
// its version table or another, also take Postgres's own SQLSTATE 55P03, which such a step meets
// outside Exec.
//
// The rows read the budget five ways. Production's, three minutes, holds 20 attempts that each
// return at once: the pauses before them spend 174 s, and a 21st would begin with 184 s spent. A
// budget of 24 s holds the fifth attempt, which begins with exactly 24 s spent, and not a sixth,
// due with 34 s spent. threeAttempts holds three. A budget shorter than the first pause holds the
// first attempt alone, and so do attempts that each spend a concurrent build's wait of
// IndexBuildLockTimeout on the clock under production's budget, which the first one spends whole:
// the time a timed-out attempt takes counts, as the time the pauses take does.
func TestALockingsRetriesPauseOnItsClock(t *testing.T) {
	t.Parallel()
	lockTimeout := &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: lockNotAvailable}}
	isLockTimeout := func(err error) bool {
		var timedOut *LockTimeoutError
		return errors.As(err, &timedOut) && timedOut == lockTimeout
	}
	pgTimeout := &pgconn.PgError{Code: lockNotAvailable}
	isPgTimeout := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr == pgTimeout
	}
	production := append([]time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, slices.Repeat([]time.Duration{10 * time.Second}, 16)...)
	for _, row := range []struct {
		name  string
		retry func(Locking, context.Context, string, func(context.Context) error) error
		// timedOut is what every attempt fails with, and found says whether an error holds it.
		timedOut error
		found    func(error) bool
	}{
		{"RetryLockTimeouts of a *LockTimeoutError", Locking.RetryLockTimeouts, lockTimeout, isLockTimeout},
		{"RetryVersionTableLockTimeouts of a *LockTimeoutError", Locking.RetryVersionTableLockTimeouts, lockTimeout, isLockTimeout},
		{"RetryVersionTableLockTimeouts of SQLSTATE 55P03", Locking.RetryVersionTableLockTimeouts, pgTimeout, isPgTimeout},
		{"RetryTableLockTimeouts of SQLSTATE 55P03", retryTable, pgTimeout, isPgTimeout},
	} {
		for _, budget := range []struct {
			name   string
			budget time.Duration
			// span is how far each attempt moves the fake before it fails, the time it takes on
			// the Locking's Clock.
			span time.Duration
			// pauses are the pauses the retry arms, in order: one fewer than its attempts.
			pauses []time.Duration
		}{
			{"production's budget", 0, 0, production},
			{"a budget the fifth attempt's start reaches exactly", 24 * time.Second, 0, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}},
			{"threeAttempts", threeAttempts, 0, []time.Duration{2 * time.Second, 4 * time.Second}},
			{"a budget shorter than the first pause", time.Second, 0, nil},
			{"attempts that each wait a concurrent build's bound", 0, IndexBuildLockTimeout, nil},
		} {
			t.Run(row.name+", "+budget.name, func(t *testing.T) {
				t.Parallel()
				start := time.Unix(0, 0).UTC()
				fake := clocktest.New(start)
				var attempts atomic.Int32
				done := make(chan error, 1)
				go func() {
					done <- row.retry(Locking{RetryBudget: budget.budget, Clock: fake}, context.Background(), "held", func(context.Context) error {
						attempts.Add(1)
						if budget.span > 0 {
							fake.Advance(budget.span)
						}
						return row.timedOut
					})
				}()
				// at is the fake's moment as the test has moved it, and as each attempt moves it.
				at := start
				for i, pause := range budget.pauses {
					n := int32(i + 1)
					at = at.Add(budget.span)
					due := at.Add(pause)
					awaitRetryPause(t, fake, done, fmt.Sprintf("the pause of %v after attempt %d", pause, n), due)
					if got := attempts.Load(); got != n {
						t.Fatalf("%d attempts ran before pause %d, want %d", got, n, n)
					}
					// Forward only: the attempt the pause wakes moves the fake on (driveRetry).
					fake.Advance(due.Sub(fake.Now()))
					at = due
				}
				err := testwait.Receive(t, "the retry to give up after its last attempt", done)
				want := len(budget.pauses) + 1
				if got := attempts.Load(); got != int32(want) {
					t.Errorf("%d attempts ran, want %d", got, want)
				}
				if prefix := "after " + attemptsMade(want) + ": "; err == nil || !strings.HasPrefix(err.Error(), prefix) {
					t.Errorf("the retry returned %v, want an error starting %q", err, prefix)
				}
				if !row.found(err) {
					t.Errorf("the retry returned %v, in which errors.As does not find the attempts' timeout %v", err, row.timedOut)
				}
			})
		}
	}
}

// RetryLockTimeouts, under the zero Locking's budget and pauses, makes as many attempts at a step
// as that budget holds when every attempt spends wait on the clock and then times out: the first
// attempt, which every step makes, and one more after each pause while it would start within the
// budget. On a fake clock each attempt moves the fake by wait and fails with a *LockTimeoutError,
// and the test moves the fake to each pause the retry arms until the retry gives up, then counts
// the attempts it made and reads the error it returned. Under production's three-minute budget
// that count is 20 attempts that each give up at once (the 20th starts at 174 s, a 21st would at
// 184 s), 19 that each wait 500 ms (the 19th starts at 173 s, a 20th would at 183.5 s), 14 that
// each wait LockTimeout (the 14th starts at 179 s, a 15th would at 194 s) and 2 that each wait
// 120 s (a third would start at 246 s).
func TestARetryThatAlwaysTimesOutMakesTheAttemptsItsBudgetHolds(t *testing.T) {
	t.Parallel()
	if LockTimeoutRetryBudget != 3*time.Minute || LockTimeout != 5*time.Second {
		t.Fatalf("LockTimeoutRetryBudget is %v and LockTimeout %v, want 3m0s and 5s, the bounds the rows count under", LockTimeoutRetryBudget, LockTimeout)
	}
	for _, row := range []struct {
		wait time.Duration
		want int
	}{{0, 20}, {500 * time.Millisecond, 19}, {LockTimeout, 14}, {120 * time.Second, 2}} {
		t.Run(row.wait.String(), func(t *testing.T) {
			t.Parallel()
			timedOut := &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: lockNotAvailable}}
			fake := clocktest.New(time.Unix(0, 0).UTC())
			var attempts atomic.Int32
			done := make(chan error, 1)
			go func() {
				done <- Locking{Clock: fake}.RetryLockTimeouts(context.Background(), "held", func(context.Context) error {
					attempts.Add(1)
					fake.Advance(row.wait)
					return timedOut
				})
			}()
			_, err := driveRetry(t, fake, done)
			if got := int(attempts.Load()); got != row.want {
				t.Errorf("RetryLockTimeouts made %d attempts that each waited %v, want %d", got, row.wait, row.want)
			}
			var lockTimeout *LockTimeoutError
			if !errors.As(err, &lockTimeout) || lockTimeout != timedOut {
				t.Errorf("RetryLockTimeouts returned %v, want the attempts' *LockTimeoutError", err)
			}
		})
	}
}

// A Locking started with ForRun shares one RetryBudget across every step of one migration run
// (RetryVersionTableLockTimeouts, RetryTableLockTimeouts and each RetryLockTimeouts), and only the
// attempts that end in a lock timeout and the pauses between attempts spend it: an attempt that
// succeeds spends none, however long it runs. Step 1 meets a holder under a budget of 24 s, timing
// out at once on each attempt before its last, which succeeds; step 2 then times out on every
// attempt. After step 1's pauses of 2 s, 4 s and 8 s, step 2 runs as a step does within what is
// left of the budget: it makes three attempts, with pauses of 2 s and 4 s. After step 1's pauses of
// 2 s, 4 s, 8 s and 10 s, which spend the budget exactly, step 2 makes its first attempt alone, as
// a next attempt due exactly at the budget still runs. Where step 1's last pause wakes a second
// late, as a pause on the wall clock wakes after its moment, that pause spends the second too and
// takes the run past the end of its budget: step 1 returns its fourth attempt's lock timeout, after
// 4 attempts, and makes no fifth, so the start fails there and no step 2 begins. The test wakes it
// late by setting the retry's clock a second ahead of the fake (clocktest.WithNow) and then moving
// the fake to the pause's moment. A move of the fake alone a second past that moment does not do
// it: the move fires the pause at its moment, and the retry can read the fake there before the move
// goes on, so on a loaded machine the pause spends the budget exactly. Where step 1's one attempt
// succeeds after 10 min on the clock, as a long index build does, it spends nothing, and step 2
// makes the five attempts of a whole budget, with pauses of 2 s, 4 s, 8 s and 10 s; a budget that
// counted the time since the run began fails that row, since step 2 would then make none. The last
// row is the exact budget's two steps under a budget for each step, a Locking without ForRun: the
// second step then makes five attempts.
//
// Control: let the retry start one more attempt after a pause that woke past the end of the
// budget, and the late wake's row fails, since step 1's fifth attempt then runs and succeeds.
func TestARunsRetryBudgetCoversEveryStepOfTheRun(t *testing.T) {
	t.Parallel()
	spent := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second}
	for _, row := range []struct {
		name string
		// forRun says the Locking runs one budget for both steps (ForRun).
		forRun bool
		// step1Pauses are the pauses step 1 arms after its timed-out attempts, before the attempt
		// that succeeds where step 1 makes it; step1LateWake is how far ahead of the fake the test
		// sets the retry's clock before it moves the fake to step 1's last pause, so that pause
		// wakes that long past its moment; and step1Last is how long that succeeding attempt takes
		// on the clock.
		step1Pauses   []time.Duration
		step1LateWake time.Duration
		step1Last     time.Duration
		// step1GivesUp says step 1's last pause takes the run past the end of its budget, so
		// step 1 returns its last lock timeout and no step 2 begins.
		step1GivesUp bool
		// step2Attempts are the attempts step 2 makes, and step2Pauses the pauses it arms
		// between them.
		step2Attempts int
		step2Pauses   []time.Duration
	}{
		{"a step begun with the budget not yet spent", true, spent[:3], 0, 0, false, 3, []time.Duration{2 * time.Second, 4 * time.Second}},
		{"a step begun with the budget spent exactly", true, spent, 0, 0, false, 1, nil},
		{"a step whose last pause wakes past the end of the budget", true, spent, time.Second, 0, true, 0, nil},
		{"a step after a long successful step", true, nil, 0, 10 * time.Minute, false, 5, spent},
		{"control of the budget spent exactly: a budget for each step", false, spent, 0, 0, false, 5, spent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Unix(0, 0).UTC()
			fake := clocktest.New(start)
			var late atomic.Int64
			retry := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(late.Load())) })
			run := Locking{RetryBudget: 24 * time.Second, Clock: retry}
			if row.forRun {
				run = run.ForRun()
			}
			pgTimeout := &pgconn.PgError{Code: lockNotAvailable}
			lockTimeout := &LockTimeoutError{Migration: "0002_held.up.sql", Timeout: LockTimeout, Err: pgTimeout}

			// Step 1 times out on each attempt before a pause, then succeeds on the attempt after
			// its last pause, where it makes one, which moves the fake by step1Last.
			var step1Attempts atomic.Int32
			step1Done := make(chan error, 1)
			go func() {
				step1Done <- run.RetryVersionTableLockTimeouts(context.Background(), "schema_migrations", func(context.Context) error {
					if int(step1Attempts.Add(1)) <= len(row.step1Pauses) {
						return pgTimeout
					}
					fake.Advance(row.step1Last)
					return nil
				})
			}()
			at := start
			for i, pause := range row.step1Pauses {
				due := at.Add(pause)
				awaitRetryPause(t, fake, step1Done, fmt.Sprintf("step 1's pause of %v after attempt %d", pause, i+1), due)
				if i == len(row.step1Pauses)-1 {
					late.Store(int64(row.step1LateWake))
				}
				// Forward only: the attempt the last pause wakes moves the fake on (driveRetry).
				fake.Advance(due.Sub(fake.Now()))
				at = due
			}
			if row.step1GivesUp {
				err := testwait.Receive(t, "step 1 to give up after its last pause", step1Done)
				want := len(row.step1Pauses)
				var pgErr *pgconn.PgError
				if got := int(step1Attempts.Load()); got != want || err == nil || !strings.HasPrefix(err.Error(), "after "+attemptsMade(want)+": ") || !errors.As(err, &pgErr) || pgErr != pgTimeout {
					t.Errorf("step 1 made %d attempts and returned %v, want %d attempts and its last lock timeout after %s", got, err, want, attemptsMade(want))
				}
				t.Logf("step 1 returned: %v", err)
				return
			}
			if err := testwait.Receive(t, "step 1 to succeed once the holder ends", step1Done); err != nil {
				t.Fatalf("step 1 returned %v, want nil", err)
			}
			at = at.Add(row.step1Last)

			// Step 2 begins once step 1 has returned, every attempt timing out.
			var step2Attempts atomic.Int32
			step2Done := make(chan error, 1)
			go func() {
				step2Done <- run.RetryLockTimeouts(context.Background(), "0002_held.up.sql", func(context.Context) error {
					step2Attempts.Add(1)
					return lockTimeout
				})
			}()
			type stepOutcome struct {
				done bool
				err  error
				due  time.Time
			}
			var step2Pauses []time.Duration
			var step2Err error
			for {
				outcome := testwait.Until(t, "step 2 to arm its next pause or give up", func() (stepOutcome, bool) {
					select {
					case err := <-step2Done:
						return stepOutcome{done: true, err: err}, true
					default:
					}
					if armed := fake.Armed(); len(armed) > 0 {
						return stepOutcome{due: armed[0]}, true
					}
					return stepOutcome{}, false
				})
				if outcome.done {
					step2Err = outcome.err
					break
				}
				step2Pauses = append(step2Pauses, outcome.due.Sub(at))
				fake.Set(outcome.due)
				at = outcome.due
			}
			if got := step2Attempts.Load(); got != int32(row.step2Attempts) || !slices.Equal(step2Pauses, row.step2Pauses) {
				t.Errorf("step 2 ran %d attempts with pauses %v, want %d with pauses %v", got, step2Pauses, row.step2Attempts, row.step2Pauses)
			}
			if prefix := "after " + attemptsMade(row.step2Attempts) + ": "; step2Err == nil || !strings.HasPrefix(step2Err.Error(), prefix) {
				t.Errorf("step 2 returned %v, want an error starting %q", step2Err, prefix)
			}
			var timedOut *LockTimeoutError
			if !errors.As(step2Err, &timedOut) || timedOut != lockTimeout {
				t.Errorf("step 2 returned %v, in which errors.As does not find %v", step2Err, lockTimeout)
			}
		})
	}
}

// A timed-out attempt spends the run's budget from its start to the end of the diagnosis of its
// holders (DiagnoseLockTimeout), which the retry runs once the attempt has returned. Here every
// attempt of a run's step times out at once and its diagnosis takes 3 s on the Locking's fake
// clock, under a budget of 24 s: by the end of each diagnosis the run has spent 3 s, 8 s, 15 s and
// 26 s, the pauses of 2 s, 4 s and 8 s between them included, so the step makes four attempts and
// the run has spent 26 s when it returns. A retry that left the diagnoses out of what the run
// spent would make a fifth attempt, after a pause of 10 s, and return with exactly 24 s spent.
func TestATimedOutAttemptsDiagnosisSpendsTheRunsBudget(t *testing.T) {
	t.Parallel()
	const diagnosis = 3 * time.Second
	fake := clocktest.New(time.Unix(0, 0).UTC())
	run := Locking{RetryBudget: 24 * time.Second, Clock: fake}.ForRun()
	var attempts atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- run.RetryLockTimeouts(context.Background(), "0001_held.up.sql", func(context.Context) error {
			attempts.Add(1)
			// Each attempt returns an error of its own: DiagnoseLockTimeout runs a diagnosis once.
			return &LockTimeoutError{Migration: "0001_held.up.sql", Timeout: LockTimeout, Err: &pgconn.PgError{Code: lockNotAvailable},
				diagnose: func(context.Context) []string {
					fake.Advance(diagnosis)
					return []string{"diagnosis of the holder"}
				}}
		})
	}()
	// The retry arms each pause once the attempt's diagnosis has moved the fake.
	pauses, err := driveRetry(t, fake, done)
	if want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}; attempts.Load() != 4 || !slices.Equal(pauses, want) {
		t.Errorf("the step made %d attempts with pauses %v, want 4 with pauses %v", attempts.Load(), pauses, want)
	}
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || !strings.HasPrefix(err.Error(), "after "+attemptsMade(4)+": ") || !slices.Equal(timedOut.Diagnoses, []string{"diagnosis of the holder"}) {
		t.Errorf("the step returned %v, want the fourth attempt's *LockTimeoutError, after 4 attempts, with its diagnosis", err)
	}
	if got := run.run.spent; got != 26*time.Second {
		t.Errorf("the run spent %v, want 26s: four diagnoses of 3 s and the pauses of 2 s, 4 s and 8 s", got)
	}
}

// A Locking whose RetryBudget is negative is refused by RetryLockTimeouts,
// RetryVersionTableLockTimeouts and RetryTableLockTimeouts before the first attempt, rather than
// read as a budget already spent. The control is the same retry under a RetryBudget of a
// nanosecond, the shortest a Locking takes, which runs the attempt.
func TestALockingRefusesANegativeRetryBudget(t *testing.T) {
	t.Parallel()
	for name, retry := range map[string]func(Locking, context.Context, string, func(context.Context) error) error{
		"RetryLockTimeouts":             Locking.RetryLockTimeouts,
		"RetryVersionTableLockTimeouts": Locking.RetryVersionTableLockTimeouts,
		"RetryTableLockTimeouts":        retryTable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, budget := range []time.Duration{-time.Nanosecond, time.Nanosecond} {
				attempts := 0
				err := retry(Locking{RetryBudget: budget, Clock: clocktest.New(time.Unix(0, 0).UTC())}, context.Background(), "held", func(context.Context) error {
					attempts++
					return nil
				})
				switch refused := errors.Is(err, errNegativeRetryBudget); {
				case budget < 0 && (!refused || attempts != 0):
					t.Errorf("under a RetryBudget of %v the retry returned %v after %d attempts, want errNegativeRetryBudget before any", budget, err, attempts)
				case budget > 0 && (err != nil || attempts != 1):
					t.Errorf("under a RetryBudget of %v the retry returned %v after %d attempts, want nil after the one attempt, which succeeds", budget, err, attempts)
				}
			}
		})
	}
	t.Run("BeforeStep", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Unix(0, 0).UTC())
		for _, l := range []Locking{{RetryBudget: -time.Second, Clock: fake}, Locking{RetryBudget: -time.Second, Clock: fake}.ForRun()} {
			if err := l.BeforeStep("a migration", "0001_held.up.sql"); !errors.Is(err, errNegativeRetryBudget) {
				t.Errorf("BeforeStep under a RetryBudget of %v (run %v) returned %v, want errNegativeRetryBudget", l.RetryBudget, l.run != nil, err)
			}
		}
	})
}

// retryTable is Locking.RetryTableLockTimeouts in the shape of the other retries, for the tables
// that run each of them.
func retryTable(l Locking, ctx context.Context, table string, attempt func(context.Context) error) error {
	return l.RetryTableLockTimeouts(ctx, "a vacuum", table, attempt)
}

// awaitRetryPause waits until fake holds a timer due at at: the pause that a retry, run on a
// goroutine whose result done carries, arms between two attempts, or a timer its attempt arms,
// such as the lock watch's tick or its cut. what names that timer. Before each reading of fake it
// reads done, and when the retry has returned it fails at once, naming what and the retry's
// result: a retry that has returned arms no timer, and the wait would run on until testwait gives
// up near the binary's deadline, naming the timer and never printing the retry's error. The wait
// looks for the one deadline, so a timer of another length fails it, and its failure prints the
// deadlines its last reading saw armed.
func awaitRetryPause(t *testing.T, fake *clocktest.Fake, done <-chan error, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		select {
		case err := <-done:
			t.Fatalf("the retry returned before %s: %v", what, err)
		default:
		}
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

// driveRetry moves fake to each pause that a retry, run on a goroutine whose result done carries,
// arms between two attempts, until the retry returns: between two attempts the retry's one timer
// on the fake is its pause, and the next attempt runs once the fake reaches it. It answers each
// pause's length, read as the fake stood when the pause was armed, and what the retry returned.
func driveRetry(t *testing.T, fake *clocktest.Fake, done <-chan error) (pauses []time.Duration, err error) {
	t.Helper()
	for returned := false; !returned; {
		armed := testwait.Until(t, "the retry to arm its next pause or to return", func() ([]time.Time, bool) {
			select {
			case err = <-done:
				returned = true
				return nil, true
			default:
			}
			armed := fake.Armed()
			return armed, len(armed) > 0
		})
		if !returned {
			pause := armed[0].Sub(fake.Now())
			pauses = append(pauses, pause)
			// Advance, never Set: the pause's timer wakes the retry before the move ends, and the
			// attempt it wakes can move the fake on (a diagnosis, a wait). Set ends its move at its
			// target whatever moved the fake meanwhile, so it would move the fake back under the
			// retry, which then charges and arms from moments that never come again.
			fake.Advance(pause)
		}
	}
	return pauses, err
}

// A Locking's Timeout is the lock_timeout Postgres runs a transactional migration under, and its
// IndexBuildTimeout the one a concurrent build runs under: the zero Locking's are production's five
// seconds and five minutes, and a Locking's Timeout does not shorten the build's. Exec's migration
// writes the lock_timeout and statement_timeout it runs under into a table, and the statement bound
// is MigrationStatementTimeout under every Locking. ExecNonTransactional's build runs under an
// event trigger that refuses it where its session's lock_timeout is not the row's build bound, its
// statement_timeout is not 0, its maintenance_work_mem is not IndexBuildMaintenanceWorkMem or it
// allows a parallel maintenance worker; the session's own lock_timeout, 7s, maintenance_work_mem,
// 7MB, and max_parallel_maintenance_workers, 3, are its again once
// ExecNonTransactional returns. The Lockings of 300 ms run on a fake clock that the row never moves,
// so their lock watch never dials the row's database: a concurrent build waits for each backend
// there that holds an older snapshot, and a watch's would be one. Each row and each control has a
// database of its own, so no other row's session holds a snapshot where a build runs. Postgres lets
// only a superuser create an event trigger, so the build rows need the test database's login to be
// one, as CI's is.
func TestALockingPinsItsTimeoutOnTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name    string
		locking Locking
		// want and wantBuild are current_setting('lock_timeout') under the row's Locking, as
		// Postgres shows it, for a transactional migration and for a concurrent build.
		want, wantBuild string
	}{
		{"a Locking of 300 ms", Locking{Timeout: 300 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}, "300ms", "5min"},
		{"a Locking of 300 ms and an index build timeout of 400 ms", Locking{Timeout: 300 * time.Millisecond, IndexBuildTimeout: 400 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}, "300ms", "400ms"},
		{"the zero Locking", Locking{}, "5s", "5min"},
	} {
		t.Run("Exec under "+row.name, func(t *testing.T) {
			t.Parallel()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table seen (lock_timeout text, statement_timeout text)"); err != nil {
				t.Fatal(err)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := row.locking.Exec(ctx, tx, Migration{Version: 1, Name: "0001_seen.up.sql", SQL: "insert into seen select current_setting('lock_timeout'), current_setting('statement_timeout')"}, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			var seen, statementTimeout string
			if err := conn.QueryRow(ctx, "select lock_timeout, statement_timeout from seen").Scan(&seen, &statementTimeout); err != nil {
				t.Fatalf("read the timeouts the migration ran under: %v", err)
			}
			if seen != row.want {
				t.Errorf("the migration ran under lock_timeout %q, want %q", seen, row.want)
			}
			if statementTimeout != "5min" {
				t.Errorf("the migration ran under statement_timeout %q, want 5min", statementTimeout)
			}
		})
		t.Run("ExecNonTransactional under "+row.name, func(t *testing.T) {
			t.Parallel()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, `create table things (kind text);
				create function check_build_lock_timeout() returns event_trigger language plpgsql as $fn$
				begin
					if current_setting('lock_timeout') <> '`+row.wantBuild+`' then
						raise exception 'build ran under lock_timeout %', current_setting('lock_timeout');
					end if;
					if current_setting('statement_timeout') <> '0' then
						raise exception 'build ran under statement_timeout %', current_setting('statement_timeout');
					end if;
					if current_setting('maintenance_work_mem') <> '`+IndexBuildMaintenanceWorkMem+`' then
						raise exception 'build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
					end if;
					if current_setting('max_parallel_maintenance_workers') <> '0' then
						raise exception 'build ran with % parallel maintenance workers', current_setting('max_parallel_maintenance_workers');
					end if;
				end $fn$;
				create event trigger check_build_lock_timeout on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_lock_timeout();
				set lock_timeout = '7s';
				set statement_timeout = '0';
				set maintenance_work_mem = '7MB';
				set max_parallel_maintenance_workers = 3`); err != nil {
				t.Fatal(err)
			}
			if err := row.locking.ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
				t.Fatalf("ExecNonTransactional: %v", err)
			}
			got := indexState(t, ctx, conn, "things_kind")
			if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
				t.Errorf("things_kind = %+v, want %+v", got, want)
			}
			var restored, restoredStatement, restoredMemory, restoredWorkers string
			if err := conn.QueryRow(ctx, "select current_setting('lock_timeout'), current_setting('statement_timeout'), current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers')").Scan(&restored, &restoredStatement, &restoredMemory, &restoredWorkers); err != nil || restored != "7s" || restoredStatement != "0" || restoredMemory != "7MB" || restoredWorkers != "3" {
				t.Errorf("after ExecNonTransactional the session's lock_timeout is %q, statement_timeout %q, maintenance_work_mem %q and max_parallel_maintenance_workers %q, %v; want 7s, 0, 7MB and 3, as the session set them", restored, restoredStatement, restoredMemory, restoredWorkers, err)
			}
		})
	}
}

// A transactional migration may change MigrationStatementTimeout for itself with SET LOCAL: one
// second cancels a two-second sleep with SQLSTATE 57014 and an error naming the migration, while
// ten seconds lets the same sleep apply.
func TestAMigrationCanSetItsOwnStatementTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name, timeout string
		cancelled     bool
	}{
		{name: "a shorter bound", timeout: "1s", cancelled: true},
		{name: "a longer bound", timeout: "10s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := connect(t, ctx, testpg.URL(t))
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			migration := Migration{Version: 1, Name: "0001_sleep.up.sql", SQL: "set local statement_timeout = '" + row.timeout + "'; select pg_sleep(2)"}
			err = Exec(ctx, tx, migration, nil)
			if !row.cancelled {
				if err != nil {
					t.Fatalf("Exec under statement_timeout %s: %v", row.timeout, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit under statement_timeout %s: %v", row.timeout, err)
				}
				return
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57014" || !strings.Contains(err.Error(), migration.Name) {
				t.Fatalf("Exec under statement_timeout %s = %v, want SQLSTATE 57014 naming %s", row.timeout, err, migration.Name)
			}
		})
	}
}

// A statement Postgres cancels for its statement_timeout is no lock timeout, and the runner does
// not try the migration again: a migration that sets its own bound of 100 ms and then sleeps a
// second, applied through a run's RetryLockTimeouts as Dispatch's store applies each migration,
// fails after one attempt with SQLSTATE 57014 and Postgres's statement-timeout message, in an
// error that holds no *LockTimeoutError. The lock watch's cancel of a wait past its attempt's cut
// ends a statement with the same SQLSTATE (queryCanceled), and watchExec reads a 57014 as a cut
// only where the watch sent that cancel and the message is not a statement timeout's
// (mayBeTheCutsCancel). The Locking runs on the wall clock under a RetryBudget of threeAttempts,
// which holds an attempt after the first pause of 2 s, so a runner that took the cancellation for
// a lock timeout would try again and the count would read more than one. The migration names no
// table, so it takes no first lock, and it waits on no lock.
func TestAStatementTimeoutIsNoLockTimeoutAndIsNotRetried(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	runner := connect(t, ctx, testpg.URL(t))
	migration := Migration{Version: 1, Name: "0001_sleep.up.sql", SQL: "set local statement_timeout = '100ms'; select pg_sleep(1)"}
	run := Locking{RetryBudget: threeAttempts}.ForRun()
	attempts := 0
	err := run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		attempts++
		return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
			return run.Exec(ctx, tx, migration, nil)
		})
	})
	if attempts != 1 {
		t.Errorf("RetryLockTimeouts ran its attempt %d times, want once: a statement timeout is no lock timeout to try again", attempts)
	}
	var timedOut *LockTimeoutError
	if errors.As(err, &timedOut) {
		t.Fatalf("RetryLockTimeouts = %v, which holds a *LockTimeoutError; want Postgres's statement-timeout cancellation", err)
	}
	const message = "canceling statement due to statement timeout"
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled || pgErr.Message != message {
		t.Fatalf("RetryLockTimeouts = %v, want SQLSTATE %s with the message %q", err, queryCanceled, message)
	}
	if !strings.Contains(err.Error(), migration.Name) {
		t.Errorf("RetryLockTimeouts = %v, want it to name %s", err, migration.Name)
	}
}

// A concurrent build takes the session's own maintenance_work_mem where it is larger than
// IndexBuildMaintenanceWorkMem, so an operator's larger setting stands: under a session of 2GB the
// build's event trigger reads 2GB, and the session reads 2GB again after it.
func TestAConcurrentBuildKeepsALargerMaintenanceMemory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create table things (kind text);
		create function check_build_memory() returns event_trigger language plpgsql as $fn$
		begin
			if current_setting('maintenance_work_mem') <> '2GB' then
				raise exception 'build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
			end if;
		end $fn$;
		create event trigger check_build_memory on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_memory();
		set maintenance_work_mem = '2GB'`); err != nil {
		t.Fatal(err)
	}
	if err := (Locking{}).ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional: %v", err)
	}
	var restored string
	if err := conn.QueryRow(ctx, "select current_setting('maintenance_work_mem')").Scan(&restored); err != nil || restored != "2GB" {
		t.Errorf("after ExecNonTransactional the session's maintenance_work_mem is %q, %v; want 2GB", restored, err)
	}
}

// The zero Locking's timeout error names production's five seconds, the bound every migration of
// a production runner waits under unless it sets its own. Here the migration sets its own, 100 ms,
// with SET LOCAL as a migration does, and then waits on a table another session holds, so Postgres
// cancels it at 100 ms; the *LockTimeoutError that the package function Exec returns still names
// the runner's bound, LockTimeout, in its Timeout and in its text.
func TestTheZeroLockingsTimeoutErrorNamesFiveSeconds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	holder := connect(t, ctx, url)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "lock table held in access share mode"); err != nil {
		t.Fatal(err)
	}
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	err = Exec(ctx, tx, Migration{Version: 1, Name: "0001_note.up.sql", SQL: "set local lock_timeout = '100ms'; alter table held add column note text"}, nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("Exec = %v, want a *LockTimeoutError", err)
	}
	if timedOut.Timeout != LockTimeout {
		t.Errorf("the error's Timeout is %v, want LockTimeout, %v", timedOut.Timeout, LockTimeout)
	}
	if want := "(5s unless the migration sets its own)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name production's timeout as %q", err, want)
	}
}

// What the watch reports after a sequence of readings. One empty reading of a wait that named its
// holders is the cancellation race between pg_locks and pg_blocking_pids and is held back; two in a
// row mean nobody holding the lock can be named - the holder left, or only a prepared transaction,
// which pg_blocking_pids reports as pid 0, still blocks - and a departed holder must not be named.
// Each row is the sequence that tells one term of the rule from its absence.
func TestObserveNamesOnlyAHolderTheLatestReadingsSupport(t *testing.T) {
	t.Parallel()
	named := func(pid uint32) *LockWait {
		return &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "messages", Holders: []Session{{PID: pid}}}
	}
	empty := func() *LockWait {
		return &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "messages"}
	}
	otherLock := &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "asks"}
	otherMode := &LockWait{LockType: "relation", Mode: "ShareLock", Object: "messages"}
	for _, tc := range []struct {
		name     string
		readings []*LockWait
		want     *LockWait
	}{
		{"one empty reading as the cancellation lands keeps the holder", []*LockWait{named(97), empty()}, named(97)},
		{"two empty readings in a row name nobody", []*LockWait{named(97), empty(), empty()}, empty()},
		{"a holder named after a held-back reading replaces it, and the next empty reading is held back again", []*LockWait{named(97), empty(), named(98), empty()}, named(98)},
		{"a holder that takes over replaces the one before it", []*LockWait{named(97), named(98)}, named(98)},
		{"an empty reading of another lock replaces at once", []*LockWait{named(97), otherLock}, otherLock},
		{"an empty reading of another mode on the same table replaces at once", []*LockWait{named(97), otherMode}, otherMode},
		{"a reading of not waiting ends the run, so the next empty one is held back", []*LockWait{named(97), empty(), nil, empty()}, named(97)},
		{"a first reading that names nobody is recorded, so the refusal names the lock", []*LockWait{empty()}, empty()},
		{"a reading of not waiting after a named one keeps it, and the next empty one is held back", []*LockWait{named(97), nil, empty()}, named(97)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w watch
			for _, reading := range tc.readings {
				w.observe(reading)
			}
			if !reflect.DeepEqual(w.wait, tc.want) {
				t.Errorf("after %d readings the watch reports %+v, want %+v", len(tc.readings), w.wait, tc.want)
			}
		})
	}
}

// stallingForwarder passes bytes between one client and the Postgres server dsn names, on a
// loopback port of its own, until stall stops it: from then on it passes nothing in either
// direction and holds both connections open, so a statement written to it neither completes nor
// fails. That is the transport failure a diagnosis's cleanup must not wait on without a bound.
// Only the cleanup this test registers releases it, by closing every connection, and that runs
// after the test's own checks: a call that came back at all came back while the stall still held.
// Every goroutine the forwarder starts has ended when the test returns.
type stallingForwarder struct {
	// addr is the address to dial in the server's place.
	addr *net.TCPAddr

	mu          sync.Mutex
	stalled     bool
	stallServer bool
	swallowed   bool
	conns       []net.Conn
	closing     bool
	wg          sync.WaitGroup

	// held and released, under mu, are the hold that holdResponses begins and releaseResponses
	// ends, nil where no hold is on: held closes once the forwarder holds a chunk from the server,
	// released once releaseResponses lets it go.
	held     chan struct{}
	released chan struct{}
}

// stall stops the forwarder passing bytes, in both directions, for the rest of the test.
func (f *stallingForwarder) stall() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalled = true
}

// stallResponses stops the forwarder passing bytes from the server to the client while still
// forwarding client writes to the server.
func (f *stallingForwarder) stallResponses() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallServer = true
}

// holdResponses holds what the server sends the client from now on, until releaseResponses, and
// answers a channel that closes once the forwarder holds the first chunk of it.
func (f *stallingForwarder) holdResponses() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held, f.released = make(chan struct{}), make(chan struct{})
	return f.held
}

// releaseResponses passes on what holdResponses held, and what the server sends after it. Where
// no hold is on it does nothing, so a stop may call it each time it decides (withStopDecided).
func (f *stallingForwarder) releaseResponses() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.released != nil {
		close(f.released)
		f.held, f.released = nil, nil
	}
}

// route points cfg at the forwarder. Everything sent on it has to cross the forwarder: a fallback
// dials the address the URL named and would reach the server behind its back, and TLS over a
// loopback hop buys nothing.
func (f *stallingForwarder) route(cfg *pgx.ConnConfig) {
	cfg.Host, cfg.Port = f.addr.IP.String(), uint16(f.addr.Port)
	cfg.TLSConfig, cfg.Fallbacks = nil, nil
}

// holding reports whether the stall has taken bytes and passed them to nobody:
// that something sent is waiting on this transport and waits on it still.
func (f *stallingForwarder) holding() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.swallowed
}

// track holds every connection the forwarder opens: a pump blocked reading one ends only when
// that connection closes, which the test's cleanup does for all of them.
func (f *stallingForwarder) track(conn net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closing {
		conn.Close()
		return false
	}
	f.conns = append(f.conns, conn)
	return true
}

// pump passes what it reads from src on to dst until either end stops or the stall begins. The
// chunk the stall meets reaches nobody, and the forwarder records that it swallowed it. A chunk
// from the server that meets a hold waits for its release.
func (f *stallingForwarder) pump(dst, src net.Conn, fromServer bool) {
	defer f.wg.Done()
	buf := make([]byte, 16*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			f.mu.Lock()
			halted := f.stalled || (fromServer && f.stallServer)
			if halted {
				f.swallowed = true
			}
			var released chan struct{}
			if fromServer && f.released != nil {
				released = f.released
				select {
				case <-f.held:
				default:
					close(f.held)
				}
			}
			f.mu.Unlock()
			if halted {
				return
			}
			if released != nil {
				<-released
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// startForwarder puts a stallingForwarder in front of the server dsn names and returns it,
// listening and passing everything on until something calls stall.
func startForwarder(t *testing.T, dsn string) *stallingForwarder {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	network, address := pgconn.NetworkAddress(config.Host, config.Port)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &stallingForwarder{addr: listener.Addr().(*net.TCPAddr)}
	t.Cleanup(func() {
		listener.Close()
		f.releaseResponses()
		f.mu.Lock()
		f.closing = true
		for _, conn := range f.conns {
			conn.Close()
		}
		f.mu.Unlock()
		testwait.Returns(t, "the forwarder's goroutines to end once its listener and connections are closed", f.wg.Wait)
	})
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !f.track(client) {
				return
			}
			server, err := net.Dial(network, address)
			if err != nil {
				t.Errorf("dial the test database: %v", err)
				client.Close()
				return
			}
			if !f.track(server) {
				return
			}
			f.wg.Add(2)
			go f.pump(server, client, false)
			go f.pump(client, server, true)
		}
	}()
	return f
}

// stallAtTheCleanup stalls the forwarder at the first statement run on a context other than the
// one the diagnosis's reads ran on. Every statement of the diagnosis - its transaction, each
// holder's savepoint, the diagnosis query and that savepoint's rollback - runs on the one context
// diagnoseHolders reads under, and the cleanup's rollback is the first that does not, because
// diagnoseHolders gives the rollback and the close a context of their own
// (diagnosisCleanupTimeout). So the stall begins once the diagnosis has been read and before any
// byte of the cleanup leaves pgx, which traces a statement before it writes it. Nothing here
// reads the wire: what the cleanup sends, and whether pgx sends anything at all, does not decide
// when the forwarder stops.
type stallAtTheCleanup struct {
	forwarder *stallingForwarder

	mu    sync.Mutex
	armed bool
	seen  bool
	reads <-chan struct{}
}

// arm starts the watch, once the connection is up: every statement from here is the diagnosis's
// or its cleanup's, and none is signing in.
func (s *stallAtTheCleanup) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

func (s *stallAtTheCleanup) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !s.armed:
	case !s.seen:
		s.seen, s.reads = true, ctx.Done()
	case ctx.Done() != s.reads:
		s.forwarder.stall()
	}
	return ctx
}

func (s *stallAtTheCleanup) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A diagnosis whose cleanup cannot finish returns anyway, with what it read. diagnoseHolders rolls
// its read-only transaction back and closes its connection on a context of their own, bounded by
// diagnosisCleanupTimeout, so a transport that takes the rollback and answers it never - neither
// completing nor failing - holds the runner up a second at most, not for as long as that
// transport lives, and the holder the diagnosis read before the stall is still named. The stall
// outlives the answer: the forwarder is released only by its own cleanup, after the checks below,
// and those checks fail a call that came back with nothing of its cleanup still held.
//
// diagnoseHolders runs under the zero Deadline, production's, on a fake clock, which arms both of
// its bounds at their durations and fires neither until the test moves it. Once the forwarder
// holds the cleanup, one of the armed deadlines must lie within three seconds of the fake's
// moment, and the test then moves the fake those three seconds: the cleanup's own bound is what
// ends the call, and no load on the machine can make it miss.
func TestDiagnoseHoldersReturnsWhenTheCleanupCannotFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.URL(t)
	// The session the diagnosis reads. It stays connected, so pg_stat_activity has a row for it.
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	var pid uint32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the holder's pid: %v", err)
	}

	forwarder := startForwarder(t, dsn)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	forwarder.route(config)
	tracer := &stallAtTheCleanup{forwarder: forwarder}
	config.Tracer = tracer
	dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			tracer.arm()
		}
		return conn, nil, err
	}

	// The bound the cleanup must keep: diagnosisCleanupTimeout's one second and two more, written
	// out rather than read from diagnosisCleanupTimeout so that raising that bound reddens this
	// row instead of moving it: a cleanup left to LockTimeout's five seconds has to fail here.
	const bound = 3 * time.Second
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done := make(chan []string, 1)
	go func() { done <- diagnoseHolders(ctx, fake, clock.Deadline{}, dial, []Session{{PID: pid}}) }()
	testwait.Until(t, "the forwarder to hold the bytes of the diagnosis's cleanup", func() (bool, bool) {
		held := forwarder.holding()
		if !held {
			select {
			case diagnoses := <-done:
				t.Fatalf("diagnoseHolders returned %q and the forwarder had swallowed nothing: the cleanup was never held open, so this row says nothing about its bound", diagnoses)
			default:
			}
		}
		return held, held
	})
	// The cleanup arms its bound before it sends the rollback the forwarder now holds.
	now, armed := fake.Now(), fake.Armed()
	if !slices.ContainsFunc(armed, func(deadline time.Time) bool { return !deadline.After(now.Add(bound)) }) {
		t.Fatalf("with the cleanup held, the fake clock holds the deadlines %v, none within %v of its moment %v: the cleanup waits on a transport that passes nothing with no bound of %v", armed, bound, now, bound)
	}
	fake.Advance(bound)
	diagnoses := testwait.Receive(t, "diagnoseHolders to return once the fake clock has passed its cleanup's bound", done)
	// The forwarder is released by its own cleanup, which runs after this check, so a forwarder
	// still holding the bytes of the rollback is one this call never waited for.
	if !forwarder.holding() {
		t.Fatalf("diagnoseHolders returned and the forwarder had swallowed nothing: the cleanup was never held open, so this row says nothing about its bound")
	}
	want := fmt.Sprintf("diagnosis of pid %d, read when refused: ", pid)
	if len(diagnoses) != 1 || !strings.HasPrefix(diagnoses[0], want) {
		t.Fatalf("diagnoseHolders returned %q, want one diagnosis starting %q", diagnoses, want)
	}
}

// Exec reads a migration as libpg_query reads it, whatever the runner's connection carries, because
// it sets the text settings (textSettings) transaction-local before the migration runs. Each row
// gives the runner's connection one setting at a value libpg_query does not read under: a session
// SET, which an earlier migration can leave on a pooled connection, a connection option, or a
// database default. The row's migration is one insert of one string constant to libpg_query, and
// under that setting Postgres reads it as two inserts, or refuses it. Each row applies the
// migration through Exec in a transaction and commits, then reads the table on a connection of
// its own in UTF-8: it must hold one row, the constant libpg_query read. A connection left in SJIS
// cannot read Á back, so the runner's connection does not read the table. The runner's
// connection must still carry the row's setting after the commit, since Exec's settings end with
// its transaction.
func TestExecReadsAMigrationUnderItsTextSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// libpg_query reads each text below as one insert of the one constant after it. Under
	// standard_conforming_strings off, \' escapes the quote after it: 'a\'' is a', and the rest of
	// the text is a second insert and a comment.
	const backslashBeforeQuote = `insert into r values ('a\'');insert into r values ($$x$$);--')`
	const backslashBeforeQuoteValue = `a\');insert into r values ($$x$$);--`
	// Under client_encoding SJIS, the second byte of Á (C3 81 in UTF-8) and the backslash after it
	// are one character, so the backslash escapes nothing and the quote after it ends the literal.
	const backslashAfterNonASCII = `insert into r values (E'Á\');insert into r values ($$x$$);--')`
	const backslashAfterNonASCIIValue = `Á');insert into r values ($$x$$);--`
	// Under backslash_quote off, Postgres refuses the \' (SQLSTATE 22P06).
	const escapedQuote = `insert into r values (E'a\'')`
	const escapedQuoteValue = `a'`
	// sessionSet connects to url and runs set on the connection, for the session.
	sessionSet := func(set string) func(*testing.T, string) *pgx.Conn {
		return func(t *testing.T, url string) *pgx.Conn {
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, set); err != nil {
				t.Fatalf("%s: %v", set, err)
			}
			return conn
		}
	}
	for _, row := range []struct {
		name string
		// runner connects to the row's database, which url names, and gives the connection the
		// row's setting.
		runner func(t *testing.T, url string) *pgx.Conn
		// setting is the setting the row changes, and value its value on the runner's connection.
		setting, value string
		// want is the one constant libpg_query reads in sql.
		sql, want string
	}{
		{"a session set of standard_conforming_strings off", sessionSet("set standard_conforming_strings = off"), "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a connection option of standard_conforming_strings off", func(t *testing.T, url string) *pgx.Conn {
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			config.RuntimeParams["options"] = "-c standard_conforming_strings=off"
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatalf("connect with standard_conforming_strings off: %v", err)
			}
			t.Cleanup(func() { conn.Close(context.Background()) })
			return conn
		}, "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a database default of standard_conforming_strings off", func(t *testing.T, url string) *pgx.Conn {
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			if _, err := connect(t, ctx, url).Exec(ctx, "alter database "+pgx.Identifier{config.Database}.Sanitize()+" set standard_conforming_strings = off"); err != nil {
				t.Fatalf("set the database's default: %v", err)
			}
			return connect(t, ctx, url)
		}, "standard_conforming_strings", "off", backslashBeforeQuote, backslashBeforeQuoteValue},
		{"a session set of client_encoding SJIS", sessionSet("set client_encoding = 'SJIS'"), "client_encoding", "SJIS", backslashAfterNonASCII, backslashAfterNonASCIIValue},
		{"a session set of backslash_quote off", sessionSet("set backslash_quote = off"), "backslash_quote", "off", escapedQuote, escapedQuoteValue},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := parseTree(row.sql)
			if err != nil {
				t.Fatalf("libpg_query refused %q: %v", row.sql, err)
			}
			statements, ok := statementsOf(row.sql, tree)
			if !ok || len(statements) != 1 {
				t.Fatalf("libpg_query read %d statements (ok %v), want one", len(statements), ok)
			}
			var parsed []string
			stringConstants(statements[0], &parsed)
			if !reflect.DeepEqual(parsed, []string{row.want}) {
				t.Fatalf("libpg_query read the string constants %q, want %q", parsed, row.want)
			}

			url := testpg.URL(t)
			readerConfig, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatalf("parse the test database's URL: %v", err)
			}
			readerConfig.RuntimeParams["client_encoding"] = "UTF8"
			reader, err := pgx.ConnectConfig(ctx, readerConfig)
			if err != nil {
				t.Fatalf("connect the reader: %v", err)
			}
			t.Cleanup(func() { reader.Close(context.Background()) })
			if _, err := reader.Exec(ctx, "create table r (v text)"); err != nil {
				t.Fatal(err)
			}

			runner := row.runner(t, url)
			carries := func(when string) {
				t.Helper()
				var value string
				if err := runner.QueryRow(ctx, "select current_setting($1)", row.setting).Scan(&value); err != nil || value != row.value {
					t.Fatalf("%s, the runner's connection has %s = %q, %v; want %q", when, row.setting, value, err, row.value)
				}
			}
			carries("before Exec")
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := Exec(ctx, tx, Migration{Version: 1, Name: "0001_r.up.sql", SQL: row.sql}, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			carries("after the commit")

			rows, err := reader.Query(ctx, "select v from r")
			if err != nil {
				t.Fatal(err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, parsed) {
				t.Fatalf("r holds %q, want %q, the one constant libpg_query read", stored, parsed)
			}
		})
	}
}

// Exec resolves a migration's names under the values that RESET gives session_authorization,
// role and search_path (resetSettings), whatever the runner's
// connection carries. An earlier migration can leave each of them changed on a pooled connection,
// by a session SET or through stored code that calls set_config, and a name can then resolve to
// another object: search_path lists the schemas a lookup searches, "$user"
// in it names the schema of the session user, and the current user's privileges decide which
// schemas a lookup can use. Each row changes one or all three for the session of the runner's
// connection: a SET of search_path, a SET ROLE, and a superuser's SET SESSION AUTHORIZATION to
// another role. The last row signs in as a login that is no superuser and makes the first two,
// as a deployment's login can. The row's migration writes the search_path, current_user and
// session_user it runs under into public.seen, and seen must hold the values that the connection
// read when it was new, before the row's SETs: the values that RESET gives. The connection must
// still carry the row's settings after the commit, since Exec's settings end with its
// transaction. Postgres lets only a session whose login is a superuser set session
// authorization, so the server is asked whether the test database's login is one (rolsuper), and
// the two rows that set it skip when it is not, except on GitHub Actions, where they fail
// (testdb.SkipOutsideCI).
func TestExecResolvesNamesUnderTheValuesResetGives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	admin := connect(t, ctx, url)
	var superuser bool
	if err := admin.QueryRow(ctx, "select rolsuper from pg_roles where rolname = session_user").Scan(&superuser); err != nil {
		t.Fatalf("ask the server whether the test database's login is a superuser: %v", err)
	}
	// A role spans the cluster that every test shares, so each role takes the name of the test's
	// own database, which is random. other and login are members of group. login signs in with a
	// password, as a deployment's login does. The test database's own login is granted group with
	// SET, for the row whose runner signs in as it and sets the role: a login that is no superuser
	// but creates roles (CREATEROLE) is given ADMIN alone on a role it creates (Postgres 16 and
	// later), which lets it grant that role but not set it.
	group, other, login := config.Database+"_group", config.Database+"_other", config.Database+"_login"
	if _, err := admin.Exec(ctx, "create role "+group+"; create role "+other+" in role "+group+"; create role "+login+" login password 'exec-test' in role "+group+"; "+
		"grant "+group+" to current_user with set true; "+
		"create schema x; create table seen (search_path text, current_user_name text, session_user_name text); grant insert on seen to public"); err != nil {
		t.Fatal(err)
	}
	// Registered before any runner connects, so every runner's connection closes first.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+other+", "+login+", "+group); err != nil {
			t.Errorf("drop the test's roles: %v", err)
		}
	})
	type names struct{ searchPath, currentUser, sessionUser string }
	read := func(t *testing.T, conn *pgx.Conn) names {
		t.Helper()
		var got names
		if err := conn.QueryRow(ctx, "select current_setting('search_path'), current_user::text, session_user::text").Scan(&got.searchPath, &got.currentUser, &got.sessionUser); err != nil {
			t.Fatalf("read search_path, current_user and session_user: %v", err)
		}
		return got
	}
	for _, row := range []struct {
		name string
		// user is the login the runner's connection signs in as, "" for the test database's own.
		user string
		set  string
		// superuser is whether set needs the runner's login to be a superuser.
		superuser bool
	}{
		{"a session set of search_path", "", "set search_path = x", false},
		{"a set role", "", "set role " + group, false},
		{"a set session authorization", "", "set session authorization " + other, true},
		{"all three", "", "set session authorization " + other + "; set role " + group + "; set search_path = x", true},
		{"a set role and a set of search_path on a login that is no superuser", login, "set role " + group + "; set search_path = x", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.superuser && !superuser {
				testdb.SkipOutsideCI(t, "%q needs the test database's login, %s, to be a superuser, which the server says it is not (rolsuper): Postgres lets only a superuser's session set session authorization", row.set, config.User)
			}
			runnerConfig := config.Copy()
			if row.user != "" {
				runnerConfig.User, runnerConfig.Password = row.user, "exec-test"
			}
			runner, err := pgx.ConnectConfig(ctx, runnerConfig)
			if err != nil {
				t.Fatalf("connect the runner: %v", err)
			}
			t.Cleanup(func() { runner.Close(context.Background()) })
			reset := read(t, runner)
			if _, err := runner.Exec(ctx, row.set); err != nil {
				t.Fatalf("%s: %v", row.set, err)
			}
			changed := read(t, runner)
			if changed == reset {
				t.Fatalf("%s changed none of search_path, current_user and session_user (%+v), so the row proves nothing", row.set, changed)
			}
			tx, err := runner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := Exec(ctx, tx, Migration{Version: 1, Name: "0001_seen.up.sql", SQL: "insert into public.seen select current_setting('search_path'), current_user, session_user"}, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if after := read(t, runner); after != changed {
				t.Fatalf("after the commit the runner's connection has %+v, want %+v, as the row set it", after, changed)
			}
			var seen names
			if err := admin.QueryRow(ctx, "delete from seen returning search_path, current_user_name, session_user_name").Scan(&seen.searchPath, &seen.currentUser, &seen.sessionUser); err != nil {
				t.Fatalf("read what the migration ran under: %v", err)
			}
			if seen != reset {
				t.Errorf("the migration ran under %+v, want %+v, the values that RESET gives", seen, reset)
			}
		})
	}
}

// triggerMigration is a transactional migration that creates a no-op trigger on table under its
// own lock_timeout of 500 ms, shorter than deadlock_timeout, as 0066's statements wait: create
// trigger takes SHARE ROW EXCLUSIVE on table, which an autovacuum blocks, so the runner
// first-locks table. Its statements wait triggerMigrationWait, under deadlock_timeout, so a first
// lock bounded by that wait in place of FirstLockTimeout never outlasts the deadlock detector's
// pass (TestAFirstLockOutwaitsAHolderThatEndsWithinItsRetries reads that difference).
const triggerMigrationWait = 500 * time.Millisecond

func triggerMigration(table string) Migration {
	return Migration{
		Version: 1,
		Name:    "0001_" + table + "_trigger.up.sql",
		SQL: fmt.Sprintf(`set local lock_timeout = '%[2]dms';
create or replace function %[1]s_noop() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger %[1]s_noop_trg after insert on %[1]s for each statement execute function %[1]s_noop();`, table, triggerMigrationWait.Milliseconds()),
	}
}

// threeAttempts is a RetryBudget under which a retry on a clocktest.Fake makes three attempts of a
// step whose every attempt times out: the pauses after the first two, 2 s and 4 s, bring the
// third attempt's start to 6 s, within it, and the third's pause of 8 s would start a fourth at
// 14 s, past it. The 4 s on either side leave room for what the attempts themselves move the fake,
// as a test that moves it to a lock watch's tick in each attempt does. Under production's
// LockTimeoutRetryBudget such a test would move its fake through some twenty pauses.
const threeAttempts = 10 * time.Second

// retryExec applies migration on runner through locking's RetryLockTimeouts on a goroutine
// (goUntilCleanup), each attempt in a transaction of its own. done carries what RetryLockTimeouts
// returns, and attemptEnded receives once for each attempt that failed, once that attempt has
// returned, its lock watch's stop and its rollback included; RetryLockTimeouts diagnoses the
// attempt's holders after that, before it arms its pause. attemptEnded's buffer holds three, the
// attempts a Locking whose RetryBudget is threeAttempts makes; a caller whose budget allows more
// reads each attempt's end as it comes, and a send that no reader takes ends at ctx's end.
func retryExec(t testing.TB, ctx context.Context, locking Locking, runner *pgx.Conn, migration Migration) (done <-chan error, attemptEnded <-chan struct{}) {
	t.Helper()
	failed := make(chan struct{}, 3)
	done = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
				return locking.Exec(ctx, tx, migration, nil)
			})
			if err != nil {
				select {
				case failed <- struct{}{}:
				case <-ctx.Done():
				}
			}
			return err
		})
	})
	return done, failed
}

// retriesPastTheGiveUp is a RetryBudget no run of a test reaches: its own give-up (testwait) ends
// the retries first. A test that advances every pause on a fake clock and ends its loop at that
// give-up takes it, so no count of attempts bounds what the test can wait for.
const retriesPastTheGiveUp = 1000 * time.Hour

// An autovacuum-like holder (SHARE UPDATE EXCLUSIVE, the lock a routine autovacuum takes) on a
// table a migration touches that releases within the runner's first-lock retry budget is
// outwaited even when the migration sets its own 500 ms lock_timeout for its statements. The
// holder is released once the test sees an attempt's first lock still waiting for it past
// deadlock_timeout (SHARE UPDATE EXCLUSIVE on held, not granted, waiting longer than that
// setting): the first lock then takes the table, and the migration applies its trigger and
// commits. A runner without a first lock never waits in that mode, so the holder is never
// released and every attempt's 500 ms statement wait times out; so does a first lock bounded by
// the migration's own wait rather than FirstLockTimeout, which is why the wait must outlast
// deadlock_timeout, the reason FirstLockTimeout is 2 s.
//
// The reading is of Postgres's own clock, not the test's: the wait it reads either outlasted
// deadlock_timeout or did not, whatever the machine was doing. No verdict reads how long anything
// took here, and no span the test chose bounds what it waits for. The window in which a reading
// can see such a wait is FirstLockTimeout less deadlock_timeout, 1 s on a server at its defaults,
// which a loaded machine can pass between two readings of pg_locks; the retries
// are therefore not three but as many as the test's own give-up allows (retriesPastTheGiveUp),
// and the loop ends at that give-up. The retry pauses are advanced on a fake clock once each
// attempt has returned, so those attempts spend no real time beyond their waits.
func TestAFirstLockOutwaitsAHolderThatEndsWithinItsRetries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table held in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	runnerPID := runner.PgConn().PID()
	// The row reads a wait that outlasted deadlock_timeout but not FirstLockTimeout, so a server
	// whose deadlock_timeout falls outside that range cannot answer what the row asks: it would
	// run to its give-up, or stop catching a first lock bounded by the migration's own wait.
	// current_setting gives the value with its unit ("1s"), which Postgres itself parses as an
	// interval; Go's ParseDuration does not take every form of it.
	var deadlockTimeoutMS int64
	if err := observer.QueryRow(ctx, `select (extract(epoch from current_setting('deadlock_timeout')::interval) * 1000)::bigint`).Scan(&deadlockTimeoutMS); err != nil {
		t.Fatal(err)
	}
	deadlockTimeout := time.Duration(deadlockTimeoutMS) * time.Millisecond
	if deadlockTimeout <= triggerMigrationWait || deadlockTimeout >= FirstLockTimeout {
		t.Fatalf("this server's deadlock_timeout is %s; this row needs one longer than the migration's own wait (%s) and shorter than FirstLockTimeout (%s), the window in which a first lock's wait can be read", deadlockTimeout, triggerMigrationWait, FirstLockTimeout)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	done, attemptEnded := retryExec(t, ctx, Locking{RetryBudget: retriesPastTheGiveUp, Clock: fake}, runner, triggerMigration("held"))
	// firstLockWaits reports whether the runner's first lock on held has waited past
	// deadlock_timeout. pg_locks.waitstart is when the wait began, on Postgres's clock. Past the
	// test's give-up the read itself fails, and the wait that called it gives up naming what it
	// waited for, so the read reports no wait rather than failing the test with its own error.
	firstLockWaits := func() bool {
		var waiting bool
		if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks
			where pid = $1 and relation = 'held'::regclass and mode = 'ShareUpdateExclusiveLock'
			and not granted and clock_timestamp() - waitstart > current_setting('deadlock_timeout')::interval)`, runnerPID).Scan(&waiting); err != nil {
			if ctx.Err() != nil {
				return false
			}
			t.Fatal(err)
		}
		return waiting
	}
	released := false
	var runErr error
	// pause is the pause RetryLockTimeouts arms after the attempt the loop is in, stepped as it
	// steps it (nextPause): 2 s, 4 s, 8 s, then 10 s.
	pause := LockTimeoutRetryPause
	for n := 1; ; n++ {
		// Each attempt ends in one of two ways: RetryLockTimeouts returns, or the attempt fails
		// and RetryLockTimeouts arms its pause on the fake. The holder is released once an
		// attempt's first lock has waited past deadlock_timeout, which may be this attempt or a
		// later one; where no attempt's wait is ever seen, this wait gives up at the test's own
		// give-up and its last reading says so, so no count of attempts ends the loop.
		returned := false
		testwait.Until(t, fmt.Sprintf("attempt %d to end, or RetryLockTimeouts to return", n), func() (string, bool) {
			select {
			case runErr = <-done:
				returned = true
				return "returned", true
			case <-attemptEnded:
				return "ended", true
			default:
			}
			if !released && firstLockWaits() {
				released = true
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if released {
				return "the holder released, the attempt running", false
			}
			return "no first lock seen waiting past deadlock_timeout", false
		})
		if returned {
			break
		}
		awaitRetryPause(t, fake, done, fmt.Sprintf("the pause after attempt %d", n), fake.Now().Add(pause))
		fake.Advance(pause)
		pause = nextPause(pause)
	}
	if !released {
		t.Fatalf("no attempt's first lock was seen waiting for the holder past deadlock_timeout, so the holder was never released; RetryLockTimeouts + Exec = %v", runErr)
	}
	if runErr != nil {
		t.Fatalf("RetryLockTimeouts + Exec = %v, want nil once the autovacuum-like holder was released during an attempt's first-lock wait", runErr)
	}
	var triggerExists bool
	if err := runner.QueryRow(ctx, `select exists(select 1 from pg_trigger where tgname = 'held_noop_trg' and tgrelid = 'held'::regclass)`).Scan(&triggerExists); err != nil {
		t.Fatal(err)
	}
	if !triggerExists {
		t.Error("held_noop_trg does not exist after RetryLockTimeouts returned nil")
	}
}

// An autovacuum-like holder (SHARE UPDATE EXCLUSIVE) that outlasts every attempt fails
// RetryLockTimeouts with a *LockTimeoutError after three attempts, under a RetryBudget of
// threeAttempts, pausing with doubling pauses on the Locking's Clock, and its error names the first
// lock's timeout (2 s, not the runner's 5 s LockTimeout) and, where the last attempt's lock watch
// read the wait, the table the first lock waited for and the holder (pid and session metadata, with
// its diagnosis).
//
// Postgres ends each attempt's first lock at 2 s on the wall clock, and the watch can name the wait
// only from a reading that returned inside that window. The row does not require one: on a loaded
// database the watch's query can take longer, and the error then says the watch did not see which
// lock, as LockTimeoutError documents. The row reads instead whether a reading returned the wait,
// from a trace of the watch's connections (lockWaitReadings), and requires the error to name the
// wait exactly where one did; where none did, the watch's error must be none, since a reading the
// watch's stop cancels is dropped with no error. The connections are opened before the run
// (preOpenedWatchConn), so no dial falls inside the window. The observer's own read of pg_locks
// can land after the window too, so each attempt's wait for it also ends with the attempt, and the
// row moves the fake to each tick the watch arms, up to firstLockTicks, so the watch reads as often
// as the database answers. Each attempt's watch must have armed its tick at the first lock's
// interval, which the row reads from the clock (timersOf): the watch arms it as its attempt starts,
// whatever the database's speed.
//
// Control: a watch that ticks hourly, so it arms no tick of the interval, fails the row; a watch
// whose reading never returns the wait (its trace counts none) is accepted, so a loaded database
// does not; and an observer whose poll straddles the attempt's end still passes, since the armed
// tick is read from the clock, not from when the poll looks.
func TestAFirstLockThatOutlastsEveryAttemptFailsNamingTableHolderAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table held (id integer)"); err != nil {
		t.Fatal(err)
	}
	holderConfig, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	holderConfig.RuntimeParams["application_name"] = "autovacuum_like_holder"
	holderConn, err := pgx.ConnectConfig(ctx, holderConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holderConn.Close(context.Background()) })
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table held in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	migration := triggerMigration("held")
	fake := clocktest.New(time.Unix(0, 0).UTC())
	readings := &lockWaitReadings{}
	watchConn := preOpenedWatchConn(t, ctx, url, 6, readings)
	timers := &timersOf{Fake: fake}
	done, attemptEnded := retryExec(t, ctx, Locking{RetryBudget: threeAttempts, Clock: timers, WatchConn: watchConn}, runner, migration)
	runnerPID := runner.PgConn().PID()
	tick := watchInterval(FirstLockTimeout)
	// returned says, for each attempt, how many readings of its lock watch returned the runner's
	// wait: an attempt's watch is stopped before the attempt returns, so the readings counted
	// between two attempts' ends are the later attempt's. The ticks each attempt's watch armed are
	// read from the clock (timersOf), whenever the row looks.
	var returned [3]int32
	for n := 1; n <= 3; n++ {
		returnedBefore := readings.returned.Load()
		// Wait until Postgres shows the runner queued on held, so that each reading after this one
		// can see the wait, or until the attempt ends: Postgres ends the first lock at 2 s on the
		// wall clock, and on a loaded database the observer's read can land after that.
		waited := testwait.Until(t, fmt.Sprintf("attempt %d to wait for a lock on held, or to end", n), func() (bool, bool) {
			// The attempt's end is read before the retry's return, which follows it (retryExec
			// signals each failed attempt as it returns), most closely after the last attempt.
			select {
			case <-attemptEnded:
				return false, true
			default:
			}
			select {
			case err := <-done:
				t.Fatalf("the retry returned before attempt %d waited: %v", n, err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = 'held'::regclass)`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})

		// Then move the fake to each tick the attempt's lock watch arms, up to firstLockTicks of
		// them, until the attempt ends: the watch reads as often as the database answers, while
		// Postgres holds the first lock's wait for its 2 s on the wall clock. A single reading moved
		// to once could land after that on a loaded database.
		ended := !waited
		for moved := 0; moved < firstLockTicks && !ended; moved++ {
			next := fake.Now().Add(tick)
			ended = testwait.Until(t, fmt.Sprintf("attempt %d's lock watch to arm its tick for %s, or the attempt to end", n, next.Format(time.RFC3339Nano)), func() (bool, bool) {
				select {
				case <-attemptEnded:
					return true, true
				default:
				}
				return false, slices.ContainsFunc(fake.Armed(), next.Equal)
			})
			if !ended {
				fake.Advance(tick)
			}
		}
		// Wait until attempt n (including its lock watch stop and its rollback) has returned; the
		// holder's diagnosis runs next, and then retryLockTimeouts arms its pause.
		if !ended {
			testwait.Receive(t, fmt.Sprintf("attempt %d to return", n), attemptEnded)
		}
		returned[n-1] = readings.returned.Load() - returnedBefore
		if n < 3 {
			pause := LockTimeoutRetryPause << (n - 1)
			awaitRetryPause(t, fake, done, fmt.Sprintf("the pause after attempt %d", n), fake.Now().Add(pause))
			fake.Advance(pause)
		}
	}
	err = testwait.Receive(t, "RetryLockTimeouts to give up after its last attempt", done)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError", err)
	}
	if want := "after 3 attempts: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error %q does not start with %q", err, want)
	}
	if timedOut.Timeout != FirstLockTimeout {
		t.Errorf("timedOut.Timeout = %v, want FirstLockTimeout (%v), not LockTimeout", timedOut.Timeout, FirstLockTimeout)
	}
	if !timedOut.FirstLock {
		t.Errorf("timedOut.FirstLock = false, want true")
	}
	for _, want := range []string{migration.Name, "(the first lock's " + FirstLockTimeout.String() + ")"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if made := timers.madeOf(tick); made != 3 {
		t.Errorf("the lock watches of the 3 attempts armed %d timers of the first lock's interval (%v), want one each: a watch arms its first tick as its attempt starts, whatever the database's speed", made, tick)
	}
	if returned[2] == 0 {
		requireNoWaitRead(t, timedOut, fmt.Sprintf("Postgres ended attempt 3's first lock (the first lock's %v, on the wall clock)", FirstLockTimeout))
		return
	}
	if timedOut.Wait == nil {
		t.Errorf("a reading of attempt 3's lock watch returned the runner's wait, and the error names none: %v", err)
		return
	}
	wants := []string{"ShareUpdateExclusiveLock on held "}
	if fromDequeueReading(timedOut.Wait, returned[2]) {
		t.Logf("attempt 3's one returning reading named the wait with no holder, as one taken as Postgres dequeued the runner does")
	} else {
		holderPID := fmt.Sprintf("pid %d", holderConn.PgConn().PID())
		wants = append(wants, holderPID, `application "autovacuum_like_holder"`, "diagnosis of "+holderPID)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// requireNoWaitRead asserts the LockTimeoutError of a watch on connections opened before the run,
// where no reading returned the runner's wait before the run's bound ended, which a loaded database
// can outlast: the error names no wait and no holder diagnosis, carries no watch error (a reading
// the watch's stop cancels is dropped with no error), and its text says the watch did not see which
// lock, as LockTimeoutError documents. before names the span the reading had to return within, for
// the log.
func requireNoWaitRead(t *testing.T, timedOut *LockTimeoutError, before string) {
	t.Helper()
	if timedOut.Wait != nil || timedOut.Diagnoses != nil {
		t.Errorf("the error's wait is %+v and its diagnoses %q, which no reading returned", timedOut.Wait, timedOut.Diagnoses)
	}
	if timedOut.WatchErr != nil {
		t.Errorf("the error names no wait, with watch error %v: a reading the watch's stop cancels is dropped with no error", timedOut.WatchErr)
	}
	if want := "the lock watch did not see which lock"; !strings.Contains(timedOut.Error(), want) {
		t.Errorf("error %q names no wait and lacks %q", timedOut, want)
	}
	t.Logf("the trace saw no reading return the wait before %s", before)
}

// fromDequeueReading reports whether wait is the one a single returning reading (returned) took as
// Postgres dequeued the waiter: pg_locks and pg_blocking_pids read the lock table in separate
// passes, so such a reading lists the ungranted lock with no blocker, and the watch keeps it
// (watch.observe). A loaded database makes a single reading more likely; where more readings
// returned the wait, the row that calls this requires the wait's holder named.
func fromDequeueReading(wait *LockWait, returned int32) bool {
	return wait != nil && len(wait.Holders) == 0 && returned == 1
}

// firstLockTicks is how many of its ticks a first-lock row moves an attempt's lock watch to, at
// most, while the attempt lasts: 5 of watchInterval(FirstLockTimeout), 0.4 s of the fake. So the
// third attempt starts at 6.8 s of the fake and a fourth would at 15.2 s, within and past
// threeAttempts' 10 s budget.
const firstLockTicks = 5

// timersOf is a fake that records the duration of each timer made through NewTimer, so a row can
// read that a lock watch armed its tick whenever the row looks: clock.NewTicker arms its first
// tick with NewTimer(interval) as the watch starts.
type timersOf struct {
	*clocktest.Fake
	mu   sync.Mutex
	made []time.Duration
}

func (c *timersOf) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	c.made = append(c.made, d)
	c.mu.Unlock()
	return c.Fake.NewTimer(d)
}

// madeOf is how many timers of d were made through NewTimer.
func (c *timersOf) madeOf(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, made := range c.made {
		if made == d {
			n++
		}
	}
	return n
}

// lockWaitReadings counts the lock watch's readings that returned a wait: lockWaitQuery's rows
// closed with no error and one row. A reading returns a row only while the backend it reads is
// queued on an ungranted lock, and every such Scan reaches watch.observe, so a counted reading is
// one the error can name. It counts lockWaitQuery alone, not a run's cutting query (cancelWaitQuery);
// none of the rows that use it runs under a cut (budgetCut is off without ForRun).
type lockWaitReadings struct{ returned atomic.Int32 }

func (r *lockWaitReadings) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (r *lockWaitReadings) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(tracedSQLKey{}).(string); sql == lockWaitQuery && data.Err == nil && data.CommandTag.RowsAffected() == 1 {
		r.returned.Add(1)
	}
}

// preOpenedWatchConn is a Locking.WatchConn that gives connections to url opened before the run, n
// of them, and dials a fresh one once they are used up, each traced by tracer: a dial on a loaded
// database can take most of the first lock's lock_timeout, which Postgres enforces on the wall
// clock. The n opened cover the watch and the diagnosis of each attempt the row reaches, so no dial
// falls inside the window; a fallback dial, past them, does, but the rows accept a reading that
// never returned, so it is harmless. The watch and the diagnosis close each connection they are
// given; the ones never given close at t's end.
func preOpenedWatchConn(t *testing.T, ctx context.Context, url string, n int, tracer pgx.QueryTracer) func(context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.Tracer = tracer
	opened := make(chan *pgx.Conn, n)
	t.Cleanup(func() {
		for {
			select {
			case conn := <-opened:
				conn.Close(context.Background())
			default:
				return
			}
		}
	})
	for range n {
		conn, err := pgx.ConnectConfig(ctx, config.Copy())
		if err != nil {
			t.Fatal(err)
		}
		opened <- conn
	}
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		select {
		case conn := <-opened:
			return conn, func() {}, nil
		default:
		}
		conn, err := pgx.ConnectConfig(ctx, config.Copy())
		return conn, func() {}, err
	}
}

// A concurrent user write is never blocked or cancelled by the runner's first lock: SHARE UPDATE
// EXCLUSIVE does not conflict with ROW EXCLUSIVE. Here a user write inserts into a_written and
// stays open while an autovacuum-like holder holds b_held, which keeps the runner in its first
// lock right after it took a_written's (firstLockNames' sorted order). (a) pg_locks shows both
// locks granted on a_written at once. (b) A new write on another connection, in a transaction of
// its own under a lock_timeout of 1 s, inserts into a_written and commits while the runner holds
// its first lock, so that lock neither held it up for a second nor cancelled it. The first write
// then commits, and once b_held is released (c) the migration applies, both triggers exist and
// both writes' rows are committed.
//
// The control is the same test with a first lock that conflicts with ROW EXCLUSIVE, SHARE ROW
// EXCLUSIVE (Locking's firstLockMode), where each step fails: (a) the runner's lock on a_written is
// not granted beside the first write but waits for it (pg_blocking_pids), and (b) the new write
// waits behind that request (pg_blocking_pids names the runner) or is cancelled at its 1 s
// lock_timeout. The new write's transaction begins and sets its lock_timeout before the runner
// starts, so its insert is sent as soon as (a) holds, inside the 2 s the runner's request waits.
// The control then ends both writes and the holder and waits for the runner to return, whatever
// it returns.
func TestAUserWriteIsNeverCancelledByTheFirstLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// mode is the mode of the runner's first lock (Locking's firstLockMode), empty for
		// production's share update exclusive.
		mode string
		// conflicts says mode conflicts with the writes' ROW EXCLUSIVE: the row is the control.
		conflicts bool
	}{
		{"share update exclusive, production's first lock", "", false},
		{"control: a first lock in share row exclusive mode", "share row exclusive", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			url := testpg.URL(t)
			runner := connect(t, ctx, url)
			observer := connect(t, ctx, url)
			if _, err := runner.Exec(ctx, "create table a_written (id integer); create table b_held (id integer)"); err != nil {
				t.Fatal(err)
			}
			writerConn := connect(t, ctx, url)
			writer, err := writerConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
			if _, err := writer.Exec(ctx, "insert into a_written (id) values (1)"); err != nil {
				t.Fatal(err)
			}
			holderConn := connect(t, ctx, url)
			holder, err := holderConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, "lock table b_held in share update exclusive mode"); err != nil {
				t.Fatal(err)
			}
			// The new write's transaction, which locks no table until its insert.
			newWriterConn := connect(t, ctx, url)
			newWriter, err := newWriterConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = newWriter.Rollback(context.Background()) })
			if _, err := newWriter.Exec(ctx, "set local lock_timeout = '1s'"); err != nil {
				t.Fatal(err)
			}
			migration := Migration{
				Version: 1,
				Name:    "0001_two_triggers.up.sql",
				SQL: `set local lock_timeout = '500ms';
create or replace function touched_noop() returns trigger language plpgsql as $$ begin return new; end $$;
create trigger a_written_noop after insert on a_written for each statement execute function touched_noop();
create trigger b_held_noop after insert on b_held for each statement execute function touched_noop();`,
			}
			fake := clocktest.New(time.Unix(0, 0).UTC())
			done, attemptEnded := retryExec(t, ctx, Locking{RetryBudget: threeAttempts, Clock: fake, firstLockMode: row.mode}, runner, migration)
			// Advance each retry pause once its attempt has returned, so a run whose first lock
			// times out fails quickly instead of waiting on the fake clock. The advancer moves the
			// fake to the pause's own moment and to no other timer's.
			stopAdvancing := make(chan struct{})
			advancerDone := make(chan struct{})
			go func() {
				defer close(advancerDone)
				for failed := 0; failed < 2; {
					select {
					case <-stopAdvancing:
						return
					case <-attemptEnded:
						failed++
						due := fake.Now().Add(LockTimeoutRetryPause << (failed - 1))
						for !slices.ContainsFunc(fake.Armed(), due.Equal) {
							select {
							case <-stopAdvancing:
								return
							case <-time.After(5 * time.Millisecond):
							}
						}
						fake.Set(due)
					}
				}
			}()
			t.Cleanup(func() {
				close(stopAdvancing)
				<-advancerDone
			})
			runnerPID := runner.PgConn().PID()
			writerPID := writerConn.PgConn().PID()
			if row.conflicts {
				// (a) The runner's SHARE ROW EXCLUSIVE on a_written waits for the writer's ROW
				// EXCLUSIVE.
				testwait.Until(t, "the runner's SHARE ROW EXCLUSIVE first lock on a_written to wait for the writer's ROW EXCLUSIVE", func() (bool, bool) {
					select {
					case err := <-done:
						t.Fatalf("the runner returned before its SHARE ROW EXCLUSIVE first lock was seen waiting for the writer's ROW EXCLUSIVE: %v", err)
					default:
					}
					var waits bool
					err := observer.QueryRow(ctx, `select
						exists(select 1 from pg_locks where pid = $1 and relation = 'a_written'::regclass and mode = 'ShareRowExclusiveLock' and not granted)
						and $2 = any(pg_blocking_pids($1))`,
						runnerPID, writerPID).Scan(&waits)
					if err != nil {
						t.Fatal(err)
					}
					return waits, waits
				})
			} else {
				// (a) The runner's SHARE UPDATE EXCLUSIVE on a_written is granted while the writer's
				// ROW EXCLUSIVE on a_written is still granted.
				testwait.Until(t, "the runner's SHARE UPDATE EXCLUSIVE and the writer's ROW EXCLUSIVE both granted on a_written", func() (bool, bool) {
					select {
					case err := <-done:
						t.Fatalf("the runner returned before its SHARE UPDATE EXCLUSIVE first lock was granted alongside the writer's ROW EXCLUSIVE: %v", err)
					default:
					}
					var bothGranted bool
					err := observer.QueryRow(ctx, `select
						exists(select 1 from pg_locks where pid = $1 and relation = 'a_written'::regclass and mode = 'ShareUpdateExclusiveLock' and granted)
						and exists(select 1 from pg_locks where pid = $2 and relation = 'a_written'::regclass and mode = 'RowExclusiveLock' and granted)`,
						runnerPID, writerPID).Scan(&bothGranted)
					if err != nil {
						t.Fatal(err)
					}
					return bothGranted, bothGranted
				})
			}
			// (b) A write that arrives once (a) holds, on another connection and in a transaction of
			// its own, inserts into a_written.
			inserted := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				_, err := newWriter.Exec(ctx, "insert into a_written (id) values (2)")
				return err
			})
			if row.conflicts {
				newWriterPID := newWriterConn.PgConn().PID()
				returned := false
				verdict := testwait.Until(t, "the new write to wait behind the runner's SHARE ROW EXCLUSIVE first lock or be cancelled at its lock_timeout", func() (string, bool) {
					select {
					case err := <-inserted:
						returned = true
						var pgErr *pgconn.PgError
						if !errors.As(err, &pgErr) || pgErr.Code != lockNotAvailable {
							t.Fatalf("the new write's insert returned %v, want it to wait behind the runner's SHARE ROW EXCLUSIVE first lock or be cancelled with SQLSTATE %s", err, lockNotAvailable)
						}
						return "cancelled at its lock_timeout", true
					default:
					}
					var blocked bool
					if err := observer.QueryRow(ctx, "select $1 = any(pg_blocking_pids($2))", runnerPID, newWriterPID).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					return "waiting behind the runner", blocked
				})
				t.Logf("the new write was %s", verdict)
				if !returned {
					t.Logf("the new write's insert returned %v", testwait.Receive(t, "the new write's insert to return", inserted))
				}
				for _, tx := range []pgx.Tx{newWriter, writer, holder} {
					if err := tx.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				t.Logf("with both writes and the holder ended, the runner returned %v", testwait.Receive(t, "RetryLockTimeouts to return", done))
				return
			}
			if err := testwait.Receive(t, "the new write's insert to return", inserted); err != nil {
				t.Fatalf("a new user write while the runner holds its first lock failed: %v", err)
			}
			if err := newWriter.Commit(ctx); err != nil {
				t.Fatalf("a new user write's commit while the runner holds its first lock failed: %v", err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("user write commit failed: %v", err)
			}
			// Release the autovacuum-like holder on b_held so the runner's first lock finishes and
			// the migration applies.
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release b_held holder: %v", err)
			}
			// (c) The migration applies and its effect exists.
			if err := testwait.Receive(t, "RetryLockTimeouts + Exec to apply the migration", done); err != nil {
				t.Fatalf("RetryLockTimeouts + Exec = %v, want nil", err)
			}
			var triggerCount int
			if err := observer.QueryRow(ctx, `select count(*) from pg_trigger where tgname in ('a_written_noop', 'b_held_noop')`).Scan(&triggerCount); err != nil {
				t.Fatal(err)
			}
			if triggerCount != 2 {
				t.Errorf("found %d of 2 triggers after migration applied", triggerCount)
			}
			var writtenCount int
			if err := observer.QueryRow(ctx, `select count(*) from a_written`).Scan(&writtenCount); err != nil {
				t.Fatal(err)
			}
			if writtenCount != 2 {
				t.Errorf("a_written has %d rows, want 2, one committed by each user write", writtenCount)
			}
		})
	}
}

// The runner's first lock takes each table whose autovacuum can hold up a statement that does not
// name the table (firstLockNames): a plain drop index locks its index's table ACCESS EXCLUSIVE, an
// alter index … set (fastupdate = …) locks its GIN index ACCESS EXCLUSIVE, which waits for the ROW
// EXCLUSIVE a vacuum of the table holds on the index, and a drop table locks each table its foreign
// keys reference ACCESS EXCLUSIVE as it drops them. Each row applies the migration with Exec in a
// transaction and reads, before its rollback, the tables its backend holds SHARE UPDATE EXCLUSIVE
// on, which only the first lock takes: the index's table in the two index rows, and the dropped
// table and the table it references in the other.
func TestTheFirstLockTakesTheTablesADropIndexAndADropTableLockWithoutNamingThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fixture, sql string
		// want names the tables the first lock takes.
		want []string
	}{
		{"a plain drop index", "create table things (id integer, kind text); create index things_kind on things (kind)",
			"drop index things_kind;", []string{"things"}},
		{"an alter index set (fastupdate = off) on a GIN index", "create table things (id integer, words tsvector); create index things_words on things using gin (words)",
			"alter index things_words set (fastupdate = off);", []string{"things"}},
		{"a drop table", "create table parents (id integer primary key); create table children (id integer, parent integer references parents)",
			"drop table children;", []string{"children", "parents"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, row.fixture); err != nil {
				t.Fatal(err)
			}
			var want []uint32
			if err := conn.QueryRow(ctx, "select array_agg(c.oid order by c.oid) from pg_class c where c.oid in (select to_regclass(u.name)::oid from unnest($1::text[]) as u(name))", row.want).Scan(&want); err != nil {
				t.Fatal(err)
			}
			migration := Migration{Version: 1, Name: "0001_drop.up.sql", SQL: row.sql}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := (Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}).Exec(ctx, tx, migration, nil); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var locked []uint32
			if err := tx.QueryRow(ctx, `select coalesce(array_agg(relation order by relation), '{}') from pg_locks
				where pid = pg_backend_pid() and locktype = 'relation' and mode = 'ShareUpdateExclusiveLock'`).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(locked, want) {
				t.Errorf("the runner's first lock took SHARE UPDATE EXCLUSIVE on the tables %v, want %v (%v)", locked, want, row.want)
			}
		})
	}
}

// A session of another role shows its pid, role and application, and Postgres hides its state
// and transaction age from a role without pg_read_all_stats; the report says each is hidden
// rather than printing an empty field. A session that is idle and shows no transaction start was
// in no transaction, and says so rather than that its age is hidden; one whose state says it is in
// a transaction or running and that shows none (a WAL sender, whose transaction start Postgres
// never records) has an age the runner cannot see, and says that. A transaction's age is printed
// as Postgres measured it, to the microsecond, never rounded.
func TestSessionStringSaysWhatPostgresHides(t *testing.T) {
	t.Parallel()
	age := 59*time.Second + 500123*time.Microsecond
	for session, want := range map[Session]string{
		{PID: 79, User: "other"}: `pid 79 (user other, application "", state not visible, transaction age not visible)`,
		{PID: 464}:               `pid 464 (user not visible, application "", state not visible, transaction age not visible)`,
		{PID: 85, User: "dispatch", State: "idle"}:                               `pid 85 (user dispatch, application "", idle, in no transaction when read)`,
		{PID: 82, User: "dispatch", State: "disabled"}:                           `pid 82 (user dispatch, application "", disabled, transaction age not visible)`,
		{PID: 86, User: "dispatch", State: "idle in transaction"}:                `pid 86 (user dispatch, application "", idle in transaction, transaction age not visible)`,
		{PID: 87, User: "dispatch", State: "active"}:                             `pid 87 (user dispatch, application "", active, transaction age not visible)`,
		{PID: 80, User: "dispatch", State: "idle in transaction", XactAge: &age}: `pid 80 (user dispatch, application "", idle in transaction, transaction open 59.500123s)`,
	} {
		if got := session.String(); got != want {
			t.Errorf("Session.String() = %q, want %q", got, want)
		}
	}
}

// Postgres hides a session's query from a role that may not see it by answering the placeholder
// <insufficient privilege> rather than null, as it does for every other column of that session,
// so the diagnosis says the query is not visible for both - the three ways a statement can be
// unreadable read alike. No value is involved: the placeholder holds no literal, number or
// comment for the redactor to take out. A query that is visible is printed only as redactedQuery
// leaves it, quoted.
func TestHolderDiagnosisSaysAQueryItMayNotSeeIsNotVisible(t *testing.T) {
	t.Parallel()
	hidden := "<insufficient privilege>"
	shown := "select 'ghp_SECRET' from asks where id = 42"
	for name, tc := range map[string]struct {
		query *string
		want  string
	}{
		"null, as Postgres answers for a session that has ended": {nil, "not visible"},
		"the placeholder, for a session the role may not see":    {&hidden, "not visible"},
		"a query the role may see":                               {&shown, `"select ? from asks where id = ?"`},
	} {
		if got := visibleQuery(tc.query); got != tc.want {
			t.Errorf("%s: visibleQuery() = %q, want %q", name, got, tc.want)
		}
	}
}

// The diagnosis of a timed-out attempt's lock holders runs after the attempt's transaction has
// rolled back and any session-level lock around it has been released (DiagnoseLockTimeout), never
// while the attempt still holds them open. Here a migration's first statement takes ACCESS
// EXCLUSIVE on table a, and its second waits on table b, which another session holds in ACCESS
// SHARE, idle in transaction. The attempt takes a session-level advisory lock around
// pgx.BeginFunc and releases it before returning, as Dispatch's inMigrationLockTx does. The runner
// applies it through RetryLockTimeouts under a 1 s lock_timeout and a one-attempt RetryBudget.
// The watch of the migration's statements has no connection when its first reading comes, so it
// must sign in, connect and read the wait on b inside that bound, which a loaded runner needs a
// second for. Its signIn hook gives the connections the lock watches and the diagnosis dial a
// tracer that holds the diagnosis as it begins its read-only transaction, for 2 s and until the
// test has read the runner's pg_stat_activity.state. No watch begins a transaction,
// so the hold falls on the diagnosis alone, however many times the watches signed in before it: a
// watch signs in at its first reading, so the first lock's watch does too whenever the first lock
// outlasts one watch interval (40 ms here), and a hold on a watch's sign-in would keep that watch
// from reading the wait. Once the migration holds a and is queued on b, a reader reads a and
// another session waits for the session advisory lock:
//
//   - the runner's state during the diagnosis is idle, not idle in transaction (aborted),
//     because BeginFunc rolled back before DiagnoseLockTimeout ran;
//   - the session advisory lock waiter gets the lock within 1 s plus an allowance of 300 ms,
//     well under the 2 s hold, because the attempt released it before returning;
//   - the reader of a also answers within 1 s plus 300 ms (this check passes without the
//     deferral too: when statement 2 fails with 55P03, Postgres's AbortTransaction releases the
//     top-level transaction's relation locks before ROLLBACK);
//   - the returned error still carries the holder's diagnosis.
//
// Controls: run diagnoseHolders inside watchExec before Exec returns, and both the state check
// (idle in transaction (aborted)) and the advisory lock waiter check (waits past the 2 s hold)
// fail, while the reader of a still answers inside 1.3 s. Hold signIn from its second call on,
// as a count of sign-ins would, with a session holding SHARE UPDATE EXCLUSIVE on a until the
// first call, so that the first lock's watch signs in first: the hold falls on the watch of the
// migration's statements, which never reads the wait on b, and the error names no lock and
// carries no diagnosis.
//
//nolint:paralleltest // the 1.3 s bounds are read on the wall clock, and the package's parallel tests would load Postgres and this process beside it.
func TestADiagnosisRunsAfterRollbackAndHoldsNoLock(t *testing.T) {
	const (
		lockWait            = 1 * time.Second
		allowance           = 300 * time.Millisecond
		diagnosisHold       = 2 * time.Second
		advisoryKey   int64 = 9055001
	)
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	observer := connect(t, ctx, url)
	reader := connect(t, ctx, url)
	advisoryWaiter := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, "create table a (id int); create table b (id int)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select count(*) from b"); err != nil {
		t.Fatal(err)
	}
	migration := Migration{
		Version: 1,
		Name:    "0001_a_then_b.up.sql",
		SQL:     "alter table a add column c int; alter table b add column c int",
	}
	var signIns atomic.Int32
	diagnosisBegan := make(chan struct{}, 1)
	stateRead := make(chan struct{})
	markStateRead := sync.OnceFunc(func() { close(stateRead) })
	tracer := &watchQueryTracer{onStart: func(sql string) {
		if !strings.HasPrefix(sql, "begin") {
			return
		}
		select {
		case diagnosisBegan <- struct{}{}:
		default:
		}
		time.Sleep(diagnosisHold)
		<-stateRead
	}}
	signIn := func(_ context.Context, cfg *pgx.ConnConfig) error {
		signIns.Add(1)
		cfg.Tracer = tracer
		return nil
	}
	// A RetryBudget shorter than the 2 s first pause makes one attempt.
	locking := Locking{Timeout: lockWait, RetryBudget: time.Second}
	runBegan := time.Now()
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			if _, err := runner.Exec(ctx, "select pg_advisory_lock($1)", advisoryKey); err != nil {
				return err
			}
			defer func() {
				_, _ = runner.Exec(context.WithoutCancel(ctx), "select pg_advisory_unlock($1)", advisoryKey)
			}()
			return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
				return locking.Exec(ctx, tx, migration, signIn)
			})
		})
	})
	// After the call above, so this cleanup runs before the one that waits for the goroutine: the
	// tracer's wait for stateRead is what that goroutine can be in.
	t.Cleanup(markStateRead)
	runnerPID := runner.PgConn().PID()
	testwait.Until(t, "the runner to hold a and wait on b", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("the runner returned before it held a and waited on b: %v", err)
		default:
		}
		var holdingAndWaiting bool
		err := observer.QueryRow(ctx, `select
			exists(select 1 from pg_locks where pid = $1 and relation = 'a'::regclass and mode = 'AccessExclusiveLock' and granted)
			and exists(select 1 from pg_locks where pid = $1 and relation = 'b'::regclass and mode = 'AccessExclusiveLock' and not granted)`,
			runnerPID).Scan(&holdingAndWaiting)
		if err != nil {
			t.Fatal(err)
		}
		return holdingAndWaiting, holdingAndWaiting
	})
	type waitResult struct {
		waited time.Duration
		err    error
	}
	readDone := goUntilCleanup(t, ctx, func(ctx context.Context) waitResult {
		sent := time.Now()
		var count int
		err := reader.QueryRow(ctx, "select count(*) from a").Scan(&count)
		return waitResult{time.Since(sent), err}
	})
	advisoryDone := goUntilCleanup(t, ctx, func(ctx context.Context) waitResult {
		sent := time.Now()
		_, err := advisoryWaiter.Exec(ctx, "select pg_advisory_lock($1)", advisoryKey)
		waited := time.Since(sent)
		if err == nil {
			_, _ = advisoryWaiter.Exec(context.WithoutCancel(ctx), "select pg_advisory_unlock($1)", advisoryKey)
		}
		return waitResult{waited, err}
	})
	// A watch that never read the wait leaves no diagnosis to begin, and the attempt returns.
	testwait.Until(t, "the diagnosis to begin its read-only transaction", func() (bool, bool) {
		select {
		case <-diagnosisBegan:
			return true, true
		case err := <-done:
			t.Fatalf("RetryLockTimeouts returned before any diagnosis began: %v", err)
		default:
		}
		return false, false
	})
	var diagState string
	if err := observer.QueryRow(ctx, "select state from pg_stat_activity where pid = $1", runnerPID).Scan(&diagState); err != nil {
		t.Fatalf("read runner state during diagnosis: %v", err)
	}
	markStateRead()
	readRes := testwait.Receive(t, "reader of a to answer", readDone)
	if readRes.err != nil {
		t.Fatalf("read a while the attempt timed out: %v", readRes.err)
	}
	advRes := testwait.Receive(t, "advisory lock waiter to acquire", advisoryDone)
	if advRes.err != nil {
		t.Fatalf("acquire advisory lock while the attempt timed out: %v", advRes.err)
	}
	runErr := testwait.Receive(t, "RetryLockTimeouts to return after the diagnosis", done)
	runElapsed := time.Since(runBegan)
	t.Logf("reader of a waited %s; advisory waiter waited %s; runner state during diagnosis = %q; RetryLockTimeouts returned after %s (%d sign-ins): %v",
		readRes.waited.Round(time.Millisecond), advRes.waited.Round(time.Millisecond), diagState, runElapsed.Round(time.Millisecond), signIns.Load(), runErr)
	bound := lockWait + allowance
	if diagState != "idle" {
		t.Errorf("runner state during the diagnosis = %q, want %q: the attempt's transaction stayed open while the diagnosis ran", diagState, "idle")
	}
	if advRes.waited > bound {
		t.Errorf("advisory lock waiter waited %s, longer than %s (%s lock_timeout + %s allowance): the diagnosis held the session lock during its %s hold",
			advRes.waited.Round(time.Millisecond), bound, lockWait, allowance, diagnosisHold)
	}
	// This check passes without the deferral too because Postgres's AbortTransaction releases a
	// failed top-level transaction's relation locks before ROLLBACK.
	if readRes.waited > bound {
		t.Errorf("reader of a waited %s, longer than %s (%s lock_timeout + %s allowance)",
			readRes.waited.Round(time.Millisecond), bound, lockWait, allowance)
	}
	if runElapsed < diagnosisHold {
		t.Errorf("RetryLockTimeouts returned after %s, before the diagnosis's %s hold", runElapsed.Round(time.Millisecond), diagnosisHold)
	}
	var timedOut *LockTimeoutError
	if !errors.As(runErr, &timedOut) {
		t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError", runErr)
	}
	wantDiag := fmt.Sprintf("diagnosis of pid %d", holderConn.PgConn().PID())
	if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
		t.Errorf("timedOut.Diagnoses = %q, want one diagnosis naming %q", timedOut.Diagnoses, wantDiag)
	}
	if !strings.Contains(runErr.Error(), wantDiag) {
		t.Errorf("error %q lacks %q", runErr, wantDiag)
	}
	// DiagnoseLockTimeout runs the pending diagnosis once and does nothing for any other error.
	before := signIns.Load()
	DiagnoseLockTimeout(ctx, runErr)
	DiagnoseLockTimeout(ctx, errors.New("not a lock timeout"))
	DiagnoseLockTimeout(ctx, nil)
	if after := signIns.Load(); after != before {
		t.Errorf("a second DiagnoseLockTimeout signed in again (%d -> %d)", before, after)
	}
}

// Once an attempt of a run passes its cut (Locking.ForRun, budgetCut: when the attempt began plus
// what was left of the run's RetryBudget then), the lock watch cancels a lock wait of the runner's
// own backend (cancelWaitQuery) only when the wait holds readers:
// either the ungranted lock is ACCESS EXCLUSIVE on a relation, or the backend holds a granted
// ACCESS EXCLUSIVE on a relation while waiting for any lock (the shape of 20261125163550_asks_node,
// which holds ACCESS EXCLUSIVE on asks while waiting for SHARE ROW EXCLUSIVE on graph_nodes).
// Every other wait keeps its own bound, including a concurrent index build waiting on a virtualxid
// for older snapshots, which applies once its blocker ends within IndexBuildLockTimeout.
//
// Controls: with an unconditional cancel, the concurrent build fails; with a narrow condition
// (waiting for ACCESS EXCLUSIVE alone), the held-ACCESS-EXCLUSIVE-while-waiting-for-SRE case fails.
//
// Each subtest's context is testwait.Context, which ends where the shared waits give up, and no
// span of the subtest's own: such a span would start before testpg.URL makes the subtest's
// database, which a loaded machine can take most of, and would then end the migration before its
// cut, or the wait for the watch's readings past the cut before they came.
//
// No subtest puts an upper bound on the wall-clock span from its migration's start to
// RetryLockTimeouts' return, after the diagnosis, because the package promises none: the rollback
// and each cutting reading before the one that cancels lie outside deadlineCleanup, as its doc
// and cancelWaitQuery's say, and a loaded machine spends that span. What ended the wait is
// read from the error instead: Exec returns a *LockTimeoutError with RunDeadline true only for
// SQLSTATE 57014 after the watch sent its cancel (watchExec), so neither the migration's own
// lock_timeout (55P03, RunDeadline false) nor the subtest's give-up can give that error. The lower
// bounds hold under any load, which only makes a span longer: the cut comes no earlier than the
// run's budget, and in the late subtest the cancel no earlier than the end of the statement that
// holds no lock.
//
// Nor does any subtest require the watch to have read the wait, or the holder's diagnosis to have
// been read: on a database that cannot answer within their bounds, each reading and the diagnosis
// time out, and the error says so, as LockTimeoutError and diagnoseHolders document;
// requireWaitNamedOrUnread says what each subtest accepts. Where a cutting reading sent its query,
// the cancel lands unless its connection broke before Postgres ran it. Where none sends its query
// (every dial from the cut on fails or outlasts the wait's own lock_timeout), nothing cancels the
// wait and the subtest fails its RunDeadline check: the product promises the cut only once a
// cutting reading sends its query. That the cut names the wait it read when its own reading fails
// is TestACutNamesTheWaitWhenTheCuttingScanFails's verdict, on a fake clock.
func TestARunsBudgetCutCancelsALockWait(t *testing.T) {
	t.Parallel()
	const (
		budget      = 1 * time.Second
		longTimeout = 60 * time.Second
		lateSleep   = 1500 * time.Millisecond
	)
	t.Run("a lock wait running at the deadline", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
		run := Locking{Timeout: longTimeout, RetryBudget: budget}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s: %v", elapsed.Round(time.Millisecond), err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if timedOut.RetryBudget != budget {
			t.Errorf("timedOut.RetryBudget = %v, want %v", timedOut.RetryBudget, budget)
		}
		if elapsed < budget {
			t.Errorf("failed after %s, before the run's budget of %s was spent: the watch cancelled a wait before its attempt's cut",
				elapsed.Round(time.Millisecond), budget)
		}
		requireWaitNamedOrUnread(t, timedOut, "t", "AccessExclusiveLock", holderConn.PgConn().PID(), elapsed-budget)
		for _, want := range []string{"past its retry budget", "next start tries"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 't' and column_name = 'c')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column c was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from t").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})

	t.Run("a lock wait that starts after the deadline", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		// The first statement runs past the 1 s deadline holding and waiting for no lock; the
		// second then waits on t, and a post-deadline reading cancels it within deadlineInterval.
		migration := Migration{
			Version: 1,
			Name:    "0001_sleep_then_add_c.up.sql",
			SQL:     "select pg_sleep(1.5); alter table t add column c int",
		}
		run := Locking{Timeout: longTimeout, RetryBudget: budget}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s (sleep %s): %v", elapsed.Round(time.Millisecond), lateSleep, err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if elapsed < lateSleep {
			t.Errorf("failed after %s, before pg_sleep(%s) finished: the watch interrupted work that was not waiting on a lock",
				elapsed.Round(time.Millisecond), lateSleep)
		}
		requireWaitNamedOrUnread(t, timedOut, "t", "AccessExclusiveLock", holderConn.PgConn().PID(), elapsed-lateSleep)
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 't' and column_name = 'c')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column c was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from t").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})

	t.Run("a concurrent index build waiting on a virtualxid past the deadline is not cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		// Establish a snapshot on the database so the concurrent build waits for this session's
		// virtualxid.
		var one int
		if err := holder.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
		migration := Migration{
			Version:          1,
			Name:             "0001_t_id_idx.up.sql",
			SQL:              "-- pgmigrate:non-transactional\ncreate index concurrently if not exists t_id_idx on t (id)",
			NonTransactional: true,
		}
		// Wait until the build is actually waiting on a virtualxid AND at least two post-deadline
		// cancelWaitQuery readings have run, then commit the holder so the build finishes.
		signIn, seenPastDeadline := countCancelReadings(2)
		run := Locking{IndexBuildTimeout: longTimeout, RetryBudget: budget}.ForRun()
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return run.ExecNonTransactional(ctx, runner, migration, signIn)
			})
		})
		// Confirm the build is waiting on a virtualxid, then wait for at least two post-D
		// cancelWaitQuery readings to confirm the watch left it alone before releasing the holder.
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		testwait.Until(t, "the concurrent build to wait on a virtualxid", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("ExecNonTransactional ended before waiting on virtualxid: %v", err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'virtualxid')`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
		testwait.Until(t, "two cancelWaitQuery readings past the cut", func() (struct{}, bool) {
			select {
			case <-seenPastDeadline:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("ExecNonTransactional ended before post-deadline readings completed: %v", err)
			default:
			}
			return struct{}{}, false
		})
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit holder: %v", err)
		}
		if err := testwait.Receive(t, "the concurrent index build to apply once its blocker ended", done); err != nil {
			t.Fatalf("RetryLockTimeouts = %v, want nil (concurrent build past D must not be cancelled)", err)
		}
		var valid bool
		if err := runner.QueryRow(ctx, `select i.indisvalid from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = 't_id_idx'`).Scan(&valid); err != nil {
			t.Fatalf("look for t_id_idx: %v", err)
		}
		if !valid {
			t.Error("t_id_idx is not valid after the concurrent build completed")
		}
	})

	t.Run("a wait on a row lock while holding access exclusive on a relation the transaction created is not cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int); insert into t values (1)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select * from t where id = 1 for update"); err != nil {
			t.Fatal(err)
		}
		// The migration creates n, which takes ACCESS EXCLUSIVE on it until the transaction ends,
		// then backfills t, whose row the holder has locked. No reader can wait on n, which is not
		// committed, and none waits on t (the migration holds nothing on it that a read conflicts
		// with), so the wait is not one the deadline cancels.
		migration := Migration{Version: 1, Name: "0001_backfill.up.sql", SQL: "create table n (id int); update t set id = id where id = 1"}
		signIn, seenPastDeadline := countCancelReadings(2)
		run := Locking{Timeout: longTimeout, RetryBudget: budget}.ForRun()
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
					return run.Exec(ctx, tx, migration, signIn)
				})
			})
		})
		// The case the row names: the runner waits on the holder's row lock while it holds a
		// granted ACCESS EXCLUSIVE lock on a relation that no other session can see in pg_class.
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		testwait.Until(t, "the backfill to wait for the holder's row lock while it holds ACCESS EXCLUSIVE on n", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("the migration ended before it waited for the row lock: %v", err)
			default:
			}
			var waiting, holdsNew bool
			if err := observer.QueryRow(ctx, `select
					exists(select 1 from pg_locks where pid = $1 and not granted and locktype in ('tuple', 'transactionid')),
					exists(select 1 from pg_locks l left join pg_class c on c.oid = l.relation
						where l.pid = $1 and l.granted and l.locktype = 'relation' and l.mode = 'AccessExclusiveLock' and c.oid is null)`, runnerPID).Scan(&waiting, &holdsNew); err != nil {
				t.Fatal(err)
			}
			return waiting && holdsNew, waiting && holdsNew
		})
		testwait.Until(t, "two cancelWaitQuery readings past the cut", func() (struct{}, bool) {
			select {
			case <-seenPastDeadline:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("the migration ended before the watch's post-deadline readings: %v", err)
			default:
			}
			return struct{}{}, false
		})
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit holder: %v", err)
		}
		if err := testwait.Receive(t, "the migration to apply once the holder committed", done); err != nil {
			t.Fatalf("RetryLockTimeouts = %v, want nil (a wait that holds up no reader must not be cancelled at the deadline)", err)
		}
		var created bool
		if err := runner.QueryRow(ctx, `select to_regclass('n') is not null`).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if !created {
			t.Error("table n was not created, want the migration applied")
		}
	})

	t.Run("a wait for share row exclusive while holding access exclusive is cancelled", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, `create table graph_nodes (id int primary key);
create table asks (id int primary key)`); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		// Hold ROW EXCLUSIVE on graph_nodes, which conflicts with the SHARE ROW EXCLUSIVE lock
		// Postgres needs on graph_nodes to add the foreign key while holding ACCESS EXCLUSIVE on
		// asks (the shape of 20261125163550_asks_node).
		if _, err := holder.Exec(ctx, "insert into graph_nodes values (1)"); err != nil {
			t.Fatal(err)
		}
		migration := Migration{
			Version: 1,
			Name:    "0001_asks_node.up.sql",
			SQL:     "alter table asks add column node_id int, add constraint asks_node foreign key (node_id) references graph_nodes (id) not valid",
		}
		run := Locking{Timeout: longTimeout, RetryBudget: budget}.ForRun()
		began := time.Now()
		done, _ := retryExec(t, ctx, run, runner, migration)
		err = testwait.Receive(t, "RetryLockTimeouts to return", done)
		elapsed := time.Since(began)
		t.Logf("failed after %s: %v", elapsed.Round(time.Millisecond), err)
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if elapsed < budget {
			t.Errorf("failed after %s, before the run's budget of %s was spent: the watch cancelled a wait before its attempt's cut",
				elapsed.Round(time.Millisecond), budget)
		}
		requireWaitNamedOrUnread(t, timedOut, "graph_nodes", "ShareRowExclusiveLock", holderConn.PgConn().PID(), elapsed-budget)
		var added bool
		if err := runner.QueryRow(ctx, `select exists(select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'asks' and column_name = 'node_id')`).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if added {
			t.Error("column node_id was added, want nothing applied")
		}
		var n int
		if err := holder.QueryRow(ctx, "select count(*) from graph_nodes").Scan(&n); err != nil {
			t.Errorf("holder's transaction was ended or cancelled: %v", err)
		}
	})
}

// requireWaitNamedOrUnread requires timedOut, when the watch read a wait, to name the wait on
// object in mode, with one diagnosis of holderPID: read, or timed out. A diagnosis times out only
// after LockTimeout, so a timed-out one needs sinceEarliestEnd, the span from the earliest moment
// the attempt could have ended to the error's return, to be at least that; load only lengthens
// that span. When the watch read no wait, it requires the watch's error to be a timeout, the one
// failure a slow database gives every reading, and no diagnosis.
func requireWaitNamedOrUnread(t *testing.T, timedOut *LockTimeoutError, object, mode string, holderPID uint32, sinceEarliestEnd time.Duration) {
	t.Helper()
	if timedOut.Wait == nil {
		if !timedOutReading(timedOut.WatchErr) {
			t.Errorf("timedOut.Wait = <nil> with watch error %v, want the wait on %s, or the timeout that kept the watch from reading it", timedOut.WatchErr, object)
		}
		if len(timedOut.Diagnoses) != 0 {
			t.Errorf("timedOut.Diagnoses = %q with no wait read, want none", timedOut.Diagnoses)
		}
		t.Logf("the watch read no wait before its cancel: %v", timedOut.WatchErr)
		return
	}
	if timedOut.Wait.Object != object || timedOut.Wait.Mode != mode {
		t.Errorf("timedOut.Wait = %+v, want %s on %s", timedOut.Wait, mode, object)
	}
	label := fmt.Sprintf("diagnosis of pid %d", holderPID)
	read := label + ", read when refused: "
	if len(timedOut.Diagnoses) == 1 && timedOutDiagnosis(timedOut.Diagnoses[0], label) {
		if sinceEarliestEnd < LockTimeout {
			t.Errorf("timedOut.Diagnoses = %q within %s of the attempt's earliest end, want one starting %q: a diagnosis times out only after LockTimeout (%s)",
				timedOut.Diagnoses, sinceEarliestEnd.Round(time.Millisecond), read, LockTimeout)
		}
		t.Logf("the holder's diagnosis timed out: %s", timedOut.Diagnoses[0])
		return
	}
	if len(timedOut.Diagnoses) != 1 || !strings.HasPrefix(timedOut.Diagnoses[0], read) {
		t.Errorf("timedOut.Diagnoses = %q, want one diagnosis starting %q", timedOut.Diagnoses, read)
	}
}

// timedOutReading reports whether err is a reading's timeout: pgconn's, or its context's deadline.
func timedOutReading(err error) bool {
	return pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded)
}

// timedOutDiagnosis reports whether diagnosis is one that ran out of its bound: diagnoseHolders'
// ("diagnosis", where its dial or its transaction's start timed out) or holderDiagnosis' (label,
// where a read of the holder timed out). pgconn's timeout and the bare deadline both end with the
// deadline's error.
func timedOutDiagnosis(diagnosis, label string) bool {
	for _, of := range []string{"diagnosis", label} {
		if why, ok := strings.CutPrefix(diagnosis, of+notCollected); ok {
			return strings.HasSuffix(why, context.DeadlineExceeded.Error())
		}
	}
	return false
}

// watchQueryTracer calls onStart and onEnd for each query traced on a connection, onEnd with the
// error the query ended with.
type watchQueryTracer struct {
	onStart func(sql string)
	onEnd   func(sql string, err error)
}

// countCancelReadings is a signIn that traces the lock watch's own connection, and a channel that
// closes once the watch has run n readings with cancelWaitQuery, which only a watch past its
// attempt's cut runs.
func countCancelReadings(n int32) (signIn func(context.Context, *pgx.ConnConfig) error, reached <-chan struct{}) {
	var reads atomic.Int32
	ch := make(chan struct{})
	var once sync.Once
	tracer := &watchQueryTracer{onEnd: func(sql string, _ error) {
		if strings.Contains(sql, "pg_cancel_backend") && reads.Add(1) >= n {
			once.Do(func() { close(ch) })
		}
	}}
	return func(_ context.Context, cfg *pgx.ConnConfig) error {
		cfg.Tracer = tracer
		return nil
	}, ch
}

// cuttingQueryTracer calls started with the connection's backend pid as each
// cutting reading's query (cancelWaitQuery) starts on a connection it traces, and ended with that
// query's error, nil where it succeeded, once it has ended.
type cuttingQueryTracer struct {
	started func(backend uint32)
	ended   func(err error)
}

func (t *cuttingQueryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == cancelWaitQuery {
		t.started(conn.PgConn().PID())
	}
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (t *cuttingQueryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, _ := ctx.Value(tracedSQLKey{}).(string); sql == cancelWaitQuery {
		t.ended(data.Err)
	}
}

type tracedSQLKey struct{}

func (t *watchQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if t.onStart != nil {
		t.onStart(data.SQL)
	}
	return context.WithValue(ctx, tracedSQLKey{}, data.SQL)
}

func (t *watchQueryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQLKey{}).(string)
	if t.onEnd != nil {
		t.onEnd(sql, data.Err)
	}
}

// When a cutting reading sends cancelWaitQuery and its Scan then fails (for example deadlineCancelTimeout
// expires because the response never arrives), the backend's 57014 must still come back as a
// *LockTimeoutError with RunDeadline true, naming the last wait observed and its holder.
// Conversely, a 57014 from statement_timeout when the watch sent no cancel must never be taken for
// a cut.
//
// The cut is on a fake clock, which moves only once the migration waits on t: to the watch's first
// tick, whose reading observes the wait, and then to the cut, before the second tick. On the wall
// clock, an attempt whose start is slow reaches the cut before any reading, and the cutting
// reading, whose response is stalled, is then the first and the only one. Each subtest's context
// is testwait.Context, for the reason TestARunsBudgetCutCancelsALockWait gives. The first
// subtest's lock_timeout is contextCutLockTimeout, not production's 5 s: Postgres enforces it on
// the wall clock, and the watch's first dial and reading through the forwarder must come inside it,
// which a starved database took longer than 5 s to do (Postgres then cancelled the migration before
// the watch read). No verdict reads its length.
//
// Control: forget the observed wait when the cutting Scan fails (watch.run's read, the cancels
// case), and the error names no wait and no diagnosis.
func TestACutNamesTheWaitWhenTheCuttingScanFails(t *testing.T) {
	t.Parallel()
	t.Run("cutting Scan fails after sending cancelWaitQuery", func(t *testing.T) {
		t.Parallel()
		const lockTimeout = contextCutLockTimeout
		interval := watchInterval(lockTimeout)
		budget := interval + interval/2
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		runner := connect(t, ctx, url)
		if _, err := runner.Exec(ctx, "create table t (id int)"); err != nil {
			t.Fatal(err)
		}
		holderConn := connect(t, ctx, url)
		holder, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
			t.Fatal(err)
		}
		// Send the watch's first connection through a forwarder that stalls server->client bytes
		// the moment cancelWaitQuery is about to be sent: the query reaches Postgres and cancels
		// the runner's backend, while the watch's Scan receives no row and runs out of its bound.
		// The connection runs its queries in exec mode, which sends Parse, Bind and Execute in one
		// write, so no earlier round trip for the statement waits on the stalled direction. Every
		// later dial (the diagnosis's) goes straight to Postgres: signIn gives the shared
		// configuration its first values back.
		forwarder := startForwarder(t, url)
		var dials atomic.Int32
		var scanStalled atomic.Bool
		read := make(chan struct{}, 1)
		var direct pgx.ConnConfig
		signIn := func(_ context.Context, cfg *pgx.ConnConfig) error {
			if dials.Add(1) > 1 {
				cfg.Host, cfg.Port, cfg.TLSConfig, cfg.Fallbacks = direct.Host, direct.Port, direct.TLSConfig, direct.Fallbacks
				cfg.Tracer, cfg.DefaultQueryExecMode = direct.Tracer, direct.DefaultQueryExecMode
				return nil
			}
			direct = *cfg
			forwarder.route(cfg)
			cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
			cfg.Tracer = &watchQueryTracer{
				onStart: func(sql string) {
					if strings.Contains(sql, "pg_cancel_backend") {
						scanStalled.Store(true)
						forwarder.stallResponses()
					}
				},
				onEnd: func(sql string, _ error) {
					if !strings.Contains(sql, "pg_cancel_backend") {
						select {
						case read <- struct{}{}:
						default:
						}
					}
				},
			}
			return nil
		}
		migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
		observer := connect(t, ctx, url)
		runnerPID := runner.PgConn().PID()
		fake := clocktest.New(time.Unix(0, 0).UTC())
		run := Locking{Timeout: lockTimeout, RetryBudget: budget, Clock: fake}.ForRun()
		done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			return run.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
				return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
					return run.Exec(ctx, tx, migration, signIn)
				})
			})
		})
		testwait.Until(t, "the migration to wait for its lock on t", func() (bool, bool) {
			select {
			case err := <-done:
				t.Fatalf("RetryLockTimeouts returned before the migration waited on t: %v", err)
			default:
			}
			var waiting bool
			if err := observer.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = 't'::regclass)`, runnerPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
		awaitRetryPause(t, fake, done, "the watch's first tick", fake.Now().Add(interval))
		awaitRetryPause(t, fake, done, "the attempt's cut", fake.Now().Add(budget))
		fake.Advance(interval)
		testwait.Until(t, "the watch's first reading", func() (struct{}, bool) {
			select {
			case <-read:
				return struct{}{}, true
			case err := <-done:
				t.Fatalf("RetryLockTimeouts returned before the watch's first reading ended: %v", err)
			default:
			}
			return struct{}{}, false
		})
		fake.Advance(budget - interval)
		err = testwait.Receive(t, "RetryLockTimeouts to return after the cut", done)
		if !scanStalled.Load() || !forwarder.holding() {
			t.Fatalf("the cutting reading's response was not stalled (stalled=%t, holding=%t); err=%v", scanStalled.Load(), forwarder.holding(), err)
		}
		var timedOut *LockTimeoutError
		if !errors.As(err, &timedOut) || !timedOut.RunDeadline {
			t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError with RunDeadline true", err)
		}
		if timedOut.Wait == nil || timedOut.Wait.Object != "t" || timedOut.Wait.Mode != "AccessExclusiveLock" {
			t.Errorf("timedOut.Wait = %+v, want AccessExclusiveLock on t observed before the failed cutting Scan", timedOut.Wait)
		}
		wantDiag := fmt.Sprintf("diagnosis of pid %d", holderConn.PgConn().PID())
		if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
			t.Errorf("timedOut.Diagnoses = %q, want one diagnosis naming %q", timedOut.Diagnoses, wantDiag)
		}
	})

	t.Run("statement_timeout 57014 is never taken for a cut", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			budget time.Duration
			sql    string
		}{
			{
				name:   "before the cut",
				budget: 10 * time.Second,
				sql:    "set local statement_timeout = '200ms'; select pg_sleep(5)",
			},
			{
				name:   "after the cut with no lock wait",
				budget: 200 * time.Millisecond,
				sql:    "set local statement_timeout = '600ms'; select pg_sleep(5)",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				runner := connect(t, ctx, testpg.URL(t))
				migration := Migration{Version: 1, Name: "0001_stmt_timeout.up.sql", SQL: row.sql}
				run := Locking{Timeout: 5 * time.Second, RetryBudget: row.budget}.ForRun()
				err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
					return run.Exec(ctx, tx, migration, nil)
				})
				var timedOut *LockTimeoutError
				if errors.As(err, &timedOut) {
					t.Fatalf("Exec returned *LockTimeoutError (%v), want plain 57014 error for statement_timeout", err)
				}
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
					t.Fatalf("Exec = %v, want SQLSTATE %s", err, queryCanceled)
				}
			})
		}
	})
}

// A reading before an attempt's cut D (budgetCut) runs under a context bounded by D on the
// Locking's Clock, so a pre-D dial or query still in flight when D arrives is cut short at D and
// cannot delay the watch's switch to cutting readings.
func TestAPreCutReadingIsBoundedByTheCut(t *testing.T) {
	t.Parallel()
	t.Run("dial cut at D does not record watchErr and starts cutting reading at D", func(t *testing.T) {
		t.Parallel()
		testwait.Bubble(t, func(t testing.TB) {
			start := time.Unix(0, 0).UTC()
			fake := clocktest.New(start)
			const (
				interval = 200 * time.Millisecond
				budget   = 1 * time.Second
			)
			deadline := start.Add(budget)
			dialStarted := make(chan struct{}, 1)
			dialCancelled := make(chan error, 1)
			secondDial := make(chan struct{}, 1)
			stopped := make(chan struct{})
			var dialCount atomic.Int32
			dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
				if dialCount.Add(1) == 1 {
					dialStarted <- struct{}{}
					<-ctx.Done()
					dialCancelled <- ctx.Err()
					return nil, nil, ctx.Err()
				}
				select {
				case secondDial <- struct{}{}:
				default:
				}
				// End the cutting dial on the watch's stop, not its own deadline.
				<-stopped
				<-ctx.Done()
				return nil, nil, context.Canceled
			}
			w := startWatch(context.Background(), fake, interval, dial, 1, deadline, true)
			// stop ends the watch's context before it lets the cutting dial return, so the dial ends
			// on the stop and not on its own bound, and a test that fails early still ends the watch.
			var release sync.Once
			stop := func() error {
				w.cancel()
				release.Do(func() { close(stopped) })
				_, _, err := w.stop(nil)
				return err
			}
			defer stop()
			fake.AwaitArmedAt(t, "the first pre-D watch tick", start.Add(interval))
			// The watch arms the cut after arming its first tick timer. A move between
			// reading the fake and arming the cut could put it an interval past D, so wait
			// for the cut at D before the first move.
			fake.AwaitArmedAt(t, "the attempt's cut", deadline)
			fake.Advance(interval)
			testwait.Receive(t, "the pre-D dial to start", dialStarted)
			fake.AwaitArmedCountAt(t, "the watch's deadline timer and the pre-D reading's deadline", deadline, 2)
			fake.Advance(budget - interval)
			if err := testwait.Receive(t, "the pre-D dial to be cancelled at D", dialCancelled); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("pre-D dial cancelled with %v, want context.DeadlineExceeded", err)
			}
			testwait.Receive(t, "the cutting reading to start immediately at D", secondDial)
			if watchErr := stop(); watchErr != nil {
				t.Fatalf("watchErr = %v, want nil (pre-D dial cut at D must not record a watch failure)", watchErr)
			}
		})
	})

	t.Run("pre-D reading cut by D leaves no watch failure in LockTimeoutError", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		url := testpg.URL(t)
		forwarder := startForwarder(t, url)
		config, err := pgx.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		// preD is sent once the pre-D reading's query has started and stalled. The stall arms no
		// timer on the fake, so the test waits for it here before it reads any timer.
		preD := make(chan struct{}, 1)
		// The pre-D reading's connection is opened before the watch starts (handedConnections), so
		// no connect falls in its bound: it goes through the forwarder, which stalls the answer to
		// its query.
		preDConfig := config.Copy()
		forwarder.route(preDConfig)
		preDConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
		preDConfig.Tracer = &watchQueryTracer{
			onStart: func(sql string) {
				if !strings.Contains(sql, "pg_cancel_backend") {
					forwarder.stallResponses()
					select {
					case preD <- struct{}{}:
					default:
					}
				}
			},
		}
		handed := handedConnections(t, ctx, preDConfig)
		// Dial #2 at D is held until the watch stops, as the first subtest's second dial is, so no
		// query is sent on it. It is the watch's next reading's dial after the stalled pre-D query is
		// cut at D: the cutting reading's, or a pre-D tick that fell due during the stall and that
		// the watch's select took ahead of the cut (lock.go's run). Either way the stalled pre-D
		// reading has returned, since the watch dials again only once it has closed that reading's
		// connection, and nextDialStarted reports that. Because the hold sends no query on this
		// dial, no query can fail within a cutting reading's one-second bound
		// (deadlineCancelTimeout) and leave the watch an error of its own, which would hide whether
		// the pre-D reading's failure was recorded.
		nextDialStarted := make(chan struct{}, 1)
		stopped := make(chan struct{})
		var dials atomic.Int32
		dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
			if dials.Add(1) == 1 {
				return handed(ctx)
			}
			select {
			case nextDialStarted <- struct{}{}:
			default:
			}
			// End this dial on the watch's stop, not its own deadline: it returns no connection, so
			// no query is sent, and ending after w.cancel keeps the dial's own error out of the
			// watch's. The watch's last error can then only be the stalled pre-D reading's.
			<-stopped
			<-ctx.Done()
			return nil, nil, context.Canceled
		}
		start := time.Unix(0, 0).UTC()
		fake := clocktest.New(start)
		const (
			interval = 200 * time.Millisecond
			budget   = 1 * time.Second
		)
		deadline := start.Add(budget)
		w := startWatch(ctx, fake, interval, dial, 1, deadline, true)
		// stop ends the watch's context before it lets the held dial return, so the dial ends on
		// the stop and not on its own bound, and a test that fails early still ends the watch.
		var release sync.Once
		stop := func() (*LockWait, error) {
			w.cancel()
			release.Do(func() { close(stopped) })
			wait, _, err := w.stop(nil)
			return wait, err
		}
		defer stop()
		fake.AwaitArmedAt(t, "the first pre-D watch tick", start.Add(interval))
		// The watch arms the cut after arming its first tick timer. A move between
		// reading the fake and arming the cut could put it an interval past D, so wait
		// for the cut at D before the first move.
		fake.AwaitArmedAt(t, "the attempt's cut", deadline)
		fake.Advance(interval)
		testwait.Receive(t, "the pre-D reading to stall", preD)
		// A reading arms the watch's next tick only once it has returned, however it ended
		// (clock.Ticker; lock.go's watch). So either both timers at D are armed with the stalled
		// pre-D reading still in flight, or that reading has failed before D and armed its next
		// tick, an interval after its own.
		preDNext := start.Add(2 * interval)
		armed := fake.AwaitArmedWhere(t, "the watch's deadline timer and the pre-D reading's deadline at D, or the pre-D reading's next tick", func(armed []time.Time) bool {
			return len(slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool { return !at.Equal(deadline) })) >= 2 ||
				slices.ContainsFunc(armed, preDNext.Equal)
		})
		if slices.ContainsFunc(armed, preDNext.Equal) {
			_, watchErr := stop()
			t.Fatalf("the stalled pre-D query ended before D: watchErr = %v", watchErr)
		}
		// Advance to D: D's context cuts the stalled pre-D query, which closes its connection
		// (lock.go's read), so the watch dials again. That next dial is held until the watch stops,
		// so no query is sent on it; nextDialStarted reports that the next reading's dial has begun,
		// which means the stalled pre-D reading has returned.
		fake.Advance(budget - interval)
		testwait.Receive(t, "the watch's next dial after the pre-D query is cut", nextDialStarted)
		wait, watchErr := stop()
		if wait != nil {
			t.Fatalf("wait = %+v, want nil (pid 1 is not waiting)", wait)
		}
		if watchErr != nil {
			t.Fatalf("watchErr = %v, want nil (pre-D reading cut at D must not record a watch failure)", watchErr)
		}
		errText := (&LockTimeoutError{
			Migration: "0001_test.up.sql",
			Timeout:   LockTimeout,
			Wait:      wait,
			WatchErr:  watchErr,
			Err:       &pgconn.PgError{Code: lockNotAvailable},
		}).Error()
		if strings.Contains(errText, "context deadline exceeded") || strings.Contains(errText, "the lock watch did not see which lock (") {
			t.Errorf("LockTimeoutError printed a watch failure:\n%s", errText)
		}
	})
}

// waitBehindAReader makes a table t that another session reads in an open transaction, and starts
// an ALTER TABLE that waits behind that reader for ACCESS EXCLUSIVE on t: the reader-holding wait a
// cutting reading cancels. It returns once the wait shows in pg_locks, with the waiting backend's
// pid and where the ALTER's error comes.
func waitBehindAReader(t *testing.T, ctx context.Context, url string) (pid uint32, blockedErr <-chan error) {
	t.Helper()
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create table t (id int)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
		t.Fatal(err)
	}
	blocked := connect(t, ctx, url)
	ended := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := blocked.Exec(ctx, "alter table t add column c int")
		return err
	})
	pid = blocked.PgConn().PID()
	testwait.Until(t, "the statement to wait for ACCESS EXCLUSIVE on t", func() (bool, bool) {
		var waiting bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'relation' and mode = 'AccessExclusiveLock')`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	return pid, ended
}

// A stop that arrives while a cutting reading is in flight does not lose the cancel. When
// cancelWaitQuery cancels the runner's backend, Postgres answers the runner's statement at once and
// watchExec stops the watch before the reading's row has come back; the reading, run on the watch's
// own context, would fail with context.Canceled, never record that it signalled the backend, and
// leave watchExec a plain 57014 with no lock named. Here the stop begins as the reading starts
// (the watch's context ends while the query is in flight), and the reading must still finish and
// say that it signalled the backend, with the wait it read.
//
// The reading's query is bounded at one second on the wall clock (deadlineCancelTimeout; the row
// sets no withSignallingBound) from the moment the watch has a connection (lock.go's run), and a
// loaded database can spend that second. The dial before it is in no such bound: it lasts until
// it connects, fails, or the watch stops (cancelWaitQuery). A dial that fails, or a reading whose
// bound runs out before its query starts, sends nothing and stops nothing, and the next tick,
// which only the test can reach on the fake clock, reads again. A query that outlasts its bound
// may be cut before Postgres runs it, and the stop at its start then leaves no watch to read
// again. So each attempt is a watch of its own, and the row passes only on an
// attempt whose reading returned its row: the statement must end with 57014, and the watch must
// report the cancel and the wait it read. A reading may fail only at its bound
// (context.DeadlineExceeded); any other error fails the row. A reading that reached its bound may
// have signalled the backend before it did, which it cannot tell, so its watch must report the
// cancel; where the statement ended, the row blocks it again, so that a later reading can name the
// wait.
//
// Controls: run the cutting reading on a context derived from the watch's, and the stop cancels
// its query (context.Canceled), which fails the row at its first attempt. Make the cutting Scan
// fail after its row has come, and the reading loses the wait it read, which fails the row. Drop
// the cancel a failed cutting reading keeps, and the row fails at the first reading that reaches
// its bound. Make the first cutting reading's dial fail, or cut the first cutting query at its
// bound before it is sent, as a starved database does, and a row that moved the fake only to the
// cut, or judged its first attempt, would wait to its give-up.
func TestAStopDuringACuttingReadingKeepsItsCancel(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create table t (id int)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select count(*) from t"); err != nil {
		t.Fatal(err)
	}
	blocked := connect(t, ctx, url)
	pid := blocked.PgConn().PID()
	// block starts the blocked statement and waits until Postgres shows it queued for ACCESS
	// EXCLUSIVE on t; it returns where the statement's error comes.
	block := func(what string) <-chan error {
		blockedErr := goUntilCleanup(t, ctx, func(ctx context.Context) error {
			_, err := blocked.Exec(ctx, "alter table t add column c int")
			return err
		})
		testwait.Until(t, what, func() (bool, bool) {
			var waiting bool
			if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'relation' and mode = 'AccessExclusiveLock')`, pid).Scan(&waiting); err != nil {
				t.Fatalf("read whether the statement waits for ACCESS EXCLUSIVE on t: %v", err)
			}
			return waiting, waiting
		})
		return blockedErr
	}
	requireCancelled := func(err error, why string) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
			t.Fatalf("the blocked statement ended with %v, want SQLSTATE %s: %s", err, queryCanceled, why)
		}
	}
	blockedErr := block("the statement to wait for ACCESS EXCLUSIVE on t")

	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	// Each attempt is one watch, stopped as its first cutting reading starts (the tracer), and
	// readingEnded carries that reading's error once its query has ended.
	var running atomic.Pointer[watch]
	var readingBackend atomic.Uint32
	readingEnded := make(chan error, 1)
	config.Tracer = &cuttingQueryTracer{
		started: func(backendPID uint32) {
			readingBackend.Store(backendPID)
			running.Load().cancel()
		},
		ended: func(err error) { readingEnded <- err },
	}
	dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
		conn, err := pgx.ConnectConfig(ctx, config)
		return conn, nil, err
	}
	// timedOut says a cutting reading reached its bound since the statement was last blocked, with
	// the statement not yet seen ending: its late signal may end the statement before a later
	// reading reads it. Each such reading's watch reported the cancel when it ended.
	timedOut := false
	// reblock blocks the statement again once a reading that reached its bound ended it, so that a
	// reading which returns its row can name the wait.
	reblock := func(attempt int) {
		t.Helper()
		blockedErr = block(fmt.Sprintf("the statement to wait for ACCESS EXCLUSIVE on t again after attempt %d", attempt))
		timedOut = false
	}
	for attempt := 1; ; attempt++ {
		if end, bounded := testwait.GiveUpAt(t); bounded && !time.Now().Before(end) {
			t.Fatalf("no cutting reading of %d attempts returned its row before the test's give-up", attempt-1)
		}
		start := time.Unix(0, 0).UTC()
		fake := clocktest.New(start)
		deadline := start.Add(time.Second)
		w := startWatch(ctx, fake, 200*time.Millisecond, dial, pid, deadline, true)
		running.Store(w)
		defer w.stop(nil)
		fake.AwaitArmedAt(t, fmt.Sprintf("attempt %d's cut", attempt), deadline)
		fake.Advance(time.Second)
		// A cutting reading whose dial fails, or whose bound runs out before its query starts,
		// sends no query, stops nothing, and leaves the next tick armed, every deadlineInterval
		// from the cut on; production's clock would reach it, so the row moves the fake there,
		// each time the watch arms it, until a reading's query has ended.
		readingErr := testwait.Until(t, fmt.Sprintf("attempt %d's cutting reading's query to end", attempt), func() (error, bool) {
			select {
			case err := <-readingEnded:
				return err, true
			default:
			}
			if next := fake.Now().Add(deadlineInterval); slices.ContainsFunc(fake.Armed(), next.Equal) {
				fake.Advance(deadlineInterval)
			}
			return nil, false
		})
		wait, cancelled, watchErr := w.stop(nil)
		if readingErr != nil {
			// The one failure the reading may have is its bound running out, which the stop cannot
			// cause: the reading runs on a context that does not end with the watch's.
			if !errors.Is(readingErr, context.DeadlineExceeded) {
				t.Fatalf("attempt %d's cutting reading failed with %v, want its row or the end of its bound (context.DeadlineExceeded)", attempt, readingErr)
			}
			// A cutting query that failed may have run and signalled the backend, which the
			// reading cannot tell, so the watch must keep the cancel.
			if !cancelled {
				t.Errorf("attempt %d's watch reports no cancel (watch error %v), want one: its cutting reading reached its bound, and may have signalled the backend before it did", attempt, watchErr)
			}
			// Once the reading's backend has ended, no signal from its query can still come.
			testwait.Until(t, fmt.Sprintf("attempt %d's watch backend to end", attempt), func() (bool, bool) {
				var gone bool
				if err := admin.QueryRow(ctx, `select not exists(select 1 from pg_stat_activity where pid = $1)`, readingBackend.Load()).Scan(&gone); err != nil {
					t.Fatalf("read whether attempt %d's watch backend ended: %v", attempt, err)
				}
				return gone, gone
			})
			select {
			case err := <-blockedErr:
				requireCancelled(err, fmt.Sprintf("a cutting reading that reached its bound, attempt %d's or an earlier one, signalled it", attempt))
				t.Logf("attempt %d's cutting reading reached its bound (%v) and the statement ended; blocking the statement again", attempt, readingErr)
				reblock(attempt)
			default:
				t.Logf("attempt %d's cutting reading reached its bound (%v) with the statement not yet seen ending; attempting again", attempt, readingErr)
				timedOut = true
			}
			continue
		}
		if !cancelled {
			// The reading returned and signalled nothing: the statement was not waiting, so the
			// late signal of an earlier reading that reached its bound had ended it.
			if !timedOut {
				t.Fatalf("attempt %d's watch reports no cancel and no wait (wait %+v, watch error %v), and no earlier reading can have signalled the statement", attempt, wait, watchErr)
			}
			err := testwait.Receive(t, fmt.Sprintf("the blocked statement to end once an earlier cutting reading signalled it, before attempt %d", attempt), blockedErr)
			requireCancelled(err, fmt.Sprintf("a cutting reading before attempt %d that reached its bound signalled it", attempt))
			t.Logf("attempt %d's cutting reading found the statement ended by an earlier reading's late signal; blocking the statement again", attempt)
			reblock(attempt)
			continue
		}
		err = testwait.Receive(t, fmt.Sprintf("the blocked statement to end once attempt %d's cutting reading signalled it", attempt), blockedErr)
		requireCancelled(err, fmt.Sprintf("attempt %d's cutting reading signalled it", attempt))
		if wait == nil || wait.Object != "t" || wait.Mode != "AccessExclusiveLock" {
			t.Errorf("wait = %+v, want AccessExclusiveLock on t, the wait attempt %d's cutting reading read", wait, attempt)
		}
		return
	}
}

// handedConnections opens one connection for each of configs before a watch starts and returns a
// dial that hands them out in that order, so a test decides which of its configs (through a
// forwarder, or straight to Postgres) each of the watch's dials gets, and no connect runs while
// the watch does. A dial whose context has already ended fails at once and hands out nothing, as
// a connect would: a pre-cut tick taken after the fake has passed the cut dials under that ended
// bound, and the connection stays for the cutting reading. A dial past the last connection fails,
// naming that. The watch closes each connection it is handed; the rest are closed when t ends.
func handedConnections(t *testing.T, ctx context.Context, configs ...*pgx.ConnConfig) func(context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	conns := make(chan *pgx.Conn, len(configs))
	for _, config := range configs {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a connection for the watch: %v", err)
		}
		conns <- conn
	}
	t.Cleanup(func() {
		for {
			select {
			case conn := <-conns:
				_ = conn.Close(context.Background())
			default:
				return
			}
		}
	})
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		select {
		case conn := <-conns:
			return conn, nil, nil
		default:
			return nil, nil, errors.New("the watch dialed for a connection past the ones the test opened")
		}
	}
}

// leftOfGiveUp is what is left before t's waits give up (testwait.GiveUpAt), or the longest
// duration where they never do (-timeout 0): the bound a test's withSignallingBound gives a
// cutting reading whose row the test needs.
func leftOfGiveUp(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 1<<63 - 1
}

// stopped is what a watch's stop returned.
type stopped struct {
	wait      *LockWait
	cancelled bool
	err       error
}

// tracedStop is a watch's stop that a test begins from a trace of the watch's own connection, as
// pgx starts one of the watch's queries and before pgx writes it: watchExec's stop, too, comes
// while a reading is in flight. begin holds that query until the stop has decided which reading
// it ends, whatever the order the goroutines run in. The watch takes the option newTracedStop
// answers with it.
type tracedStop struct {
	decided chan struct{}
	once    sync.Once
	stops   chan stopped
}

func newTracedStop() (*tracedStop, watchOption) {
	s := &tracedStop{decided: make(chan struct{}), stops: make(chan stopped, 1)}
	return s, withStopDecided(func() { s.once.Do(func() { close(s.decided) }) })
}

// begin starts w's stop with err on a goroutine of its own, since the stop waits for the watch's
// goroutine, which runs the trace that calls this, and returns once the stop has decided, or ctx
// has ended. The stop's results come on s.stops.
func (s *tracedStop) begin(ctx context.Context, w *watch, err error) {
	go func() {
		var r stopped
		r.wait, r.cancelled, r.err = w.stop(err)
		s.stops <- r
	}()
	select {
	case <-s.decided:
	case <-ctx.Done():
	}
}

// A stop ends a cutting reading taken after a reading's row has said the backend was signalled,
// rather than wait that reading's own bound (deadlineCancelTimeout) out. The reading that signals
// runs detached from the stop, so a stop that follows a fast cancel keeps the Scan that says the
// backend was signalled (TestAStopDuringACuttingReadingKeepsItsCancel). After it, the watch reads
// the wait again every deadlineInterval until the runner's statement returns, and one such reading
// in flight at the stop held watchExec up to deadlineCancelTimeout past what deadlineCleanup
// counts. Here the stop, given the 57014 that the first reading's cancel ended the runner's
// statement with, begins as pgx starts the second cutting reading and decides before pgx writes
// its query (tracedStop): the reading then sends nothing and ends on the stop's cancel
// (context.Canceled), and the watch must record no error for it. The forwarder holds Postgres's
// answers from then on, so a reading the stop keeps, as the control keeps it, waits its own bound
// out.
//
// The test needs the first cutting reading's row, since only a row can say the backend was
// signalled, and a loaded database can answer that reading after its one-second bound. So the
// watch takes withSignallingBound, which bounds each reading taken before a row has said so, and
// the test's function gives the first such reading what is left of the test's give-up and any
// later one deadlineCancelTimeout. In a correct watch only the first reading asks, and the second,
// taken after the first one's row, keeps deadlineCancelTimeout; a watch that lost the first row's
// signal would ask again, and its second reading, which its stop then keeps for the 57014, still
// ends at its own one-second bound and fails the test at its assertion rather than at the give-up.
// TestACuttingReadingAfterAFailedOneKeepsItsScanPastTheStop leaves the option unset, so its first
// reading, which never has its row, must end on its own bound, with an error, before the test's
// give-up. The watch's connection is opened before it starts (handedConnections), so no dial
// falls in either bound.
//
// Control: let the stop decide by the runner's error alone, whatever a row has said, and it keeps
// the second reading for the 57014: that reading is sent, its answer is held, and it ends at its
// own bound a second later ("timeout: context deadline exceeded").
func TestAStopEndsACuttingReadingTakenAfterTheBackendWasSignalled(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	pid, blockedErr := waitBehindAReader(t, ctx, url)

	// The watch reads through the forwarder, in exec mode, which sends Parse, Bind and Execute in
	// one write. As pgx traces the second cutting reading, before it writes a byte of it, the
	// forwarder stops passing Postgres's answers and the watch's stop begins.
	forwarder := startForwarder(t, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	// runnerErr is the end that the first reading's cancel gave the runner's statement, which the
	// stop is given.
	var runnerErr atomic.Pointer[pgconn.PgError]
	var cuttingReadings atomic.Int32
	firstEnded := make(chan error, 1)
	secondEnded := make(chan error, 1)
	config.Tracer = &watchQueryTracer{
		onStart: func(sql string) {
			if strings.Contains(sql, "pg_cancel_backend") && cuttingReadings.Add(1) == 2 {
				forwarder.stallResponses()
				stop.begin(ctx, running.Load(), runnerErr.Load())
			}
		},
		onEnd: func(sql string, err error) {
			if !strings.Contains(sql, "pg_cancel_backend") {
				return
			}
			switch cuttingReadings.Load() {
			case 1:
				firstEnded <- err
			case 2:
				secondEnded <- err
			}
		},
	}
	dial := handedConnections(t, ctx, config)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	var signallingBounds atomic.Int32
	w := startWatch(ctx, fake, 200*time.Millisecond, dial, pid, cut, true, stopDecided, withSignallingBound(func() time.Duration {
		if signallingBounds.Add(1) > 1 {
			return deadlineCancelTimeout
		}
		return leftOfGiveUp(t)
	}))
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to end", firstEnded); err != nil {
		t.Fatalf("the first cutting reading ended with %v, want its row: it is bounded by the test's own give-up (withSignallingBound)", err)
	}
	err = testwait.Receive(t, "the blocked statement to be cancelled by the first cutting reading", blockedErr)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
		t.Fatalf("the blocked statement ended with %v, want SQLSTATE %s", err, queryCanceled)
	}
	runnerErr.Store(pgErr)
	// The ticker arms the next tick only once the first reading has returned, so the reading at
	// that tick is the second, taken after the first one's row said the backend was signalled.
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	ended := testwait.Receive(t, "the second cutting reading to end", secondEnded)
	if !errors.Is(ended, context.Canceled) {
		t.Errorf("the second cutting reading ended with %v, want context.Canceled: the stop did not end a reading taken after the backend was signalled, so the stop waited for it past what deadlineCleanup counts", ended)
	}
	s := testwait.Receive(t, "the stop that the second cutting reading's start began to return", stop.stops)
	if s.err != nil {
		t.Errorf("the stop returned the watch error %v, want none: the stop's own end of a reading is no watch failure", s.err)
	}
	if !s.cancelled {
		t.Errorf("the watch reports no cancel, want one: the first cutting reading signalled the backend")
	}
	if s.wait == nil || s.wait.Object != "t" || s.wait.Mode != "AccessExclusiveLock" {
		t.Errorf("wait = %+v, want AccessExclusiveLock on t, the wait the first cutting reading read", s.wait)
	}
}

// A cutting reading that follows a failed one, before any reading's row has said the backend was
// signalled, keeps its Scan past the stop, as the first cutting reading does. A cutting Scan that
// fails marks the watch cancelled, since its query may have signalled the backend, but the query
// may never have reached Postgres: the next reading is then the one that signals it, and a stop
// that ended that reading would leave the wait unnamed and its holders undiagnosed. Here the
// forwarder swallows the first cutting reading's query whole, so that reading fails at its own
// bound having signalled nothing. The second reading goes straight to Postgres, and the stop,
// given the 57014 that this reading's cancel ends the runner's statement with, begins as it starts
// and decides before pgx writes its query (tracedStop). The second reading must still signal the
// backend and name the wait.
//
// Control: mark a row's signal (watch.signalled) where a cutting Scan fails, as the watch marks a
// cancel there, and the stop ends the second reading before it is sent: no wait is named, and the
// statement is not cancelled.
func TestACuttingReadingAfterAFailedOneKeepsItsScanPastTheStop(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	pid, blockedErr := waitBehindAReader(t, ctx, url)

	// The first connection the watch is handed goes through the forwarder, which stops passing
	// anything as pgx traces the first cutting reading, before it writes a byte of it, so that query
	// never reaches Postgres. The second goes straight to Postgres. The stop begins as pgx traces the
	// second cutting reading. Both are opened before the watch starts (handedConnections).
	forwarder := startForwarder(t, url)
	direct, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	direct.DefaultQueryExecMode = pgx.QueryExecModeExec
	// Postgres ends a statement that a cancel signal interrupts with this 57014.
	cutsCancel := &pgconn.PgError{Code: queryCanceled, Message: "canceling statement due to user request"}
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	var cuttingReadings atomic.Int32
	firstEnded := make(chan error, 1)
	direct.Tracer = &watchQueryTracer{
		onStart: func(sql string) {
			if !strings.Contains(sql, "pg_cancel_backend") {
				return
			}
			switch cuttingReadings.Add(1) {
			case 1:
				forwarder.stall()
			case 2:
				stop.begin(ctx, running.Load(), cutsCancel)
			}
		},
		onEnd: func(sql string, err error) {
			if strings.Contains(sql, "pg_cancel_backend") && cuttingReadings.Load() == 1 {
				select {
				case firstEnded <- err:
				default:
				}
			}
		},
	}
	throughForwarder := direct.Copy()
	forwarder.route(throughForwarder)
	dial := handedConnections(t, ctx, throughForwarder, direct)
	// An interval past the cut, so no reading before the cut names the wait first.
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, stopDecided)
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to fail at its own bound", firstEnded); err == nil {
		t.Fatal("the first cutting reading ended with no error, want its own bound to end it: the forwarder swallowed its query")
	}
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	s := testwait.Receive(t, "the stop that the second cutting reading's start began to return", stop.stops)
	if s.wait == nil || s.wait.Object != "t" || s.wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("wait = %+v, want AccessExclusiveLock on t: the stop ended the reading that signalled the backend, so it named no wait", s.wait)
	}
	if !s.cancelled {
		t.Errorf("the watch reports no cancel, want one")
	}
	err = testwait.Receive(t, "the blocked statement to be cancelled by the second cutting reading", blockedErr)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
		t.Errorf("the blocked statement ended with %v, want SQLSTATE %s from the second cutting reading", err, queryCanceled)
	}
}

// A cutting reading's dial, where the watch has no connection at the cut, lasts until it connects
// or the watch stops (cancelWaitQuery). Here every dial takes twice the reading's query bound
// (deadlineCancelTimeout) before it connects, the cut has passed as the watch starts, and the
// watch must still cancel the wait, with no dial ended while the watch runs. A slower machine only
// makes the dial later. The watch's interval is an hour, so no pre-cut tick can race the cut and
// dial under an expired bound: every reading is a cutting one, at min(interval, deadlineInterval).
//
// The reading that cancels must also return its row, which names the wait, and a loaded database
// can answer it after its one-second bound. So withSignallingBound gives each cutting reading's
// query what is left of the test's give-up once the dial has handed out its connection, and
// deadlineCancelTimeout until then: a watch that reads that bound before it dials, and bounds the
// dial by it, as the control does, gives its dial one second, as a watch without the option would.
//
// Control: read the cutting reading's bound before its dial and bound the dial and the query by
// it together, and the first dial ends with "context deadline exceeded" before it connects: a dial
// that bound ended was begun again from nothing at the next reading, so on a machine that dials
// slower than it no reading came.
func TestACuttingReadingsDialSlowerThanItsBoundStillCancelsTheWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	pid, blockedErr := waitBehindAReader(t, ctx, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	var handed atomic.Bool
	dialEnded := make(chan error, 1)
	dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
		select {
		case <-ctx.Done():
		case <-time.After(2 * deadlineCancelTimeout):
		}
		if err := ctx.Err(); err != nil {
			select {
			case dialEnded <- err:
			default:
			}
			return nil, nil, err
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			handed.Store(true)
		}
		return conn, nil, err
	}
	w := startWatch(ctx, clock.Real(), time.Hour, dial, pid, time.Now(), true, withSignallingBound(func() time.Duration {
		if !handed.Load() {
			return deadlineCancelTimeout
		}
		return leftOfGiveUp(t)
	}))
	defer w.stop(nil)
	var ended error
	testwait.Until(t, "the watch to cancel the statement after its slow dial", func() (string, bool) {
		select {
		case err := <-dialEnded:
			t.Fatalf("a dial of the watch ended with %v before it connected, with the watch still running: a dial slower than the reading's bound never connects, so nothing cancels the wait", err)
		case ended = <-blockedErr:
			return "the statement ended", true
		default:
		}
		return "the statement still waits", false
	})
	var pgErr *pgconn.PgError
	if !errors.As(ended, &pgErr) || pgErr.Code != queryCanceled {
		t.Fatalf("the blocked statement ended with %v, want SQLSTATE %s from the watch", ended, queryCanceled)
	}
	wait, cancelled, watchErr := w.stop(ended)
	if !cancelled {
		t.Errorf("the watch reports no cancel (watch error %v), want one", watchErr)
	}
	if wait == nil || wait.Object != "t" || wait.Mode != "AccessExclusiveLock" {
		t.Errorf("wait = %+v, want AccessExclusiveLock on t, the wait the cutting reading read", wait)
	}
}

// A stop after the runner's statement ended in a way the cut cannot have caused ends a cutting
// reading still in flight, where no row has said the backend was signalled, rather than wait that
// reading's own bound out (stop). Here the runner waits on a row lock, which the cut does not
// cancel: the first cutting reading reads that wait and signals nothing. As pgx starts the second
// one, the forwarder stops passing Postgres's answers, and the tracer begins the watch's stop with
// the end the runner's statement then returns with, none; the stop decides before pgx writes the
// query (tracedStop). The second reading must end on the stop's cancel (context.Canceled), and the
// watch must record no error for it. The holder then ends, and the runner's statement returns with
// no error, as the stop was told.
//
// withSignallingBound gives the first reading, whose row names the wait, what is left of the
// test's give-up, and the second half of what is left then: long enough that only the stop ends
// it, and short enough that a reading the stop keeps, as the control keeps it, ends at that bound
// and fails the test at its assertion rather than at the give-up.
//
// Control: keep every cutting reading in flight at the stop, whatever the runner's statement ended
// with, and the second reading ends at its own bound instead ("timeout: context deadline exceeded").
func TestAStopAfterAnEndTheCutCannotHaveCausedEndsTheCuttingReadingInFlight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create table t (id int); insert into t values (1)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connect(t, ctx, url)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "select id from t where id = 1 for update"); err != nil {
		t.Fatal(err)
	}
	blocked := connect(t, ctx, url)
	blockedErr := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := blocked.Exec(ctx, "select id from t where id = 1 for update")
		return err
	})
	pid := blocked.PgConn().PID()
	testwait.Until(t, "the statement to wait for the holder's row lock", func() (bool, bool) {
		var waiting bool
		if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and locktype = 'transactionid')`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})

	forwarder := startForwarder(t, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	forwarder.route(config)
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	var cuttingReadings atomic.Int32
	firstEnded := make(chan error, 1)
	secondEnded := make(chan error, 1)
	config.Tracer = &watchQueryTracer{
		onStart: func(sql string) {
			if strings.Contains(sql, "pg_cancel_backend") && cuttingReadings.Add(1) == 2 {
				forwarder.stallResponses()
				stop.begin(ctx, running.Load(), nil)
			}
		},
		onEnd: func(sql string, err error) {
			if !strings.Contains(sql, "pg_cancel_backend") {
				return
			}
			ended := firstEnded
			if cuttingReadings.Load() == 2 {
				ended = secondEnded
			}
			select {
			case ended <- err:
			default:
			}
		},
	}
	dial := handedConnections(t, ctx, config)
	// An interval past the cut, so the first reading is a cutting one.
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	var signallingBounds atomic.Int32
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, stopDecided, withSignallingBound(func() time.Duration {
		if signallingBounds.Add(1) > 1 {
			return leftOfGiveUp(t) / 2
		}
		return leftOfGiveUp(t)
	}))
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to end", firstEnded); err != nil {
		t.Fatalf("the first cutting reading ended with %v, want its row, which names the wait", err)
	}
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	s := testwait.Receive(t, "the stop that the second cutting reading's start began to return", stop.stops)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if ended := testwait.Receive(t, "the runner's statement to return once the holder ended", blockedErr); ended != nil {
		t.Fatalf("the runner's statement ended with %v, want none: the holder ended, and the cut does not cancel a row lock's wait", ended)
	}
	if err := testwait.Receive(t, "the second cutting reading to end", secondEnded); !errors.Is(err, context.Canceled) {
		t.Errorf("the second cutting reading ended with %v, want context.Canceled: the stop waited out a reading whose answer could change nothing", err)
	}
	if s.err != nil {
		t.Errorf("the stop returned the watch error %v, want none: the stop's own end of a reading is no watch failure", s.err)
	}
	if s.cancelled {
		t.Errorf("the watch reports a cancel, want none: no reading signalled the backend, and the stop's end of the second is none")
	}
	if s.wait == nil || s.wait.LockType != "transactionid" {
		t.Errorf("wait = %+v, want the row lock's transactionid wait the first cutting reading read", s.wait)
	}
}

// A stop after a lock_timeout's 55P03 lets the cutting reading in flight finish (stop): that
// reading may be the only one that ever names the wait the error reports, and the holders it
// diagnoses. Here the runner waits for ACCESS EXCLUSIVE behind a reader, the watch's first reading
// is a cutting one, and the stop, given a 55P03, begins as pgx starts that reading and decides
// before pgx writes its query (tracedStop). The reading must still name the wait;
// withSignallingBound gives it what is left of the test's give-up, so no one-second bound decides
// whether it has its row.
//
// Control: end the reading in flight whatever the runner's statement ended with, and the stop
// returns no wait, so the error names no lock and diagnoses no holder.
func TestAStopKeepsACuttingReadingWhereTheWatchHasNamedNoWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	pid, _ := waitBehindAReader(t, ctx, url)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	stop, stopDecided := newTracedStop()
	var running atomic.Pointer[watch]
	var cuttingReadings atomic.Int32
	// The runner's statement ended with its lock_timeout's 55P03, which the cut cannot have
	// caused: Postgres words it "canceling statement due to lock timeout".
	lockTimedOut := &pgconn.PgError{Code: lockNotAvailable, Message: "canceling statement due to lock timeout"}
	config.Tracer = &watchQueryTracer{
		onStart: func(sql string) {
			if strings.Contains(sql, "pg_cancel_backend") && cuttingReadings.Add(1) == 1 {
				stop.begin(ctx, running.Load(), lockTimedOut)
			}
		},
	}
	dial := handedConnections(t, ctx, config)
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	cut := start.Add(time.Second)
	w := startWatch(ctx, fake, 2*time.Second, dial, pid, cut, true, stopDecided, withSignallingBound(func() time.Duration { return leftOfGiveUp(t) }))
	running.Store(w)
	defer w.stop(nil)
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	s := testwait.Receive(t, "the stop that the cutting reading's start began to return", stop.stops)
	if s.err != nil {
		t.Errorf("the stop returned the watch error %v, want none", s.err)
	}
	if s.wait == nil || s.wait.Object != "t" || s.wait.Mode != "AccessExclusiveLock" {
		t.Fatalf("wait = %+v, want AccessExclusiveLock on t: the stop abandoned the only reading that could name the wait, so the error names no lock and diagnoses no holder", s.wait)
	}
}

// A lock_timeout's 55P03 names the lock the statement timed out on, and diagnoses its holder,
// where the watch named an earlier lock of the same statement and the reading of the later one is
// in flight at the stop. One LOCK TABLE takes its tables one after another, each wait under
// lock_timeout on its own (takeFirstLocks), and watchExec reports and diagnoses the wait the watch
// read last, which observe keeps where the statement got past it. Here the runner's LOCK TABLE a,
// b waits behind a holder of a, which the first cutting reading names; that holder then ends, and
// the runner waits behind a holder of b. The forwarder holds the answer of the second cutting
// reading, which reads that wait, and the statement then ends with its lock_timeout's 55P03: the
// function the test gives watchExec returns that end, and the statement itself waits under no
// lock_timeout, so no wall clock decides when it times out. The stop is given that end, and the
// forwarder passes the held answer only once the stop has decided (withStopDecided). The second
// reading must end with its row, not on the stop's cancel (context.Canceled), and the error and
// its diagnosis must name b and b's holder.
//
// Control: end the reading in flight at a 55P03 where the watch has already named a wait, and the
// error names a and diagnoses a's holder, which holds nothing the statement still waits for.
func TestALockTimeoutOnASecondLockNamesThatLockAndItsHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create table a (id int); create table b (id int)"); err != nil {
		t.Fatal(err)
	}
	// holding locks table against the runner's SHARE UPDATE EXCLUSIVE, in a transaction it leaves
	// open, and answers that transaction and its session's pid.
	holding := func(table string) (pgx.Tx, uint32) {
		conn := connect(t, ctx, url)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, "lock table "+table+" in share update exclusive mode"); err != nil {
			t.Fatal(err)
		}
		return tx, conn.PgConn().PID()
	}
	holderOfA, pidOfA := holding("a")
	_, pidOfB := holding("b")
	runner := connect(t, ctx, url)
	pid := runner.PgConn().PID()
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "set local lock_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, "lock table a, b in share update exclusive mode")
		return err
	})
	waitingOn := func(table string) {
		t.Helper()
		testwait.Until(t, "the runner's LOCK TABLE to wait on "+table, func() (bool, bool) {
			var waiting bool
			if err := admin.QueryRow(ctx, `select exists(select 1 from pg_locks where pid = $1 and not granted and relation = to_regclass($2))`, pid, table).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting
		})
	}
	waitingOn("a")

	// The watch reads through the forwarder, in exec mode, which sends Parse, Bind and Execute in
	// one write; the diagnosis reads straight from Postgres. Both connections are opened before
	// the watch starts (handedConnections).
	forwarder := startForwarder(t, url)
	direct, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	watched := direct.Copy()
	forwarder.route(watched)
	watched.DefaultQueryExecMode = pgx.QueryExecModeExec
	var cuttingReadings atomic.Int32
	firstEnded := make(chan error, 1)
	secondEnded := make(chan error, 1)
	watched.Tracer = &watchQueryTracer{
		onEnd: func(sql string, err error) {
			if !strings.Contains(sql, "pg_cancel_backend") {
				return
			}
			switch cuttingReadings.Add(1) {
			case 1:
				firstEnded <- err
			case 2:
				secondEnded <- err
			}
		},
	}
	start := time.Unix(0, 0).UTC()
	fake := clocktest.New(start)
	// The cut falls a second after the start, and the watch's interval, a 25th of the Timeout, past
	// it, so the first reading is a cutting one.
	run := Locking{Timeout: time.Minute, RetryBudget: time.Second, Clock: fake, WatchConn: handedConnections(t, ctx, watched, direct)}.ForRun()
	cut := start.Add(time.Second)
	lockTimedOut := make(chan struct{})
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		bound := LockTimeoutError{Migration: "0001_lock_a_and_b.up.sql", Timeout: run.Timeout}
		return run.watchExec(ctx, runner, bound, nil, false, func(ctx context.Context) error {
			select {
			case <-lockTimedOut:
				return &pgconn.PgError{Code: lockNotAvailable, Message: "canceling statement due to lock timeout"}
			case <-ctx.Done():
				return ctx.Err()
			}
		}, withSignallingBound(func() time.Duration { return leftOfGiveUp(t) }), withStopDecided(forwarder.releaseResponses))
	})
	fake.AwaitArmedAt(t, "the attempt's cut", cut)
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the first cutting reading to end", firstEnded); err != nil {
		t.Fatalf("the first cutting reading ended with %v, want its row, which names the wait on a", err)
	}
	if err := holderOfA.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitingOn("b")
	held := forwarder.holdResponses()
	fake.AwaitArmedAt(t, "the second cutting reading's tick", cut.Add(deadlineInterval))
	fake.Advance(deadlineInterval)
	testwait.Receive(t, "the forwarder to hold the answer of the second cutting reading", held)
	close(lockTimedOut)
	err = testwait.Receive(t, "watchExec to return the statement's lock timeout", done)
	if ended := testwait.Receive(t, "the second cutting reading to end", secondEnded); ended != nil {
		t.Errorf("the second cutting reading ended with %v, want its row: the stop ended the reading of the lock the statement timed out on", ended)
	}
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("watchExec = %v, want a *LockTimeoutError", err)
	}
	if wait := timedOut.Wait; wait == nil || wait.Object != "b" || !slices.ContainsFunc(wait.Holders, func(s Session) bool { return s.PID == pidOfB }) {
		t.Errorf("the error names the wait %+v, want b's, queued behind pid %d, not a's, behind pid %d: %v", wait, pidOfB, pidOfA, err)
	}
	DiagnoseLockTimeout(ctx, err)
	wantDiag := fmt.Sprintf("diagnosis of pid %d", pidOfB)
	if len(timedOut.Diagnoses) != 1 || !strings.Contains(timedOut.Diagnoses[0], wantDiag) {
		t.Errorf("the diagnoses are %q, want one naming %q, b's holder", timedOut.Diagnoses, wantDiag)
	}
}

// A watch takes no reading once it is stopped, so it never dials, nor signs in through the
// caller's signIn, after the statement it watched has returned. A reading that outlasts the watch
// interval leaves the next tick due at once (clock.Ticker's Next), and select chooses at random
// between that tick and the stop. Here each watch's first dial lasts until the stop, and the fake
// clock passes the next tick while it does, so that tick is due as the stop comes.
//
// Control: take the tick without reading the watch's context, and about half of these watches
// dial a second time, after their stop.
func TestAWatchDialsNothingOnceStopped(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const (
			interval = 8 * time.Millisecond
			watches  = 64
		)
		redialedAfterStop := func() bool {
			start := time.Unix(0, 0).UTC()
			fake := clocktest.New(start)
			var dials atomic.Int32
			dialing := make(chan struct{}, 1)
			dial := func(ctx context.Context) (*pgx.Conn, func(), error) {
				if dials.Add(1) == 1 {
					dialing <- struct{}{}
				}
				<-ctx.Done()
				return nil, nil, ctx.Err()
			}
			w := startWatch(context.Background(), fake, interval, dial, 1, time.Time{}, false)
			defer w.stop(nil)
			fake.AwaitArmedAt(t, "the watch's first tick", start.Add(interval))
			fake.Advance(interval)
			testwait.Receive(t, "the watch's first dial", dialing)
			fake.Advance(2 * interval)
			w.stop(nil)
			return dials.Load() > 1
		}
		redialed := 0
		for range watches {
			if redialedAfterStop() {
				redialed++
			}
		}
		if redialed > 0 {
			t.Errorf("%d of %d watches dialed again after they were stopped, want none", redialed, watches)
		}
	})
}

// stringConstants appends to found every string constant of a parse tree: the sval of each String
// message under node.
func stringConstants(node *pg_query.Node, found *[]string) {
	var visit func(protoreflect.Message)
	visit = func(m protoreflect.Message) {
		if s, ok := m.Interface().(*pg_query.String); ok {
			*found = append(*found, s.GetSval())
		}
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			switch {
			case fd.Kind() != protoreflect.MessageKind:
			case fd.IsList():
				for i := range v.List().Len() {
					visit(v.List().Get(i).Message())
				}
			default:
				visit(v.Message())
			}
			return true
		})
	}
	visit(node.ProtoReflect())
}

// A concurrent drop that timed out says what the next attempt does with what it left, and no
// more: it drops the index, and nothing builds it again, since the statement that timed out was a
// drop (a marked migration's, or ExecIndexDrop's for a retired index). A concurrent build's
// timeout keeps its own account, which ends with the build. A drop whose caller tries it again
// itself (CallerRetries, which ExecIndexDrop sets) is named by its own name rather than as a
// migration, and says it is tried again later rather than that the service must start again.
// Control: give the drop the build's text, or the retried drop a migration's ending, and a case
// fails.
func TestADropsLockTimeoutSaysTheNextAttemptDropsItAndNothingBuildsItAgain(t *testing.T) {
	t.Parallel()
	errText := func(drop, retried bool) string {
		return (&LockTimeoutError{
			Migration:        "index retirement public.retired",
			NonTransactional: true,
			Drop:             drop,
			CallerRetries:    retried,
			Timeout:          IndexBuildLockTimeout,
			Err:              &pgconn.PgError{Code: lockNotAvailable},
		}).Error()
	}
	drop := errText(true, false)
	if strings.Contains(drop, "builds the index again") {
		t.Errorf("a drop's timeout says a build follows:\n%s", drop)
	}
	if want := "a concurrent drop may have left the index INVALID; the next attempt drops it"; !strings.Contains(drop, want) {
		t.Errorf("a drop's timeout does not say %q:\n%s", want, drop)
	}
	if want := "a build then builds the index again"; !strings.Contains(errText(false, false), want) {
		t.Errorf("a build's timeout no longer says %q:\n%s", want, errText(false, false))
	}
	if want := "migration index retirement public.retired gave up"; !strings.HasPrefix(drop, want) {
		t.Errorf("a marked migration's drop does not start %q:\n%s", want, drop)
	}
	if want := "then start the service again"; !strings.Contains(drop, want) {
		t.Errorf("a marked migration's drop no longer says %q:\n%s", want, drop)
	}
	retried := errText(true, true)
	if want := "index retirement public.retired gave up"; !strings.HasPrefix(retried, want) {
		t.Errorf("a drop its caller retries does not start %q:\n%s", want, retried)
	}
	if strings.Contains(retried, "start the service again") {
		t.Errorf("a drop its caller retries says the service must start again:\n%s", retried)
	}
	if want := "end the holder or let it finish; the drop is tried again later"; !strings.Contains(retried, want) {
		t.Errorf("a drop its caller retries does not say %q:\n%s", want, retried)
	}
}
