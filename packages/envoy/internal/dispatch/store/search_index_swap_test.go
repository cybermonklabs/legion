package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testcheckout"
)

// wordIndex is the index the tests below replace under its own name.
const wordIndex = "search_items_search"

// earlierWordIndex builds search_items_search as a build before this one builds it, gin (search),
// and earlierWordIndexDefinition is that index as pg_get_indexdef writes it.
const (
	earlierWordIndex           = `create index search_items_search on search_items using gin (search) with (fastupdate = off)`
	earlierWordIndexDefinition = `CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)`
)

// wordIndexDefinition is search_items_search as this build builds it, as pg_get_indexdef writes it,
// written out here rather than read from searchIndexes, so a list that no longer builds it fails.
const wordIndexDefinition = `CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)`

// The rows withTheEarlierWordIndex writes for the capped count: wordIndexRows of wordIndexProject
// and wordIndexOtherRows of another project, each holding wordIndexWord.
const (
	wordIndexProject   = "SWAP"
	wordIndexWord      = "zymurgy"
	wordIndexRows      = 30
	wordIndexOtherRows = 15
)

// wordIndexCappedCount is the capped count of a search of the present over one project, in the
// shape api's searchBM25CountSQL writes it with that project's label (searchBM25Label) and the
// query's words (searchBM25Matches), which this package cannot import: $1 the project, $2 the words.
const wordIndexCappedCount = `select count(*) from (select 1 from search_items s
   where (($1::text = '' or s.project_key = $1::text)) is true
     and numnode(plainto_tsquery('english', $2::text)) > 0 and s.search @@ plainto_tsquery('english', $2::text)
   limit 1001) matched`

// productionSearchIndexes are the search indexes of production's database before this build boots,
// as its pg_get_indexdef writes them: gin (search) under the word index's name, and the bm25 indexes
// with text_config=english, unqualified, where this build writes 'pg_catalog.english'.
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
	earlierWordIndexDefinition,
	`CREATE INDEX search_items_bm25 ON public.search_items USING bm25 (((text || ''::text))) WITH (text_config=english)`,
}

// withTheEarlierWordIndex makes store's database one an earlier build booted: search_items_search
// is gin (search) (earlierWordIndex) beside every other search index this build builds, which the
// head template holds, and search_items holds the rows the capped count counts.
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

// withProductionSearchIndexes makes store's database hold productionSearchIndexes, each built from
// its text as it stands, in place of the head template's search indexes, then runs the statements
// of migration 20261221071117 on them, as the boot's migrations do before its build, which set
// compaction = 'manual' on each bm25 index; and it writes the rows the capped count counts.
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

