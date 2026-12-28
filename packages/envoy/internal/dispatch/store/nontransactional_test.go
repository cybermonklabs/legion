package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitForInvalidIndex waits for the INVALID catalog entry a concurrent build writes before it
// waits for the transactions it must see out, and returns that index's oid. A build's ungranted
// wait is on a virtualxid rather than on the relation, so waitForQueuedLock cannot see it. Its one
// bound is the test binary's deadline less testwait's margin (testwait.Until): what comes before
// the build, the runner's first parse of a marked migration among it, takes as long as it takes.
func waitForInvalidIndex(t *testing.T, store *Store, name string) uint32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("an INVALID %s while the concurrent build waits", name), func() (uint32, bool) {
		// Not built yet, or already valid on a database this test cannot have reached, is no answer.
		oid, valid, found := indexValidity(t, store, name)
		return oid, found && !valid
	})
}

// indexValidity reads the index of the given name from pg_index: its oid, whether it is valid,
// and whether there is one.
func indexValidity(t *testing.T, store *Store, name string) (oid uint32, valid, found bool) {
	t.Helper()
	err := store.Pool.QueryRow(context.Background(), `select i.indexrelid, i.indisvalid from pg_index i
		join pg_class c on c.oid = i.indexrelid where c.relname = $1`, name).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, false
	}
	if err != nil {
		t.Fatalf("read %s from pg_index: %v", name, err)
	}
	return oid, valid, true
}

// migrationKeyRows selects the rows of pg_locks that are advisory locks on migrationLockKey in
// the current database, with the key as $1. Postgres stores a lock on a bigint key in two oids, its
// high 32 bits as classid and its low 32 bits as objid, with objsubid 1 (two int4 keys have
// objsubid 2), and the rows are read by that split. migrationKeyLocks counts them,
// migrationKeyLockPids lists their sessions and migrationKeyHeld reads whether one is granted, all
// through it, so the shape of an advisory-key row (locktype, database, classid, objid, objsubid) is
// written once.
const migrationKeyRows = `from pg_locks where locktype = 'advisory'
	and database = (select oid from pg_database where datname = current_database())
	and classid = ($1::bigint >> 32)::oid and objid = ($1::bigint & 4294967295)::oid and objsubid = 1`

// migrationKeyLocks counts the advisory locks held on migrationLockKey in this store's database.
// It reads pg_locks through store.Pool, which is where a leaked key would be: pg_locks is the
// whole server's, so a pooled connection sees the rows of every session, its own included, and
// the leak these tests are about is a pooled connection handed back while it still holds the key.
func migrationKeyLocks(t *testing.T, store *Store) int {
	t.Helper()
	var held int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) "+migrationKeyRows, migrationLockKey).Scan(&held); err != nil {
		t.Fatalf("count the migration key's advisory locks: %v", err)
	}
	return held
}

// migrationKeyWaitingRunners counts the runners that have said they are waiting for
// migrationLockKey. lockMigrations writes one record the first time its try for the key is
// refused, and none at all for a runner granted the key straight away, so one such record is one
// runner that is in the poll rather than still on its way to its first try. They are read by the
// "key" attribute every record this runner writes about the key carries, the way
// migrationKeyErrorMessages reads the ERROR ones, and by the message, so that the record written
// when the same runner's wait ends is no second count of it.
//
// The log is all a waiting runner leaves behind here. A poll holds nothing open between two
// tries, so a runner waiting for the key shows in no catalog of the server at all: pg_locks has
// an ungranted advisory row only for the blocking wait lockMigrations refuses.
func migrationKeyWaitingRunners(records []slog.Record) int {
	waiting := 0
	for _, record := range records {
		if record.Level != slog.LevelInfo || !strings.Contains(record.Message, "waiting for it") {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "key" && attr.Value.Kind() == slog.KindInt64 && attr.Value.Int64() == migrationLockKey {
				waiting++
				return false
			}
			return true
		})
	}
	return waiting
}

func TestMigrateConcurrentIndexHoldsMigrationLockAndRetriesAnUnrecordedBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": {Data: []byte("create table things (kind text)")},
		"migrations/0002_index.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
	}
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatal(err)
	}
	// This run was transactional throughout, so both of its pooled connections had to unlock
	// before they went back: nothing closed one out of the pool to cover for them.
	if held := migrationKeyLocks(t, store); held != 0 {
		t.Fatalf("migration lock leaked: %d advisory locks on the key after a transactional run", held)
	}
	// The event trigger runs in the build's own session and checks the lock while it builds.
	// Recording the version fails once, after the concurrent statement has already committed.
	if _, err := store.Pool.Exec(ctx, `
		create function require_migration_lock() returns event_trigger language plpgsql as $$
		begin
			if not exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'
				and classid = 0 and objid = 8150001 and objsubid = 1 and granted) then
				raise exception 'concurrent build lost the migration lock';
			end if;
		end $$;
		create event trigger require_migration_lock on ddl_command_start when tag in ('CREATE INDEX') execute function require_migration_lock();
		create function refuse_index_version() returns trigger language plpgsql as $$
		begin
			if current_setting('lock_timeout') <> '5s' then
				raise exception 'version record lost its lock_timeout';
			end if;
			raise exception 'version record deliberately failed';
		end $$;
		create trigger refuse_index_version before insert on schema_migrations for each row execute function refuse_index_version();
	`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(ctx, set); err == nil || !strings.Contains(err.Error(), "version record deliberately failed") {
		t.Fatalf("migrate = %v, want failure after the build", err)
	}
	var oid uint32
	if err := store.Pool.QueryRow(ctx, "select 'things_kind'::regclass::oid").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	if got := schemaVersion(t, store); got != 1 {
		t.Fatalf("failed version record advanced to %d", got)
	}
	if _, err := store.Pool.Exec(ctx, "drop trigger refuse_index_version on schema_migrations"); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("retry after version recording failed: %v", err)
	}
	var retriedOID uint32
	if err := store.Pool.QueryRow(ctx, "select 'things_kind'::regclass::oid").Scan(&retriedOID); err != nil {
		t.Fatal(err)
	}
	if retriedOID != oid || schemaVersion(t, store) != 2 {
		t.Fatalf("retry rebuilt the index or failed to record version: oid %d -> %d, version %d", oid, retriedOID, schemaVersion(t, store))
	}
	// Every connection that took the key gives it back, the failed attempt's included: the two
	// transactional sites unlock before they release, and the concurrent build's connection unlocks
	// before it closes after the failed attempt (freeKeyThenClose) and before its reset and release
	// after the retry (freeKeyThenRelease), so the key is free the moment migrate returns.
	if held := migrationKeyLocks(t, store); held != 0 {
		t.Fatalf("migration lock leaked: %d advisory locks on the key after migrate returned", held)
	}
}

func TestMigrateTransactionalFailureStillRollsBackTheWholeMigration(t *testing.T) {
	t.Parallel()
	store := openEmptyTestStore(t)
	set := fstest.MapFS{"migrations/0001_fail.up.sql": {Data: []byte("create table rolled_back (id integer); select 1 / 0;")}}
	if err := store.migrate(context.Background(), set); err == nil {
		t.Fatal("failing migration succeeded")
	}
	var exists bool
	if err := store.Pool.QueryRow(context.Background(), "select to_regclass('rolled_back') is not null").Scan(&exists); err != nil || exists {
		t.Fatalf("transactional DDL survived failure: %v, %v", exists, err)
	}
	if schemaVersion(t, store) != 0 {
		t.Fatal("failed transactional migration recorded its version")
	}
	// Both sites of this run held the key on a pooled connection - the version table's and the
	// failing migration's - and nothing closed one out of the pool afterwards, so this is where a
	// connection handed back to the pool while it still holds the key shows up.
	if held := migrationKeyLocks(t, store); held != 0 {
		t.Errorf("migration lock leaked: %d advisory locks on the key after a failed migration", held)
	}
}

