package store

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const taskRunStartsMigration = "20261224144057_version_task_run_starts.up.sql"

var versionFormMigrations = []string{
	"20261222010748_artifact_versions_text_form.up.sql",
	"20261222010749_artifact_version_text_functions.up.sql",
	"20261222010750_server_processes_version_forms.up.sql",
	taskRunStartsMigration,
}

var versionPassMigrations = []string{
	"20261222142144_artifact_version_text_runs.up.sql",
	"20261228150206_artifact_version_pass.up.sql",
	"20261228150207_artifact_version_pass_marks.up.sql",
}

var heldTables = []string{"artifact_versions", "server_processes"}

var heldTableModes = []string{"ShareLock", "ShareRowExclusiveLock", "AccessExclusiveLock"}

var previousReleaseLocks = []struct{ table, mode, lockMode string }{
	{"artifact_versions", "access share", "AccessShareLock"},
	{"artifact_versions", "row exclusive", "RowExclusiveLock"},
	{"server_processes", "access share", "AccessShareLock"},
	{"server_processes", "row exclusive", "RowExclusiveLock"},
}

type migrationLockSet struct {
	migrations []string
	after      []string
	findings   func([]relationLock) []lockFinding
	controls   []lockControl
}

type lockControl struct {
	name, table, statement, mode, left string
	blockedBy                          []string
}

func addColumnControl(table string) lockControl {
	return lockControl{
		name:      table + "_add_column",
		table:     table,
		statement: "alter table " + table + " add column lock_control integer",
		mode:      "AccessExclusiveLock",
		left: `select exists(select from information_schema.columns
			where table_name = '` + table + `' and column_name = 'lock_control')`,
		blockedBy: []string{"AccessShareLock", "RowExclusiveLock"},
	}
}

var createTriggerControl = lockControl{
	name:      "artifact_versions_create_trigger",
	table:     "artifact_versions",
	statement: "create trigger lock_control after insert on artifact_versions for each row execute function document_block_versions_owe()",
	mode:      "ShareRowExclusiveLock",
	left:      `select exists(select from pg_trigger where tgname = 'lock_control')`,
	blockedBy: []string{"RowExclusiveLock"},
}

func TestTheVersionFormMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites(t *testing.T) {
	t.Parallel()
	set := migrationLockSet{
		migrations: versionFormMigrations,
		after:      slices.Concat(versionPassMigrations, migrationsFrom(t, readerGrantVersion)),
		findings:   heldTableLockFindings,
		controls:   []lockControl{addColumnControl("artifact_versions"), addColumnControl("server_processes")},
	}
	templates := previousReleaseTemplates(t, set.leftOut())
	requireTheSetTakesNoHeldLock(t, set, previousReleaseStore(t, templates))
	store := previousReleaseStore(t, templates)
	t.Run("Migrate applies them beside the held locks", func(t *testing.T) {
		requireMigrateAppliesTheSetBesideTheHeldLocks(t, set, store)
	})
	t.Run("Migrate applies the later migrations once the locks are released", func(t *testing.T) {
		_, later := set.beside(t)
		before := recordedVersions(t, store)
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatalf("Migrate with no lock held: %v", err)
		}
		if applied := appliedSince(t, store, before); !slices.Equal(applied, later) {
			t.Errorf("Migrate applied %v, want %v", applied, later)
		}
	})
	for _, c := range set.controls {
		t.Run("control: "+c.statement, func(t *testing.T) {
			requireTheRunnerGivesUpOnTheControl(t, set, store, c)
		})
	}
}

var versionPassLockSet = migrationLockSet{
	migrations: versionPassMigrations,
	after:      []string{"20261229080407_content_policy_other.up.sql"},
	findings:   heldTableAnyLockFindings,
}

func TestTheVersionPassMigrationsTakeNoLockOnATableOfThePreviousRelease(t *testing.T) {
	t.Parallel()
	requireTheSetTakesNoHeldLock(t, versionPassLockSet, previousReleaseStore(t, previousReleaseTemplates(t, versionPassLockSet.leftOut())))
}

func TestTheVersionPassMigrationsApplyBesideThePreviousReleasesOpenReadsAndWrites(t *testing.T) {
	t.Parallel()
	requireMigrateAppliesTheSetBesideTheHeldLocks(t, versionPassLockSet, previousReleaseStore(t, previousReleaseTemplates(t, versionPassLockSet.leftOut())))
}

