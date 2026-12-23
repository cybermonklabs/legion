package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
)

// coreOutageItemsVersion is the migration that holds the Legion outage route's state: each
// project's outage items (core_outage_items) and each obligation join or end applied to one
// (core_outage_effects).
const coreOutageItemsVersion = 20261217230838

// insertOutageItem writes the outage item (project, item) straight into core_outage_items, as the
// route's create transaction does, open unless ended.
func insertOutageItem(ctx context.Context, store *Store, project string, item int64, ended bool) error {
	_, err := store.Pool.Exec(ctx, `insert into core_outage_items (project, item, assignee, dispatch_issue, ended) values ($1, $2, 'alice@example.com', $3, $4)`, project, item, fmt.Sprintf("%s-%d", project, item), ended)
	return err
}

// insertOutageEffect writes the effect (project, item, effect) of operation straight into
// core_outage_effects, as the route's write batch does.
func insertOutageEffect(ctx context.Context, store *Store, project string, item, effect int64, operation string) error {
	_, err := store.Pool.Exec(ctx, `insert into core_outage_effects (project, item, effect, operation) values ($1, $2, $3, $4)`, project, item, effect, operation)
	return err
}

// runCoreOutageItemsDown runs 20261217230838_core_outage_items.down.sql on store's database, as an
// operator does by hand, and returns its error.
func runCoreOutageItemsDown(t *testing.T, store *Store) error {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/20261217230838_core_outage_items.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Pool.Exec(context.Background(), string(down))
	return err
}

// coreOutageItemsVersionRecorded is whether schema_migrations records the migration's version.
func coreOutageItemsVersionRecorded(t *testing.T, store *Store) bool {
	t.Helper()
	var recorded bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select 1 from schema_migrations where version = $1)`, coreOutageItemsVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", coreOutageItemsVersion, err)
	}
	return recorded
}

// TestTheCoreOutageItemsMigrationCreatesItsTables: neither table is there before the migration;
// after it a project holds one open outage item at a time, refused by name
// (core_outage_one_open_per_project) for a second, and takes the next once the first has ended,
// while another project opens its own; an effect names an item that exists and an operation the
// route writes.
func TestTheCoreOutageItemsMigrationCreatesItsTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, coreOutageItemsVersion-1)
	for _, table := range []string{"core_outage_items", "core_outage_effects"} {
		if tableExists(t, store, table) {
			t.Fatalf("%s exists at %d, before its migration", table, coreOutageItemsVersion-1)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, coreOutageItemsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", coreOutageItemsVersion, err)
	}

	if err := insertOutageItem(ctx, store, "ACME", 1, false); err != nil {
		t.Fatalf("open ACME's first outage item: %v", err)
	}
	err := insertOutageItem(ctx, store, "ACME", 2, false)
	if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.UniqueViolation) || refusal.PgError().ConstraintName != "core_outage_one_open_per_project" {
		t.Fatalf("a second open outage item of ACME: %v, want SQLSTATE %s from core_outage_one_open_per_project", err, pgerrcode.UniqueViolation)
	}
	if err := insertOutageItem(ctx, store, "OTHER", 1, false); err != nil {
		t.Fatalf("open another project's outage item beside ACME's: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update core_outage_items set ended = true, closed_at = now() where project = 'ACME' and item = 1`); err != nil {
		t.Fatalf("end ACME's first outage item: %v", err)
	}
	if err := insertOutageItem(ctx, store, "ACME", 2, false); err != nil {
		t.Fatalf("open ACME's next outage item after the first ended: %v", err)
	}

	if err := insertOutageEffect(ctx, store, "ACME", 2, 1, "join"); err != nil {
		t.Fatalf("record a join on ACME's open item: %v", err)
	}
	if err := insertOutageEffect(ctx, store, "ACME", 2, 1, "end"); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Errorf("a second row of the same effect: %v, want SQLSTATE %s from the primary key", err, pgerrcode.UniqueViolation)
	}
	if err := insertOutageEffect(ctx, store, "ACME", 9, 2, "join"); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("an effect on no item: %v, want SQLSTATE %s from the key to core_outage_items", err, pgerrcode.ForeignKeyViolation)
	}
	if err := insertOutageEffect(ctx, store, "ACME", 2, 3, "open"); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("an effect of an operation the route never writes: %v, want SQLSTATE %s", err, pgerrcode.CheckViolation)
	}
	if err := insertOutageItem(ctx, store, "ACME", 0, true); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("an item that is not positive: %v, want SQLSTATE %s", err, pgerrcode.CheckViolation)
	}
}

// TestTheCoreOutageItemsDownMigrationRefusesRowsAndDropsEmptyTables: while either table holds a row
// the down migration refuses, naming why, and changes nothing; on empty tables it drops both and
// deletes the version row, so the next migrate applies it again.
func TestTheCoreOutageItemsDownMigrationRefusesRowsAndDropsEmptyTables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, coreOutageItemsVersion)
	if err := insertOutageItem(ctx, store, "ACME", 1, false); err != nil {
		t.Fatalf("open ACME's outage item: %v", err)
	}
	if err := insertOutageEffect(ctx, store, "ACME", 1, 1, "join"); err != nil {
		t.Fatalf("record a join on it: %v", err)
	}
	if err := runCoreOutageItemsDown(t, store); !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("the down migration over tables that hold rows: %v, want SQLSTATE %s", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	if !tableExists(t, store, "core_outage_items") || !tableExists(t, store, "core_outage_effects") || !coreOutageItemsVersionRecorded(t, store) {
		t.Fatal("the refused down migration changed the tables or the version row")
	}

	if _, err := store.Pool.Exec(ctx, `delete from core_outage_effects; delete from core_outage_items`); err != nil {
		t.Fatalf("empty the tables: %v", err)
	}
	if err := runCoreOutageItemsDown(t, store); err != nil {
		t.Fatalf("run the down migration over empty tables: %v", err)
	}
	for _, table := range []string{"core_outage_items", "core_outage_effects"} {
		if tableExists(t, store, table) {
			t.Fatalf("%s exists after the down migration", table)
		}
	}
	if coreOutageItemsVersionRecorded(t, store) {
		t.Fatalf("schema_migrations still records %d after the down migration", coreOutageItemsVersion)
	}
	if err := store.migrate(ctx, migrationsThrough(t, coreOutageItemsVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", coreOutageItemsVersion, err)
	}
	if !tableExists(t, store, "core_outage_items") || !tableExists(t, store, "core_outage_effects") {
		t.Fatal("the tables are not there after the migration applied again")
	}
}

func TestWindowGitHubReadinessDownAllowsReapply(t *testing.T) {
	t.Parallel()
	const version = 20261223121654
	const name = "20261223121654_window_github_readiness"
	ctx := t.Context()
	store := openMigratedTestStore(t, version)
	const table = "merge_window_readiness_policy_fences"
	if !tableExists(t, store, table) {
		t.Fatalf("%s missing after initial migration", table)
	}
	if err := runDownScript(t, store, name, psqlStops); err != nil {
		t.Fatal(err)
	}
	if tableExists(t, store, table) {
		t.Fatalf("%s survived the down migration", table)
	}
	if err := store.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatalf("apply readiness again after down: %v", err)
	}
	if !tableExists(t, store, table) {
		t.Fatalf("%s is missing after reapplying: the down migration left the version recorded", table)
	}
}
