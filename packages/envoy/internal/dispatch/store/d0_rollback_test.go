package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
// schema_migrations, and the function's also the seed's, so the migration runner, as the next boot
// of a build carrying them runs it, applies the six and the seed again and restores all of it.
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
	if recorded := recordedD0Versions(t, store); len(recorded) != 0 {
		t.Fatalf("after the rollbacks schema_migrations records %v of D-0's trigger and seed migrations, want none: the function's rollback takes the seed's version too", recorded)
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
	if recorded := recordedD0Versions(t, store); !slices.Equal(recorded, []int64{20261217042200, 20261217042201, 20261217042202, 20261217042206, 20261217042207, 20261217042208, 20261217042209}) {
		t.Fatalf("after the migration runner schema_migrations records %v of D-0's trigger and seed migrations, want all seven: it runs the seed again", recorded)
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
		// The versions the script deletes that recordedD0Versions reads: its own, and for the
		// function's also the seed's (its third, 20261217042205's, is not among them).
		deletes := []int64{version}
		if version == 20261217042206 {
			deletes = append(deletes, 20261217042209)
		}
		before := read()
		if !slices.Contains(before.recorded, version) {
			t.Fatalf("before %s.down.sql schema_migrations records %v, want %d among them", name, before.recorded, version)
		}
		for _, run := range psqlRuns {
			err := runDownScript(t, store, name, run)
			if !isSQLState(err, "P0001") || !strings.Contains(err.Error(), "refused the delete of version ") {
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
		if want := slices.DeleteFunc(slices.Clone(before.recorded), func(v int64) bool { return slices.Contains(deletes, v) }); !slices.Equal(after.recorded, want) {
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

// stampTableRollback names the rollback script of 20261209152803, which made
// issue_task_progress_rules, the table of the task count stamps: migrations/<stampTableRollback>.down.sql.
const stampTableRollback = "20261209152803_issue_task_progress_rules"

// d0DownFilesNewestFirst are every rollback script of D-0's migrations, newest first: the order an
// operator who rolls back past one of them runs them in (internal/dispatch/store/README.md,
// "Rollbacks run in reverse version order"). 20261217042204 and the seed, 20261217042209, have none.
var d0DownFilesNewestFirst = []string{
	"20261217042210_server_processes_heartbeat_at",
	"20261217042208_task_progress_owe_issues",
	"20261217042207_task_progress_owe_versions",
	"20261217042206_task_progress_owe",
	"20261217042205_issue_task_progress_rules_rule",
	"20261217042203_build_announcements_unpublished",
	"20261217042202_build_announcements_notify",
	"20261217042201_search_items_queue_notify",
	"20261217042200_server_processes_membership_notify",
}

// versionOf is the version a migration's name starts with.
func versionOf(t *testing.T, name string) int64 {
	t.Helper()
	prefix, _, _ := strings.Cut(name, "_")
	version, err := strconv.ParseInt(prefix, 10, 64)
	if err != nil {
		t.Fatalf("read the version of %s: %v", name, err)
	}
	return version
}

// stampTableState is what the stamps table's rollback script drops or deletes, beside what D-0's
// migrations add: whether issue_task_progress_rules stands, whether 20261217042205's index on it
// stands and is valid, the table's stamps as "<issue_key> <counted_version> <rule>" in key order,
// D-0's triggers and functions (presentD0Objects), and every version schema_migrations records, in
// order.
type stampTableState struct {
	table, index        bool
	stamps              []string
	triggers, functions []string
	versions            []int64
}

// sameAs is whether s and other hold the same.
func (s stampTableState) sameAs(other stampTableState) bool {
	return s.table == other.table && s.index == other.index && slices.Equal(s.stamps, other.stamps) &&
		slices.Equal(s.triggers, other.triggers) && slices.Equal(s.functions, other.functions) &&
		slices.Equal(s.versions, other.versions)
}

// readStampTableState reads store's stampTableState.
func readStampTableState(t *testing.T, store *Store) stampTableState {
	t.Helper()
	ctx := context.Background()
	var state stampTableState
	if err := store.Pool.QueryRow(ctx, `
		select to_regclass('issue_task_progress_rules') is not null,
			coalesce((select indisvalid from pg_index where indexrelid = to_regclass('issue_task_progress_rules_rule')), false)`).Scan(&state.table, &state.index); err != nil {
		t.Fatalf("read whether the stamps table and its index stand: %v", err)
	}
	if state.table {
		rows, err := store.Pool.Query(ctx, `select issue_key || ' ' || counted_version || ' ' || rule from issue_task_progress_rules order by issue_key`)
		if err != nil {
			t.Fatalf("read the stamps: %v", err)
		}
		if state.stamps, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read the stamps: %v", err)
		}
	}
	state.triggers, state.functions = presentD0Objects(t, store)
	rows, err := store.Pool.Query(ctx, `select version from schema_migrations order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if state.versions, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return state
}

// owedRowsOf is how many rows of task_progress_owed owe issue.
func owedRowsOf(t *testing.T, store *Store, issue string) int {
	t.Helper()
	var owed int
	if err := store.Pool.QueryRow(context.Background(), `select count(*) from task_progress_owed where issue_key = $1`, issue).Scan(&owed); err != nil {
		t.Fatalf("read the rows that owe %s: %v", issue, err)
	}
	return owed
}

// insertsCommit answers whether an insert of an issue and of a version of its primary document
// commits: the two writes D-0's task-progress triggers run task_progress_owe at the commit of, which
// fails while the function stands and issue_task_progress_rules is gone. key names the issue, in
// project TPRB.
func insertsCommit(t *testing.T, store *Store, key string, number int) error {
	t.Helper()
	_, err := store.Pool.Exec(context.Background(), `
		with issue as (
			insert into issues (key, project_key, number, title, created_by, rank, tasks_done, tasks_total, tasks_version)
			values ($1, 'TPRB', $2::int, 'Written after the stamps table went', '{"kind":"user","id":"alice"}', lpad($2::int::text, 8, '0'), 0, 0, 0)
			returning key),
		doc as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, 'TPRB', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from issue returning id)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, '- [ ] a task', '[]' from doc`, key, number)
	return err
}

// The rollback script of 20261209152803, kept as main holds it, drops issue_task_progress_rules,
// which task_progress_owe - the function of D-0's task-progress triggers - reads at the commit of
// every insert into issues and artifact_versions. Postgres tracks no dependency of a PL/pgSQL body
// on the tables it reads, so nothing in the catalog stops the drop; what keeps the function from
// reading a dropped table is the order rollbacks run in, newest first (internal/dispatch/store/README.md,
// "Rollbacks run in reverse version order"). Every D-0 migration's version is above
// 20261209152803's, so an operator who rolls back past 20261209152803 runs every D-0 rollback script
// before it. The test runs them in that order (d0DownFilesNewestFirst), as psql runs them
// (runDownScript): after them no D-0 trigger or function stands, and 20261217042206's script has
// taken off schema_migrations the versions of 20261217042205, whose index goes with the table, and
// of the seed, 20261217042209. 20261209152803's script then drops the table and deletes its own
// version row, and an issue and a version of its spec, written after it, commit. The migration
// runner, as the next boot of a build carrying them runs it, then creates the table again, empty,
// builds the index again, runs the seed again, which owes the issue whose count was current until
// its stamp went with the table, and records every version it recorded before the rollbacks.
//
// Control: with 20261209152803's script run before D-0's, the writes after it fail at commit, since
// task_progress_owe reads the table it dropped, and the test fails there. Before the scripts the
// table, its stamp and the index stand, every version is recorded and the issue is owed nothing, so
// each check after them can fail.
func TestTheStampTablesRollbackRunsAfterD0sAndLeavesNothingReadingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stampTable := versionOf(t, stampTableRollback)
	for _, name := range d0DownFilesNewestFirst {
		if version := versionOf(t, name); version <= stampTable {
			t.Fatalf("%s's version is not above %s's: rolled back newest first, its rollback would not run before the drop of issue_task_progress_rules", name, stampTableRollback)
		}
	}
	store := openMigratedTestStore(t, 20261217042210)
	const issue = "TPRB-1"
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TPRB', 'Stamp table rollback', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank, tasks_done, tasks_total, tasks_version)
			values ('TPRB-1', 'TPRB', 1, 'Counted, with no spec', '{"kind":"user","id":"alice"}', '00000001', 0, 0, 0);
		insert into issue_task_progress_rules (issue_key, counted_version, rule)
			values ('TPRB-1', 0, 'paragraph-task-markers-v1')`); err != nil {
		t.Fatalf("seed an issue whose count is current and stamped: %v", err)
	}
	if owed := owedRowsOf(t, store, issue); owed != 0 {
		t.Fatalf("after the seed of an issue with its count current and stamped, %d rows owe it, want none", owed)
	}
	initial := readStampTableState(t, store)
	if !initial.table || !initial.index || !slices.Equal(initial.stamps, []string{issue + " 0 paragraph-task-markers-v1"}) ||
		len(initial.triggers) != len(d0Triggers) || len(initial.functions) != len(d0Functions) {
		t.Fatalf("before the rollbacks the database holds %+v, want the stamps table, its index, the issue's stamp and every trigger and function of D-0", initial)
	}
	for _, version := range []int64{stampTable, 20261217042205, 20261217042209} {
		if !slices.Contains(initial.versions, version) {
			t.Fatalf("before the rollbacks schema_migrations records %v, want %d among them", initial.versions, version)
		}
	}

	for _, name := range d0DownFilesNewestFirst {
		if err := runDownScript(t, store, name, psqlStops); err != nil {
			t.Fatalf("run %s.down.sql: %v", name, err)
		}
	}
	beforeDrop := readStampTableState(t, store)
	if len(beforeDrop.triggers) != 0 || len(beforeDrop.functions) != 0 {
		t.Fatalf("after D-0's rollbacks the database still holds triggers %q and functions %q", beforeDrop.triggers, beforeDrop.functions)
	}
	if slices.Contains(beforeDrop.versions, 20261217042205) || slices.Contains(beforeDrop.versions, 20261217042209) {
		t.Fatalf("after D-0's rollbacks schema_migrations records %v, want neither 20261217042205 nor 20261217042209: 20261217042206's rollback takes both off", beforeDrop.versions)
	}

	if err := runDownScript(t, store, stampTableRollback, psqlStops); err != nil {
		t.Fatalf("run %s.down.sql after D-0's rollbacks: %v", stampTableRollback, err)
	}
	wantVersions := slices.DeleteFunc(slices.Clone(beforeDrop.versions), func(version int64) bool { return version == stampTable })
	if after := readStampTableState(t, store); after.table || after.index || !slices.Equal(after.versions, wantVersions) {
		t.Fatalf("after %s.down.sql the database holds %+v, want no stamps table, no index and the versions %v", stampTableRollback, after, wantVersions)
	}
	if err := insertsCommit(t, store, "TPRB-2", 2); err != nil {
		t.Fatalf("an issue and a version of its spec, written after %s.down.sql, failed: %v; nothing may still read the dropped table", stampTableRollback, err)
	}

	if err := store.migrate(ctx, migrationsThrough(t, 20261217042210)); err != nil {
		t.Fatalf("run the migration runner after the rollbacks: %v", err)
	}
	after := readStampTableState(t, store)
	if !after.table || !after.index || len(after.stamps) != 0 || !slices.Equal(after.versions, initial.versions) ||
		len(after.triggers) != len(d0Triggers) || len(after.functions) != len(d0Functions) {
		t.Fatalf("after the migration runner the database holds %+v, want the stamps table again, empty, its index, every trigger and function of D-0, and the versions it recorded before the rollbacks, %v", after, initial.versions)
	}
	if owed := owedRowsOf(t, store, issue); owed != 1 {
		t.Fatalf("after the migration runner %d rows owe %s, whose stamp went with the table, want the one the seed appends", owed, issue)
	}
}