func TestTheLockReadAndTheRunnerRefuseAColumnAddedToArtifactVersions(t *testing.T) {
	t.Parallel()
	requireTheRunnerGivesUpOnTheControl(t, versionPassLockSet, seededHeadStore(t), addColumnControl("artifact_versions"))
}

func TestTheLockReadAndTheRunnerRefuseAColumnAddedToServerProcesses(t *testing.T) {
	t.Parallel()
	requireTheRunnerGivesUpOnTheControl(t, versionPassLockSet, seededHeadStore(t), addColumnControl("server_processes"))
}

func TestTheLockReadAndTheRunnerRefuseATriggerCreatedOnArtifactVersions(t *testing.T) {
	t.Parallel()
	requireTheRunnerGivesUpOnTheControl(t, versionPassLockSet, seededHeadStore(t), createTriggerControl)
}

func (set migrationLockSet) leftOut() []string {
	leftOut := slices.Concat(set.migrations, set.after)
	slices.Sort(leftOut)
	return slices.Compact(leftOut)
}

func (set migrationLockSet) beside(t *testing.T) (beside, later []string) {
	t.Helper()
	migrations := embeddedSet(t, set.migrations)
	last := migrations[len(migrations)-1].Version
	for _, migration := range embeddedSet(t, set.leftOut()) {
		if migration.Version <= last {
			beside = append(beside, migration.Name)
		} else {
			later = append(later, migration.Name)
		}
	}
	return beside, later
}

func appliedSince(t *testing.T, store *Store, before []int) []string {
	t.Helper()
	after := recordedVersions(t, store)
	var applied []string
	for _, migration := range migratedTemplates.migrations(t) {
		if migration.Baseline == nil && slices.Contains(after, migration.Version) && !slices.Contains(before, migration.Version) {
			applied = append(applied, migration.Name)
		}
	}
	return applied
}

func migrationsFrom(t *testing.T, version int) []string {
	t.Helper()
	var names []string
	for _, migration := range migratedTemplates.migrations(t) {
		if migration.Baseline == nil && migration.Version >= version {
			names = append(names, migration.Name)
		}
	}
	return names
}