//nolint:paralleltest // captureLogs replaces the process's default logger.
func TestCoveringIndexMigrationKeepsItsBuildWhileItReportsAnOldSnapshot(t *testing.T) {
	ctx := testwait.Context(t)
	store, _ := migratedToOne(t)
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	// Refuse a build whose own lock_timeout could discard the index and change its
	// snapshot cutoff. This probes the migration connection, not the observer.
	if _, err := store.Pool.Exec(ctx, `
		create function require_one_build() returns event_trigger language plpgsql as $$
		begin
			if current_setting('lock_timeout') <> '0' then
				raise exception 'startup build can time out and lose its snapshot cutoff';
			end if;
		end $$;
		create event trigger require_one_build on ddl_command_start when tag in ('CREATE INDEX')
			execute function require_one_build();
	`); err != nil {
		t.Fatal(err)
	}
	holder := connectForTest(t, ctx, store)
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `select pg_current_snapshot(), 'private text of the snapshot holder'`); err != nil {
		t.Fatal(err)
	}
	holderPID := holder.PgConn().PID()
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/20261221100612_user_threads_unread_covering.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
	}
	buildCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var result error
	go func() {
		defer close(done)
		result = store.migrate(buildCtx, set)
	}()
	defer func() { cancel(); <-done }()
	oid := testwait.Until(t, "build waiting for this old snapshot", func() (uint32, bool) {
		select {
		case <-done:
			t.Fatalf("migration returned before the holder released its snapshot: %v", result)
		default:
		}
		var id uint32
		err := store.Pool.QueryRow(ctx, `select index_relid from pg_stat_progress_create_index
			where datname = current_database() and phase = 'waiting for old snapshots' and current_locker_pid = $1`, holderPID).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return id, id != 0
	})
	armed := fake.AwaitArmed(t, "the build's watch tick", 1)
	fake.Set(armed[0])
	observed := testwait.Until(t, "the live holder diagnosis", func() (string, bool) {
		out := logs.String()
		return out, strings.Contains(out, fmt.Sprintf("pid %d", holderPID)) &&
			strings.Contains(out, "transaction open") && strings.Contains(out, "pg_current_snapshot")
	})
	if strings.Contains(observed, "private text of the snapshot holder") {
		t.Fatal("the live holder diagnosis exposed the statement's literal")
	}
	if acquired := store.Pool.Stat().AcquiredConns(); acquired != 2 {
		t.Fatalf("the build and its lock watch must both use pooled connections; acquired %d, want 2", acquired)
	}
	if version := schemaVersion(t, store); version != 1 {
		t.Fatalf("migration recorded version %d while the build was still blocked", version)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if result != nil {
		t.Fatal(result)
	}
	if built, valid, found := indexValidity(t, store, "things_kind"); !found || !valid || oid != built {
		t.Fatalf("build did not keep index oid %d: got %d, valid %t, found %t", oid, built, valid, found)
	}
	if version := schemaVersion(t, store); version != 20261221100612 {
		t.Fatalf("completed build recorded version %d, want 20261221100612", version)
	}
}

func TestDeferredIndexesBuildTheSecondIndexAfterTheFirstFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openEmptyTestStore(t)
	// This table has everything the dismissed index needs but no unread column.
	if _, err := store.Pool.Exec(ctx, `create table user_threads (
		login text, replied_at timestamptz, dismissed_at timestamptz, thread_id text,
		project_key text, issue_key text, artifact_id text);
		create table legion_current (value jsonb, field text)`); err != nil {
		t.Fatal(err)
	}
	if err := store.MigrateDeferredIndexes(ctx); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("deferred migrations returned %v, want the unread index's missing column error", err)
	}
	if _, valid, found := indexValidity(t, store, "user_threads_dismissed_covering"); !found || !valid {
		t.Fatal("failure of the unread build skipped the dismissed index")
	}
	var unread, dismissed bool
	if err := store.Pool.QueryRow(ctx, `select
		exists (select from schema_migrations where version = 20261221100612),
		exists (select from schema_migrations where version = 20261221120305)`).Scan(&unread, &dismissed); err != nil {
		t.Fatal(err)
	}
	if unread || !dismissed {
		t.Fatalf("recorded unread=%t dismissed=%t; want only dismissed", unread, dismissed)
	}
}

func TestCoveringIndexMigrationDoesNotRetryAStatementError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _ := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, `
		create sequence build_attempts;
		create function count_build_attempt() returns event_trigger language plpgsql as $$
		begin
			perform nextval('build_attempts');
		end $$;
		create event trigger count_build_attempt on ddl_command_start when tag in ('CREATE INDEX')
			execute function count_build_attempt();
	`); err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/20261221100612_user_threads_unread_covering.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (missing);")},
	}
	if err := store.migrate(ctx, set); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("migration returned %v, want the missing column error", err)
	}
	var attempts int
	if err := store.Pool.QueryRow(ctx, `select last_value from build_attempts where is_called`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("the failing CREATE ran %d times, want one attempt", attempts)
	}
	if version := schemaVersion(t, store); version != 1 {
		t.Fatalf("failed build recorded version %d, want only version 1", version)
	}
}

// A unique concurrent build over a table that holds two rows of one key fails, and the runner
// reports it: migrate returns Postgres's unique violation, which names the index, with the key the
// rows share, records no version for the build, and leaves no valid index of that name, so nothing
// counts the build as done. Once one of the two rows is gone, the next migrate drops the INVALID
// index the failed build left, builds the index again and records the version, and the index then
// refuses a second row of the key. The control is a runner that takes the failed build for one
// that succeeded: its migrate returns nil over the duplicate and records the version.
func TestMigrateReportsAUniqueConcurrentBuildOverADuplicateKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": {Data: []byte("create table things (kind text); insert into things values ('same'), ('same'), ('other')")},
		"migrations/0002_index.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists things_kind on things (kind);")},
	}
	err := store.migrate(ctx, set)
	if !ReadSQLState(err).Is(pgerrcode.UniqueViolation) || !strings.Contains(err.Error(), `could not create unique index "things_kind"`) || !strings.Contains(err.Error(), "Key (kind)=(same) is duplicated") {
		t.Fatalf("migrate = %v, want the unique violation of things_kind, naming the key two rows share", err)
	}
	t.Logf("the failed build: %v", err)
	if got := schemaVersion(t, store); got != 1 {
		t.Fatalf("schema version after the failed build = %d, want 1: the build's version was recorded", got)
	}
	leftover, valid, found := indexValidity(t, store, "things_kind")
	if found && valid {
		t.Fatalf("after the failed build things_kind is a valid index (oid %d), want none or an INVALID one", leftover)
	}
	if _, err := store.Pool.Exec(ctx, "delete from things where ctid in (select ctid from things where kind = 'same' limit 1)"); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate once the duplicate is gone = %v, want the index built and its version recorded", err)
	}
	oid, valid, found := indexValidity(t, store, "things_kind")
	if !found || !valid || oid == leftover {
		t.Fatalf("after the second migrate things_kind is oid %d, valid %t, found %t; want a valid index other than the leftover %d", oid, valid, found, leftover)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Fatalf("schema version after the second migrate = %d, want 2", got)
	}
	_, err = store.Pool.Exec(ctx, "insert into things values ('same')")
	if !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("a second 'same' = %v, want the unique index to refuse it", err)
	}
	if held := migrationKeyLocks(t, store); held != 0 {
		t.Errorf("migration lock leaked: %d advisory locks on the key after migrate returned", held)
	}
}

