package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// afterMergeStatesVersion is the migration that stores merge metadata, commit ancestry answers and
// deploys (20261125125702_after_merge_states).
const afterMergeStatesVersion = 20261125125702

// afterMergeStatesObjects is what 20261125125702 adds and its down migration drops: each table,
// index and sequence by name, and each column as <table>.<column>.
var afterMergeStatesObjects = []string{
	"check_results_live",
	"check_results.check_program",
	"check_results.check_subject",
	"deploys",
	"deploys_pkey",
	"deploys_id_seq",
	"deploys_newest",
	"deploys_run",
	"commit_holds",
	"commit_holds_pkey",
	"pull_request_heads_merged_head_ref",
	"pull_request_heads.merged_at",
	"pull_request_heads.merge_commit_sha",
	"delivery_runs.run_attempt",
}

// afterMergeStatesDown names the migration's down script, migrations/<afterMergeStatesDown>.down.sql.
// Each test here runs it as an operator runs it with psql: statement by statement on one session,
// so only the script's own transaction, if it has one, groups its statements (runDownScript).
const afterMergeStatesDown = "20261125125702_after_merge_states"

// afterMergeStatesObjectsPresent is which of afterMergeStatesObjects store's database holds, in
// that list's order, joined by ", ".
func afterMergeStatesObjectsPresent(t *testing.T, store *Store) string {
	t.Helper()
	var present string
	if err := store.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(object, ', ' order by place), '')
		from unnest($1::text[]) with ordinality as objects (object, place)
		where case
			when strpos(object, '.') > 0 then exists (
				select 1 from pg_attribute
				where attrelid = to_regclass(split_part(object, '.', 1))
					and attname = split_part(object, '.', 2)
					and not attisdropped)
			else to_regclass(object) is not null
		end`, afterMergeStatesObjects).Scan(&present); err != nil {
		t.Fatalf("read which objects of %d are there: %v", afterMergeStatesVersion, err)
	}
	return present
}

// afterMergeStatesVersionRecorded is whether schema_migrations records the migration's version.
func afterMergeStatesVersionRecorded(t *testing.T, store *Store) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, afterMergeStatesVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", afterMergeStatesVersion, err)
	}
	return recorded
}

// TestAfterMergeStatesRollbackIsAtomicWhenVersionDeleteFails: run as psql runs it (runDownScript),
// whether psql goes on past a failed statement or stops at it, a down migration whose delete of its
// version row fails leaves every table, index and column the migration added, and the version row.
// A release that carries the migration then still finds what it reads, rather than a recorded
// version whose schema is gone, which no boot would add back.
//
// Control: with the script's DO block split into its statements and no begin or commit around
// them, each drop commits on its own before the refused delete, and the test fails naming the
// objects gone. The same statements between begin and commit pass, since psql runs them as one
// transaction. The runner before runDownScript sent each statement through store.Pool, where the
// begin ended with its connection, and failed that script too.
func TestAfterMergeStatesRollbackIsAtomicWhenVersionDeleteFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, afterMergeStatesVersion)
	if _, err := store.Pool.Exec(ctx, `
		create function refuse_after_merge_states_version_delete() returns trigger language plpgsql as $$
		begin
			raise exception 'refused the delete of version %', old.version;
		end $$`); err != nil {
		t.Fatalf("create the refusing trigger's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, fmt.Sprintf(`
		create trigger refuse_after_merge_states_version_delete before delete on schema_migrations
		for each row when (old.version = %d)
		execute function refuse_after_merge_states_version_delete()`, afterMergeStatesVersion)); err != nil {
		t.Fatalf("create the trigger that refuses the version row's delete: %v", err)
	}
	for _, run := range psqlRuns {
		err := runDownScript(t, store, afterMergeStatesDown, run)
		if refusal := fmt.Sprintf("refused the delete of version %d", afterMergeStatesVersion); !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("run the down migration by %s with its version delete refused = %v, want that refusal", run.name, err)
		}
		if present, want := afterMergeStatesObjectsPresent(t, store), strings.Join(afterMergeStatesObjects, ", "); present != want {
			t.Fatalf("after the refused down migration, run by %s, the database holds %q of the migration's objects, want all: %q", run.name, present, want)
		}
		if !afterMergeStatesVersionRecorded(t, store) {
			t.Fatalf("schema_migrations no longer records %d after the refused down migration, run by %s", afterMergeStatesVersion, run.name)
		}
	}
}

// TestAfterMergeStatesRollbackDropsObjectsAndReapplies: run as psql runs it (runDownScript), the
// down migration drops every table, index and column the migration added and deletes the version
// row, so the next migrate applies the migration again and all of them are back.
//
// Control: with the script's statements between begin and rollback, psql's run changes nothing,
// and the test fails at its first check. The runner before runDownScript sent each statement
// through store.Pool, where the begin ended with its connection and each statement committed on its
// own, and passed that script.
func TestAfterMergeStatesRollbackDropsObjectsAndReapplies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, afterMergeStatesVersion)
	if err := runDownScript(t, store, afterMergeStatesDown, psqlStops); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
	if present := afterMergeStatesObjectsPresent(t, store); present != "" {
		t.Fatalf("after the down migration the database still holds %q of the migration's objects, want none", present)
	}
	if afterMergeStatesVersionRecorded(t, store) {
		t.Fatalf("schema_migrations still records %d after the down migration", afterMergeStatesVersion)
	}
	for _, table := range []string{"check_results", "pull_request_heads", "delivery_runs"} {
		if !tableExists(t, store, table) {
			t.Fatalf("the down migration dropped existing table %s", table)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, afterMergeStatesVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", afterMergeStatesVersion, err)
	}
	if present, want := afterMergeStatesObjectsPresent(t, store), strings.Join(afterMergeStatesObjects, ", "); present != want {
		t.Fatalf("after the migration applied again the database holds %q of the migration's objects, want all: %q", present, want)
	}
	if !afterMergeStatesVersionRecorded(t, store) {
		t.Fatalf("schema_migrations does not record %d after the migration applied again", afterMergeStatesVersion)
	}
}

// TestAfterMergeStatesRollbackRefusesWhileALaterMigrationOnDeploysIsRecorded: with only
// 20261203080541 rolled back, as its .up.sql prints it, and 20261203074732 and 20261203074731 still
// recorded, the down migration, run as psql runs it (runDownScript), refuses before it drops
// anything, whether psql goes on past the refusal or stops at it. Without the refusal it dropped
// deploys and those two versions' columns with it, and the next migrate, finding both recorded, put
// back a deploys without them.
//
// Control: with the script's DO block split into its statements and no begin or commit around
// them, psql's default run goes on past the refusal and drops what the migration added, and the
// test fails naming the objects gone. The runner before runDownScript stopped at the refusal and
// passed that script.
func TestAfterMergeStatesRollbackRefusesWhileALaterMigrationOnDeploysIsRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261203080541)
	for _, statement := range []string{
		`drop index deploys_repository_deployed`,
		`drop table pull_request_deploys`,
		`delete from schema_migrations where version = 20261203080541`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("roll back 20261203080541: %s: %v", statement, err)
		}
	}
	for _, run := range psqlRuns {
		err := runDownScript(t, store, afterMergeStatesDown, run)
		if refusal := "schema_migrations records 20261203074732, 20261203074731, which build on deploys: run the rollback each one's .up.sql prints first, newest first, each with psql -v ON_ERROR_STOP=1 --single-transaction"; !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("run the down migration by %s with 20261203074732 and 20261203074731 recorded = %v, want the refusal %q", run.name, err, refusal)
		}
		if present, want := afterMergeStatesObjectsPresent(t, store), strings.Join(afterMergeStatesObjects, ", "); present != want {
			t.Fatalf("after the refused down migration, run by %s, the database holds %q of the migration's objects, want all: %q", run.name, present, want)
		}
		if !afterMergeStatesVersionRecorded(t, store) {
			t.Fatalf("schema_migrations no longer records %d after the refused down migration, run by %s", afterMergeStatesVersion, run.name)
		}
		var laterColumns int
		if err := store.Pool.QueryRow(ctx, `
			select count(*) from pg_attribute
			where attrelid = 'deploys'::regclass and not attisdropped
				and attname in ('fanned_out_at', 'fan_out_cursor', 'generation', 'image_digest', 'config_fingerprint')`).Scan(&laterColumns); err != nil {
			t.Fatalf("read the columns 20261203074731 and 20261203074732 add to deploys: %v", err)
		}
		if laterColumns != 5 {
			t.Fatalf("after the refused down migration, run by %s, deploys holds %d of the 5 columns 20261203074731 and 20261203074732 add", run.name, laterColumns)
		}
	}
}

// TestAfterMergeStatesRollbackGivesUpOnALockWaitAndChangesNothing: while another transaction holds a
// lock on delivery_runs, the last table the down migration locks, the down migration run on a
// connection with no lock_timeout, as psql's is by default, fails on its own 5 s lock_timeout
// (SQLSTATE 55P03) and leaves every object and the version row. Without that timeout it held
// check_results, deploys, commit_holds and pull_request_heads for as long as the holder held
// delivery_runs, and every read of them waited behind it. The timeout it sets must be at most
// 30 s; the test reads it from the server rather than timing the wait.
func TestAfterMergeStatesRollbackGivesUpOnALockWaitAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, afterMergeStatesVersion)
	operator, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the operator's session: %v", err)
	}
	defer operator.Close(ctx)
	if _, err := operator.Exec(ctx, `set lock_timeout = 0`); err != nil {
		t.Fatalf("clear the operator's session lock_timeout: %v", err)
	}
	down, err := migrationFiles.ReadFile("migrations/" + afterMergeStatesDown + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	statements := pgmigrate.Statements(string(down))
	// The down migration is one statement, so nothing runs between its lock waits: run it once
	// with nothing held, inside a transaction, and read the lock_timeout its set_config(..., true)
	// leaves in force there. The rollback puts back every drop and the version row.
	trial, err := operator.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the operator's trial transaction: %v", err)
	}
	for _, statement := range statements {
		if _, err := trial.Exec(ctx, statement); err != nil {
			t.Fatalf("run the down migration with nothing held: %v", err)
		}
	}
	var lockTimeout time.Duration
	if err := trial.QueryRow(ctx, `select current_setting('lock_timeout')::interval`).Scan(&lockTimeout); err != nil {
		t.Fatalf("read lock_timeout in the down migration's transaction: %v", err)
	}
	if err := trial.Rollback(ctx); err != nil {
		t.Fatalf("roll back the operator's trial transaction: %v", err)
	}
	if lockTimeout <= 0 || lockTimeout > 30*time.Second {
		t.Fatalf("the down migration's transaction runs under lock_timeout %v, want it set and at most 30 s: a wait for delivery_runs holds check_results, deploys, commit_holds and pull_request_heads", lockTimeout)
	}
	holder, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the lock holder: %v", err)
	}
	defer holder.Close(ctx)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `lock table delivery_runs in access share mode`); err != nil {
		t.Fatalf("hold a lock on delivery_runs: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- runStatements(ctx, operator, string(down), psqlStops)
	}()
	// Release the holder and wait for the script before closing the operator's session.
	defer func() {
		_ = held.Rollback(ctx)
		if err := <-done; err != nil {
			t.Logf("once released, the down migration answered %v", err)
		}
	}()
	err = testwait.Receive(t, "the down migration to give up on its lock_timeout while another transaction holds delivery_runs", done)
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("run the down migration while delivery_runs is held = %v, want a lock timeout (SQLSTATE %s)", err, pgerrcode.LockNotAvailable)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("release delivery_runs: %v", err)
	}
	if present, want := afterMergeStatesObjectsPresent(t, store), strings.Join(afterMergeStatesObjects, ", "); present != want {
		t.Fatalf("after the timed-out down migration the database holds %q of the migration's objects, want all: %q", present, want)
	}
	if !afterMergeStatesVersionRecorded(t, store) {
		t.Fatalf("schema_migrations no longer records %d after the timed-out down migration", afterMergeStatesVersion)
	}
}