func requireTheSetTakesNoHeldLock(t *testing.T, set migrationLockSet, read *Store) {
	t.Helper()
	ctx := context.Background()
	migrations := embeddedSet(t, set.migrations)
	for _, migration := range migrations {
		locks := migrationLocks(t, read, migration)
		for _, lock := range locks {
			t.Logf("%s takes %s", migration.Name, lock)
		}
		for _, finding := range set.findings(locks) {
			if migration.Name == taskRunStartsMigration && finding.lock.name == "artifact_version_forms" && finding.lock.mode == "AccessExclusiveLock" {
				continue
			}
			t.Errorf("%s takes %s", migration.Name, finding)
		}
		var formID string
		if migration.Name == taskRunStartsMigration {
			t.Run("task run starts migration yields to an open form read", func(t *testing.T) {
				formID = seedVersionFormForLockTest(t, read)
				locking := read.locking
				locking.Timeout = time.Minute
				requireTaskRunStartsMigrationDoesNotQueue(t, read, formID, func(ctx context.Context, tx pgx.Tx) error {
					return locking.Exec(ctx, tx, migration, read.Pool.Config().BeforeConnect)
				})
			})
		}
		if err := read.MigrateThrough(ctx, migration.Version); err != nil {
			t.Fatalf("apply %s once its locks are read: %v", migration.Name, err)
		}
		if formID != "" {
			var empty bool
			if err := read.Pool.QueryRow(ctx, `select task_run_starts is null from artifact_version_forms where version_id = $1`, formID).Scan(&empty); err != nil || !empty {
				t.Errorf("read the new column on the existing form: null=%t, err=%v", empty, err)
			}
			t.Run("task run starts rollback yields to an open form read", func(t *testing.T) {
				if migration.Down == "" {
					t.Fatal("the task run starts migration has no rollback")
				}
				requireTaskRunStartsMigrationDoesNotQueue(t, read, formID, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local lock_timeout = '1min'`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, migration.Down)
					return err
				})
				if err := runInOneTransaction(t, read, migration.Down); err != nil {
					t.Fatalf("apply the rollback after the reader releases its lock: %v", err)
				}
				if _, err := read.Pool.Exec(t.Context(), `select task_run_starts from artifact_version_forms`); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
					t.Fatalf("read the rollback's removed column: %v, want undefined column", err)
				}
			})
		}
	}
}

func requireMigrateAppliesTheSetBesideTheHeldLocks(t *testing.T, set migrationLockSet, store *Store) {
	t.Helper()
	ctx := context.Background()
	beside, _ := set.beside(t)
	last := embeddedSet(t, beside[len(beside)-1:])[0].Version
	holders := holdThePreviousReleasesLocks(t, store)
	before := recordedVersions(t, store)
	start := time.Now()
	err := store.MigrateThrough(ctx, last)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("Migrate beside the held locks returned after %s: %v", took.Round(time.Millisecond), err)
	}
	applied := appliedSince(t, store, before)
	if !slices.Equal(applied, beside) {
		t.Errorf("Migrate applied %v, want %v", applied, beside)
	}
	for _, problem := range heldLockProblems(t, store, holders) {
		t.Errorf("after Migrate: %s", problem)
	}
	t.Logf("Migrate applied %d migrations in %s: %s", len(applied), took.Round(time.Millisecond), strings.Join(applied, ", "))
	for _, holder := range holders {
		t.Logf("pid %d held %s on %s through the run, idle in its open transaction", holder.pid, holder.lockMode, holder.table)
	}
}

func seededHeadStore(t *testing.T) *Store {
	t.Helper()
	store := openMigratedTestStore(t, latestVersion)
	seedThePreviousRelease(t, store)
	return store
}

func requireTheRunnerGivesUpOnTheControl(t *testing.T, set migrationLockSet, store *Store, c lockControl) {
	t.Helper()
	ctx := context.Background()
	migrations := embeddedSet(t, set.migrations)
	const controlLockTimeout = time.Second
	name := fmt.Sprintf("%d_control_%s.up.sql", freeVersionsBelow(t, migrations[0].Version, 1)[0], c.name)
	control := controlMigration(t, name, c.statement)
	store.locking.RetryBudget = threeAttempts
	fake := underLocking(store, controlLockTimeout)
	pauses := &pauseRecorder{Fake: fake}
	store.locking.Clock = pauses

	locks := migrationLocks(t, store, control)
	for _, lock := range locks {
		t.Logf("%s takes %s", name, lock)
	}
	findings := set.findings(locks)
	for _, finding := range findings {
		t.Logf("the lock read fails %s: it takes %s", name, finding)
	}
	if !slices.ContainsFunc(findings, func(finding lockFinding) bool {
		return finding.lock.name == c.table && finding.lock.mode == c.mode
	}) {
		t.Errorf("the lock read of %s found %v, want %s on %s among them", name, findings, c.mode, c.table)
	}

	withControl := migrationsThrough(t, latestVersion)
	withControl["migrations/"+name] = &fstest.MapFile{Data: []byte(c.statement)}
	holders := holdThePreviousReleasesLocks(t, store)
	var blockers []uint32
	for _, holder := range holders {
		if holder.table == c.table && slices.Contains(c.blockedBy, holder.lockMode) {
			blockers = append(blockers, holder.pid)
		}
	}
	watchConn, onWait := store.locking.WatchConn, store.locking.OnWait
	t.Cleanup(func() { store.locking.WatchConn, store.locking.OnWait = watchConn, onWait })
	store.locking.WatchConn = preOpenedWatchConns(t, store, 2*threeAttemptCount)
	var faultAttempt atomic.Int32
	savedFaults := pgmigrate.FaultForTest
	t.Cleanup(func() { pgmigrate.FaultForTest = savedFaults })
	switch *lockFault {
	case "dequeue":
		pgmigrate.FaultForTest.DropHolders = func() bool { return faultAttempt.Load() == threeAttemptCount }
	case "holders":
		pgmigrate.FaultForTest.DropHolders = func() bool { return true }
	case "werr":
		pgmigrate.FaultForTest.WatchErrWhenNoWait = errors.New("FAULT CONTROL: a forced watch error")
	case "obj":
		pgmigrate.FaultForTest.ObjectSuffix = "_other"
	case "drop":
		pgmigrate.FaultForTest.DropWait = true
	case "early":
		store.locking.RetryBudget = time.Second
	case "extra":
		store.locking.RetryBudget = 30 * time.Second
	case "errholders":
		pgmigrate.FaultForTest.DropErrHolders = true
	case "timeout":
		pgmigrate.FaultForTest.Timeout = 2 * time.Second
	case "firstpause", "thirdpause":
		at := map[string]int{"firstpause": 1, "thirdpause": threeAttemptCount}[*lockFault]
		pgmigrate.FaultForTest.PauseAfter = func(n int, pause time.Duration) time.Duration {
			if n == at {
				return 3 * time.Second
			}
			return pause
		}
	}
	t.Logf("FAULT CONTROL: lock fault %q", *lockFault)
	var readingsMu sync.Mutex
	var returned []pgmigrate.LockWait
	store.locking.OnWait = func(wait pgmigrate.LockWait) {
		readingsMu.Lock()
		defer readingsMu.Unlock()
		returned = append(returned, wait)
	}
	readings := func() []pgmigrate.LockWait {
		readingsMu.Lock()
		defer readingsMu.Unlock()
		return slices.Clone(returned)
	}
	runCtx, cancel := context.WithCancel(ctx)
	migrated := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		migrated <- store.migrate(runCtx, withControl)
	}()
	t.Cleanup(func() {
		testwait.Returns(t, "the control's runner to return once its context is cancelled", func() {
			cancel()
			<-done
		})
	})
	type pauseOrResult struct {
		paused bool
		err    error
	}
	pausedOrReturned := func(attempt int) pauseOrResult {
		return testwait.Until(t, fmt.Sprintf("the runner to pause after attempt %d, or to return", attempt), func() (pauseOrResult, bool) {
			select {
			case err := <-migrated:
				return pauseOrResult{err: err}, true
			default:
			}
			return pauseOrResult{paused: true}, len(pauses.asked()) >= attempt
		})
	}
	var firstSeen, lastFrom int
	var began time.Time
	for attempt := 1; attempt <= threeAttemptCount; attempt++ {
		faultAttempt.Store(int32(attempt))
		if attempt == 1 && *lockFault == "observer" {
			testwait.Until(t, "FAULT CONTROL: attempt 1's pause, asked for before the test reads pg_locks", func() (bool, bool) { return true, len(pauses.asked()) >= 1 })
		}
		ended := func() bool { return len(migrated) > 0 || len(pauses.asked()) >= attempt }
		lastFrom = len(readings())
		waitBegan := testwait.Until(t, fmt.Sprintf("attempt %d of the runner to queue for %s's %s, with the moment its wait began, or to end", attempt, c.table, c.mode), func() (*time.Time, bool) {
			var start *time.Time
			if err := store.Pool.QueryRow(ctx, `select min(waitstart) from pg_locks where relation = $2::regclass and mode = $3 and not granted
				and database = (select oid from pg_database where datname = current_database())
				and pid in (`+runnerBackend+`)`, migrationLockKey, c.table, c.mode).Scan(&start); err != nil {
				t.Fatalf("read when attempt %d of the runner began to wait for %s's %s: %v", attempt, c.table, c.mode, err)
			}
			return start, start != nil || ended()
		})
		if waitBegan != nil {
			if firstSeen == 0 {
				firstSeen, began = attempt, *waitBegan
			}
			testwait.Until(t, fmt.Sprintf("the first tick of attempt %d's lock watch to be armed, or the attempt to end", attempt), func() (bool, bool) {
				_, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
					if len(armed) == 0 || ended() {
						return time.Time{}, false
					}
					return armed[0], true
				})
				return moved, moved || ended()
			})
		}
		if attempt < threeAttemptCount {
			if got := pausedOrReturned(attempt); !got.paused {
				t.Fatalf("the runner returned before its pause after attempt %d: %v", attempt, got.err)
			}
			pause := pauses.asked()[attempt-1]
			if pause != retryPause(attempt) {
				t.Fatalf("the runner paused %s after attempt %d, want %s", pause, attempt, retryPause(attempt))
			}
			fake.AwaitArmedAt(t, fmt.Sprintf("the runner's pause after attempt %d", attempt), fake.Now().Add(pause))
			fake.Advance(pause)
		}
	}
	result := pausedOrReturned(threeAttemptCount)
	if result.paused {
		t.Fatalf("the runner paused %s after its attempt %d, for more attempts than the %d its retry budget allows", pauses.asked()[threeAttemptCount-1], threeAttemptCount, threeAttemptCount)
	}
	err := result.err
	var waited time.Duration
	if firstSeen > 0 {
		waited = waitedSince(t, store, began)
	}

	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || lockTimeout.Migration != name {
		t.Fatalf("the runner beside the held locks answered %v, want a lock timeout of %s", err, name)
	}
	if lockTimeout.Timeout != controlLockTimeout {
		t.Errorf("the runner's error names the lock_timeout %s for its last attempt, want the %s it was given: %v", lockTimeout.Timeout, controlLockTimeout, err)
	}
	namesTheControl := func(wait pgmigrate.LockWait) bool {
		return wait.LockType == "relation" && wait.Mode == c.mode && wait.Object == c.table
	}
	missing := func(wait pgmigrate.LockWait) []uint32 {
		var absent []uint32
		for _, pid := range blockers {
			if !slices.ContainsFunc(wait.Holders, func(holder pgmigrate.Session) bool { return holder.PID == pid }) {
				absent = append(absent, pid)
			}
		}
		return absent
	}
	all := readings()
	last := all[lastFrom:]
	if !slices.ContainsFunc(all, func(wait pgmigrate.LockWait) bool { return namesTheControl(wait) && len(missing(wait)) == 0 }) {
		t.Errorf("no reading of the lock watch in the runner's %d attempts returned its wait for %s on %s behind pids %v; the readings returned %+v", threeAttemptCount, c.mode, c.table, blockers, all)
	}
	wants := []string{fmt.Sprintf("after %d attempts:", threeAttemptCount)}
	switch wait := lockTimeout.Wait; {
	case len(last) == 0:
		if wait != nil || lockTimeout.Diagnoses != nil {
			t.Errorf("the runner's error names the wait %+v and the diagnoses %q, which no reading of its last attempt's lock watch returned: %v", wait, lockTimeout.Diagnoses, err)
		}
		if lockTimeout.WatchErr != nil {
			t.Errorf("the runner's error names no wait, with the watch error %v: a reading that the end of the attempt cancels is dropped with no error", lockTimeout.WatchErr)
		}
		wants = append(wants, "the lock watch did not see which lock")
		t.Logf("no reading of the last attempt's lock watch returned its wait before PostgreSQL's %s lock_timeout ended it, so the error names no lock; %d readings of the earlier attempts returned it", controlLockTimeout, len(all))
	case wait == nil:
		t.Errorf("%d readings of the last attempt's lock watch returned the runner's wait, and its error names none: %v", len(last), err)
	default:
		if !namesTheControl(*wait) {
			t.Errorf("the runner's error names the wait %s %s on %s, want %s on the relation %s: %v", wait.LockType, wait.Mode, wait.Object, c.mode, c.table, err)
		}
		wants = append(wants, "gave up waiting for "+c.mode+" on "+c.table)
		if len(wait.Holders) == 0 && len(last) == 1 && len(last[0].Holders) == 0 && namesTheControl(last[0]) {
			t.Logf("the last attempt's one returning reading named the wait with no holder, as a reading taken as PostgreSQL dequeues the runner does, and the error names that reading")
			break
		}
		if m := missing(*wait); len(m) > 0 {
			t.Errorf("the runner's error names the holders %+v of its wait, without pids %v: %v", wait.Holders, m, err)
		}
		wants = append(wants, "it was queued behind")
		for _, pid := range blockers {
			wants = append(wants, fmt.Sprintf("pid %d (", pid))
		}
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the runner's error lacks %q: %v", want, err)
		}
	}
	switch least := time.Duration(threeAttemptCount-firstSeen+1) * controlLockTimeout; {
	case firstSeen == 0:
		t.Errorf("no reading of pg_locks saw the runner wait for %s on %s in any of its %d attempts", c.mode, c.table, threeAttemptCount)
	case waited < least:
		t.Errorf("the runner gave up %s after the wait of its attempt %d began, on the database's clock, short of %d attempts of the %s lock timeout",
			waited.Round(time.Millisecond), firstSeen, threeAttemptCount-firstSeen+1, controlLockTimeout)
	}
	if slices.Contains(recordedVersions(t, store), control.Version) {
		t.Errorf("the runner recorded %s, which gave up", name)
	}
	var left bool
	if err := store.Pool.QueryRow(ctx, c.left).Scan(&left); err != nil {
		t.Fatalf("look for the control's change: %v", err)
	}
	if left {
		t.Errorf("%s left its change on %s, having given up", name, c.table)
	}
	for _, problem := range heldLockProblems(t, store, holders) {
		t.Errorf("after the runner gave up: %s", problem)
	}
	t.Logf("the runner gave up on %s %s after the wait of its attempt %d began, on the database's clock: %v", name, waited.Round(time.Millisecond), firstSeen, err)
}

// pauseRecorder is the runner's clock in requireTheRunnerGivesUpOnTheControl. pgmigrate pauses
// between lock-timeout attempts through Locking.Clock.Sleep, and the recorder keeps each pause's
// length before the fake arms it, so the test sees a pause of any length as soon as the runner asks
// for it. In that run the retry pause is the only Sleep on the store's clock: the run key renews on
// the real clock, and no other runner holds the migration lock of the test's own database.
type pauseRecorder struct {
	*clocktest.Fake
	mu     sync.Mutex
	pauses []time.Duration
}

func (r *pauseRecorder) Sleep(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	r.pauses = append(r.pauses, d)
	r.mu.Unlock()
	return r.Fake.Sleep(ctx, d)
}

func (r *pauseRecorder) asked() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pauses)
}

// preOpenedWatchConns gives the runner's lock watches, and the diagnosis each timed-out attempt
// reads, connections to the store's database that were opened before the run: n of them, then a
// new dial each once they are used up. n = 2*threeAttemptCount covers the watch and the diagnosis
// of each attempt. A lock watch dials its connection at its first tick, and that tick comes inside
// the wait it is to read, which the control's lock_timeout ends after one second on the wall clock.
// On a loaded machine the dial alone can use most of that second, and Postgres then ends the wait
// before a reading returns, so the runner's error names no lock ("the lock watch did not see which
// lock"). pgmigrate's own tests open their watch connections before the run for the same reason
// (preOpenedWatchConn in its lock_test.go).
func preOpenedWatchConns(t *testing.T, store *Store, n int) func(context.Context) (*pgx.Conn, func(), error) {
	t.Helper()
	config := store.Pool.Config().ConnConfig
	if *lockFault == "late" || *lockFault == "werr" {
		config.Tracer = lateLastReadingAfter(config.Tracer)
	}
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
		conn, err := pgx.ConnectConfig(t.Context(), config.Copy())
		if err != nil {
			t.Fatalf("open a connection for the runner's lock watch before the run: %v", err)
		}
		opened <- conn
	}
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
		select {
		case conn := <-opened:
			return conn, nil, nil
		default:
		}
		conn, err := pgx.ConnectConfig(ctx, config.Copy())
		return conn, nil, err
	}
}

var lockFault = flag.String("lock_fault", "", "FAULT CONTROL, reverted before merge")

type lateLastReading struct{ started atomic.Int32 }

func lateLastReadingAfter(next pgx.QueryTracer) pgx.QueryTracer {
	if next == nil {
		return &lateLastReading{}
	}
	return multitracer.New(next, &lateLastReading{})
}

func (l *lateLastReading) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "where w.pid = $1 and not w.granted") && l.started.Add(1) == threeAttemptCount {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*lateLastReading) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func seedVersionFormForLockTest(t *testing.T, store *Store) string {
	t.Helper()
	ctx := t.Context()
	var formID string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifact_version_forms (version_id)
		select v.id from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.project_key = 'LOCK' and a.slug = 'notes' and v.number = 1
		returning version_id::text`).Scan(&formID); err != nil {
		t.Fatalf("seed the version form before the migration: %v", err)
	}
	return formID
}

func requireTaskRunStartsMigrationDoesNotQueue(t *testing.T, store *Store, formID string, execute func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	const readForm = `select version_id::text from artifact_version_forms where version_id = $1`
	var heldID string
	if err := holder.QueryRow(ctx, readForm, formID).Scan(&heldID); err != nil || heldID != formID {
		t.Fatalf("hold a read of form %s: read %q, err=%v", formID, heldID, err)
	}

	observer, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Release()
	holderPID := BackendPID(holder)
	var held bool
	if err := observer.QueryRow(ctx, `
		select exists (select 1 from pg_locks where pid = $1 and granted
			and relation = 'public.artifact_version_forms'::regclass and mode = 'AccessShareLock')
	`, holderPID).Scan(&held); err != nil || !held {
		t.Fatalf("reader %d does not hold the form table: held=%t, err=%v", holderPID, held, err)
	}

	conn := connectForTest(t, ctx, store)
	attempt, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback(context.Background())
	attemptPID := conn.PgConn().PID()
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	finished := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		finished <- execute(probeCtx, attempt)
	}()
	defer func() {
		cancel()
		<-exited
	}()
	testwait.Until(t, "the task run starts migration to yield to the existing reader", func() (bool, bool) {
		var queued bool
		if err := observer.QueryRow(probeCtx, `
			select exists (select 1 from pg_locks where pid = $1 and not granted
				and relation = 'public.artifact_version_forms'::regclass and mode = 'AccessExclusiveLock')
		`, attemptPID).Scan(&queued); err != nil {
			t.Fatalf("observe the migration's lock attempt: %v", err)
		}
		if queued {
			t.Fatal("the task run starts migration queued behind the open read")
		}
		select {
		case err := <-finished:
			if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("migration beside the open read returned %v, want lock not available", err)
			}
			return true, true
		default:
			return false, false
		}
	})
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatalf("roll back the contended migration: %v", err)
	}
	var freshID string
	if err := observer.QueryRow(probeCtx, readForm, formID).Scan(&freshID); err != nil || freshID != formID {
		t.Fatalf("read form %s while the original reader remains open: read %q, err=%v", formID, freshID, err)
	}
}

func embeddedSet(t *testing.T, names []string) []pgmigrate.Migration {
	t.Helper()
	var set []pgmigrate.Migration
	for _, migration := range migratedTemplates.migrations(t) {
		if slices.Contains(names, migration.Name) {
			set = append(set, migration)
		}
	}
	if len(set) != len(names) {
		t.Fatalf("the embedded set holds %d of the migrations %v", len(set), names)
	}
	return set
}

func freeVersionsBelow(t *testing.T, version, count int) []int {
	t.Helper()
	held := map[int]bool{}
	for _, migration := range migratedTemplates.migrations(t) {
		held[migration.Version] = true
	}
	var free []int
	for candidate := version - 1; len(free) < count && candidate > 0; candidate-- {
		if !held[candidate] {
			free = append(free, candidate)
		}
	}
	if len(free) < count {
		t.Fatalf("no %d free migration versions below %d", count, version)
	}
	return free
}

func previousReleaseTemplates(t *testing.T, leftOut []string) *templateLadder {
	t.Helper()
	base := slices.DeleteFunc(slices.Clone(migratedTemplates.migrations(t)), func(migration pgmigrate.Migration) bool {
		return slices.Contains(leftOut, migration.Name) || coversAny(migration, leftOut)
	})
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return base })
	ladder.useBaseline = true
	admin := adminDatabaseURL(t)
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(time.Now())); err != nil {
			t.Errorf("drop the previous release's templates: %v", err)
		}
	})
	return ladder
}

