package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const shortLockTimeout = 100 * time.Millisecond

func underLocking(store *Store, timeout time.Duration) *clocktest.Fake {
	fake := clocktest.New(time.Unix(0, 0).UTC())
	store.locking.Clock = fake
	store.locking.Timeout = timeout
	return fake
}

// boundedCopy is a store on s's pool with s's settings, whose migrations, index builds and
// retirements run on c under the given limits.
func boundedCopy(s *Store, c clock.Clock, lockTimeout, statementTimeout time.Duration) *Store {
	bounded := &Store{Pool: s.Pool, storeSettings: s.storeSettings}
	bounded.searchIndexesMissing.Store(s.missingSince())
	bounded.locking.Clock = c
	bounded.locking.Timeout = lockTimeout
	bounded.locking.IndexBuildTimeout = lockTimeout
	bounded.locking.StatementTimeout = statementTimeout
	bounded.locking.RetryBudget = lockTimeout
	return bounded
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
	pid := waitForQueuedLock(t, store, migrationLockKey, relation, mode)
	var waitStart *time.Time
	_ = store.Pool.QueryRow(context.Background(), "select min(waitstart) from pg_locks where pid = $1 and not granted", int32(pid)).Scan(&waitStart)
	fmt.Fprintf(os.Stderr, "DIAGT %s pid=%d queue seen, waitstart=%v\n", time.Now().UTC().Format("15:04:05.000000"), pid, waitStart)
	armed := fake.AwaitArmed(t, "the lock watch's first tick", 1)
	fmt.Fprintf(os.Stderr, "DIAGT %s pid=%d armed %v\n", time.Now().UTC().Format("15:04:05.000000"), pid, armed)
	fake.Set(armed[0])
	fmt.Fprintf(os.Stderr, "DIAGT %s pid=%d set\n", time.Now().UTC().Format("15:04:05.000000"), pid)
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
	return testwait.Until(t, fmt.Sprintf("the runner's backend to wait for a %s lock, with the moment its wait began", locktype), func() (time.Time, bool) {
		var began *time.Time
		if err := store.Pool.QueryRow(ctx, `select min(l.waitstart) from pg_locks l
			where l.locktype = $2 and not l.granted and l.pid in (`+runnerBackend+`)`, migrationLockKey, locktype).Scan(&began); err != nil {
			t.Fatalf("read when the runner's backend began to wait for a %s lock: %v", locktype, err)
		}
		if began != nil {
			return *began, true
		}
		if ended() {
			t.Fatalf("the runner's wait for a %s lock ended before a reading of pg_locks saw it, far short of the lock_timeout it was to wait out", locktype)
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

func migrationKeyHolderDrains(t *testing.T, store *Store) bool {
	t.Helper()
	var drains bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where state = 'idle in transaction' and query = $2 and pid in (select pid `+migrationKeyRows+` and granted))`,
		migrationLockKey, ownerLockGateCallersQuery).Scan(&drains); err != nil {
		t.Fatalf("read whether the migration key's holder waits for older transactions: %v", err)
	}
	return drains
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

const pastTheDrainPause = "past the pause of awaitOwnerLockGateDrain, which the runner arms with the key held, once every transaction that drain can wait for has ended: each move before that only brings the drain's own timeout nearer"

func movePastTheDrainPause(t *testing.T, store *Store, fake *clocktest.Fake) bool {
	t.Helper()
	pastIt := func(now time.Time, pending []time.Time) (time.Time, bool) {
		end := now.Add(ownerLockGateDrainPause)
		return end, len(pending) > 0 && !pending[0].After(end)
	}
	if _, near := pastIt(fake.Now(), fake.Armed()); !near {
		return false
	}
	var drained bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity runner
		where runner.pid in (`+runnerBackend+`) and runner.state = 'idle in transaction' and runner.query = $2
			and not exists (select from pg_stat_activity caller
				where caller.datid = runner.datid and caller.usesysid is not null and caller.pid not in (runner.pid, pg_backend_pid())
					and caller.xact_start <= runner.state_change))`, migrationLockKey, ownerLockGateCallersQuery).Scan(&drained); err != nil {
		t.Fatalf("read whether the runner pauses in awaitOwnerLockGateDrain with no transaction left to wait for: %v", err)
	}
	if !drained {
		return false
	}
	_, moved := fake.SetWhen(pastIt)
	return moved
}

func receiveMovingPastTheKeyPauses(t *testing.T, store *Store, fake *clocktest.Fake, what string, returned <-chan error) error {
	t.Helper()
	var answer error
	testwait.Until(t, what+", the test moving the store's clock past each pause the runner arms between two tries for the migration key once no session holds the key, and "+pastTheDrainPause, func() (string, bool) {
		select {
		case answer = <-returned:
			return "returned", true
		default:
		}
		if movePastTheDrainPause(t, store, fake) {
			return fmt.Sprintf("moved the fake to %s, past the pause of awaitOwnerLockGateDrain", fake.Now()), false
		}
		now := fake.Now()
		armed := fake.Armed()
		if !slices.ContainsFunc(armed, now.Add(KeyPollFirstPause).Equal) {
			return fmt.Sprintf("the fake at %s, no pause of pollSessionKey armed; armed: %v", now, armed), false
		}
		if migrationKeyHeld(t, store) {
			return fmt.Sprintf("the fake at %s, the pause of pollSessionKey armed, and a session holds the key; armed: %v", now, armed), false
		}
		fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
			pause := now.Add(KeyPollFirstPause)
			return pause, slices.ContainsFunc(pending, pause.Equal)
		})
		return fmt.Sprintf("moved the fake past the pause of pollSessionKey at %s", now.Add(KeyPollFirstPause)), false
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
	testwait.Until(t, what+", the test moving the store's clock past each pause a runner arms between two tries for the migration key while no session holds the key, and "+pastTheDrainPause, func() (string, bool) {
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
			if movePastTheDrainPause(t, store, fake) {
				return fmt.Sprintf("not returned: %s; moved the fake to %s, past the pause of awaitOwnerLockGateDrain", strings.Join(left, ", "), fake.Now()), false
			}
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

func TestAStoreOpenReturnsRunsProductionsLockDiscipline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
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
		"migrations/0001_seen.up.sql": {Data: []byte(`create table seen as select
			current_setting('lock_timeout') as lock_timeout,
			(select setting::bigint from pg_settings where name = 'statement_timeout') as statement_ms`)},
	}
	if err := store.migrateThrough(ctx, set, 1); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	var seen string
	var statementMillis int64
	if err := store.Pool.QueryRow(ctx, "select lock_timeout, statement_ms from seen").Scan(&seen, &statementMillis); err != nil {
		t.Fatalf("read the lock_timeout and statement_timeout 0001 ran under: %v", err)
	}
	if seen != "5s" {
		t.Errorf("a migration of a Store Open returned ran under lock_timeout %q, want 5s", seen)
	}
	if statementMillis != pgmigrate.MigrationStatementTimeout.Milliseconds() {
		t.Errorf("a migration of a Store Open returned ran under statement_timeout %d ms, want %d ms", statementMillis, pgmigrate.MigrationStatementTimeout.Milliseconds())
	}
}

func TestTheStatementTimeoutOfABoundedStoreEndsAMigrationStatement(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	conn := connectForTest(t, ctx, database)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the planted migration: %v", err)
	}
	defer tx.Rollback(context.Background())

	giveUp := time.Now().Add(time.Second - testwait.CleanupShare())
	lockTimeout := testdb.LockTimeoutUntil(giveUp, true)
	statementTimeout := testdb.LockTimeoutUntil(giveUp.Add(testwait.CleanupShare()), true)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	locking := boundedCopy(database, fake, lockTimeout, statementTimeout).locking
	migration := pgmigrate.Migration{Version: 1, Name: "0001_sleep.up.sql", SQL: "select pg_sleep(30)"}
	err = locking.Exec(ctx, tx, migration, nil)
	returned := time.Now()
	if state := ReadSQLState(err); !state.Is(pgerrcode.QueryCanceled) ||
		!strings.Contains(state.PgError().Message, "statement timeout") || !strings.Contains(err.Error(), migration.Name) {
		t.Fatalf("the planted migration returned %v; want Postgres's statement timeout (SQLSTATE %s) naming %s", err, pgerrcode.QueryCanceled, migration.Name)
	}
	if at := giveUp.Add(testwait.CleanupShare()); returned.Before(at) {
		t.Errorf("the migration ended %v before CleanupShare past the give-up", at.Sub(returned))
	}
}

// The runner's first pause is longer than this retry budget, so a run whose migration waits past its
// lock timeout gives up after one attempt; under production's three minutes it would pause and try
// again.
func TestAStoreOpenedWithLockingMigratesUnderIt(t *testing.T) {
	t.Parallel()
	database, _ := migratedToOne(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	bounded, err := Open(ctx, database.Pool.Config().ConnString(),
		WithLocking(pgmigrate.Locking{Clock: fake, Timeout: shortLockTimeout, RetryBudget: shortLockTimeout, Deadline: testDeadline(t)}))
	if err != nil {
		t.Fatalf("open a store with a lock discipline of its own: %v", err)
	}
	t.Cleanup(bounded.Pool.Close)
	holdWrite(t, database)
	migrated := make(chan error, 1)
	go func() { migrated <- bounded.migrate(ctx, withOwedTrigger()) }()
	pause := fake.Now().Add(retryPause(1))
	paused := testwait.Until(t, "the migration to give up on its lock, or to pause before another attempt", func() (bool, bool) {
		pausing := slices.ContainsFunc(fake.Armed(), pause.Equal)
		return pausing, pausing || len(migrated) > 0
	})
	if paused {
		t.Fatalf("the run paused to try a lock again; want it to give up, its retry budget of %s spent", shortLockTimeout)
	}
	err = <-migrated
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Migration != "0002_things_owed.up.sql" || timedOut.Timeout != shortLockTimeout || !strings.Contains(err.Error(), "after 1 attempt:") {
		t.Fatalf("migrate = %v, want a lock timeout of 0002 under %s after 1 attempt", err, shortLockTimeout)
	}
}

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

	runner := waitForQueuedLock(t, store, migrationLockKey, "things", "AccessExclusiveLock")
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