// A runner frees the migration key before it returns, whatever its last step: a set whose last
// migration is transactional or a concurrent build, a concurrent build that gives up at its lock
// timeout on every attempt, and a migration that fails, transactional or a concurrent build. Each
// step frees the key with pg_advisory_unlock before it returns (unlockSessionKey,
// freeKeyThenClose, freeKeyThenRelease). A close alone frees it only once Postgres has ended the
// connection's backend, which pgx's Close does not wait for. Where a build frees the key by its
// close alone, the concurrent-build row finds the key still held at migrate's return in 13 of 300
// runs in the pod (-count=300, no -race), so one green run does not show that the unlock is there.
//
// Each row reads pg_locks on a connection of its own, opened before migrate starts, the moment
// migrate returns, and fails naming each session that still holds the key, beside the sessions the
// row's concurrent builds ran on. The give-up row is the timed-out build of
// TestMigrateRecordsTheVersionAfterATimedOutConcurrentBuild with a writer that stays, so each
// attempt's connection ends on an error path. It also reads pg_locks each time the runner has armed
// its pause between two attempts, which the runner arms once the attempt's step has returned, and it
// runs on a fake clock, which the test moves past each pause, under shortLockTimeout and
// threeAttempts' budget, since no verdict reads how long an attempt waited. Its builds wait under
// shortLockTimeout too (IndexBuildTimeout), so each attempt times out behind the writer within this
// test, where pgmigrate.IndexBuildLockTimeout's five minutes would wait the writer out.
func TestMigrateFreesTheMigrationKeyBeforeItReturns(t *testing.T) {
	t.Parallel()
	const build = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);"
	for _, row := range []struct {
		name string
		// last is the set's 0002, after thingsBase's 0001, which the database already records.
		last string
		// failBuild fails the concurrent build once its statement has returned
		// (afterNonTransactionalStatement), before its version is recorded.
		failBuild bool
		// giveUp holds a write open on things through every attempt, which the build must see out,
		// so each attempt gives up at its lock timeout.
		giveUp bool
		// wantErr is a text migrate's error must hold, empty where migrate must succeed.
		wantErr string
	}{
		{name: "a set ending in a transactional migration", last: "alter table things add column note text"},
		{name: "a set ending in a concurrent build", last: build},
		{name: "a concurrent build that gives up at its lock timeout", last: build, giveUp: true, wantErr: fmt.Sprintf("after %d attempts", threeAttemptCount)},
		{name: "a transactional migration that fails", last: "alter table things add column note text; select 1 / 0", wantErr: "division by zero"},
		{name: "a concurrent build that fails", last: build, failBuild: true, wantErr: "the build failed after its statement"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, _ := migratedToOne(t)
			set := fstest.MapFS{
				"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
				"migrations/0002_last.up.sql":   {Data: []byte(row.last)},
			}
			var buildsMu sync.Mutex
			var builds []uint32
			store.afterNonTransactionalStatement = func(_ context.Context, conn *pgx.Conn) error {
				buildsMu.Lock()
				builds = append(builds, conn.PgConn().PID())
				buildsMu.Unlock()
				if row.failBuild {
					return errors.New("the build failed after its statement")
				}
				return nil
			}
			watcher := connectForTest(t, ctx, store)
			keyFree := func(when string) {
				t.Helper()
				// One round trip, with no statement to prepare first, so the reading lands as soon
				// after migrate's return as the test can send it.
				rows, err := watcher.Query(ctx, "select pid "+migrationKeyRows+" and granted order by pid", pgx.QueryExecModeExec, migrationLockKey)
				if err != nil {
					t.Fatalf("read the sessions holding the migration key: %v", err)
				}
				holders, err := pgx.CollectRows(rows, pgx.RowTo[int32])
				if err != nil {
					t.Fatalf("read the sessions holding the migration key: %v", err)
				}
				if len(holders) > 0 {
					buildsMu.Lock()
					ran := slices.Clone(builds)
					buildsMu.Unlock()
					t.Errorf("%s, sessions %v still held the migration key %d (the row's concurrent builds ran on %v): the runner left the key held after the step that took it had returned", when, holders, migrationLockKey, ran)
				}
			}
			var fake *clocktest.Fake
			if row.giveUp {
				store.locking.RetryBudget = threeAttempts
				store.locking.IndexBuildTimeout = shortLockTimeout
				fake = underLocking(store, shortLockTimeout)
				holdWrite(t, store)
			}
			// A runner left in a pause by a failure of this row returns once the row ends.
			running, stop := context.WithCancel(ctx)
			t.Cleanup(stop)
			migrated := make(chan error, 1)
			go func() { migrated <- store.migrate(running, set) }()
			if row.giveUp {
				for attempt := 1; attempt < threeAttemptCount; attempt++ {
					awaitThePause(t, fake, attempt)
					keyFree(fmt.Sprintf("once attempt %d had given up and the runner had armed its pause", attempt))
					fake.Advance(retryPause(attempt))
				}
			}
			err := testwait.Receive(t, "migrate to return", migrated)
			keyFree(fmt.Sprintf("the moment migrate returned %v", err))
			switch {
			case row.wantErr == "" && err != nil:
				t.Errorf("migrate = %v, want nil", err)
			case row.wantErr != "" && (err == nil || !strings.Contains(err.Error(), row.wantErr)):
				t.Errorf("migrate = %v, want an error holding %q", err, row.wantErr)
			case err != nil && strings.Contains(err.Error(), "was not freed"):
				t.Errorf("migrate = %v: the runner's unlock did not free the key it held", err)
			}
			var lockTimeout *pgmigrate.LockTimeoutError
			if row.giveUp && !errors.As(err, &lockTimeout) {
				t.Errorf("migrate = %v, want a *pgmigrate.LockTimeoutError from the build that gave up", err)
			}
		})
	}
}

// The pod stopped mid-migration INFRA-1973 is about, at the layer that holds the key. The sleep
// is still in flight when the context is cancelled, so pgx's deadline watcher closes the
// connection over the migration statement's own failure, and BeginFunc's rollback then fails on
// a connection already closed; a cancel landing between two statements reaches the same place by
// the rollback's own failure instead (pgx's tx.go, die). Either way the deferred unlock finds a
// closed connection, and the session took the key with it, so this leaves no advisory lock
// behind and logs no ERROR about the key - the unlock is told the connection was closed before
// it and says so instead. The records are read by the key they carry rather than by their level
// alone, because an unrelated ERROR somewhere else on a boot's path says nothing about this one.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read what the runner logs about the migration key.
func TestACancelledMigrationEndsTheKeyWithItsSessionAndLogsNoError(t *testing.T) {
	store := openEmptyTestStore(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	set := fstest.MapFS{"migrations/0001_slow.up.sql": {Data: []byte("create table slow (id integer); select pg_sleep(30);")}}
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, set) }()
	waitForRunningStatement(t, store, "pg_sleep(30)")
	cancel()
	if err := testwait.Receive(t, "the cancelled migration to return", migrated); !errors.Is(err, context.Canceled) {
		t.Fatalf("migrate = %v, want the cancellation", err)
	}
	// The key goes with the session, and the session goes when the server reads the end of the
	// socket pgx closed, which is not the same instant. Everything else here is already settled.
	// Its one bound is the test binary's deadline less testwait's margin (testwait.Until).
	testwait.Until(t, "the migration key's advisory locks to end with the cancelled migration's session (while they stay, the lock leaked)", func() (int, bool) {
		held := migrationKeyLocks(t, store)
		return held, held == 0
	})
	closedConnection := false
	for _, record := range records.Records() {
		if strings.Contains(record.Message, "connection was closed before the unlock") {
			closedConnection = true
		}
	}
	if keyErrors := migrationKeyErrorMessages(records.Records()); len(keyErrors) > 0 {
		t.Errorf("a cancelled migration logged errors about the migration key: %v", keyErrors)
	}
	if !closedConnection {
		t.Error("the unlock did not meet the closed connection a cancelled transaction leaves, so this run proves nothing about what it logs")
	}
	if schemaVersion(t, store) != 0 {
		t.Error("the cancelled migration recorded its version")
	}
}

// migrationKeyErrorMessages are the messages of the records written at ERROR about
// migrationLockKey: the level unlockSessionKey uses for a key that may still be held, and the
// "key" attribute every record this runner writes about the key carries. Reading them by that
// attribute is what tells an ERROR about the key apart from any other ERROR a boot writes.
func migrationKeyErrorMessages(records []slog.Record) []string {
	var messages []string
	for _, record := range records {
		if record.Level < slog.LevelError {
			continue
		}
		aboutTheKey := false
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "key" && attr.Value.Kind() == slog.KindInt64 && attr.Value.Int64() == migrationLockKey {
				aboutTheKey = true
				return false
			}
			return true
		})
		if aboutTheKey {
			messages = append(messages, record.Message)
		}
	}
	return messages
}

// waitForGoneBackend waits for the backend pid to leave pg_stat_activity, which is how a test
// says a connection was closed out of its pool rather than handed back to it: a pooled
// connection's session stays, a destroyed one's ends. The server reads the end of the socket a
// moment after the close, so this waits rather than looks once. Its one bound is the test
// binary's deadline less testwait's margin (testwait.Until), and stayed, what a backend that
// stays means, goes in the failure.
func waitForGoneBackend(t *testing.T, store *Store, pid int32, stayed string) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("backend %d to leave pg_stat_activity (while it stays, %s)", pid, stayed), func() (int, bool) {
		var alive int
		if err := store.Pool.QueryRow(ctx, "select count(*) from pg_stat_activity where pid = $1", pid).Scan(&alive); err != nil {
			t.Fatalf("look for backend %d: %v", pid, err)
		}
		return alive, alive == 0
	})
}