func previousReleaseStore(t *testing.T, templates *templateLadder) *Store {
	t.Helper()
	admin := adminDatabaseURL(t)
	migrations := templates.migrations(t)
	template := templates.template(t, admin, migrations[len(migrations)-1].Version)
	store := openTemplateCopy(t, admin, template)
	seedThePreviousRelease(t, store)
	return store
}

func coversAny(migration pgmigrate.Migration, names []string) bool {
	if migration.Baseline == nil {
		return false
	}
	return slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool {
		return slices.Contains(names, covered.Identity.Name)
	})
}

func seedThePreviousRelease(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `
		with project as (
			insert into projects (key, name, default_assignee) values ('LOCK', 'Locks', 'alice@example.com')
			returning key
		), document as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select key, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}' from project
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, '# Notes' from document`); err != nil {
		t.Fatalf("write a version of a document: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', 'build-before', '{K0}', $1)`, OwnerLockProtocol); err != nil {
		t.Fatalf("register a server process: %v", err)
	}
}

type relationLock struct {
	name, mode string
	existed    bool
}

func (l relationLock) String() string {
	if !l.existed {
		return fmt.Sprintf("%s on %s, which it creates", l.mode, l.name)
	}
	return fmt.Sprintf("%s on %s", l.mode, l.name)
}

