package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two migrations of the search table's index: 20261202203342 stops the boot while the search
// items fill is not done, and 20261202203343 builds search_items_search concurrently.
const (
	searchItemsFillGuardVersion = 20261202203342
	searchItemsSearchVersion    = 20261202203343
)

const (
	searchItemsFillGuardFile = "migrations/20261202203342_search_items_fill_guard.up.sql"
	searchItemsSearchFile    = "migrations/20261202203343_search_items_search.up.sql"
)

// fillTheSearchTable fills the search table as the server of the release that holds
// 20261201082432 does (FillSearchItems), bringing the schema to just below the guard first. A test
// that stores an item at a schema older than 20261201082431 and then migrates to head calls it in
// between: 20261201082431 records the fill not done over such an item, and 20261202203342 stops
// the migration until the fill is done, as it stops a deployment's boot.
func fillTheSearchTable(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	if err := store.MigrateThrough(ctx, migrationBefore(t, searchItemsFillGuardVersion)); err != nil {
		t.Fatalf("migrate to just below the search items fill's guard: %v", err)
	}
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill the search table: %v", err)
	}
}

// searchItemsSearchIndex reads search_items_search from the catalog: whether it exists, and where
// it does, whether Postgres marks it valid and its definition as pg_get_indexdef gives it.
func searchItemsSearchIndex(t *testing.T, store *Store) (exists, valid bool, definition string) {
	t.Helper()
	err := store.Pool.QueryRow(context.Background(), `
		select i.indisvalid, pg_get_indexdef(i.indexrelid)
		  from pg_index i
		 where i.indexrelid = to_regclass('search_items_search')`).Scan(&valid, &definition)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, ""
	}
	if err != nil {
		t.Fatalf("read search_items_search from the catalog: %v", err)
	}
	return true, valid, definition
}

// requireSearchItemsSearchBuilt holds search_items_search to the index 20261202203343 builds: a
// valid GIN index of search_items' vector, with its pending list off.
func requireSearchItemsSearchBuilt(t *testing.T, store *Store) {
	t.Helper()
	exists, valid, definition := searchItemsSearchIndex(t, store)
	if !exists || !valid || !strings.HasSuffix(definition, ".search_items USING gin (search) WITH (fastupdate=off)") {
		t.Fatalf("search_items_search: exists %v, valid %v, definition %q; want a valid GIN index of search_items (search) with fastupdate off",
			exists, valid, definition)
	}
}