// waitForPollingBackend waits for the backend lockMigrations is polling the key on and returns
// its pid. It reads that backend's last statement rather than a running one (waitForRunningStatement),
// because a poll refused the key is idle between two tries and that is most of the time it
// waits. Its one bound is the test binary's deadline less testwait's margin (testwait.Until).
//
// The statement it looks for is spelled in two halves on purpose: this query's own text reaches
// pg_stat_activity as well, and a pooled connection that has just run it must not be mistaken
// for the one polling for the key.
func waitForPollingBackend(t *testing.T, store *Store) int32 {
	t.Helper()
	ctx := context.Background()
	polling := testwait.Until(t, "a backend of this database to poll for the migration key", func() ([]int32, bool) {
		var pids []int32
		rows, err := store.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid()
			and query like '%pg_try_advisory' || '_lock%'`)
		if err != nil {
			t.Fatalf("look for the backend polling for the key: %v", err)
		}
		for rows.Next() {
			var pid int32
			if err := rows.Scan(&pid); err != nil {
				t.Fatalf("read the polling backend's pid: %v", err)
			}
			pids = append(pids, pid)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the backends polling for the key: %v", err)
		}
		if len(pids) > 1 {
			t.Fatalf("%d backends of this database polled for the migration key; this test expects one", len(pids))
		}
		return pids, len(pids) == 1
	})
	return polling[0]
}

// migrationKeyLockPids are the sessions holding or waiting for an advisory lock on
// migrationLockKey in this store's database, so a test can say whose the locks left behind are
// rather than only how many there are.
func migrationKeyLockPids(t *testing.T, store *Store) []int32 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), "select pid "+migrationKeyRows+" order by pid", migrationLockKey)
	if err != nil {
		t.Fatalf("read the sessions holding the migration key: %v", err)
	}
	var pids []int32
	for rows.Next() {
		var pid int32
		if err := rows.Scan(&pid); err != nil {
			t.Fatalf("read a holder's pid: %v", err)
		}
		pids = append(pids, pid)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the sessions holding the migration key: %v", err)
	}
	return pids
}

// unlockSessionKey's other branch, the ERROR one: duty.FreeSessionLock met a live connection and
// its unlock did not answer true, so what that session holds is unknown and the connection must
// not serve anyone else. The migration here gives the key back itself, which is what drives the
// real runner into that branch: pg_advisory_unlock is the session's, not the transaction's, so
// the key is gone the moment the migration's own statement runs, and the deferred unlock then
// meets pg_advisory_unlock answering false - the same false FreeSessionLock gets from a session
// whose unlock did not land, which is the case this branch exists for and cannot tell apart.
//
// The migration records the pid it ran on, so this can say what happened to that connection: its
// session ends (FreeSessionLock hijacks and closes it), rather than going back to the pool where
// the next caller would take and release a key this session may still hold.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the ERROR the runner logs about the key.
func TestAnUnlockThatDoesNotLandLogsAtErrorAndEndsItsConnection(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	set := fstest.MapFS{"migrations/0001_loose.up.sql": {Data: []byte(fmt.Sprintf(
		"create table loose (pid integer);\ninsert into loose values (pg_backend_pid());\nselect pg_advisory_unlock(%d);",
		migrationLockKey))}}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate a set whose migration releases the key: %v", err)
	}
	var pid int32
	if err := store.Pool.QueryRow(ctx, "select pid from loose").Scan(&pid); err != nil {
		t.Fatalf("read the pid the migration ran on: %v", err)
	}
	keyErrors := migrationKeyErrorMessages(records.Records())
	if len(keyErrors) != 1 || !strings.Contains(keyErrors[0], "was not released") {
		t.Errorf("the records about the key at ERROR are %v; want the one saying the key was not released", keyErrors)
	}
	waitForGoneBackend(t, store, pid, "the connection whose unlock answered false went back to the pool instead of being closed out of it")
}

// inMigrationLockTx's failed-lock path, the one no test reached: lockMigrations fails where the
// key may already have been granted, so the connection's lock state is unknown and it is closed
// out of the pool rather than unlocked or released. A boot cancelled inside the poll is the
// ordinary way in - the pod stopped while queued behind another runner's migration.
//
// The test's own session holds the key throughout, so the boot can only ever be inside
// lockMigrations, and the cancel lands there. What the path promises is what this asserts: the
// cancellation reaches the caller, the boot leaves no lock on the key behind (the test's holder
// keeps the only one), and the connection it may have been granted the key on serves nobody
// else, which is its session ending. Nothing is logged at ERROR about the key here: this path
// does not reach an unlock at all.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read that the runner logs no ERROR about the key.
func TestABootCancelledWaitingForTheKeyClosesItsConnectionOutOfThePool(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the session that holds the key while the boot waits: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.WithoutCancel(ctx)) })
	var holderPid int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&holderPid); err != nil {
		t.Fatalf("read the holding session's pid: %v", err)
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatalf("take the migration key on the test's own session: %v", err)
	}
	booting, cancel := context.WithCancel(ctx)
	defer cancel()
	set := fstest.MapFS{"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"]}
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(booting, set) }()
	pid := waitForPollingBackend(t, store)
	cancel()
	if err := testwait.Receive(t, "migrate to return once its boot, waiting for the key, was cancelled", migrated); !errors.Is(err, context.Canceled) {
		t.Fatalf("migrate = %v, want the cancellation of a boot waiting for the key", err)
	}
	waitForGoneBackend(t, store, pid, "the connection of a boot whose wait for the key failed stayed in the pool, where its next caller gets a connection that may hold the key")
	pids := migrationKeyLockPids(t, store)
	if len(pids) != 1 || pids[0] != holderPid {
		t.Errorf("the sessions on the key are %v; want the test's own holder (%d) alone", pids, holderPid)
	}
	if keyErrors := migrationKeyErrorMessages(records.Records()); len(keyErrors) > 0 {
		t.Errorf("a boot cancelled before it held the key logged errors about the key: %v", keyErrors)
	}
	// The boot failed before inMigrationLockTx opened its transaction, so its first migration -
	// the version table itself - never ran.
	var created bool
	if err := store.Pool.QueryRow(ctx, "select to_regclass('schema_migrations') is not null").Scan(&created); err != nil {
		t.Fatalf("look for schema_migrations: %v", err)
	}
	if created {
		t.Error("the cancelled boot created schema_migrations, so its wait for the key did not fail where this test needs it to")
	}
}

// waitForRunningStatement waits for a backend of this database other than the caller's to be
// running a statement that holds substring, which is how a test reaches into a migration while
// it is still open. Its one bound is the test binary's deadline less testwait's margin
// (testwait.Until).
func waitForRunningStatement(t *testing.T, store *Store, substring string) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, fmt.Sprintf("a backend of this database to run %s", substring), func() (int, bool) {
		var running int
		if err := store.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid()
			and state = 'active' and query like '%' || $1 || '%'`, substring).Scan(&running); err != nil {
			t.Fatalf("look for a backend running %s: %v", substring, err)
		}
		return running, running > 0
	})
}

func TestWindowOwnerMigrationKeepsAnExistingValidPartialIndex(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, 20261102233625)
	ctx := context.Background()
	// This is the index already present where the original form of 20261102233625 ran.
	if _, err := store.Pool.Exec(ctx, `create index embeddings_window_owner on embeddings
		(kind, split_part(id, '#', 1)) where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')`); err != nil {
		t.Fatal(err)
	}
	var before uint32
	if err := store.Pool.QueryRow(ctx, "select 'embeddings_window_owner'::regclass::oid").Scan(&before); err != nil {
		t.Fatal(err)
	}
	migrateAbove(t, store, 20261102233625, 20261102233630)
	var after uint32
	var valid, partial bool
	if err := store.Pool.QueryRow(ctx, `select indexrelid, indisvalid, indpred is not null
		from pg_index where indexrelid = 'embeddings_window_owner'::regclass`).Scan(&after, &valid, &partial); err != nil {
		t.Fatal(err)
	}
	if after != before || !valid || !partial {
		t.Fatalf("existing index changed: oid %d -> %d, valid %v, partial %v", before, after, valid, partial)
	}
}

