package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// 20261209161923 takes the pending list off document_search_vector, the GIN index over each
// document's latest vector, which every version insert writes through 20261101182454's trigger.
const documentSearchFastupdate = 20261209161923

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
	holdAutovacuumOff(t, ctx, store, "document_search")

	var options []string
	if err := store.Pool.QueryRow(ctx,
		`select coalesce(reloptions, '{}') from pg_class where relname = 'document_search_vector'`).Scan(&options); err != nil {
		t.Fatalf("read the index's options: %v", err)
	}
	if !slices.Contains(options, "fastupdate=off") {
		t.Fatalf("document_search_vector's options are %v, want fastupdate=off", options)
	}

	writeDocumentSearchRows(t, ctx, store, 1, 200)
	if pages := ginPendingPages(t, ctx, store, "document_search_vector"); pages != 0 {
		t.Errorf("document_search_vector held %d pages of pending entries after the migration, want none", pages)
	}

	// The control: the same index batching again, and the same writes.
	if _, err := store.Pool.Exec(ctx, `alter index document_search_vector set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate back on: %v", err)
	}
	writeDocumentSearchRows(t, ctx, store, 1001, 200)
	if pages := ginPendingPages(t, ctx, store, "document_search_vector"); pages == 0 {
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
	holdAutovacuumOff(t, ctx, store, "document_search")

	writeDocumentSearchRows(t, ctx, store, 1, 200)
	migrateAbove(t, store, documentSearchFastupdate-1, documentSearchFastupdate)
	if pages := ginPendingPages(t, ctx, store, "document_search_vector"); pages == 0 {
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
	if pages := ginPendingPages(t, ctx, store, "document_search_vector"); pages != 0 {
		t.Errorf("document_search_vector still held %d pages of pending entries after a vacuum, want none", pages)
	}
}

// What the migration names in its own text: no table, since its statement names the index. The
// alter writes the index's one catalog row and reads and rewrites no row of document_search or of
// the index.
func TestTheDocumentSearchFastupdateMigrationNamesNoTable(t *testing.T) {
	t.Parallel()
	const file = "20261209161923_document_search_fastupdate.up.sql"
	sql, err := migrationFiles.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	if touched := pgmigrate.TouchedTables(string(sql)); len(touched) != 0 {
		t.Fatalf("%s names the tables %v in its own text, want none: it names the index", file, touched)
	}
}
