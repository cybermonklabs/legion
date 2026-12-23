package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

var d0RollbackVersions = []string{
	"20261222175308_task_progress_owe_issues",
	"20261222175307_task_progress_owe_versions",
	"20261222175306_task_progress_owe",
	"20261222175302_build_announcements_notify",
	"20261222175301_search_items_queue_notify",
	"20261222175300_server_processes_membership_notify",
}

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

func TestTheRollbackScriptsOfD0sTriggersRemoveTheirCommitCost(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, 20261222175310)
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
		err := runDownScript(t, store, "20261222175306_task_progress_owe", run)
		if !ReadSQLState(err).Is(pgerrcode.DependentObjectsStillExist) {
			t.Fatalf("the function's rollback, run by %s while its triggers stand, answered %v, want 2BP01 (dependent objects still exist)", run.name, err)
		}
		if recorded := recordedD0Versions(t, store); !slices.Contains(recorded, int64(20261222175306)) {
			t.Fatalf("after the refused rollback, run by %s, schema_migrations records %v, want 20261222175306 still: the refusal must roll the script back whole", run.name, recorded)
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
	if recorded := recordedD0Versions(t, store); !slices.Equal(recorded, []int64{20261222175309}) {
		t.Fatalf("after the rollbacks schema_migrations records %v of D-0's trigger and seed migrations, want only the seed's, [20261222175309]", recorded)
	}

	if err := store.migrate(context.Background(), migrationsThrough(t, 20261222175310)); err != nil {
		t.Fatalf("run the migration runner after the rollbacks: %v", err)
	}
	if triggers, functions := presentD0Objects(t, store); !slices.Equal(triggers, wantTriggers) || !slices.Equal(functions, wantFunctions) {
		t.Fatalf("after the migration runner the database holds triggers %q and functions %q, want %q and %q", triggers, functions, wantTriggers, wantFunctions)
	}
	if !registrationNotifies(t, store) {
		t.Fatal("a registration's commit notified nothing after the migration runner ran again")
	}
}