func TestWindowOwnerMigrationBuildsAValidPartialIndex(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, 20261102233630)
	var valid, partial bool
	if err := store.Pool.QueryRow(context.Background(), `select indisvalid, indpred is not null
		from pg_index where indexrelid = 'embeddings_window_owner'::regclass`).Scan(&valid, &partial); err != nil {
		t.Fatal(err)
	}
	if !valid || !partial {
		t.Fatalf("new owner index must be valid and partial over window kinds: valid %v, partial %v", valid, partial)
	}
}

// INFRA-1973's own sequence at the layer that records a version: a concurrent build cancelled at
// the runner's lock_timeout leaves an INVALID index of the migration's own name, and the retry
// drops that leftover, builds the index again and records the migration's version. The store's
// builds wait under pgmigrate.LockTimeout here (store.locking), so the first attempt times out
// behind the writer within this test, where pgmigrate.IndexBuildLockTimeout's five minutes would
// wait the writer out.
//
// The store runs under production's Timeout, 5 s, and an IndexBuildTimeout of the same 5 s, on a
// fake clock. Under a shorter IndexBuildTimeout a runner whose build gives up sooner passes - one
// that sets a shorter lock_timeout after its pin, builds NOWAIT, or bounds the wait by anything
// else short of 5 s - and no assertion that ends sooner fails on each of those. So the test waits
// out the 5 s: the build's wait for the writer, read on the database's clock from the moment
// pg_locks gives as its start (lockWaitBegan) to the runner's pause after it (waitedSince), lasts
// at least 5 s, which each of those runners fails. The wall clock from migrate's start would not
// do: where the runner's parse of the marked migration is the test binary's first, it holds the
// compile of the WebAssembly parser (pgmigrate's TestMain describes it), which took 13 s under
// -race in this pod. No verdict reads the lock watch, which on a clock the test never moves to its
// tick never dials, so it holds no snapshot the build would wait for; and the writer holds the one
// snapshot the build waits for until the runner has paused after the first attempt, which is the
// fact the test waits for (awaitThePause), so the attempt gives up at the server's lock_timeout
// however slowly the server runs. The writer commits in that pause. The runner frees the key on
// the first attempt's connection before it closes it (freeKeyThenClose); where that unlock fails,
// the key goes only once Postgres has ended the closed session, which can come after the runner
// has armed its pause (awaitTheMigrationKeyFree), so the test waits until no session holds the key
// before it moves the store's clock past the pause: the retry's try for the key is then granted,
// and it arms no pause of lockMigrations that the test would not move.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read the runner's attempt and INVALID-index lines.
func TestMigrateRecordsTheVersionAfterATimedOutConcurrentBuild(t *testing.T) {
	ctx := context.Background()
	store, _ := migratedToOne(t)
	store.locking.IndexBuildTimeout = pgmigrate.LockTimeout
	fake := underLocking(store, 0)
	logs := captureLogs(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
	}
	// ROW EXCLUSIVE does not conflict with the build's SHARE UPDATE EXCLUSIVE, but the open
	// write holds a snapshot the build must see out, so the first attempt is cancelled at its
	// lock_timeout with its INVALID index already in the catalog.
	held, _ := holdWrite(t, store)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, set) }()
	leftover := waitForInvalidIndex(t, store, "things_kind")
	// The build waits for the writer's virtualxid, which it must see out. The runner's pause after
	// the attempt says the wait is over.
	pause := fake.Now().Add(retryPause(1))
	began := lockWaitBegan(t, store, "virtualxid", func() bool { return slices.ContainsFunc(fake.Armed(), pause.Equal) })
	// Past the first attempt's lock_timeout and into the pause, then let the writer go.
	awaitThePause(t, fake, 1)
	if waited := waitedSince(t, store, began); waited < pgmigrate.LockTimeout {
		t.Errorf("the build's first attempt gave up %s after its wait for the writer began, on the database's clock, short of the store's %s lock_timeout: something shorter ended its wait",
			waited.Round(time.Millisecond), pgmigrate.LockTimeout)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	awaitTheMigrationKeyFree(t, store)
	fake.Advance(retryPause(1))
	if err := testwait.Receive(t, "migrate to return once the writer committed", migrated); err != nil {
		t.Fatalf("migrate after the timed-out concurrent build: %v", err)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Errorf("schema version = %d, want 2: the migration completed but its version went unrecorded", got)
	}
	var rebuilt uint32
	var valid bool
	if err := store.Pool.QueryRow(ctx, `select indexrelid, indisvalid from pg_index
		where indexrelid = 'things_kind'::regclass`).Scan(&rebuilt, &valid); err != nil {
		t.Fatalf("read things_kind from pg_index: %v", err)
	}
	if !valid {
		t.Error("things_kind is still INVALID after the retry")
	}
	if rebuilt == leftover {
		t.Errorf("things_kind kept the leftover's oid %d: the INVALID index was not dropped and built again", leftover)
	}
	out := logs.String()
	for _, want := range []string{
		"migration=0002_things_kind.up.sql", "attempt=1", "the runner tries it again",
		"dropping an INVALID index of this migration's own name",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "attempt=3") {
		t.Errorf("the build timed out on three attempts:\n%s", out)
	}
}

// leaveInvalidWindowOwner seeds two window rows under one owner key and fails a UNIQUE
// concurrent build of embeddings_window_owner over them, which leaves exactly the INVALID index
// a killed or timed-out build of 20261102233630 leaves behind, and returns that leftover's oid
// (as pgmigrate's leaveInvalidIndex does for its own table). Both window-owner tests start from
// this one fixture, so a correction to it reaches both.
func leaveInvalidWindowOwner(t *testing.T, store *Store) uint32 {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash) values
		('document_block', 'owner#0', 'first block', 'hash-first'),
		('document_block', 'owner#1', 'second block', 'hash-second')`); err != nil {
		t.Fatalf("seed two window rows of one owner: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `create unique index concurrently embeddings_window_owner on embeddings
		(kind, split_part(id, '#', 1)) where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')`); err == nil {
		t.Fatal("the unique build over two rows of one owner succeeded; it must fail and leave an INVALID index")
	}
	var leftover uint32
	var valid bool
	if err := store.Pool.QueryRow(ctx, `select indexrelid, indisvalid from pg_index
		where indexrelid = 'embeddings_window_owner'::regclass`).Scan(&leftover, &valid); err != nil {
		t.Fatalf("read the leftover embeddings_window_owner from pg_index: %v", err)
	}
	if valid {
		t.Fatal("the fixture left a VALID embeddings_window_owner: the migration would have nothing to recover from")
	}
	return leftover
}

// checkRebuiltWindowOwner is what 20261102233630 must leave behind once it has recovered from
// leaveInvalidWindowOwner's leftover: a VALID partial index of that name on embeddings, and a
// different index from the leftover, since recovering means dropping that one and building
// again. Both window-owner tests check the rebuild through here.
func checkRebuiltWindowOwner(t *testing.T, store *Store, leftover uint32) {
	t.Helper()
	var rebuilt uint32
	var valid, partial, onEmbeddings bool
	if err := store.Pool.QueryRow(context.Background(), `select indexrelid, indisvalid, indpred is not null, indrelid = 'embeddings'::regclass
		from pg_index where indexrelid = 'embeddings_window_owner'::regclass`).Scan(&rebuilt, &valid, &partial, &onEmbeddings); err != nil {
		t.Fatalf("read embeddings_window_owner from pg_index: %v", err)
	}
	if !valid || !partial || !onEmbeddings {
		t.Errorf("rebuilt owner index: valid %v, partial %v, on embeddings %v", valid, partial, onEmbeddings)
	}
	if rebuilt == leftover {
		t.Errorf("embeddings_window_owner kept the leftover's oid %d: the INVALID index was not dropped and built again", leftover)
	}
}

