package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const shortLockTimeout = 100 * time.Millisecond

func underLocking(store *Store, timeout time.Duration) *clocktest.Fake {
	fake := clocktest.New(time.Unix(0, 0).UTC())
	store.locking.Clock = fake
	store.locking.Timeout = timeout
	return fake
}

func retryPause(attempt int) time.Duration {
	return min(pgmigrate.LockTimeoutRetryPause<<(attempt-1), pgmigrate.LockTimeoutRetryPauseMax)
}

func awaitThePause(t *testing.T, fake *clocktest.Fake, attempt int) {
	t.Helper()
	fake.AwaitArmedAt(t, fmt.Sprintf("the runner's pause after its attempt %d timed out", attempt), fake.Now().Add(retryPause(attempt)))
}

func movePastThePause(t *testing.T, fake *clocktest.Fake, attempt int) {
	t.Helper()
	awaitThePause(t, fake, attempt)
	fake.Advance(retryPause(attempt))
}

func movePastEveryPause(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	for attempt := 1; attempt < threeAttemptCount; attempt++ {
		movePastThePause(t, fake, attempt)
	}
}

func watchReadsTheWait(t *testing.T, store *Store, fake *clocktest.Fake, relation, mode string) {
	t.Helper()
	waitForQueuedLock(t, store, relation, mode)
	armed := fake.AwaitArmed(t, "the lock watch's first tick", 1)
	fake.Set(armed[0])
}

func everyAttemptTimesOut(t *testing.T, store *Store, fake *clocktest.Fake, relation, mode string) {
	t.Helper()
	for attempt := 1; attempt <= threeAttemptCount; attempt++ {
		watchReadsTheWait(t, store, fake, relation, mode)
		if attempt < threeAttemptCount {
			movePastThePause(t, fake, attempt)
		}
	}
}

func lockWaitBegan(t *testing.T, store *Store, locktype string, ended func() bool) time.Time {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, fmt.Sprintf("a backend of this database to wait for a %s lock, with the moment its wait began", locktype), func() (time.Time, bool) {
		var began *time.Time
		if err := store.Pool.QueryRow(ctx, `select min(l.waitstart) from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where a.datname = current_database() and l.locktype = $1 and not l.granted`, locktype).Scan(&began); err != nil {
			t.Fatalf("read when a wait for a %s lock began: %v", locktype, err)
		}
		if began != nil {
			return *began, true
		}
		if ended() {
			t.Fatalf("the wait for a %s lock ended before a reading of pg_locks saw it, far short of the lock_timeout it was to wait out", locktype)
		}
		return time.Time{}, false
	})
}

func waitedSince(t *testing.T, store *Store, since time.Time) time.Duration {
	t.Helper()
	var waited time.Duration
	if err := store.Pool.QueryRow(context.Background(), "select clock_timestamp() - $1::timestamptz", since).Scan(&waited); err != nil {
		t.Fatalf("read how long it is since %s on the database's clock: %v", since, err)
	}
	return waited
}

func migrationKeyHeld(t *testing.T, store *Store) bool {
	t.Helper()
	var held bool
	if err := store.Pool.QueryRow(context.Background(), "select exists (select 1 "+migrationKeyRows+" and granted)", migrationLockKey).Scan(&held); err != nil {
		t.Fatalf("read whether a session holds the migration key: %v", err)
	}
	return held
}

func awaitTheMigrationKeyFree(t *testing.T, store *Store) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("no session of this database to hold the migration key %d", migrationLockKey), func() (string, bool) {
		if migrationKeyHeld(t, store) {
			return "a session holds the key", false
		}
		return "free", true
	})
}

func receiveMovingPastTheKeyPauses(t *testing.T, store *Store, fake *clocktest.Fake, what string, returned <-chan error) error {
	t.Helper()
	var answer error
	testwait.Until(t, what+", the test moving the store's clock past each pause the runner arms between two tries for the migration key once no session holds the key", func() (string, bool) {
		select {
		case answer = <-returned:
			return "returned", true
		default:
		}
		now := fake.Now()
		armed := fake.Armed()
		if !slices.ContainsFunc(armed, now.Add(KeyPollFirstPause).Equal) {
			return fmt.Sprintf("the fake at %s, no pause of lockMigrations armed; armed: %v", now, armed), false
		}
		if migrationKeyHeld(t, store) {
			return fmt.Sprintf("the fake at %s, lockMigrations' pause armed, and a session holds the key; armed: %v", now, armed), false
		}
		fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
			pause := now.Add(KeyPollFirstPause)
			return pause, slices.ContainsFunc(pending, pause.Equal)
		})
		return fmt.Sprintf("moved the fake past lockMigrations' pause at %s", now.Add(KeyPollFirstPause)), false
	})
	return answer
}