// writeWordIndexRows writes the rows of search_items the capped count counts, and requires
// search_items_search to be gin (search).
func writeWordIndexRows(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'comment', 'swap-' || i, case when i <= $1::int then $2::text else 'SWAPOTHER' end, now(), 'comment', 'swap-' || i,
			'a zymurgy ledger', to_tsvector('english', 'a zymurgy ledger')
		from generate_series(1, $1::int + $3::int) i`, wordIndexRows, wordIndexProject, wordIndexOtherRows); err != nil {
		t.Fatalf("write the rows of search_items the capped count counts: %v", err)
	}
	requireWordIndexWrittenAs(t, store, earlierWordIndexDefinition, "with the earlier build's word index")
}

// requireWordIndexWrittenAs fails t unless search_items_search is valid, ready and live and
// pg_get_indexdef writes it as want.
func requireWordIndexWrittenAs(t *testing.T, store *Store, want, when string) uint32 {
	t.Helper()
	var oid uint32
	var definition string
	var readable bool
	if err := store.Pool.QueryRow(context.Background(), `select i.indexrelid, pg_get_indexdef(i.indexrelid), `+searchIndexReadable+`
		from pg_index i where i.indexrelid = to_regclass($1::text)`, wordIndex).Scan(&oid, &definition, &readable); err != nil {
		t.Fatalf("%s, read %s: %v", when, wordIndex, err)
	}
	if definition != want || !readable {
		t.Fatalf("%s, %s is %q, valid, ready and live: %t; want %q, readable", when, wordIndex, definition, readable, want)
	}
	return oid
}

// requireTheWordIndexOfThisBuild fails t unless search_items_search is this build's
// (wordIndexDefinition), search_items holds no other GIN index over search, no index stands under a
// swap's other names, and SearchIndexesReady answers true. It answers search_items_search's oid.
func requireTheWordIndexOfThisBuild(t *testing.T, store *Store, when string) uint32 {
	t.Helper()
	ctx := context.Background()
	oid := requireWordIndexWrittenAs(t, store, wordIndexDefinition, when)
	var gins []string
	if err := store.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		where i.indrelid = 'search_items'::regclass and a.amname = 'gin'
		  and exists (select from pg_attribute t
		    where t.attrelid = i.indrelid and t.attname = 'search' and t.attnum = any(i.indkey::int2[]))`).Scan(&gins); err != nil {
		t.Fatalf("%s, read the GIN indexes over search: %v", when, err)
	}
	if !slices.Equal(gins, []string{wordIndex}) {
		t.Fatalf("%s, the GIN indexes of search_items over search are %q; want %s alone", when, gins, wordIndex)
	}
	for _, name := range []string{searchIndexNext(wordIndex), searchIndexOld(wordIndex)} {
		if _, _, found := indexValidity(t, store, name); found {
			t.Fatalf("%s, %s stands; want it dropped", when, name)
		}
	}
	requireSearchIndexesReady(t, store, true, when)
	return oid
}

// wordIndexReader is a connection of the test's own on a store's database, outside its pool, which
// reads search_items as a search of either build reads it, at each pause of a build: its pause is
// the build's searchIndexHooks.afterStatement.
type wordIndexReader struct {
	conn *pgx.Conn
	// paused is each statement the build paused after, in order.
	paused []string
}

// readWordIndex opens a wordIndexReader on store's database, with sequential scans off, so the
// count reads search_items through an index of it.
func readWordIndex(t *testing.T, store *Store) *wordIndexReader {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	return &wordIndexReader{conn: conn}
}

// pause records statement, then reads search_items_search by its name, as a search finds the
// index its count reads (api's searchBM25CountIndex), and runs the capped count
// (wordIndexCappedCount). It answers an error, which ends the build, where the name names no
// relation, the count fails, or the count is not the project's rows.
func (r *wordIndexReader) pause(ctx context.Context, statement string) error {
	r.paused = append(r.paused, statement)
	var oid *uint32
	if err := r.conn.QueryRow(ctx, `select to_regclass($1::text)::oid`, wordIndex).Scan(&oid); err != nil {
		return fmt.Errorf("after %q, read the relation %s names: %w", statement, wordIndex, err)
	}
	if oid == nil {
		return fmt.Errorf("after %q, to_regclass('%s') is null: a search of either build finds no word index", statement, wordIndex)
	}
	var counted int
	if err := r.conn.QueryRow(ctx, wordIndexCappedCount, wordIndexProject, wordIndexWord).Scan(&counted); err != nil {
		return fmt.Errorf("after %q, the capped count failed: %w", statement, err)
	}
	if counted != wordIndexRows {
		return fmt.Errorf("after %q, the capped count answered %d; want %d", statement, counted, wordIndexRows)
	}
	return nil
}

// requirePauses fails t unless reader paused after exactly want, in order.
func requirePauses(t *testing.T, reader *wordIndexReader, want []string, when string) {
	t.Helper()
	if !slices.Equal(reader.paused, want) {
		t.Fatalf("%s, the build paused after %q; want %q", when, reader.paused, want)
	}
}