func migrationLocks(t *testing.T, store *Store, migration pgmigrate.Migration) []relationLock {
	t.Helper()
	ctx := context.Background()
	rows, err := store.Pool.Query(ctx, "select oid from pg_class")
	if err != nil {
		t.Fatalf("read the relations before %s: %v", migration.Name, err)
	}
	oids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the relations before %s: %v", migration.Name, err)
	}
	existed := make(map[uint32]bool, len(oids))
	for _, oid := range oids {
		existed[oid] = true
	}
	tx, err := connectForTest(t, ctx, store).Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", migration.Name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.locking.Exec(ctx, tx, migration, store.Pool.Config().BeforeConnect); err != nil {
		t.Fatalf("run %s's statements: %v", migration.Name, err)
	}
	rows, err = tx.Query(ctx, `
		select l.relation, l.relation::regclass::text, l.mode
		from pg_locks l
		where l.locktype = 'relation' and l.pid = pg_backend_pid()
			and l.relation <> 'pg_catalog.pg_locks'::regclass
		order by 2, 3`)
	if err != nil {
		t.Fatalf("read the locks of %s: %v", migration.Name, err)
	}
	var locks []relationLock
	for rows.Next() {
		var relation uint32
		var lock relationLock
		if err := rows.Scan(&relation, &lock.name, &lock.mode); err != nil {
			t.Fatalf("read the locks of %s: %v", migration.Name, err)
		}
		lock.existed = existed[relation]
		locks = append(locks, lock)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the locks of %s: %v", migration.Name, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll %s back: %v", migration.Name, err)
	}
	return locks
}

