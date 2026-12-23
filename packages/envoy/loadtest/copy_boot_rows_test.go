package main

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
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
	t.Parallel()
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

// copyBootWorkRun is how TestTheServersFillsRunOnTheCopy treats one Work of bootwork.Works: run, the
// server's own code that does it, on the copy, or skip, why the test runs none.
type copyBootWorkRun struct {
	run  func(t *testing.T, ctx context.Context, database *store.Store) error
	skip string
}

// copyQueueOfALoop is why the test runs no drain of a queue or a debt: a running server's loop
// drains it as the copy's writes feed it, and it is no record a migration inserted, which is what
// a copy that empties one would stop the server's boot or its fill on.
const copyQueueOfALoop = "a queue or debt a running server's loop drains, which reads no record a migration inserted"

// copyFill runs fill, one of the store's boot fills.
func copyFill(fill func(*store.Store) func(context.Context) (int64, error)) copyBootWorkRun {
	return copyBootWorkRun{run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		_, err := fill(database)(ctx)
		return err
	}}
}

// copyBootWork is, for each Work of bootwork.Works, the server code TestTheServersFillsRunOnTheCopy
// runs on the copy, or why it runs none; the test fails naming a Work with neither.
var copyBootWork = map[string]copyBootWorkRun{
	"document_search_backfill": copyFill(func(s *store.Store) func(context.Context) (int64, error) {
		return func(ctx context.Context) (int64, error) { return s.FillDocumentSearch(ctx, versions.HeadForm) }
	}),
	"session_titles_backfill":         copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillSessionTitles }),
	"issue_sessions_fill":             copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillIssueSessions }),
	"embeddings_project_key_backfill": copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillEmbeddingProjectKeys }),
	"meaning_vectors": {run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			return err
		}
		for {
			batch, err := database.FillMeaningVectorsBatch(ctx)
			if err != nil {
				return err
			}
			if batch.Done || batch.Paused {
				break
			}
		}
		_, err := database.BuildMeaningVectorIndexes(ctx)
		return err
	}},
	"search_items_fill":            copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillSearchItems }),
	"search_text_versions_fill":    {run: runCopyKeywordFill},
	"priority_members_fill":        copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillPriorityMembers }),
	"issue_resolved_fill":          copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillIssueResolved }),
	"priority_members_fields_fill": copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillPriorityMembersFields }),
	"priority_members_order_fill":  copyFill(func(s *store.Store) func(context.Context) (int64, error) { return s.FillPriorityMembersOrder }),
	"search_indexes": {run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		_, err := database.BuildSearchIndexes(ctx)
		return err
	}},
	"index_retirement": {run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		_, err := database.RetireIndexes(ctx)
		return err
	}},
	"text_tree_rebuild": {run: runCopyDisplayTreeFill},
	"search_coverage_filled": {run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		return embedqueue.FillCoverage(ctx, database)
	}},
	"search_items_queue": {run: func(_ *testing.T, ctx context.Context, database *store.Store) error {
		for {
			n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
			if err != nil || n == 0 {
				return err
			}
		}
	}},
	"search_coverage_deltas":         {skip: copyQueueOfALoop},
	"refs_forms_owed":                {skip: copyQueueOfALoop},
	"refs_decisions_forms_owed":      {skip: copyQueueOfALoop},
	"refs_decisions_forms_seed_owed": {skip: copyQueueOfALoop},
	"refs_store_forms_owed":          {skip: copyQueueOfALoop},
	"refs_result_forms_owed":         {skip: copyQueueOfALoop},
	"refs_grammar_owed":              {skip: copyQueueOfALoop},
	"block_grammar_owed":             {skip: copyQueueOfALoop},
	"block_index_documents":          {skip: copyQueueOfALoop},
	"comment_block_index":            {skip: copyQueueOfALoop},
	"message_block_index":            {skip: copyQueueOfALoop},
	"ask_block_index":                {skip: copyQueueOfALoop},
	"document_windows":               {skip: copyQueueOfALoop},
	"comment_windows":                {skip: copyQueueOfALoop},
	"message_windows":                {skip: copyQueueOfALoop},
	"ask_windows":                    {skip: copyQueueOfALoop},
	"doc_settlements_pending":        {skip: copyQueueOfALoop},
	"reference_excerpt_owed":         {skip: copyQueueOfALoop},
	"meaning_vectors_owner_repairs":  {skip: copyQueueOfALoop},
}