// requireBuiltTheWordIndexAlone fails t unless a build built search_items_search alone.
func requireBuiltTheWordIndexAlone(t *testing.T, built []string, when string) {
	t.Helper()
	if !slices.Equal(built, []string{wordIndex}) {
		t.Fatalf("%s built %q; want %s alone", when, built, wordIndex)
	}
}

// The word index of a database an earlier build booted, gin (search) under search_items_search,
// becomes this build's, gin (project_key, kind, search), under the same name, with no moment at which
// a search of either build finds the name missing and reads around it (api's searchBM25CountIndex).
// Each build runs with a hook that pauses it after each statement it sends (searchIndexHooks), and at
// each pause a connection of the test's own reads to_regclass('search_items_search') and runs the
// capped count: the name names an index at every pause, and the count answers the project's rows.
// Each ends with search_items_search as this build writes it (pg_get_indexdef), no other GIN index
// over search, nothing under a swap's other names, and SearchIndexesReady true:
//   - from gin (search): the build makes the new index under search_items_search_next, moves the
//     old one off the name and the new one onto it in one transaction, and drops the old one;
//   - from production's search indexes as its pg_get_indexdef writes them, each built from that text
//     (productionSearchIndexes), its bm25 ones with text_config=english and then set on manual
//     compaction by migration 20261221071117 (withProductionSearchIndexes): the build swaps the word
//     index alone, pausing after no other build, and every other index keeps its oid;
//   - from a new index the build made under search_items_search_next and never swapped, the hook
//     having ended that build: one more build moves it onto the name, under its oid, building
//     nothing;
//   - from one left not valid there, its build cut short by a writer of search_items: one more build
//     drops it, builds it again and swaps it.
//
// A builder that drops the old index before it moves the name onto the new one fails at the pause
// after that drop, where the name names nothing; one that tells the index by its name alone builds
// nothing and leaves gin (search), which the definition fails.
func TestTheWordIndexTakesItsNewDefinitionUnderItsOwnName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	definition := searchIndexNamed(t, wordIndex).Definition
	next, old := searchIndexNext(wordIndex), searchIndexOld(wordIndex)
	build := searchIndexStatement(next, definition)
	swap := slices.Concat(searchIndexSwapStatements(wordIndex), []string{"commit", "drop index concurrently if exists " + old})

	t.Run("from gin (search)", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over gin (search): %v", err)
		}
		requireTheWordIndexOfThisBuild(t, store, "after the build over gin (search)")
		requireBuiltTheWordIndexAlone(t, built, "the build over gin (search)")
		requirePauses(t, reader, slices.Concat([]string{build}, swap), "over gin (search)")
	})

	t.Run("production's indexes, bm25 under text_config=english", func(t *testing.T) {
		store := openTestStore(t)
		withProductionSearchIndexes(t, store)
		before := searchItemsIndexes(t, store)
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build over production's indexes: %v", err)
		}
		requireTheWordIndexOfThisBuild(t, store, "after the build over production's indexes")
		requireBuiltTheWordIndexAlone(t, built, "the build over production's indexes")
		requirePauses(t, reader, slices.Concat([]string{build}, swap), "over production's indexes")
		after := searchItemsIndexes(t, store)
		delete(before, wordIndex)
		delete(after, wordIndex)
		if !maps.Equal(after, before) {
			t.Fatalf("the build over production's indexes changed an index other than %s:\nbefore %v\nafter  %v", wordIndex, before, after)
		}
	})

	t.Run("a new index built and never swapped", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
		errBeforeSwap := errors.New("the test ends the build before its swap")
		store.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
			if statement == build {
				return errBeforeSwap
			}
			return nil
		}
		if _, err := store.BuildSearchIndexes(ctx); !errors.Is(err, errBeforeSwap) {
			t.Fatalf("the build the test ends after its build of %s answered %v; want the test's end", next, err)
		}
		requireWordIndexWrittenAs(t, store, earlierWordIndexDefinition, "once the build ended before its swap")
		nextOID, valid, found := indexValidity(t, store, next)
		if !found || !valid {
			t.Fatalf("once the build ended before its swap, %s stands: %t, valid: %t; want it valid", next, found, valid)
		}
		requireSearchIndexesReady(t, store, false, "with "+next+" built and not swapped")
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		swapped, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds %s valid: %v", next, err)
		}
		if oid := requireTheWordIndexOfThisBuild(t, store, "after the build that finds "+next+" valid"); oid != nextOID {
			t.Fatalf("%s is the index of oid %d; want %d, the one built under %s, moved onto the name", wordIndex, oid, nextOID, next)
		}
		requireBuiltTheWordIndexAlone(t, swapped, "the build that finds "+next+" valid")
		requirePauses(t, reader, swap, "from "+next+" valid")
	})

	t.Run("a new index left not valid", func(t *testing.T) {
		store := openTestStore(t)
		withTheEarlierWordIndex(t, store)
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
		var timedOut *pgmigrate.LockTimeoutError
		if _, err := store.BuildSearchIndexes(ctx); !errors.As(err, &timedOut) {
			t.Fatalf("the build while a writer holds search_items answered %v; want a lock timeout", err)
		}
		requireWordIndexWrittenAs(t, store, earlierWordIndexDefinition, "once the build of "+next+" timed out")
		leftover, valid, found := indexValidity(t, store, next)
		if !found || valid {
			t.Fatalf("once the build of %s timed out, it stands: %t, valid: %t; want it there and not valid", next, found, valid)
		}
		if err := holding.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		store.locking.IndexBuildTimeout = 0
		reader := readWordIndex(t, store)
		store.searchIndexHooks.afterStatement = reader.pause
		built, err := store.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("the build that finds %s not valid: %v", next, err)
		}
		if oid := requireTheWordIndexOfThisBuild(t, store, "after the build that finds "+next+" not valid"); oid == leftover {
			t.Fatalf("%s is the index of oid %d, the one left not valid; want it built again", wordIndex, oid)
		}
		requireBuiltTheWordIndexAlone(t, built, "the build that finds "+next+" not valid")
		requirePauses(t, reader, slices.Concat([]string{"drop index concurrently if exists " + next, build}, swap), "from "+next+" not valid")
	})
}