// The index of the search table is built on the filled table and on no other. 20261202203342
// stops the boot while search_items_fill reads not done, with a line that names the record and
// the way out, and the runner stops there, so 20261202203343 builds nothing; once the fill is
// done, the next boot builds the index. A fresh database's fill reads done from 20261201082431,
// so it builds the index at its first boot. And the census answers for the guard, 1 while the
// fill is not done, without taking the concurrent index exception from the build after it, which
// a DO block in the guard would; the build has to be a migration of its own, since the runner
// refuses a non-transactional migration holding a second statement.
//
// Negative controls, each seen failing and then restored: the first row fails with the guard's
// migration removed (Migrate applies the index and returns nil); the second fails with the index
// migration removed (no search_items_search), and with the guard's text cast as constants alone,
// which Postgres folds while it plans the select, so the guard refuses a fresh database too; the
// third fails with the guard written as a DO block that raises the same line (the census voids
// the index migration's exception and refuses it at the one-byte limit), and with the guard's
// census answering `select 0` (0 where the fill is not done).
func TestTheSearchIndexesWaitForTheFill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a database whose fill is not done stops at the guard until the fill is done", func(t *testing.T) {
		t.Parallel()
		// An issue stored before 20261201082431, as on a deployment that held items when that
		// release migrated, so its migration records the fill not done.
		before := migrationBefore(t, searchItemsTableVersion)
		store := openMigratedTestStore(t, before)
		seedSearchItemsProject(t, store)
		seedSearchItemsIssue(t, store, 1, "Stored before the search table")
		migrateAbove(t, store, before, searchItemsQueueVersion)
		if _, _, done, _ := searchItemsFillRecord(t, store); done {
			t.Fatal("the fill's record reads done with an issue to fill; the row tests nothing")
		}

		err := store.Migrate(ctx)
		if err == nil {
			t.Fatal("Migrate over a fill that is not done = nil, want the guard's refusal")
		}
		for _, want := range []string{
			"20261202203342",
			"search_items_fill reads not done",
			"Boot a build that holds migration 20261201082432_search_items_queue and not 20261202203342_search_items_fill_guard",
			`wait until its log says "` + searchItemsFillFinishedLine + `"`,
			"then boot this build",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Migrate's refusal %q does not say %q", err, want)
			}
		}
		if exists, _, _ := searchItemsSearchIndex(t, store); exists {
			t.Error("search_items_search exists after the guard refused: the index was built before the fill")
		}
		var recorded int
		if err := store.Pool.QueryRow(ctx, `select count(*) from schema_migrations where version in ($1, $2)`,
			searchItemsFillGuardVersion, searchItemsSearchVersion).Scan(&recorded); err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		if recorded != 0 {
			t.Errorf("schema_migrations records %d of the guard and the index after the refusal, want neither", recorded)
		}

		// The way out: the release before this one fills the table, and the next boot builds the
		// index on it.
		if _, err := store.FillSearchItems(ctx); err != nil {
			t.Fatalf("fill the search table: %v", err)
		}
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("Migrate after the fill: %v", err)
		}
		requireSearchItemsSearchBuilt(t, store)
	})

	t.Run("a fresh database builds the index at its first boot", func(t *testing.T) {
		t.Parallel()
		store := openEmptyTestStore(t)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("Migrate a fresh database: %v", err)
		}
		requireSearchItemsSearchBuilt(t, store)
	})

	t.Run("the census answers for the guard and keeps the index build's exception", func(t *testing.T) {
		t.Parallel()
		// Every migration below the guard applied, the search table's columns and statistics
		// (20261202123347 to 20261202123350) among them, so the census's pending set is the guard
		// and the index alone, and the drain writes the columns this build's upsert names.
		store := openMigratedTestStore(t, migrationBefore(t, searchItemsFillGuardVersion))
		seedSearchItemsProject(t, store)
		seedSearchItemsIssue(t, store, 1, "Stored after the search table")
		drainSearchItems(t, store)
		if _, _, done, _ := searchItemsFillRecord(t, store); !done {
			t.Fatal("the fill's record reads not done on a database whose items came after the table; the row tests nothing")
		}
		url := store.Pool.Config().ConnString()
		set := migrationsThrough(t, searchItemsSearchVersion)
		// The one-byte limit puts search_items above it, so the build passes on its concurrent
		// index exception alone.
		takeCensus := func() *pgmigrate.Report {
			t.Helper()
			report, err := census(ctx, url, set, pgmigrate.CensusOptions{TableLimit: 1})
			if err != nil {
				t.Fatalf("census: %v", err)
			}
			if len(report.Pending) != 2 || report.Pending[0].Migration.Version != searchItemsFillGuardVersion ||
				report.Pending[1].Migration.Version != searchItemsSearchVersion {
				t.Fatalf("pending = %+v, want the guard and the index", report.Pending)
			}
			return report
		}

		report := takeCensus()
		if report.Refused() {
			t.Errorf("the census refused the guard and the index over a filled table: %v", refusals(report))
		}
		if count := report.Pending[0].Count; count == nil || *count != 0 {
			t.Errorf("the guard's census answered %s over a filled table, want 0", pointed(count))
		}
		if !report.Pending[1].ConcurrentIndex {
			t.Errorf("the index migration is not a concurrent index build to the census:\n%s", reportText(report))
		}

		seedSearchItemsExec(t, store, "a fill not done", `update search_items_fill set done = false, completed_at = null`)
		report = takeCensus()
		if count := report.Pending[0].Count; count == nil || *count != 1 {
			t.Errorf("the guard's census answered %s over a fill not done, want 1", pointed(count))
		}
		if got := refusals(report); len(got) != 1 || !strings.Contains(got[0], "20261202203342_search_items_fill_guard.up.sql: its census counts 1") {
			t.Errorf("refusals = %v, want the guard's census alone", got)
		}

		// The guard cannot ride in the build's own migration: the runner refuses a
		// non-transactional migration of more than its one concurrent build.
		if _, err := pgmigrate.Load(set, "migrations"); err != nil {
			t.Fatalf("load the set through the index: %v", err)
		}
		guard, err := migrationFiles.ReadFile(searchItemsFillGuardFile)
		if err != nil {
			t.Fatal(err)
		}
		index, err := migrationFiles.ReadFile(searchItemsSearchFile)
		if err != nil {
			t.Fatal(err)
		}
		set[searchItemsSearchFile] = &fstest.MapFile{Data: append(append(index, '\n'), guard...)}
		if _, err := pgmigrate.Load(set, "migrations"); err == nil ||
			!strings.Contains(err.Error(), "non-transactional migration must contain exactly one CREATE INDEX CONCURRENTLY IF NOT EXISTS statement") {
			t.Fatalf("load with the guard inside the index migration = %v, want the one-statement refusal", err)
		}
	})
}