type keyRunner struct {
	name     string
	returned <-chan error
}

func receiveEveryRunnerMovingPastTheKeyPauses(t *testing.T, store *Store, fake *clocktest.Fake, what string, runners []keyRunner) {
	t.Helper()
	returned := make([]bool, len(runners))
	testwait.Until(t, what+", the test moving the store's clock past each pause a runner arms between two tries for the migration key while no session holds the key", func() (string, bool) {
		var left []string
		for i, runner := range runners {
			if returned[i] {
				continue
			}
			select {
			case err := <-runner.returned:
				returned[i] = true
				if err != nil {
					t.Errorf("%s failed: %v", runner.name, err)
				}
			default:
				left = append(left, runner.name)
			}
		}
		if len(left) == 0 {
			return "every runner returned", true
		}
		if migrationKeyHeld(t, store) {
			return fmt.Sprintf("not returned: %s; a session holds the key; armed on the store's clock: %v", strings.Join(left, ", "), fake.Armed()), false
		}
		armed, _ := fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
			if len(pending) == 0 {
				return now, false
			}
			return pending[0], pending[0].Sub(now) <= KeyPollMaxPause
		})
		return fmt.Sprintf("not returned: %s; no session holds the key; armed on the store's clock: %v", strings.Join(left, ", "), armed), false
	})
}

// A Store Open returns runs production's lock discipline, the zero pgmigrate.Locking: its Timeout,
// its IndexBuildTimeout and its RetryBudget are zero, which pgmigrate reads as LockTimeout,
// IndexBuildLockTimeout and LockTimeoutRetryBudget, and its Clock is nil, which pgmigrate reads as
// clock.Real(), the clock of the runner's pauses and lock watch, and which clk reads the same way
// for lockMigrations' pause and the held time a search items fill batch answers
// (fillSearchItemsBatch) alone. They are read from the store (locking) and from Postgres: a
// migration the store applies records the lock_timeout it ran under, 5s. The pauses between
// attempts are pgmigrate's, the same for every Locking: 2 s, doubling from LockTimeoutRetryPause
// up to LockTimeoutRetryPauseMax, 10 s, and the runner tries a step again only while what is left
// of the run's retry budget, LockTimeoutRetryBudget (3 min) at production, holds the next pause.
// The row fails if Open gave the store another Timeout, another IndexBuildTimeout, another
// RetryBudget or another clock.
func TestAStoreOpenReturnsRunsProductionsLockDiscipline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if store.locking.Timeout != 0 {
		t.Errorf("the Timeout of a Store Open returned = %v, want zero, which pgmigrate reads as LockTimeout (%v)", store.locking.Timeout, pgmigrate.LockTimeout)
	}
	if store.locking.IndexBuildTimeout != 0 {
		t.Errorf("the IndexBuildTimeout of a Store Open returned = %v, want zero, which pgmigrate reads as IndexBuildLockTimeout (%v)", store.locking.IndexBuildTimeout, pgmigrate.IndexBuildLockTimeout)
	}
	if store.locking.Clock != nil || store.clk() != clock.Real() {
		t.Errorf("the lock discipline of a Store Open returned runs on %T, from a Clock of %T, want clock.Real() from a nil Clock", store.clk(), store.locking.Clock)
	}
	if store.locking.RetryBudget != 0 {
		t.Errorf("the RetryBudget of a Store Open returned = %v, want zero, which pgmigrate reads as LockTimeoutRetryBudget (%v)", store.locking.RetryBudget, pgmigrate.LockTimeoutRetryBudget)
	}
	if pgmigrate.LockTimeout != 5*time.Second || pgmigrate.LockTimeoutRetryBudget != 3*time.Minute || pgmigrate.LockTimeoutRetryPause != 2*time.Second || pgmigrate.LockTimeoutRetryPauseMax != 10*time.Second {
		t.Errorf("the runner's discipline is LockTimeout %v, a retry budget of %v and a first pause of %v that doubles up to %v, want production's 5s, 3m0s, 2s and 10s", pgmigrate.LockTimeout, pgmigrate.LockTimeoutRetryBudget, pgmigrate.LockTimeoutRetryPause, pgmigrate.LockTimeoutRetryPauseMax)
	}
	set := fstest.MapFS{
		"migrations/0001_seen.up.sql": {Data: []byte("create table seen as select current_setting('lock_timeout') as lock_timeout")},
	}
	if err := store.migrateThrough(ctx, set, 1); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	var seen string
	if err := store.Pool.QueryRow(ctx, "select lock_timeout from seen").Scan(&seen); err != nil {
		t.Fatalf("read the lock_timeout 0001 ran under: %v", err)
	}
	if seen != "5s" {
		t.Errorf("a migration of a Store Open returned ran under lock_timeout %q, want 5s", seen)
	}
}

