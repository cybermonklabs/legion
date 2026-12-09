package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// 20261209161923 takes the pending list off document_search_vector, the GIN index over each
// document's latest vector, which every version insert writes through 20261101182454's trigger.
const documentSearchFastupdate = 20261209161923

// documentSearchPending is how many pages of pending entries document_search_vector carries, read
// by emptying the list, as issuesSearchPending reads issues_search's: gin_clean_pending_list
// answers the pages it moved into the index.
func documentSearchPending(t *testing.T, ctx context.Context, store *Store) int {
	t.Helper()
	var pages int
	if err := store.Pool.QueryRow(ctx, `select gin_clean_pending_list('document_search_vector')`).Scan(&pages); err != nil {
		t.Fatalf("empty the pending list: %v", err)
	}
	return pages
}

// writeDocumentSearchRows writes count rows of document_search, numbered from from, each with
// words of its own, as 20261101182454's trigger writes a document's row: enough to put more than
// one page of entries into a GIN index that batches them. The table has no foreign key
// (20261101182447), so a row needs no document.
func writeDocumentSearchRows(t *testing.T, ctx context.Context, store *Store, from, count int) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into document_search (artifact_id, number, created_at, search)
		select md5('document ' || g)::uuid, 1, now(), to_tsvector('simple', 'word' || g || ' text' || g || ' more' || g)
		from generate_series($1::int, $2::int) g`, from, from+count-1); err != nil {
		t.Fatalf("write document_search rows: %v", err)
	}
}

// holdAutovacuumOffDocumentSearch turns autovacuum off on document_search in the test's own
// database, so the test's own reading is the one thing that empties document_search_vector's
// pending list: an autovacuum worker's VACUUM or ANALYZE of the table empties it too
// (holdAutovacuumOffIssues says how that failed the issues_search tests).
func holdAutovacuumOffDocumentSearch(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `alter table document_search set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("turn autovacuum off on document_search: %v", err)
	}
}

// What the migration is for: with fastupdate on, which is what a GIN index is created with, a
// write of document_search leaves entries in a pending list, and the write that finds the list
// full moves all of it into the index inside its own transaction. After the migration a write
// leaves nothing pending. The control is the same writes against the same index with fastupdate
// turned back on, so a test that answered 0 because the writes were too small to fill a page would
// fail there too.
func TestDocumentSearchFastupdateMigrationStopsTheIndexBatchingItsWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, documentSearchFastupdate)
	holdAutovacuumOffDocumentSearch(t, ctx, store)

	var options []string
	if err := store.Pool.QueryRow(ctx,
		`select coalesce(reloptions, '{}') from pg_class where relname = 'document_search_vector'`).Scan(&options); err != nil {
		t.Fatalf("read the index's options: %v", err)
	}
	if !slices.Contains(options, "fastupdate=off") {
		t.Fatalf("document_search_vector's options are %v, want fastupdate=off", options)
	}

	writeDocumentSearchRows(t, ctx, store, 1, 200)
	if pages := documentSearchPending(t, ctx, store); pages != 0 {
		t.Errorf("document_search_vector held %d pages of pending entries after the migration, want none", pages)
	}

	// The control: the same index batching again, and the same writes.
	if _, err := store.Pool.Exec(ctx, `alter index document_search_vector set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate back on: %v", err)
	}
	writeDocumentSearchRows(t, ctx, store, 1001, 200)
	if pages := documentSearchPending(t, ctx, store); pages == 0 {
		t.Fatalf("document_search_vector held nothing pending with fastupdate on, so the reading above decided nothing")
	}
}

// The migration leaves the list it inherits, since it calls no gin_clean_pending_list, whose time
// grows with the list, and a vacuum of document_search empties it, as autovacuum's next pass of
// the table does. This migrates a database that already batched a list and reads the list still
// there. That reading emptied it, so the same writes batch a list again under fastupdate on, the
// option goes off again, and a vacuum leaves the index clean.
func TestDocumentSearchFastupdateMigrationLeavesTheListItInheritsToTheNextVacuum(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, documentSearchFastupdate-1)
	holdAutovacuumOffDocumentSearch(t, ctx, store)

	writeDocumentSearchRows(t, ctx, store, 1, 200)
	migrateAbove(t, store, documentSearchFastupdate-1, documentSearchFastupdate)
	if pages := documentSearchPending(t, ctx, store); pages == 0 {
		t.Fatalf("document_search_vector held nothing pending after the migration, want the list the writes before it left")
	}

	if _, err := store.Pool.Exec(ctx, `alter index document_search_vector set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate back on: %v", err)
	}
	writeDocumentSearchRows(t, ctx, store, 1001, 200)
	for _, statement := range []string{`alter index document_search_vector set (fastupdate = off)`, `vacuum document_search`} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if pages := documentSearchPending(t, ctx, store); pages != 0 {
		t.Errorf("document_search_vector still held %d pages of pending entries after a vacuum, want none", pages)
	}
}

// document_search is above the census's table limit on a database of production's size, and the
// migration ships because its one statement is the census's catalog-only alter index: of a GIN
// index, setting fastupdate off alone (pgmigrate catalogOnlyAlterIndex). The limit is injected at
// one byte so the test needs no gigabyte, over a database at the migration before it, where
// document_search, with its index, is already above that.
func TestCensusExemptsTheDocumentSearchFastupdateMigrationFromTheTableLimit(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, documentSearchFastupdate-1)
	report, err := census(context.Background(), store.Pool.Config().ConnString(),
		migrationsThrough(t, documentSearchFastupdate), pgmigrate.CensusOptions{TableLimit: 1})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if report.Refused() {
		t.Errorf("the migration was refused: %v", refusals(report))
	}
	if len(report.Pending) != 1 || report.Pending[0].TableSizeExemption != "alter index" {
		t.Errorf("pending = %+v, want %d alone, exempt as an alter index", report.Pending, documentSearchFastupdate)
	}
	if out := reportText(report); !strings.Contains(out, "touches document_search: ") ||
		!strings.Contains(out, "from which the migration is exempt because its statements are only alter index") {
		t.Errorf("report:\n%s", out)
	}
}

// What the migration locks above ACCESS SHARE, read as the census reads it: document_search, and
// nothing else. Its statement names the index, so TouchedTables, which reads the text alone,
// answers no table, and CensusTables resolves the index to the table it belongs to.
func TestTheDocumentSearchFastupdateMigrationTouchesOnlyDocumentSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, documentSearchFastupdate)
	const file = "20261209161923_document_search_fastupdate.up.sql"
	sql, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	if touched := pgmigrate.TouchedTables(string(sql)); len(touched) != 0 {
		t.Fatalf("%s names the tables %v in its own text, want none: it names the index", file, touched)
	}
	reading, err := pgmigrate.CensusTables(ctx, store.Pool, string(sql))
	if err != nil {
		t.Fatalf("read %s's census tables: %v", file, err)
	}
	var names []string
	for _, table := range reading {
		names = append(names, table.Name)
	}
	if !slices.Equal(names, []string{"document_search"}) {
		t.Fatalf("%s touches %v, want document_search alone", file, names)
	}
}
