package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// d0RollbackVersions are the migrations whose triggers add to the commits of other writes, newest
// first, the order their .down.sql files run in by hand.
var d0RollbackVersions = []string{
	"20261217042208_task_progress_owe_issues",
	"20261217042207_task_progress_owe_versions",
	"20261217042206_task_progress_owe",
	"20261217042202_build_announcements_notify",
	"20261217042201_search_items_queue_notify",
	"20261217042200_server_processes_membership_notify",
}

// d0Triggers are the triggers and d0Functions the functions those migrations create.
var (
	d0Triggers = []string{
		"search_items_queue_notify", "server_build_announcements_notify", "server_processes_joined",
		"server_processes_left", "task_progress_owe_issues", "task_progress_owe_versions",
	}
	d0Functions = []string{
		"search_items_queue_notify", "server_build_announcements_notify", "server_processes_membership_notify",
		"task_progress_owe",
	}
)

// psqlRun is one way psql runs a file given with -f once a statement of the file fails.
type psqlRun struct {
	// name is the command an operator types for it.
	name string
	// stops is whether psql stops at the failed statement, as -v ON_ERROR_STOP=1 makes it, rather
	// than go on to the next statement, as it does by default.
	stops bool
}

var (
	psqlGoesOn = psqlRun{name: "psql -f", stops: false}
	psqlStops  = psqlRun{name: "psql -v ON_ERROR_STOP=1 -f", stops: true}
	// psqlRuns are both: a rollback script must leave the same database whichever one an operator
	// types.
	psqlRuns = []psqlRun{psqlGoesOn, psqlStops}
)

// runDownScript runs migrations/<name>.down.sql on store's database as run runs it, and answers the
// error of the first statement that failed. Like psql, it sends each statement alone, split at each
// semicolon outside quotes and comments (pgmigrate.Statements), on a session of its own that opens
// no transaction, so only the script's own begin and commit put its statements in one transaction.
// Sending the whole file in one Exec would hide that: pgx sends a text with no arguments as one
// simple query, and PostgreSQL runs a simple query of several statements as one implicit
// transaction, whether the script has begin and commit or not. When the run ends inside the
// script's transaction, as psqlStops's run does when a statement after begin fails, psql's session
// ends and the server rolls that transaction back; the helper sends the rollback itself before it
// closes the session, so the next session that locks the script's tables does not wait for the
// closing one.
func runDownScript(t *testing.T, store *Store, name string, run psqlRun) error {
	t.Helper()
	ctx := context.Background()
	text, err := migrationFiles.ReadFile("migrations/" + name + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to run %s.down.sql: %v", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var first error
	for _, statement := range pgmigrate.Statements(string(text)) {
		if _, err := conn.Exec(ctx, statement); err != nil {
			if first == nil {
				first = fmt.Errorf("%s: %w", statement, err)
			}
			if run.stops {
				break
			}
		}
	}
	if conn.PgConn().TxStatus() != 'I' {
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			t.Fatalf("roll back the transaction %s.down.sql left open: %v", name, err)
		}
	}
	return first
}