type lockFinding struct {
	lock   relationLock
	reason string
}

func (f lockFinding) String() string { return f.lock.String() + ", " + f.reason }

func heldTableLockFindings(locks []relationLock) []lockFinding {
	var findings []lockFinding
	for _, lock := range locks {
		switch {
		case slices.Contains(heldTables, lock.name) && lock.mode == "AccessExclusiveLock":
			findings = append(findings, lockFinding{lock, "which waits behind the previous release's open reads and writes of it"})
		case slices.Contains(heldTables, lock.name) && slices.Contains(heldTableModes, lock.mode):
			findings = append(findings, lockFinding{lock, "which waits behind the previous release's open writes of it"})
		case lock.existed && lock.mode == "AccessExclusiveLock":
			findings = append(findings, lockFinding{lock, "a relation that existed before the migration, which waits behind every open read of it"})
		}
	}
	return findings
}

func heldTableAnyLockFindings(locks []relationLock) []lockFinding {
	findings := heldTableLockFindings(locks)
	for _, lock := range locks {
		if slices.Contains(heldTables, lock.name) && !slices.ContainsFunc(findings, func(finding lockFinding) bool { return finding.lock == lock }) {
			findings = append(findings, lockFinding{lock, "a lock on a table the previous release reads and writes"})
		}
	}
	return findings
}

