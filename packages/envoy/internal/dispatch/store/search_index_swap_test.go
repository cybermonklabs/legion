package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const wordIndex = "search_items_search"

const earlierWordIndex = `create index search_items_search on search_items using gin (search) with (fastupdate = off)`

const (
	wordIndexProject   = "SWAP"
	wordIndexWord      = "zymurgy"
	wordIndexRows      = 30
	wordIndexOtherRows = 15
)

// The store cannot import the API's capped-count statement without an import cycle.
const wordIndexCappedCount = `select count(*) from (select 1 from search_items s
   where (($1::text = '' or s.project_key = $1::text)) is true
     and numnode(plainto_tsquery('english', $2::text)) > 0 and s.search @@ plainto_tsquery('english', $2::text)
   limit 1001) matched`

var productionSearchIndexes = []string{
	`CREATE INDEX search_items_kind_written_at ON public.search_items USING btree (kind, written_at DESC, id)`,
	`CREATE INDEX search_items_name_bm25_issue ON public.search_items USING bm25 (name) WITH (text_config=english) WHERE ((kind = 'issue'::text) AND (name <> ''::text))`,
	`CREATE INDEX search_items_name_bm25_document ON public.search_items USING bm25 (name) WITH (text_config=english) WHERE ((kind = 'document'::text) AND (name <> ''::text))`,
	`CREATE INDEX search_items_name_bm25 ON public.search_items USING bm25 (((name || ''::text))) WITH (text_config=english) WHERE (name <> ''::text)`,
	`CREATE INDEX search_items_bm25_ask ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'ask'::text)`,
	`CREATE INDEX search_items_bm25_message ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'message'::text)`,
	`CREATE INDEX search_items_bm25_issue ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'issue'::text)`,
	`CREATE INDEX search_items_bm25_comment ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'comment'::text)`,
	`CREATE INDEX search_items_bm25_document ON public.search_items USING bm25 (text) WITH (text_config=english) WHERE (kind = 'document'::text)`,
	earlierWordIndex,
	`CREATE INDEX search_items_bm25 ON public.search_items USING bm25 (((text || ''::text))) WITH (text_config=english)`,
}

func withTheEarlierWordIndex(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{`drop index ` + wordIndex, earlierWordIndex} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	writeWordIndexRows(t, store)
}

