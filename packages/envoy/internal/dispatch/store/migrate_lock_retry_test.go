package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withOwedTrigger is thingsBase plus a pending 0002 that adds a row trigger to things: a function and
// a create trigger, which takes SHARE ROW EXCLUSIVE on things and so waits behind an open write.
func withOwedTrigger() fstest.MapFS {
	return fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_owed.up.sql": {Data: []byte(
			"create function owe() returns trigger language plpgsql as $$ begin return null; end $$;\n" +
				"create trigger things_owed after insert on things for each row execute function owe();")},
	}
}

// holdWrite opens a connection of its own and leaves a transaction open that has written to
// things, holding ROW EXCLUSIVE on it, as a request that writes and has not committed does. It
// returns the transaction and the holder's backend pid.
func holdWrite(t *testing.T, store *Store) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "insert into things (id, kind) values (1, 'written')"); err != nil {
		t.Fatal(err)
	}
	return held, holder.PgConn().PID()
}

// A migration queued behind an open write gives up at its lock_timeout, rolls back, holding
// nothing while it pauses, and tries again; once the writer commits, the next attempt applies it.
// The timed-out attempt is logged with the lock, the writer, the writer's diagnosis and the
// budget it is retried within, production's pgmigrate.LockTimeoutRetryBudget.
//
// The store runs under pgmigrate.LockTimeout, 5 s, on a fake clock: the logged lock and writer are
// what the lock watch read, and its reading must land inside the wait (watchReadsTheWait). Under a
// shorter Timeout a runner whose wait gives up sooner passes - one that sets a shorter lock_timeout
// after its pin, locks NOWAIT, or bounds the wait by anything else short of 5 s - and no assertion
// that ends sooner fails on each of those. So the test waits out the 5 s:
// the first attempt's wait for the writer, read on the database's clock from the moment
// pg_locks gives as its start (lockWaitBegan) to the runner's pause after it (waitedSince), lasts
// at least 5 s, which each of those fails. The wall clock from migrate's start would not do: it
// also counts what the runner does before that wait begins, so a slow start lets a shorter wait
// pass. The writer commits in the pause the runner arms on the store's clock once its first
// attempt has timed out (awaitThePause), and the test then moves the clock past that pause.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the runner's attempt lines.
func TestMigrateTriesALockTimeoutAgainAndAppliesOnceTheWriterCommits(t *testing.T) {
	ctx := context.Background()
	store, _ := migratedToOne(t)
	fake := underLocking(store, pgmigrate.LockTimeout)
	logs := captureLogs(t)
	held, pid := holdWrite(t, store)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, withOwedTrigger()) }()
	// The trigger's wait for the writer, which the runner's pause after the first attempt, or
	// migrate's return, says is over.
	pause := fake.Now().Add(retryPause(1))
	began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
	watchReadsTheWait(t, store, fake, "things", "ShareRowExclusiveLock")
	// Past the first attempt's lock_timeout and into the pause, then let the writer go.
	awaitThePause(t, fake, 1)
	if waited := waitedSince(t, store, began); waited < pgmigrate.LockTimeout {
		t.Errorf("the first attempt gave up %s after its wait for the writer began, on the database's clock, short of the store's %s lock_timeout: something shorter ended its wait",
			waited.Round(time.Millisecond), pgmigrate.LockTimeout)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(retryPause(1))
	if err := testwait.Receive(t, "migrate to return once the writer committed", migrated); err != nil {
		t.Fatalf("migrate once the writer committed: %v", err)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Errorf("schema version = %d, want 2", got)
	}
	out := logs.String()
	holder := "pid " + strconv.FormatUint(uint64(pid), 10)
	for _, want := range []string{
		"the runner tries it again", "migration=0002_things_owed.up.sql", "attempt=1", "budget=" + pgmigrate.LockTimeoutRetryBudget.String(),
		"gave up waiting for ShareRowExclusiveLock on things", holder, "diagnosis of " + holder,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "attempt=2") {
		t.Errorf("a second attempt timed out after the writer committed:\n%s", out)
	}
}