type heldLock struct {
	table, lockMode string
	pid             uint32
}

func holdThePreviousReleasesLocks(t *testing.T, store *Store) []heldLock {
	t.Helper()
	holders := make([]heldLock, 0, len(previousReleaseLocks))
	for _, lock := range previousReleaseLocks {
		holders = append(holders, heldLock{table: lock.table, lockMode: lock.lockMode, pid: holdLock(t, store, lock.table, lock.mode)})
	}
	if problems := heldLockProblems(t, store, holders); len(problems) > 0 {
		t.Fatalf("the previous release's locks are not held: %s", strings.Join(problems, "; "))
	}
	return holders
}

func heldLockProblems(t *testing.T, store *Store, holders []heldLock) []string {
	t.Helper()
	var problems []string
	for _, holder := range holders {
		var state string
		var granted bool
		err := store.Pool.QueryRow(context.Background(), `
			select coalesce(a.state, ''), exists(select from pg_locks l where l.pid = a.pid and l.locktype = 'relation'
				and l.relation = $2::regclass and l.mode = $3 and l.granted)
			from pg_stat_activity a where a.pid = $1`, holder.pid, holder.table, holder.lockMode).Scan(&state, &granted)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			problems = append(problems, fmt.Sprintf("pid %d, which held %s on %s, has no session", holder.pid, holder.lockMode, holder.table))
		case err != nil:
			t.Fatalf("read the lock pid %d holds: %v", holder.pid, err)
		case !granted || state != "idle in transaction":
			problems = append(problems, fmt.Sprintf("pid %d is %q and holds %s on %s granted: %t, want idle in transaction and granted",
				holder.pid, state, holder.lockMode, holder.table, granted))
		}
	}
	return problems
}

func controlMigration(t *testing.T, name, statement string) pgmigrate.Migration {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/" + name: {Data: []byte(statement)}}, "migrations")
	if err != nil || len(migrations) != 1 {
		t.Fatalf("load %s: %v (%d migrations)", name, err, len(migrations))
	}
	return migrations[0]
}