// The production case INFRA-1973 reports, against the real migration set: a killed boot left an
// INVALID embeddings_window_owner behind, and 20261102233630 must drop it, build the index again
// and record its version instead of refusing on every later boot.
func TestWindowOwnerMigrationDropsAnInvalidLeftoverAndRebuilds(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, 20261102233625)
	leftover := leaveInvalidWindowOwner(t, store)
	migrateAbove(t, store, 20261102233625, 20261102233630)
	checkRebuiltWindowOwner(t, store, leftover)
	if got := schemaVersion(t, store); got != 20261102233630 {
		t.Errorf("schema version = %d, want 20261102233630", got)
	}
}

// Each race uses its own database. Run them one at a time: concurrent races would add load
// to the server, and other tests need a step to land inside production's five-second
// lock_timeout (the callers of watchReadsTheWait in lock_discipline_test.go).
const bootRaces = 20

// Two Dispatch processes booting at once over the INVALID leftover INFRA-1973 reports. One of
// them holds the migration advisory key while 20261102233630 drops that leftover and builds
// embeddings_window_owner again, both CONCURRENTLY; the other waits for the key.
//
// A runner that waited for the key inside Postgres - pg_advisory_xact_lock in a transaction, or a
// blocking pg_advisory_lock on a session - would keep the snapshot its blocked statement took,
// and a concurrent index build waits for every older snapshot, so the holder would wait for the
// waiter and the waiter for the holder: PostgreSQL 18.6 answers that cycle with "deadlock
// detected" (SQLSTATE 40P01) and one of the two boots fails on it. Polling for the key
// (lockMigrations) leaves nothing open between two tries, so both boots finish.
//
// The second runner is a Store of its own on the same database, not a goroutine on the first
// one's pool, because two booting processes are what this is about.
//
// Both boots' stores wait for the key on one fake clock (Store.locking), and the test moves it past
// each pause a boot arms between two tries for the key while no session holds the key
// (receiveEveryRunnerMovingPastTheKeyPauses), so no boot waits a pause out on the wall clock.
func TestTwoBootsAtOnceOverAnInvalidLeftoverNeverDeadlock(t *testing.T) {
	t.Parallel()
	started := time.Now()
	t.Cleanup(func() { t.Logf("%d boot races took %s", bootRaces, time.Since(started).Round(time.Millisecond)) })
	const ownerMigration = 20261102233630
	for attempt := 1; attempt <= bootRaces; attempt++ {
		t.Run(fmt.Sprintf("boot-race-%d", attempt), func(t *testing.T) {
			ctx := context.Background()
			first := openMigratedTestStore(t, 20261102233625)
			leftover := leaveInvalidWindowOwner(t, first)
			opened, err := Open(ctx, first.Pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the second booting process's store: %v", err)
			}
			second := withTestDeadline(t, opened)
			// A boot of second's that never returns keeps a connection of its pool, and the
			// pool's Close waits for every connection to come back, so the close is a wait.
			t.Cleanup(func() {
				testwait.Returns(t, "the second booting process's pool to close once every connection has come back", second.Pool.Close)
			})
			fake := clocktest.New(time.Unix(0, 0).UTC())
			first.locking.Clock = fake
			second.locking.Clock = fake
			// A boot the test stops moving the fake for, as a failure does, waits in its pause
			// with a connection of its pool. Its context ends before the pools close (cleanups
			// run last registered first), so the pause ends with it and the connection comes back.
			running, stop := context.WithCancel(ctx)
			t.Cleanup(stop)
			var gate *pgx.Conn
			if attempt != 1 {
				// Before letting either boot build the index, make both contend for the key.
				// A plain race can let both reach the rebuild without ever waiting in
				// the transactional path.
				gate = connectForTest(t, ctx, first)
				if _, err := gate.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
					t.Fatalf("hold the migration key before both boots: %v", err)
				}
			}
			// Each boot sends its result on a channel of its own, so the wait for it names
			// the boot that has not returned.
			release := make(chan struct{})
			var boots []keyRunner
			for _, boot := range []struct {
				name    string
				booting *Store
			}{{"the first booting process", first}, {"the second booting process", second}} {
				booted := make(chan error, 1)
				boots = append(boots, keyRunner{name: boot.name, returned: booted})
				go func() {
					<-release
					if attempt == 1 {
						booted <- boot.booting.Migrate(running)
					} else {
						booted <- boot.booting.MigrateThrough(running, ownerMigration)
					}
				}()
			}
			close(release)
			if gate != nil {
				testwait.Until(t, "both boots to poll for the migration key while the test holds it", func() (int, bool) {
					for _, boot := range boots {
						select {
						case err := <-boot.returned:
							t.Fatalf("%s returned while the test held the migration key: %v", boot.name, err)
						default:
						}
					}
					var blocked int
					if err := gate.QueryRow(ctx, "select count(*) "+migrationKeyRows+" and not granted", migrationLockKey).Scan(&blocked); err != nil {
						t.Fatalf("read the migration key waiters: %v", err)
					}
					if blocked != 0 {
						t.Fatalf("%d boot(s) waited for the migration key inside PostgreSQL, keeping a snapshot that can deadlock a concurrent index build", blocked)
					}
					armed := len(fake.Armed())
					return armed, armed == 2
				})
				if err := gate.Close(ctx); err != nil {
					t.Fatalf("release the migration key for both boots: %v", err)
				}
			}
			receiveEveryRunnerMovingPastTheKeyPauses(t, first, fake, "both boots' migrate to return", boots)
			checkRebuiltWindowOwner(t, first, leftover)
			var records int
			if err := first.Pool.QueryRow(ctx, "select count(*) from schema_migrations where version = $1", ownerMigration).Scan(&records); err != nil {
				t.Fatalf("count the owner migration's version records: %v", err)
			}
			if records != 1 {
				t.Errorf("schema_migrations holds %d records of %d, want 1", records, ownerMigration)
			}
			// Both boots have returned, so neither session may still hold the key.
			if held := migrationKeyLocks(t, first); held != 0 {
				t.Errorf("migration lock leaked: %d advisory locks on the key after two boots", held)
			}
		})
	}
}

