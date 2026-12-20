package main

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// migratedTableRows counts the rows of every base table of public that holds any.
func migratedTableRows(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' order by table_name`)
	if err != nil {
		t.Fatalf("list public base tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, table := range tables {
		if n := countTable(t, ctx, pool, table); n > 0 {
			out[table] = n
		}
	}
	return out
}

// TestEveryRowAMigrationInsertsSurvivesTheCopy reads, by content, the rows the migrations insert:
// on a database the migrations alone made, every row a table holds is a migration's, and the
// server's boot reads them (the fills' records, the embedder's token bucket, the sweep's cursor),
// since no other writer makes them again. The copy's emptying of the tables it does not keep
// (truncateNonKeptTables) then runs on that database, and each table must still hold every row
// it held, named where it does not.
func TestEveryRowAMigrationInsertsSurvivesTheCopy(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	migrated := migratedTableRows(t, ctx, database.Pool)
	if len(migrated) == 0 {
		t.Fatal("the migrations left no row in any table, so the test reads nothing")
	}
	if err := truncateNonKeptTables(ctx, database.Pool); err != nil {
		t.Fatalf("truncateNonKeptTables: %v", err)
	}
	kept := migratedTableRows(t, ctx, database.Pool)
	for _, table := range slices.Sorted(maps.Keys(migrated)) {
		if kept[table] != migrated[table] {
			t.Errorf("%s holds %d rows a migration inserted, and the copy leaves %d (its copy rule is %q): a migration already recorded never inserts them again, so the copy keeps them", table, migrated[table], kept[table], copyRules[table].Table)
		}
	}
}

// TestTheServersFillsRunOnTheCopy copies a small source at multiple 2 and runs on the copy, in
// order, each fill the server's boot runs before it serves (cmd/dispatch/startup_database.go),
// and once each fill the boot starts in the background (cmd/dispatch/startup_store_loops.go).
// Each reads the record a migration inserted: a copy that empties one stops the boot, or stops
// that fill for good. The embedder's token bucket and the suggestion sweep's cursor, which no
// fill reads, are each one row, the cursor at the start of a pass.
func TestTheServersFillsRunOnTheCopy(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "BOOT", 2)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	count := func(fill func(context.Context) (int64, error)) func() error {
		return func() error { _, err := fill(ctx); return err }
	}
	for _, fill := range []struct {
		name string
		run  func() error
	}{
		{"document_search fill (FillDocumentSearch)", count(database.FillDocumentSearch)},
		{"session_titles fill (FillSessionTitles)", count(database.FillSessionTitles)},
		{"artifact_version_counts fill (store.FillVersionCounts)", func() error { _, err := store.FillVersionCounts(ctx, database.Pool); return err }},
		{"issue_sessions fill (FillIssueSessions)", count(database.FillIssueSessions)},
		{"decisions step's backfill (DecisionStep.Boot)", func() error { return docs.NewDecisionStep(database, "copy-test", nil).Boot(ctx) }},
		{"embeddings project_key fill (FillEmbeddingProjectKeys)", count(database.FillEmbeddingProjectKeys)},
		{"search_items fill (FillSearchItems)", count(database.FillSearchItems)},
		{"meaning_vectors fill (FillMeaningVectorsBatch)", func() error { _, err := database.FillMeaningVectorsBatch(ctx); return err }},
		{"priority_members fill (FillPriorityMembers)", count(database.FillPriorityMembers)},
		{"issue_resolved fill (FillIssueResolved)", count(database.FillIssueResolved)},
		{"priority_members fields fill (FillPriorityMembersFields)", count(database.FillPriorityMembersFields)},
		{"priority_members order fill (FillPriorityMembersOrder)", count(database.FillPriorityMembersOrder)},
	} {
		if err := fill.run(); err != nil {
			t.Errorf("the server's %s fails on the copy: %v", fill.name, err)
		}
	}
	if n := countTable(t, ctx, database.Pool, "embeddings_rate_limit"); n != 1 {
		t.Errorf("the copy holds %d rows of the embedder's token bucket (embeddings_rate_limit), want its one row", n)
	}
	var cursors int
	var cursor *int64
	if err := database.Pool.QueryRow(ctx, `select count(*) over (), event_id from suggestion_outcome_cursor`).Scan(&cursors, &cursor); err != nil {
		t.Fatalf("read the suggestion sweep's cursor: %v", err)
	}
	if cursors != 1 || cursor != nil {
		t.Errorf("the copy holds %d suggestion sweep cursors at event %v, want one at the start of a pass (null)", cursors, cursor)
	}
}