func TestEachRollbackScriptOfD0sTriggersChangesNothingWhenItFailsPartway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261222175310)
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
			if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), fmt.Sprintf("refused the delete of version %d", version)) {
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

func recordedD0Versions(t *testing.T, store *Store) []int64 {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `
		select version from schema_migrations
		where version in (20261222175300, 20261222175301, 20261222175302, 20261222175306, 20261222175307, 20261222175308, 20261222175309)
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

const stampTableRollback = "20261209152803_issue_task_progress_rules"

var stampTableReaders = []int64{20261222175308, 20261222175307, 20261222175306}

type stampTableState struct {
	table, index        bool
	stamps              []string
	triggers, functions []string
	versions            []int64
}

func (s stampTableState) sameAs(other stampTableState) bool {
	return s.table == other.table && s.index == other.index && slices.Equal(s.stamps, other.stamps) &&
		slices.Equal(s.triggers, other.triggers) && slices.Equal(s.functions, other.functions) &&
		slices.Equal(s.versions, other.versions)
}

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

func owedRowsOf(t *testing.T, store *Store, issue string) int {
	t.Helper()
	var owed int
	if err := store.Pool.QueryRow(context.Background(), `select count(*) from task_progress_owed where issue_key = $1`, issue).Scan(&owed); err != nil {
		t.Fatalf("read the rows that owe %s: %v", issue, err)
	}
	return owed
}

func TestTheStampTablesRollbackRefusesUnderD0sTriggersAndLetsTheNextBootOweEveryIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261222175310)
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
	deleted := []int64{20261209152803, 20261222175305, 20261222175309}
	for _, version := range slices.Concat(deleted, stampTableReaders) {
		if !slices.Contains(initial.versions, version) {
			t.Fatalf("before the rollbacks schema_migrations records %v, want %d among them", initial.versions, version)
		}
	}
	if !initial.table || !initial.index || !slices.Equal(initial.stamps, []string{issue + " 0 paragraph-task-markers-v1"}) ||
		len(initial.triggers) != len(d0Triggers) || len(initial.functions) != len(d0Functions) {
		t.Fatalf("before the rollbacks the database holds %+v, want the stamps table, its index, the issue's stamp and every trigger and function of D-0", initial)
	}

	if _, err := store.Pool.Exec(ctx, `
		create table stamp_rollback_saved_versions as
			select * from schema_migrations where version in (20261222175306, 20261222175307, 20261222175308);
		delete from schema_migrations where version in (20261222175306, 20261222175307, 20261222175308)`); err != nil {
		t.Fatalf("delete D-0's version rows by hand: %v", err)
	}
	handDeleted := readStampTableState(t, store)
	if len(handDeleted.functions) != len(d0Functions) || slices.ContainsFunc(stampTableReaders, func(version int64) bool { return slices.Contains(handDeleted.versions, version) }) {
		t.Fatalf("with D-0's version rows deleted by hand the database holds %+v, want D-0's functions and none of %v recorded", handDeleted, stampTableReaders)
	}
	functionRefusal := "the function task_progress_owe(), which reads issue_task_progress_rules, still exists though schema_migrations records none of 20261222175306, 20261222175307 and 20261222175308: " +
		"run the rollback scripts 20261222175308_task_progress_owe_issues.down.sql, then 20261222175307_task_progress_owe_versions.down.sql, then 20261222175306_task_progress_owe.down.sql first"
	for _, run := range psqlRuns {
		err := runDownScript(t, store, stampTableRollback, run)
		if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), functionRefusal) {
			t.Fatalf("%s.down.sql, run by %s with D-0's version rows deleted by hand and its function standing, answered %v, want the refusal %q", stampTableRollback, run.name, err, functionRefusal)
		}
		if after := readStampTableState(t, store); !after.sameAs(handDeleted) {
			t.Fatalf("after %s.down.sql, run by %s with D-0's version rows deleted by hand, was refused, the database holds %+v, want what it held before the run, %+v", stampTableRollback, run.name, after, handDeleted)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into schema_migrations select * from stamp_rollback_saved_versions;
		drop table stamp_rollback_saved_versions`); err != nil {
		t.Fatalf("put D-0's version rows back: %v", err)
	}
	if restored := readStampTableState(t, store); !restored.sameAs(initial) {
		t.Fatalf("after D-0's version rows were put back the database holds %+v, want what it held before, %+v", restored, initial)
	}

	for _, name := range d0RollbackVersions {
		before := readStampTableState(t, store)
		var recorded []string
		for _, version := range stampTableReaders {
			if slices.Contains(before.versions, version) {
				recorded = append(recorded, strconv.FormatInt(version, 10))
			}
		}
		if len(recorded) > 0 {
			refusal := "schema_migrations records " + strings.Join(recorded, ", ") + ", the task progress triggers and the function they run, which reads issue_task_progress_rules: " +
				"run the rollback scripts 20261222175308_task_progress_owe_issues.down.sql, then 20261222175307_task_progress_owe_versions.down.sql, then 20261222175306_task_progress_owe.down.sql first"
			for _, run := range psqlRuns {
				err := runDownScript(t, store, stampTableRollback, run)
				if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), refusal) {
					t.Fatalf("%s.down.sql, run by %s before %s.down.sql, answered %v, want the refusal %q", stampTableRollback, run.name, name, err, refusal)
				}
				if after := readStampTableState(t, store); !after.sameAs(before) {
					t.Fatalf("after %s.down.sql, run by %s before %s.down.sql, was refused, the database holds %+v, want what it held before the run, %+v", stampTableRollback, run.name, name, after, before)
				}
			}
		}
		if err := runDownScript(t, store, name, psqlStops); err != nil {
			t.Fatalf("run %s.down.sql: %v", name, err)
		}
	}

	beforeDrop := readStampTableState(t, store)
	wantVersions := slices.DeleteFunc(slices.Clone(beforeDrop.versions), func(version int64) bool { return slices.Contains(deleted, version) })
	if len(wantVersions) != len(beforeDrop.versions)-len(deleted) {
		t.Fatalf("after D-0's rollbacks schema_migrations records %v, want each of %v among them", beforeDrop.versions, deleted)
	}
	if err := runDownScript(t, store, stampTableRollback, psqlStops); err != nil {
		t.Fatalf("run %s.down.sql after D-0's rollbacks: %v", stampTableRollback, err)
	}
	if after := readStampTableState(t, store); after.table || after.index || !slices.Equal(after.versions, wantVersions) {
		t.Fatalf("after %s.down.sql ran after D-0's rollbacks, the database holds %+v, want no stamps table, no index and the versions %v: those it recorded before the run, %v, less %v", stampTableRollback, after, wantVersions, beforeDrop.versions, deleted)
	}

	if err := store.migrate(ctx, migrationsThrough(t, 20261222175310)); err != nil {
		t.Fatalf("run the migration runner after the rollbacks: %v", err)
	}
	if after := readStampTableState(t, store); !after.table || !after.index || len(after.stamps) != 0 || !slices.Equal(after.versions, initial.versions) {
		t.Fatalf("after the migration runner the database holds %+v, want the stamps table again, empty, its index and the versions it recorded before the rollbacks, %v", after, initial.versions)
	}
	if owed := owedRowsOf(t, store, issue); owed != 1 {
		t.Fatalf("after the migration runner %d rows owe %s, whose stamp went with the table, want the one the seed appends", owed, issue)
	}
}
