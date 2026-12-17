package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// runMigrationFile runs migrations/<name>.<suffix>.sql on store's database, as an operator runs it
// by hand, and returns its error.
func runMigrationFile(t *testing.T, store *Store, name, suffix string) error {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/" + name + "." + suffix + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Pool.Exec(context.Background(), string(text))
	return err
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

// The rollback scripts of D-0's trigger migrations, run by hand newest first, remove every trigger
// and function those migrations add to the commits of other writes, so a registration's commit
// notifies nothing; run a second time they change nothing and fail nothing, so an operator can run
// them again after a lock timeout. The function of the two task-progress triggers refuses to drop
// while either trigger stands, and that refusal rolls its script back whole, version row included,
// so it cannot run out of order. Each script takes its migration's version off schema_migrations
// and the seed keeps its own, so the migration runner, as the next boot of a build carrying them
// runs it, applies the six again and restores all of it.
//
// Control: before the scripts, the database holds every trigger and function and a registration
// notifies, so the checks after them can fail.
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

	err := runMigrationFile(t, store, "20261217042206_task_progress_owe", "down")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "2BP01" {
		t.Fatalf("the function's rollback, run while its triggers stand, answered %v, want 2BP01 (dependent objects still exist)", err)
	}
	if recorded := recordedD0Versions(t, store); !slices.Contains(recorded, int64(20261217042206)) {
		t.Fatalf("after the refused rollback schema_migrations records %v, want 20261217042206 still: the refusal must roll the script back whole", recorded)
	}

	for round := 1; round <= 2; round++ {
		for _, name := range d0RollbackVersions {
			if err := runMigrationFile(t, store, name, "down"); err != nil {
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