// presentD0Objects is which of d0Triggers and of d0Functions the database holds, sorted.
func presentD0Objects(t *testing.T, store *Store) (triggers, functions []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.Pool.Query(ctx, `select tgname from pg_trigger where tgname = any($1) order by tgname`, d0Triggers)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err = store.Pool.Query(ctx, `select proname from pg_proc where proname = any($1) order by proname`, d0Functions)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		functions = append(functions, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return triggers, functions
}

// registrationNotifies registers a server process and answers whether its commit notified
// dispatch_server_processes, read on a connection that listens on that channel.
func registrationNotifies(t *testing.T, store *Store) bool {
	t.Helper()
	ctx := context.Background()
	listener, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `listen dispatch_server_processes`); err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _, _ = listener.Exec(context.Background(), `unlisten *`) }()
	if _, err := store.Pool.Exec(ctx, `
		insert into server_processes (instance, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), '{fingerprint}', $1)`, OwnerLockProtocol); err != nil {
		t.Fatalf("register a process: %v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = listener.Conn().WaitForNotification(wait)
	return err == nil
}

// The rollback scripts of D-0's trigger migrations, run by hand newest first as an operator runs
// them with psql, each statement on its own (runDownScript), remove every trigger and function those
// migrations add to the commits of other writes, so a registration's commit notifies nothing; run a
// second time they change nothing and fail nothing, so an operator can run them again after a lock
// timeout. The function of the two task-progress triggers refuses to drop while either trigger
// stands, and that refusal rolls its script back whole, version row included, so it cannot run out
// of order: psql by default goes on past the refused drop to the script's delete of its version row,
// which only the script's own transaction takes back. Each script takes its migration's version off
// schema_migrations and the seed keeps its own, so the migration runner, as the next boot of a build
// carrying them runs it, applies the six again and restores all of it.
//
// Control: with begin and commit taken out of 20261217042206_task_progress_owe.down.sql, psql's
// default run deletes the version row after the refused drop, and the test fails at its check that
// 20261217042206 is still recorded. The test passed that file while it sent each script whole in one
// Exec, which PostgreSQL ran as one implicit transaction. Before the scripts, the database holds
// every trigger and function and a registration notifies, so the checks after them can fail.
func TestTheRollbackScriptsOfD0sTriggersRemoveTheirCommitCost(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, 20261217042210)
	all := func() ([]string, []string) {
		triggers, functions := slices.Clone(d0Triggers), slices.Clone(d0Functions)
		slices.Sort(triggers)
		slices.Sort(functions)
		return triggers, functions
	}
	wantTriggers, wantFunctions := all()
	if triggers, functions := presentD0Objects(t, store); !slices.Equal(triggers, wantTriggers) || !slices.Equal(functions, wantFunctions) {
		t.Fatalf("after the migrations the database holds triggers %q and functions %q, want %q and %q", triggers, functions, wantTriggers, wantFunctions)
	}
	if !registrationNotifies(t, store) {
		t.Fatal("a registration's commit notified nothing with the membership triggers standing")
	}

	for _, run := range psqlRuns {
		err := runDownScript(t, store, "20261217042206_task_progress_owe", run)
		if !isSQLState(err, "2BP01") {
			t.Fatalf("the function's rollback, run by %s while its triggers stand, answered %v, want 2BP01 (dependent objects still exist)", run.name, err)
		}
		if recorded := recordedD0Versions(t, store); !slices.Contains(recorded, int64(20261217042206)) {
			t.Fatalf("after the refused rollback, run by %s, schema_migrations records %v, want 20261217042206 still: the refusal must roll the script back whole", run.name, recorded)
		}
	}

	for round := 1; round <= 2; round++ {
		for _, name := range d0RollbackVersions {
			if err := runDownScript(t, store, name, psqlStops); err != nil {
				t.Fatalf("run %s.down.sql, round %d: %v", name, round, err)
			}
		}
		if triggers, functions := presentD0Objects(t, store); len(triggers) != 0 || len(functions) != 0 {
			t.Fatalf("after the rollbacks, round %d, the database still holds triggers %q and functions %q", round, triggers, functions)
		}
	}
	if registrationNotifies(t, store) {
		t.Fatal("a registration's commit notified dispatch_server_processes after the rollbacks")
	}
	if recorded := recordedD0Versions(t, store); !slices.Equal(recorded, []int64{20261217042209}) {
		t.Fatalf("after the rollbacks schema_migrations records %v of D-0's trigger and seed migrations, want only the seed's, [20261217042209]", recorded)
	}

	if err := store.migrate(context.Background(), migrationsThrough(t, 20261217042210)); err != nil {
		t.Fatalf("run the migration runner after the rollbacks: %v", err)
	}
	if triggers, functions := presentD0Objects(t, store); !slices.Equal(triggers, wantTriggers) || !slices.Equal(functions, wantFunctions) {
		t.Fatalf("after the migration runner the database holds triggers %q and functions %q, want %q and %q", triggers, functions, wantTriggers, wantFunctions)
	}
	if !registrationNotifies(t, store) {
		t.Fatal("a registration's commit notified nothing after the migration runner ran again")
	}
}