// runCopyDisplayTreeFill records the build, as each process does before it serves, and runs the
// display tree fill (texttreefill.Run) until the copy owes no pass of it.
func runCopyDisplayTreeFill(t *testing.T, ctx context.Context, database *store.Store) error {
	if err := texttreefill.RecordBuild(ctx, database.Pool, "copy-test"); err != nil {
		return err
	}
	fillCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		texttreefill.Run(fillCtx, database.Pool, storetest.Leases(t, database.Pool), "copy-test")
	}()
	defer func() { stop(); testwait.Receive(t, "the display tree fill to stop", stopped) }()
	return awaitCopyWorkSettled(t, ctx, database, "text_tree_rebuild")
}

// runCopyKeywordFill runs the keyword fill as a serving process runs it (textversions.Run, on the
// lease pool it reserves) until the copy owes it no event.
func runCopyKeywordFill(t *testing.T, ctx context.Context, database *store.Store) error {
	callers, err := database.Pool.Leases()
	if err != nil {
		return err
	}
	leases, err := textversions.ReserveLeases(callers)
	if err != nil {
		return err
	}
	serving := make(chan struct{})
	close(serving)
	fillCtx, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() {
		stopped <- textversions.Run(fillCtx, textversions.Config{
			Leases: leases, Horizon: events.NewHorizon(database.Pool), Latency: sessionanswers.NewLatency(time.Now), Serving: serving,
		})
	}()
	settled := awaitCopyWorkSettled(t, ctx, database, "search_text_versions_fill")
	stop()
	if err := testwait.Receive(t, "the keyword fill to stop", stopped); err != nil {
		return err
	}
	return settled
}

// awaitCopyWorkSettled waits until the copy owes none of the Work named.
func awaitCopyWorkSettled(t *testing.T, ctx context.Context, database *store.Store, name string) error {
	work, ok := bootWorkNamed(name)
	if !ok {
		t.Fatalf("no Work of bootwork.Works is named %s", name)
	}
	var readErr error
	testwait.Until(t, "the copy to owe none of "+name, func() (bool, bool) {
		n, err := work.Owed(ctx, database.Pool)
		readErr = err
		return n == 0 || err != nil, n == 0 || err != nil
	})
	return readErr
}

// TestTheServersFillsRunOnTheCopy copies a small source at multiple 2 and runs on the copy the
// boot's passes that read what the copy keeps before the server serves (cmd/dispatch's
// startup_database.go), then, for each Work of the server's boot work (bootwork.Works), the server's
// own code that does it (copyBootWork), failing naming a Work it neither runs nor says why it does
// not. Each fill reads the record a migration inserted: a copy that empties one stops the boot, or
// stops that fill for good. Once they ran, the copy owes none of the Works the test ran. The
// embedder's token bucket and the suggestion sweep's cursor, which no fill reads, are each one row,
// the cursor at the start of a pass.
func TestTheServersFillsRunOnTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	writeSmallCopySource(t, database, "BOOT", 2)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if _, err := store.FillVersionCounts(ctx, database.Pool); err != nil {
		t.Errorf("the server's artifact_version_counts fill (store.FillVersionCounts) fails on the copy: %v", err)
	}
	if err := docs.NewDecisionStep(database, "copy-test", nil).Boot(ctx); err != nil {
		t.Errorf("the server's decisions step backfill (DecisionStep.Boot) fails on the copy: %v", err)
	}
	ran := map[string]bool{}
	for _, work := range bootwork.Works {
		entry, ok := copyBootWork[work.Name]
		switch {
		case !ok:
			t.Errorf("%s (%s) is boot work the test neither runs on the copy nor says why not: add it to copyBootWork", work.Name, work.What)
		case entry.run != nil && entry.skip != "":
			t.Errorf("copyBootWork both runs %s and says why it does not (%q)", work.Name, entry.skip)
		case entry.run != nil:
			ran[work.Name] = true
			if err := entry.run(t, ctx, database); err != nil {
				t.Errorf("the server's %s (%s) fails on the copy: %v", work.Name, work.What, err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(copyBootWork)) {
		if _, ok := bootWorkNamed(name); !ok {
			t.Errorf("copyBootWork names %s, which is no Work of bootwork.Works", name)
		}
	}
	debts, err := bootwork.Owed(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, debt := range debts {
		if ran[debt.Name] {
			t.Errorf("the copy still owes %s after the server's code for it ran", debt)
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