// A migration whose lock wait outlasts its lock_timeout on every attempt fails the runner after
// three attempts under threeAttempts, applies nothing, and its error names the writer it was
// queued behind with the writer's diagnosis. Each attempt is logged.
//
// The store runs under pgmigrate.LockTimeout on a fake clock: the error's writer is what the lock
// watch read, and its reading must land inside the wait (everyAttemptTimesOut).
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read and count the runner's attempt lines.
func TestMigrateFailsNamingTheWriterOnceEveryAttemptTimesOut(t *testing.T) {
	ctx := context.Background()
	store, _ := migratedToOne(t)
	store.locking = threeAttempts
	fake := underLocking(store, pgmigrate.LockTimeout)
	logs := captureLogs(t)
	_, pid := holdWrite(t, store)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, withOwedTrigger()) }()
	everyAttemptTimesOut(t, store, fake, "things", "ShareRowExclusiveLock")
	err := testwait.Receive(t, "migrate to give up after its last attempt", migrated)
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || lockTimeout.Migration != "0002_things_owed.up.sql" {
		t.Fatalf("migrate = %v, want a lock timeout of 0002", err)
	}
	holder := "pid " + strconv.FormatUint(uint64(pid), 10)
	for _, want := range []string{
		"after 3 attempts:", "gave up waiting for ShareRowExclusiveLock on things",
		"it was queued behind " + holder,
		"diagnosis of " + holder + ", read when refused: state idle in transaction, xact_start ",
		"relation things RowExclusiveLock granted",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	if got := schemaVersion(t, store); got != 1 {
		t.Errorf("schema version = %d, want 1: the migration must not apply", got)
	}
	out := logs.String()
	if n := strings.Count(out, "migration=0002_things_owed.up.sql"); n != threeAttemptCount {
		t.Errorf("logged %d timed-out attempts, want %d:\n%s", n, threeAttemptCount, out)
	}
	if !strings.Contains(out, "on its last attempt; the next pause would take the run's timed-out attempts and pauses past its retry budget, so the runner fails") {
		t.Errorf("logs lack the last attempt:\n%s", out)
	}
}

// lockTimeoutSlack is how far past MigrationLockTimeout a wait that the runner's lock_timeout ends
// may read on the database's clock in
// TestTheRunnerGivesUpEachTryWithinItsLockTimeoutAndHoldsAQueuedReaderNoLonger: the server's cancel
// of the wait once its timer fires and the test's polls of pg_locks, not a bound the runner keeps.
// Under pgmigrate.LockTimeout each wait lasts ten times as long, so that runner fails by seconds.
const lockTimeoutSlack = 500 * time.Millisecond