// Each rollback script of D-0's trigger migrations is one transaction. Run as an operator runs it
// with psql, each statement on its own (runDownScript), a script whose last statement, the delete
// of its version row, fails keeps every trigger and function it dropped before that statement, and
// keeps the row, whether psql goes on past the failure or stops at it. An operator whose run fails
// partway then finds the migration whole and recorded, as before the run, and runs the script
// again. A trigger on schema_migrations refuses each delete. The scripts run newest first, as by
// hand: each one refused, then run for real with that trigger disabled, so that the next one finds
// what it drops. The function's script reaches its delete only after the triggers that run the
// function are gone.
//
// Control: with begin and commit taken out of
// 20261217042200_server_processes_membership_notify.down.sql, its two trigger drops and its
// function drop each commit before the refused delete, and the test fails, naming them gone. The
// test before this one, which sent each script whole in one Exec, passed that file, because
// PostgreSQL ran the file as one implicit transaction. Each real run must remove its script's
// version and some of its objects, so the check that a refused run changed nothing can see the
// script's drops.
func TestEachRollbackScriptOfD0sTriggersChangesNothingWhenItFailsPartway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261217042210)
	if _, err := store.Pool.Exec(ctx, `
		create function refuse_d0_version_delete() returns trigger language plpgsql as $$
		begin
			raise exception 'refused the delete of version %', old.version;
		end $$`); err != nil {
		t.Fatalf("create the refusing trigger's function: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		create trigger refuse_d0_version_delete before delete on schema_migrations
		for each row execute function refuse_d0_version_delete()`); err != nil {
		t.Fatalf("create the trigger that refuses each delete of a version row: %v", err)
	}
	type state struct {
		triggers, functions []string
		recorded            []int64
	}
	read := func() state {
		triggers, functions := presentD0Objects(t, store)
		return state{triggers: triggers, functions: functions, recorded: recordedD0Versions(t, store)}
	}
	refuse := func(on bool) {
		t.Helper()
		action := "disable"
		if on {
			action = "enable"
		}
		if _, err := store.Pool.Exec(ctx, "alter table schema_migrations "+action+" trigger refuse_d0_version_delete"); err != nil {
			t.Fatalf("%s the refusing trigger: %v", action, err)
		}
	}

	for _, name := range d0RollbackVersions {
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("read the version of %s: %v", name, err)
		}
		before := read()
		if !slices.Contains(before.recorded, version) {
			t.Fatalf("before %s.down.sql schema_migrations records %v, want %d among them", name, before.recorded, version)
		}
		for _, run := range psqlRuns {
			err := runDownScript(t, store, name, run)
			if !isSQLState(err, "P0001") || !strings.Contains(err.Error(), fmt.Sprintf("refused the delete of version %d", version)) {
				t.Fatalf("%s.down.sql, run by %s with its version row's delete refused, answered %v, want that refusal", name, run.name, err)
			}
			if after := read(); !slices.Equal(after.triggers, before.triggers) || !slices.Equal(after.functions, before.functions) || !slices.Equal(after.recorded, before.recorded) {
				t.Fatalf("after %s.down.sql, run by %s, failed at its version row's delete, the database holds triggers %q, functions %q and versions %v, want what it held before the run, %q, %q and %v: the script must be one transaction",
					name, run.name, after.triggers, after.functions, after.recorded, before.triggers, before.functions, before.recorded)
			}
		}

		refuse(false)
		if err := runDownScript(t, store, name, psqlStops); err != nil {
			t.Fatalf("run %s.down.sql with its version row's delete allowed: %v", name, err)
		}
		refuse(true)
		after := read()
		if want := slices.DeleteFunc(slices.Clone(before.recorded), func(v int64) bool { return v == version }); !slices.Equal(after.recorded, want) {
			t.Fatalf("after %s.down.sql ran with its delete allowed, schema_migrations records %v, want %v", name, after.recorded, want)
		}
		if len(after.triggers)+len(after.functions) >= len(before.triggers)+len(before.functions) {
			t.Fatalf("after %s.down.sql ran with its delete allowed, the database still holds triggers %q and functions %q, all it held before: the check of the refused runs saw no drop it could miss", name, after.triggers, after.functions)
		}
	}
}

// recordedD0Versions is which of D-0's six trigger migrations and its seed schema_migrations
// records, in order.
func recordedD0Versions(t *testing.T, store *Store) []int64 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select version from schema_migrations
		where version in (20261217042200, 20261217042201, 20261217042202, 20261217042206, 20261217042207, 20261217042208, 20261217042209)
		order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return versions
}