// A boot already blocked on the migration key when the concurrent build starts. That order is
// the one a runner waiting for the key inside Postgres deadlocks on, and it is the one
// TestTwoBootsAtOnceOverAnInvalidLeftoverNeverDeadlock does not reach at this site: in a plain
// race the two boots arrive at the concurrent migration together, so the loser's wait begins
// after the winner's build has taken the snapshot it waits for older transactions out of, and
// the build never waits for the loser. With applyNonTransactionalMigration's wait made blocking
// again, forty of those races passed.
//
// A third session of the test's own holds the key first, so both runners are queued for it
// before either can build. When that session lets go, the winner starts CREATE INDEX
// CONCURRENTLY while the loser is still inside the statement it was waiting in - a statement
// whose snapshot is older than the build's phase, which the build must therefore see out, while
// the loser waits for the key the builder holds. PostgreSQL 18.6 ends that cycle with "deadlock
// detected" (SQLSTATE 40P01), which is no lock timeout and so fails the boot that gets it
// (RetryLockTimeouts). Polling for the key (lockMigrations) keeps no snapshot between two tries,
// so both runners finish.
//
// The two runners call applyMigration rather than migrate because migrate's first wait for the
// key is prepareVersionTable's: with a third session holding the key both boots would queue
// there instead, and the winner would then hold the key from that wait right through its build,
// so the loser could never be waiting at the site this test is about.
//
// Both runners wait for the key on one fake clock (Store.locking), on which each arms its pause
// between two tries (lockMigrations), so the test, not the machine, sets the order: both runners
// have armed their first pause when the key comes free, one move fires both, and the loser's next
// pause is moved past only once the winner has returned, so the build runs while the loser waits
// in the poll. That order holds whatever lockMigrations' pauses are: no length of
// KeyPollMaxPause lets the key come free on fewer than two runners in the poll, and no
// runner waits a pause out on the wall clock.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose records are the only sign that each runner waits for the key.
func TestABootAlreadyWaitingForTheKeyDoesNotDeadlockTheConcurrentBuild(t *testing.T) {
	ctx := context.Background()
	first, databaseURL := migratedToOne(t)
	// The runners' own records are what says they are waiting for the key: their wait is a
	// poll, which holds nothing open between two tries and so shows in no catalog of the
	// server (migrationKeyWaitingRunners).
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
	}
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatalf("load the set the two runners apply: %v", err)
	}
	pending := migrations[1]
	if !pending.NonTransactional || pending.Version != 2 {
		t.Fatalf("the pending migration is %s at version %d, non-transactional %v; want the concurrent 0002",
			pending.Name, pending.Version, pending.NonTransactional)
	}
	// The second store opens before the holder below connects, so the holder's cleanup runs
	// before the store's (cleanups run last registered first): a failure taken while the key is
	// held, the wait for both runners giving up among them, ends the holder's session and the
	// key with it before pgxpool.Pool.Close waits for the connections of the runners blocked on
	// that key.
	opened, err := Open(ctx, first.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the second booting process's store: %v", err)
	}
	second := withTestDeadline(t, opened)
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the second runner's pool to come back, so the pool closes", second.Pool.Close)
	})
	fake := clocktest.New(time.Unix(0, 0).UTC())
	first.locking.Clock = fake
	second.locking.Clock = fake
	// A session of the test's own, not one of the pools': it holds the key while both runners
	// queue for it, and no pooled connection may be left holding a session-level key.
	config, err := ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the database's URL: %v", err)
	}
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the session that holds the key first: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.WithoutCancel(ctx)) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatalf("take the migration key on the test's own session: %v", err)
	}
	applied := make(chan error, 2)
	for _, booting := range []*Store{first, second} {
		go func(booting *Store) { applied <- booting.applyMigration(ctx, migrations, pending) }(booting)
	}
	// Each runner says it is waiting for the key on its first refused try, which takes no sleep at
	// all. The wait's one bound is the test binary's deadline less testwait's margin
	// (testwait.Until), so the key is released only once both runners are waiting for it: it is
	// the loser still waiting while the winner builds the index concurrently that deadlocks, and a
	// release that reaches one runner never sets that up.
	waiting := testwait.Until(t, "both runners to say they are waiting for the migration key (migrationKeyWaitingRunners)", func() (int, bool) {
		said := migrationKeyWaitingRunners(records.Records())
		return said, said >= 2
	})
	// Each runner arms its first pause once it has said so, and the fake has not moved, so the two
	// pauses fall due at one moment: both runners are in the poll, between two tries, when the key
	// comes free.
	firstTries := fake.Now().Add(KeyPollFirstPause)
	fake.AwaitArmedCountAt(t, "both runners' first pause between two tries for the key, on the store's clock", firstTries, 2)
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatalf("release the key the test's own session holds: %v", err)
	}
	holder.Close(ctx)
	if waiting != 2 {
		t.Fatalf("the records say %d runners were waiting for the key when it was released, want the 2 this test starts, each counted once (migrationKeyWaitingRunners)",
			waiting)
	}
	// One move fires both pauses, so both runners try for the key at once: one is granted it and
	// builds the index concurrently, and the other is refused and arms its next pause, which the
	// test leaves armed until the winner has returned. The winner's lock watch arms its tick on the
	// same clock, and no move reaches it while the build runs.
	fake.Set(firstTries)
	if err := testwait.Receive(t, "the runner granted the key to finish its migration", applied); err != nil {
		t.Errorf("a runner queued for the key before the build began: %v", err)
	}
	// The winner's lock watch ended with its build, so a timer armed on the fake now is the loser's
	// pause between two tries for the key, no further off than KeyPollMaxPause. The test moves
	// the fake to each such pause until the loser, granted the key, finds the migration recorded and
	// returns.
	testwait.Until(t, "the runner refused the key to finish its migration, the test moving the store's clock past each pause it arms", func() ([]time.Time, bool) {
		select {
		case err := <-applied:
			if err != nil {
				t.Errorf("a runner queued for the key before the build began: %v", err)
			}
			return nil, true
		default:
		}
		armed, _ := fake.SetWhen(func(now time.Time, pending []time.Time) (time.Time, bool) {
			if len(pending) == 0 {
				return now, false
			}
			return pending[0], pending[0].Sub(now) <= KeyPollMaxPause
		})
		return armed, false
	})
	var valid bool
	if err := first.Pool.QueryRow(ctx, `select indisvalid from pg_index
		where indexrelid = 'things_kind'::regclass`).Scan(&valid); err != nil {
		t.Fatalf("read things_kind from pg_index: %v", err)
	}
	if !valid {
		t.Error("things_kind is INVALID: the concurrent build did not finish")
	}
	var versionRecords int
	if err := first.Pool.QueryRow(ctx, "select count(*) from schema_migrations where version = $1::bigint", pending.Version).Scan(&versionRecords); err != nil {
		t.Fatalf("count the migration's version records: %v", err)
	}
	if versionRecords != 1 {
		t.Errorf("schema_migrations holds %d records of version %d, want 1", versionRecords, pending.Version)
	}
}

// thingsKindBuild is thingsBase's 0001 and a concurrent build on its table, the build last.
var thingsKindBuild = fstest.MapFS{
	"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
	"migrations/0002_things_kind.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
}

// nextCallerAfterTheBuild migrates a store whose pool holds one connection (poolOf(1)) over
// thingsKindBuild, 0001 already recorded, and takes the pool's connection the moment the build's
// step gives it back, before the runner's next step, the version table's grant, can take it. The
// build's step pauses after its statement (afterNonTransactionalStatement) until the test's own
// caller waits in Pool.Acquire behind it, and the pool hands a released connection to the caller
// that has waited longest. It fails unless that caller got the backend the build ran on, and got
// it as the next acquire after the build's own: the pool counts one acquire, the caller's, between
// the pause and the take. The test releases the connection, after which migrate goes on, and
// receives migrate's result from migrated.
func nextCallerAfterTheBuild(t *testing.T) (store *Store, next *pgxpool.Conn, migrated <-chan error) {
	t.Helper()
	ctx := context.Background()
	store = openIsolatedStoreWithPool(t, poolOf(1))
	if err := store.migrate(ctx, thingsBase); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	paused := make(chan uint32, 1)
	resume := make(chan struct{})
	store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
		paused <- conn.PgConn().PID()
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// A runner left paused by a failure of the test returns once the test ends.
	running, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	done := make(chan error, 1)
	go func() { done <- store.migrate(running, thingsKindBuild) }()
	buildPid := testwait.Receive(t, "the build's statement to return", paused)
	acquiresBefore := store.Pool.Stat().AcquireCount()
	type taken struct {
		conn *pgxpool.Conn
		err  error
	}
	asking := make(chan struct{})
	took := make(chan taken, 1)
	go func() {
		close(asking)
		conn, err := store.Pool.Acquire(running)
		took <- taken{conn, err}
	}()
	<-asking
	close(resume)
	got := testwait.Receive(t, "the test's caller to take the pool's connection after the build", took)
	if got.err != nil {
		t.Fatalf("take the pool's connection after the build: %v", got.err)
	}
	t.Cleanup(got.conn.Release)
	if pid := got.conn.Conn().PgConn().PID(); pid != buildPid {
		t.Fatalf("the caller after the build got backend %d, not the build's %d: the build's step did not give its connection back to the pool", pid, buildPid)
	}
	if acquires := store.Pool.Stat().AcquireCount() - acquiresBefore; acquires != 1 {
		t.Fatalf("the pool counted %d acquires from the build's pause to the test's take, want 1, the test's own: another step took the connection first, so the test reads it after that step's reset and proves nothing", acquires)
	}
	return store, got.conn, done
}

// sessionState is what readSession reads of a session: the settings the runner pins
// (Locking.PinSession), the ones the pool's connections take from their connection options
// (sessionSettings), and the number of statements prepared on the server.
type sessionState struct {
	lockTimeout, statementTimeout, searchPath, role      string
	standardStrings, backslashQuote, clientEncoding, jit string
	isolation                                            string
	prepared                                             int
}