// At the store's runner: a context that ends a migration after its lock wait ended,
// while the migration runs a statement that waits on no lock, cut no lock wait, so Migrate returns
// the context's error and no *pgmigrate.LockTimeoutError, and its error names no holder. One would
// name the lock the migration already holds and a holder that has left, and tell whoever reads the
// boot's log to end that holder. The lock watch keeps the wait it read after the migration got past
// it, so the wait it answers says nothing of whether the migration still waited when the context
// ended. (internal/pgmigrate's TestACancelAfterTheLockWaitEndedIsNoLockTimeout holds Locking.Exec
// to the same; this row holds the runner that applies it.)
//
// The store runs under production's Timeout on a fake clock, so the lock watch reads only where the
// test moves the fake to its tick: once while the runner waits on the holder's lock, which the
// watch records, and once after the runner holds it and sleeps, which reads no wait and keeps that
// record. The first reading must land inside the 5 s the runner waits before Postgres cancels it,
// the value no slowed step outlasts (watchReadsTheWait). The watch arms each tick only once the
// reading before it is done (clock.Ticker), so the test knows each reading has returned when it
// sees the next tick armed.
func TestACancelAfterTheRunnersLockWaitEndedIsNoLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	fake := underLocking(store, 0)
	start := fake.Now()
	if _, err := store.Pool.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	holderConn := connectForTest(t, ctx, store)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, "lock table things in access share mode"); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{
		"migrations/0001_added.up.sql": {Data: []byte("alter table things add column added int; select pg_sleep(3600)")},
	}
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(cut, set) }()

	waitForQueuedLock(t, store, "things", "AccessExclusiveLock")
	var runner uint32
	if err := store.Pool.QueryRow(ctx, "select pid from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&runner); err != nil {
		t.Fatalf("read the runner's backend, which waits on the holder's lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", runner)
	})
	first := fake.AwaitArmed(t, "the lock watch's first tick", 1)[0]
	interval := first.Sub(start)
	fake.Set(first)
	fake.AwaitArmedAt(t, "the lock watch's tick after its reading of the wait", first.Add(interval))
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the holder: %v", err)
	}
	testwait.Until(t, "the runner to hold the lock and sleep", func() (bool, bool) {
		var sleeping bool
		if err := store.Pool.QueryRow(ctx, `select coalesce(bool_or(wait_event = 'PgSleep'), false) from pg_stat_activity where pid = $1`, runner).Scan(&sleeping); err != nil {
			t.Fatalf("read whether the runner sleeps: %v", err)
		}
		return sleeping, sleeping
	})
	fake.Set(first.Add(interval))
	fake.AwaitArmedAt(t, "the lock watch's tick after its reading of no wait", first.Add(2*interval))
	cancel()
	err = testwait.Receive(t, "migrate to return once its context is cancelled", migrated)
	var named *pgmigrate.LockTimeoutError
	if errors.As(err, &named) {
		t.Errorf("migrate = %v\nwant no *pgmigrate.LockTimeoutError: the migration held its lock and waited on none when the context ended, yet the error names the wait on %+v", err, named.Wait)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("migrate = %v, want errors.Is(context.Canceled) to hold", err)
	}
	if holderPID := "pid " + strconv.FormatUint(uint64(holderConn.PgConn().PID()), 10); err != nil && strings.Contains(err.Error(), holderPID) {
		t.Errorf("migrate = %v, which names the holder (%s) that had left before the context ended", err, holderPID)
	}
}