func withProductionSearchIndexes(t *testing.T, store *Store) {
	t.Helper()
	dropSearchIndexes(t, store)
	for _, statement := range slices.Concat(productionSearchIndexes, pgmigrate.Statements(manualCompactionFile(t, "up"))) {
		if _, err := store.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	writeWordIndexRows(t, store)
}

func writeWordIndexRows(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'comment', 'swap-' || i, case when i <= $1::int then $2::text else 'SWAPOTHER' end, now(), 'comment', 'swap-' || i,
			'a zymurgy ledger', to_tsvector('english', 'a zymurgy ledger')
		from generate_series(1, $1::int + $3::int) i`, wordIndexRows, wordIndexProject, wordIndexOtherRows); err != nil {
		t.Fatalf("write the rows of search_items the capped count counts: %v", err)
	}
}

type wordIndexReader struct {
	store *Store
	conn  *pgx.Conn
}

func readWordIndex(t *testing.T, store *Store) *wordIndexReader {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	reader := &wordIndexReader{store: store, conn: conn}
	if err := reader.read(ctx); err != nil {
		t.Fatalf("before the swap: %v", err)
	}
	return reader
}

func (r *wordIndexReader) read(ctx context.Context) error {
	missing, err := r.store.MissingSearchIndexes(ctx)
	if err != nil {
		return fmt.Errorf("read which search indexes are missing: %w", err)
	}
	if missing != 0 {
		return fmt.Errorf("MissingSearchIndexes answered %b; want none missing", missing)
	}
	var counted int
	if err := r.conn.QueryRow(ctx, wordIndexCappedCount, wordIndexProject, wordIndexWord).Scan(&counted); err != nil {
		return fmt.Errorf("the capped count failed: %w", err)
	}
	if counted != wordIndexRows {
		return fmt.Errorf("the capped count answered %d; want %d", counted, wordIndexRows)
	}
	return nil
}

func (r *wordIndexReader) pause(ctx context.Context, _ string) error {
	return r.read(ctx)
}

func requireWordIndexOutcome(t *testing.T, results []SearchIndexBuildResult, want SearchIndexBuildOutcome, when string) {
	t.Helper()
	if len(results) != 1 || results[0].Outcome != want {
		t.Fatalf("%s returned %+v; want one index with outcome %q", when, results, want)
	}
}

func requireWordIndexReady(t *testing.T, store *Store, reader *wordIndexReader, when string) {
	t.Helper()
	requireSearchIndexesReady(t, store, true, when)
	if err := reader.read(context.Background()); err != nil {
		t.Fatalf("%s: %v", when, err)
	}
}

func TestTheWordIndexTakesItsNewDefinitionUnderItsOwnName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	definition := searchIndexNamed(t, wordIndex).Definition
	build := searchIndexStatement(searchIndexNext(wordIndex), definition)

	t.Run("from gin (search)", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over gin (search): %v", err)
		}
		requireWordIndexReady(t, store, reader, "after the build over gin (search)")
		requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build over gin (search)")
	})

	t.Run("production's indexes, bm25 under text_config=english", func(t *testing.T) {
		store := openTestStore(t)
		withProductionSearchIndexes(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over production's indexes: %v", err)
		}
		requireWordIndexReady(t, store, reader, "after the build over production's indexes")
		want := []SearchIndexBuildResult{{Name: wordIndex, Outcome: SearchIndexBuilt}}
		for _, index := range searchFilteredPassIndexes {
			want = append(want, SearchIndexBuildResult{Name: index.Name, Outcome: SearchIndexBuilt})
		}
		if !slices.Equal(built, want) {
			t.Fatalf("the build over production's indexes returned %+v; want the word index built under its new definition, then the filtered pass's indexes, which production's indexes do not include: %+v", built, want)
		}
	})

	t.Run("a new index built and never swapped", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		errBeforeSwap := errors.New("the test ends the build before its swap")
		store.searchIndexHooks.afterStatement = func(ctx context.Context, statement string) error {
			if err := reader.read(ctx); err != nil {
				return err
			}
			if statement == build {
				return errBeforeSwap
			}
			return nil
		}
		if built, err := store.BuildSearchIndexes(ctx); !errors.Is(err, errBeforeSwap) || len(built) != 0 {
			t.Fatalf("the interrupted swap returned %+v, %v; want no completed index and the test's end", built, err)
		}
		requireSearchIndexesReady(t, store, false, "with the temporary index built and not swapped")
		store.searchIndexHooks.afterStatement = reader.pause
		swapped, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds the temporary index valid: %v", err)
		}
		requireWordIndexOutcome(t, swapped, SearchIndexSwapFinished, "the build that finds the temporary index valid")
		requireWordIndexReady(t, store, reader, "after finishing the interrupted swap")
	})

	t.Run("a new index left not valid", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		writer, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { writer.Close(context.Background()) })
		holding, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holding.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
			t.Fatalf("hold ROW EXCLUSIVE on search_items: %v", err)
		}
		store.locking.IndexBuildTimeout = 200 * time.Millisecond
		store.searchIndexHooks.afterStatement = reader.pause
		var timedOut *pgmigrate.LockTimeoutError
		if built, err := store.BuildSearchIndexes(ctx); !errors.As(err, &timedOut) || len(built) != 0 {
			t.Fatalf("the build beside the writer returned %+v, %v; want no completed index and a lock timeout", built, err)
		}
		requireSearchIndexesReady(t, store, false, "with the temporary index left not valid")
		if err := reader.read(ctx); err != nil {
			t.Fatalf("after the temporary build timed out: %v", err)
		}
		if err := holding.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		store.locking.IndexBuildTimeout = 0
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds the temporary index not valid: %v", err)
		}
		requireWordIndexOutcome(t, built, SearchIndexBuilt, "the build that finds the temporary index not valid")
		requireWordIndexReady(t, store, reader, "after rebuilding the invalid temporary index")
	})
}