// readSession reads conn's session in the simple protocol, so the read prepares no statement of
// its own.
func readSession(t *testing.T, ctx context.Context, conn *pgx.Conn) sessionState {
	t.Helper()
	var s sessionState
	if err := conn.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout'),
		current_setting('search_path'), current_setting('role'), current_setting('standard_conforming_strings'),
		current_setting('backslash_quote'), current_setting('client_encoding'), current_setting('jit'),
		current_setting('default_transaction_isolation'), (select count(*) from pg_prepared_statements)`,
		pgx.QueryExecModeSimpleProtocol).Scan(&s.lockTimeout, &s.statementTimeout, &s.searchPath, &s.role,
		&s.standardStrings, &s.backslashQuote, &s.clientEncoding, &s.jit, &s.isolation, &s.prepared); err != nil {
		t.Fatalf("read the session's settings: %v", err)
	}
	return s
}

// A non-transactional step that succeeded gives its connection back to the pool with the session a
// new connection has (freeKeyThenRelease's pgmigrate.ResetSession). The step pinned its session
// (Locking.PinSession), lock_timeout at the runner's Timeout among the settings, which the build
// gives back on return, and the statements it sent in pgx's cache mode are prepared on the server.
// A migration's own text cannot leave more there: the runner admits one CREATE or DROP INDEX
// CONCURRENTLY in a marked file, and Postgres rolls back what an index expression's stored code
// sets during the build (index_build). The test takes that connection as the pool's next caller
// (nextCallerAfterTheBuild) and reads it against a connection of its own that the pool never gave
// out. The control pins a connection of its own as the step does and reads it, which shows the
// pin leaves a lock_timeout and prepared statements that a new connection lacks, so the row proves
// the reset cleared them.
//
// Control: drop the pgmigrate.ResetSession call from freeKeyThenRelease, so the connection goes
// back as the unlock leaves it, and this fails: the next caller reads lock_timeout 5s and the
// step's prepared statements.
func TestANonTransactionalStepGivesItsConnectionBackWithTheSessionANewConnectionHas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, next, migrated := nextCallerAfterTheBuild(t)
	got := readSession(t, ctx, next.Conn())
	next.Release()
	want := readSession(t, ctx, connectForTest(t, ctx, store))
	if got != want {
		t.Errorf("the pool's next caller after the build reads %+v; want %+v, what a new connection reads: the build's step gave its connection back with its session as the step left it", got, want)
	}
	if err := testwait.Receive(t, "migrate to return", migrated); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	control := connectForTest(t, ctx, store)
	if err := store.locking.PinSession(ctx, control); err != nil {
		t.Fatalf("control: pin a connection of the test's own: %v", err)
	}
	if pinned := readSession(t, ctx, control); pinned.lockTimeout == want.lockTimeout || pinned.prepared == want.prepared {
		t.Fatalf("control: a pinned connection reads lock_timeout %q and %d prepared statements, a new one %q and %d: the pin leaves nothing a new connection lacks, so the row proves nothing", pinned.lockTimeout, pinned.prepared, want.lockTimeout, want.prepared)
	}
}

// A non-transactional step that succeeded frees the migration key before its connection goes back
// to the pool (freeKeyThenRelease frees it, then resets, then releases), so the caller the pool
// gives that connection to next holds no advisory lock, and another session can take the key
// while that caller holds the connection. TestMigrateFreesTheMigrationKeyBeforeItReturns reads the
// key only once migrate has returned, after the version table's grant, the runner's last step, has
// taken and freed the key again, so it cannot tell when the build's step let go of it.
//
// Control: release the connection before the unlock, then free the key and reset on the
// connection the pool has already given out, and this fails: the next caller's read of its own
// session's advisory locks collides with the step's unlock on the same connection ("conn busy"),
// or finds the key held.
func TestANonTransactionalStepFreesTheKeyBeforeItsConnectionGoesBackToThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, next, migrated := nextCallerAfterTheBuild(t)
	var held int
	if err := next.QueryRow(ctx, "select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()",
		pgx.QueryExecModeSimpleProtocol).Scan(&held); err != nil {
		t.Errorf("read the advisory locks of the session the pool gave out after the build: %v", err)
	} else if held != 0 {
		t.Errorf("the session the pool gave out after the build holds %d advisory locks; want none: the build's step gave its connection back before it freed the migration key", held)
	}
	other := connectForTest(t, ctx, store)
	var took bool
	if err := other.QueryRow(ctx, "select pg_try_advisory_lock($1)", pgx.QueryExecModeExec, migrationLockKey).Scan(&took); err != nil {
		t.Fatalf("try for the migration key on a session of the test's own: %v", err)
	}
	if took {
		if _, err := other.Exec(ctx, "select pg_advisory_unlock($1)", pgx.QueryExecModeExec, migrationLockKey); err != nil {
			t.Fatalf("free the migration key the test's own session took: %v", err)
		}
	} else {
		t.Errorf("a session of the test's own could not take the migration key %d while the pool's next caller held the build's connection: the key was still held", migrationLockKey)
	}
	next.Release()
	if err := testwait.Receive(t, "migrate to return", migrated); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

// A non-transactional step whose reset fails after it freed its key closes its connection rather
// than giving it back (freeKeyThenRelease), and keeps the result the step had: the build and its
// version record stand, and migrate succeeds. DISCARD ALL drops the session's temporary tables, so
// it waits for a temporary table whose lock another session holds, and the test cancels it there
// (pg_cancel_backend). That fails DISCARD ALL and leaves the connection open and idle, with the
// temporary table, a connection the pool would give out as it stands. Another session's temporary
// table is out of the test role's reach (its schema grants nothing), so the build's session makes
// its temporary table a child of things (afterNonTransactionalStatement), and the test's LOCK TABLE
// things takes that child's lock too, as LOCK TABLE does for each inheritance child.
//
// Control: give the connection back to the pool where the reset fails, rather than closing it, and
// this fails: the pool's one connection after migrate is the build's own backend.
func TestANonTransactionalStepWhoseResetFailsClosesItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openIsolatedStoreWithPool(t, poolOf(1))
	if err := store.migrate(ctx, thingsBase); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	blocker := connectForTest(t, ctx, store)
	watcher := connectForTest(t, ctx, store)
	type built struct {
		pid  int32
		lock pgx.Tx
		err  error
	}
	builds := make(chan built, 1)
	store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
		var b built
		defer func() { builds <- b }()
		if b.err = conn.QueryRow(ctx, "select pg_backend_pid()", pgx.QueryExecModeSimpleProtocol).Scan(&b.pid); b.err != nil {
			return b.err
		}
		if _, err := conn.Exec(ctx, "create temporary table reset_blocker () inherits (things)"); err != nil {
			b.err = fmt.Errorf("give the build's session a temporary child of things: %w", err)
			return b.err
		}
		b.lock, b.err = blocker.Begin(ctx)
		if b.err == nil {
			_, b.err = b.lock.Exec(ctx, "lock table things in access share mode")
		}
		return b.err
	}
	running, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(running, thingsKindBuild) }()
	build := testwait.Receive(t, "the build's statement to return", builds)
	if build.err != nil {
		t.Fatalf("hold the lock of the build's temporary table: %v", build.err)
	}
	testwait.Until(t, fmt.Sprintf("backend %d's DISCARD ALL to wait for the lock on its temporary table", build.pid), func() (bool, bool) {
		var waiting bool
		if err := watcher.QueryRow(ctx, `select count(*) > 0 from pg_stat_activity
			where pid = $1 and wait_event_type = 'Lock' and query = 'discard all'`, build.pid).Scan(&waiting); err != nil {
			t.Fatalf("read what backend %d waits for: %v", build.pid, err)
		}
		return waiting, waiting
	})
	var cancelled bool
	if err := watcher.QueryRow(ctx, "select pg_cancel_backend($1)", build.pid).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel backend %d's DISCARD ALL = %t, %v; want true", build.pid, cancelled, err)
	}
	if err := build.lock.Rollback(ctx); err != nil {
		t.Fatalf("end the lock on the build's temporary table: %v", err)
	}
	if err := testwait.Receive(t, "migrate to return", migrated); err != nil {
		t.Fatalf("migrate = %v, want nil: a reset that fails after the step's key was freed leaves the step's result as it was", err)
	}
	if got := schemaVersion(t, store); got != 2 {
		t.Errorf("schema version after migrate = %d, want 2: the build's version record did not stand", got)
	}
	if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
		t.Errorf("things_kind found %t, valid %t; want a valid index", found, valid)
	}
	var pid int32
	if err := store.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the backend of the pool's connection: %v", err)
	}
	if pid == build.pid {
		t.Fatalf("the pool gave out backend %d, the build's, whose reset failed: the step gave the connection back instead of closing it", pid)
	}
	waitForGoneBackend(t, store, build.pid, "the build's connection, whose reset failed, stayed open")
}