// Production's runner gives up each try of a migration queued behind a held lock within
// MigrationLockTimeout, and a read queued behind that try waits no longer. A holder keeps ACCESS
// SHARE on things, as a long read does. 0002's alter waits for ACCESS EXCLUSIVE behind it on every
// try (its first lock, SHARE UPDATE EXCLUSIVE, conflicts with no read), and in each try a read of
// things on a connection of the store's pool queues behind the alter's request. Read on the
// database's clock, each try's wait lasts from the moment pg_locks gives as its start until
// pg_locks no longer shows it: at least MigrationLockTimeout, so Postgres's lock_timeout ended it,
// and at most lockTimeoutSlack past it. Each read that pg_locks showed queued took no longer than
// that from its statement's start to its answer, and at least one read queued. The store keeps
// production's Timeout and retries under threeAttempts' budget on a fake clock, which the test
// moves past each pause, so the runner gives up after three tries with a
// *pgmigrate.LockTimeoutError under MigrationLockTimeout.
//
// The control is the runner under pgmigrate.LockTimeout (migrationLocking answering locking as it
// is): each try waits 5 s, and the test fails on the first try's wait and its read.
func TestTheRunnerGivesUpEachTryWithinItsLockTimeoutAndHoldsAQueuedReaderNoLonger(t *testing.T) {
	// Not parallel: it holds each wait to a bound on the database's clock, which the package's tests beside it could stretch.
	ctx := context.Background()
	store, _ := migratedToOne(t)
	store.locking.RetryBudget = threeAttempts.RetryBudget
	fake := underLocking(store, 0)
	holdLock(t, store, "things", "access share")
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":       thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_added.up.sql": {Data: []byte("alter table things add column added integer")},
	}
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, set) }()
	type answer struct {
		took time.Duration
		err  error
	}
	readsQueued := 0
	for try := 1; try <= threeAttemptCount; try++ {
		pause := fake.Now().Add(retryPause(try))
		began := lockWaitBegan(t, store, "relation", func() bool { return len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal) })
		reader, err := store.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readerPID := reader.Conn().PgConn().PID()
		answered := make(chan answer, 1)
		go func() {
			// The simple protocol sends one message, whose receipt statement_timestamp() marks,
			// before the statement waits for its lock on things.
			var took time.Duration
			err := reader.QueryRow(ctx, "select clock_timestamp() - statement_timestamp() from (select count(*) from things) counted", pgx.QueryExecModeSimpleProtocol).Scan(&took)
			answered <- answer{took, err}
		}()
		readQueued := false
		waited := testwait.Until(t, "try "+strconv.Itoa(try)+"'s wait for things to end", func() (time.Duration, bool) {
			var since time.Duration
			var runnerWaits, readerWaits bool
			if err := store.Pool.QueryRow(ctx, `select clock_timestamp() - $1::timestamptz,
				exists(select 1 from pg_locks where relation = 'things'::regclass and mode = 'AccessExclusiveLock' and not granted),
				exists(select 1 from pg_locks where pid = $2 and not granted)`, began, readerPID).Scan(&since, &runnerWaits, &readerWaits); err != nil {
				t.Fatalf("read try %d's wait: %v", try, err)
			}
			readQueued = readQueued || readerWaits
			return since, !runnerWaits
		})
		if waited < MigrationLockTimeout || waited > MigrationLockTimeout+lockTimeoutSlack {
			t.Errorf("try %d's wait for ACCESS EXCLUSIVE on things lasted %s on the database's clock, want from %s to %s: the runner's lock_timeout is MigrationLockTimeout", try, waited.Round(time.Millisecond), MigrationLockTimeout, MigrationLockTimeout+lockTimeoutSlack)
		}
		read := testwait.Receive(t, "try "+strconv.Itoa(try)+"'s read of things to answer", answered)
		reader.Release()
		if read.err != nil {
			t.Fatalf("try %d's read of things: %v", try, read.err)
		}
		if readQueued {
			readsQueued++
			if read.took > MigrationLockTimeout+lockTimeoutSlack {
				t.Errorf("try %d's read of things, queued behind the runner's request, took %s on the database's clock, want at most %s", try, read.took.Round(time.Millisecond), MigrationLockTimeout+lockTimeoutSlack)
			}
		}
		if try < threeAttemptCount {
			movePastThePause(t, fake, try)
		}
	}
	if readsQueued == 0 {
		t.Errorf("no read of things queued behind the runner's request in any of its %d tries, so none tested the wait a queued read has", threeAttemptCount)
	}
	err := testwait.Receive(t, "migrate to give up after its last try", migrated)
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) {
		t.Fatalf("migrate = %v, want a *pgmigrate.LockTimeoutError of 0002's alter", err)
	}
	if lockTimeout.Timeout != MigrationLockTimeout || lockTimeout.FirstLock {
		t.Errorf("migrate gave up under a lock_timeout of %s (first lock %t), want 0002's alter under MigrationLockTimeout (%s)", lockTimeout.Timeout, lockTimeout.FirstLock, MigrationLockTimeout)
	}
	if !strings.Contains(err.Error(), "after "+strconv.Itoa(threeAttemptCount)+" attempts:") {
		t.Errorf("migrate = %v, want it to give up after %d attempts", err, threeAttemptCount)
	}
}