// baseBuildDatabaseURL names the variable that carries the test's database URL to the program
// runBaseBuilder runs.
const baseBuildDatabaseURL = "DISPATCH_SEARCH_INDEX_BASE_BUILD_URL"

// baseBuilderProgram is the program runBaseBuilder writes into the base's Envoy module and runs: it
// opens the database baseBuildDatabaseURL names with that module's store, calls its
// BuildSearchIndexes, and prints the names it built as a JSON array.
const baseBuilderProgram = `package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	database, err := store.Open(ctx, os.Getenv("` + baseBuildDatabaseURL + `"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	built, err := database.BuildSearchIndexes(ctx)
	database.Pool.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(built); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

// gitIn runs git with args in dir and answers its output, trimmed.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var stderr strings.Builder
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out))
}

// baseEnvoyModule reads revision's Envoy module with git from this checkout (git archive), as
// TestTheAddedAndMergedMigrationsAgreeInBothOrders reads DISPATCH_MIGRATION_BASE's migrations, into a
// directory of the test's own, and answers the commit and the module's directory there.
func baseEnvoyModule(t *testing.T, revision string) (commit, module string) {
	t.Helper()
	root := gitIn(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
	commit = gitIn(t, root, "rev-parse", "--verify", revision+"^{commit}")
	dir := t.TempDir()
	archive := filepath.Join(dir, "base.tar")
	gitIn(t, root, "archive", "--format=tar", "--output="+archive, commit, "packages/envoy")
	untar := exec.Command("tar", "-xf", archive, "-C", dir)
	untar.Dir = dir
	if out, err := untar.CombinedOutput(); err != nil {
		t.Fatalf("unpack %s's Envoy module: %v: %s", commit, err, out)
	}
	return commit, filepath.Join(dir, "packages", "envoy")
}

// runBaseBuilder writes baseBuilderProgram into module, an Envoy module of another commit, and runs
// it there with go run on databaseURL's database, and answers the names its BuildSearchIndexes
// built. The module stands alone, with no go.work beside it, so go builds it as its own go.mod says
// (GOWORK=off).
func runBaseBuilder(t *testing.T, module, databaseURL string) []string {
	t.Helper()
	dir := filepath.Join(module, "cmd", "search-index-base-build")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(baseBuilderProgram), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-30*time.Second))
		defer cancel()
	}
	run := exec.CommandContext(ctx, "go", "run", "-buildvcs=false", "./cmd/search-index-base-build")
	run.Dir = module
	run.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", baseBuildDatabaseURL+"="+databaseURL)
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		t.Fatalf("go run the base's builder in %s: %v\n%s", module, err, stderr.String())
	}
	var built []string
	if err := json.Unmarshal(stdout.Bytes(), &built); err != nil {
		t.Fatalf("read what the base's builder built from %q: %v", stdout.String(), err)
	}
	return built
}

// searchItemsIndexes is each index on search_items by its name: its oid, whether it is valid, ready
// and live, and its definition (pg_get_indexdef).
func searchItemsIndexes(t *testing.T, store *Store) map[string]string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select c.relname::text,
			format('oid %s, readable %s, %s', i.indexrelid, `+searchIndexReadable+`, pg_get_indexdef(i.indexrelid))
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass`)
	if err != nil {
		t.Fatalf("read the indexes on search_items: %v", err)
	}
	indexes := map[string]string{}
	var name, index string
	if _, err := pgx.ForEachRow(rows, []any{&name, &index}, func() error {
		indexes[name] = index
		return nil
	}); err != nil {
		t.Fatalf("read the indexes on search_items: %v", err)
	}
	return indexes
}

// The builder of the base, the commit DISPATCH_MIGRATION_BASE names, run on a database whose word
// index this build replaced (TestTheWordIndexTakesItsNewDefinitionUnderItsOwnName's first case),
// builds nothing and leaves the indexes on search_items as they were: it tells an index by its name
// alone, and finds search_items_search valid. The test reads the base's Envoy module with git, as
// TestTheAddedAndMergedMigrationsAgreeInBothOrders reads its migrations at that variable, and runs a
// program in that module that calls the base's Store.BuildSearchIndexes (runBaseBuilder). Bazel's
// run reads no checkout's history and sets no such variable, so there the test skips.
func TestTheBaseBuilderBuildsNothingOnceTheWordIndexIsReplaced(t *testing.T) {
	t.Parallel()
	revision := os.Getenv("DISPATCH_MIGRATION_BASE")
	if revision == "" {
		t.Skip("DISPATCH_MIGRATION_BASE is unset, so the run has no checkout of the base whose builder this test runs: run go test with DISPATCH_MIGRATION_BASE=<the base's commit> in a checkout that holds it")
	}
	ctx := context.Background()
	store := openTestStore(t)
	withTheEarlierWordIndex(t, store)
	built, err := store.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("this build over gin (search): %v", err)
	}
	requireTheWordIndexOfThisBuild(t, store, "after this build over gin (search)")
	requireBuiltTheWordIndexAlone(t, built, "this build over gin (search)")
	before := searchItemsIndexes(t, store)
	commit, module := baseEnvoyModule(t, revision)
	if built := runBaseBuilder(t, module, store.Pool.Config().ConnString()); len(built) != 0 {
		t.Fatalf("the builder of the base %s built %q; want nothing", commit, built)
	}
	if after := searchItemsIndexes(t, store); !maps.Equal(after, before) {
		t.Fatalf("the builder of the base %s changed the indexes on search_items:\nbefore %v\nafter  %v", commit, before, after)
	}
	t.Logf("the builder of the base %s built nothing, and search_items holds the same %d indexes", commit, len(before))
}
