package vectorsets

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.Main.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// key is a configured embedder's key.
func key(identity string, version itemblocks.TextVersion, dimension int) *Key {
	return &Key{Identity: identity, TextVersion: version, Dimension: dimension}
}

// register registers setup on database, failing the test on an error.
func register(t *testing.T, database *store.Store, setup Setup) *Sets {
	t.Helper()
	sets, err := Register(context.Background(), database, setup)
	if err != nil {
		t.Fatalf("register %+v: %v", setup, err)
	}
	return sets
}

// current registers key as a process's current embedder, and answers its set.
func current(t *testing.T, database *store.Store, current *Key) Set {
	t.Helper()
	return *register(t, database, Setup{Current: current}).State().Current
}

// catalog is every row of embedding_sets, as Set reads it, in the order of their ids.
func catalog(t *testing.T, database *store.Store) []Set {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), selectSets+` order by id`)
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	return sets
}

// mustExec runs statement on database, failing the test on an error.
func mustExec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// buildIndexes runs the index builder on database, failing the test on an error.
func buildIndexes(t *testing.T, database *store.Store) {
	t.Helper()
	if err := BuildIndexes(context.Background(), database); err != nil {
		t.Fatalf("build the vector sets' indexes: %v", err)
	}
}

// isIndexed is Indexed, failing the test on an error.
func isIndexed(t *testing.T, database *store.Store, set Set) bool {
	t.Helper()
	indexed, err := Indexed(context.Background(), database, set)
	if err != nil {
		t.Fatal(err)
	}
	return indexed
}

// indexNamed is the one index of IndexStatements(set) whose name ends in suffix.
func indexNamed(t *testing.T, set Set, suffix string) Index {
	t.Helper()
	for _, index := range IndexStatements(set) {
		if strings.HasSuffix(index.Name, suffix) {
			return index
		}
	}
	t.Fatalf("%s has no index ending in %s: %+v", set, suffix, IndexStatements(set))
	return Index{}
}

// leaveInvalidKindProject leaves the B-tree on kind and project of set INVALID, as a build that
// failed leaves it: two rows of one kind and one project under the set, and a UNIQUE concurrent
// build of the index's own name over them, which fails on them after it has committed its catalog
// rows. It answers the leftover's oid.
func leaveInvalidKindProject(t *testing.T, database *store.Store, set Set) uint32 {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{"DUP-1", "DUP-2"} {
		mustExec(t, database, `select public.embedding_set_enqueue($1, 'issue', $2, 'an issue', null, 'DUP')`, set.ID, id)
	}
	index := indexNamed(t, set, "_kind_project")
	unique := strings.Replace(index.Statement, "create index concurrently if not exists", "create unique index concurrently", 1)
	if _, err := database.Pool.Exec(ctx, unique); err == nil {
		t.Fatalf("the unique build of %s over two rows of one kind and project succeeded; it must fail and leave an INVALID index", index.Name)
	}
	var oid uint32
	var valid bool
	if err := database.Pool.QueryRow(ctx, `select indexrelid, indisvalid from pg_index where indexrelid = to_regclass($1)`, index.Name).
		Scan(&oid, &valid); err != nil {
		t.Fatalf("read the leftover %s from pg_index: %v", index.Name, err)
	}
	if valid {
		t.Fatalf("the failed build left %s valid, want INVALID", index.Name)
	}
	return oid
}

// indexDefinition is what the catalog holds of an index: its access method, the operator class
// and the definition of each key column, its predicate and its storage options.
type indexDefinition struct {
	method, predicate, options string
	keys, classes              []string
}

// definitionOf reads index's definition from the catalog.
func definitionOf(t *testing.T, database *store.Store, index string) indexDefinition {
	t.Helper()
	var definition indexDefinition
	if err := database.Pool.QueryRow(context.Background(), `
		select a.amname::text, coalesce(pg_get_expr(i.indpred, i.indrelid), ''), coalesce(array_to_string(c.reloptions, ','), ''),
		       array(select pg_get_indexdef(i.indexrelid, k, true) from generate_series(1, i.indnkeyatts) k order by k),
		       array(select o.opcname::text from unnest(i.indclass::oid[]) with ordinality u (oid, k) join pg_opclass o on o.oid = u.oid order by u.k)
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		where i.indexrelid = to_regclass($1)`, index).
		Scan(&definition.method, &definition.predicate, &definition.options, &definition.keys, &definition.classes); err != nil {
		t.Fatalf("read the definition of %s: %v", index, err)
	}
	return definition
}

// Each set of the new store, at 1,024 and at 1,536 dimensions, takes from the builder the base
// indexes main builds for the set embeddings holds, at its own size: the B-tree on kind and project
// of main's embeddings_kind_project, with that index's key and its kinds; the HNSW index of main's
// embeddings_cosine, with its access method, its operator class and its options, over the set's
// vectors cast to its size; and the HNSW index of each of main's embeddings_cosine_issue,
// embeddings_cosine_ask_part and embeddings_cosine_message_block (migrations 20261206023335 to
// 20261206023337), with the same three and its kind's predicate, over the same cast. Each is
// partial on the set's id, and the set is indexed once all five stand. The set embeddings holds has
// no index of the function's: its indexes are its migrations'.
func TestTheIndexFunctionMakesTheBaseIndexesOfTheSetsShape(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sets := []Set{
		current(t, database, key("azure:example.services.ai.azure.com/embed-1024", itemblocks.TextTwo, 1024)),
		current(t, database, key("azure:example.services.ai.azure.com/embed-1536", itemblocks.TextTwo, 1536)),
	}
	embeddings := current(t, database, key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536))
	if indexes := IndexStatements(embeddings); len(indexes) != 0 {
		t.Errorf("the embeddings store's set has the indexes %+v, want none: its migrations build its indexes", indexes)
	}
	buildIndexes(t, database)

	mainKindProject := definitionOf(t, database, "embeddings_kind_project")
	mainCosine := definitionOf(t, database, "embeddings_cosine")
	// The kinds of main's indexes of one kind's vectors, in their migrations' order.
	ownKinds := []string{"issue", "ask_part", "message_block"}
	for _, set := range sets {
		id := strconv.FormatInt(set.ID, 10)
		var names []string
		for _, index := range IndexStatements(set) {
			names = append(names, index.Name)
		}
		want := []string{"embedding_set_rows_" + id + "_kind_project", "embedding_set_rows_" + id + "_cosine"}
		for _, kind := range ownKinds {
			want = append(want, "embedding_set_rows_"+id+"_cosine_"+kind)
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: the index function makes %v, want %v", set, names, want)
		}

		kindProject := definitionOf(t, database, want[0])
		if kindProject.method != mainKindProject.method || !slices.Equal(kindProject.keys, mainKindProject.keys) ||
			!slices.Equal(kindProject.classes, mainKindProject.classes) || kindProject.options != mainKindProject.options ||
			kindProject.predicate != "((set_id = "+id+") AND "+mainKindProject.predicate+")" {
			t.Errorf("%s: %s is %+v, want embeddings_kind_project's shape %+v under set_id = %s", set, want[0], kindProject, mainKindProject, id)
		}

		cosine := definitionOf(t, database, want[1])
		wantKey := "(embedding::vector(" + strconv.Itoa(set.Dimension) + "))"
		if cosine.method != mainCosine.method || !slices.Equal(cosine.classes, mainCosine.classes) || cosine.options != mainCosine.options ||
			!slices.Equal(cosine.keys, []string{wantKey}) || cosine.predicate != "((set_id = "+id+") AND "+mainCosine.predicate+")" {
			t.Errorf("%s: %s is %+v, want embeddings_cosine's shape %+v over %s under set_id = %s", set, want[1], cosine, mainCosine, wantKey, id)
		}
		for i, kind := range ownKinds {
			mainKind := definitionOf(t, database, "embeddings_cosine_"+kind)
			// The set's predicate is main's conditions after the set's own, in one AND list, as
			// Postgres prints `set_id = <id> and kind = '<kind>' and embedding is not null`.
			conditions := strings.TrimSuffix(strings.TrimPrefix(mainKind.predicate, "("), ")")
			own := definitionOf(t, database, want[2+i])
			if own.method != mainKind.method || !slices.Equal(own.classes, mainKind.classes) || own.options != mainKind.options ||
				!slices.Equal(own.keys, []string{wantKey}) || own.predicate != "((set_id = "+id+") AND "+conditions+")" {
				t.Errorf("%s: %s is %+v, want embeddings_cosine_%s's shape %+v over %s under set_id = %s", set, want[2+i], own, kind, mainKind, wantKey, id)
			}
		}
		if !isIndexed(t, database, set) {
			t.Errorf("%s is not indexed once the builder built its indexes", set)
		}
	}
}

// Two processes that register one key at once make one row: the registration lock orders them, so
// the second reads the first's row and takes it, for a set of the new store and for the embeddings
// store's set alike.
func TestTwoProcessesRegisteringOneSetMakeOneRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, setup := range []Setup{
		{Current: key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024)},
		{Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536)},
	} {
		const processes = 4
		ids := make([]int64, processes)
		errs := make([]error, processes)
		var started, done sync.WaitGroup
		started.Add(1)
		for i := range processes {
			done.Add(1)
			go func() {
				defer done.Done()
				started.Wait()
				sets, err := Register(context.Background(), database, setup)
				if err != nil {
					errs[i] = err
					return
				}
				ids[i] = sets.State().Current.ID
			}()
		}
		started.Done()
		done.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("%+v: process %d: %v", *setup.Current, i, err)
			}
		}
		if distinct := slices.Compact(slices.Sorted(slices.Values(ids))); len(distinct) != 1 {
			t.Errorf("%+v: the processes registered the sets %v, want one", *setup.Current, ids)
		}
	}
	if rows := catalog(t, database); len(rows) != 2 {
		t.Errorf("the catalog holds %+v, want one row for each key", rows)
	}
}

// A key whose identity and text version a live set of the catalog holds at another size is refused
// at boot, naming both sizes and the set, for a current and for a next embedder, and registers
// nothing. Another text version of the same identity is another set, at a size of its own.
func TestASizeOtherThanTheCatalogsIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const identity = "azure:example.services.ai.azure.com/embed-v-5-0"
	held := current(t, database, key(identity, itemblocks.TextTwo, 1024))
	for _, setup := range []Setup{
		{Current: key(identity, itemblocks.TextTwo, 1536)},
		{Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536), Next: key(identity, itemblocks.TextTwo, 1536)},
	} {
		_, err := Register(context.Background(), database, setup)
		if err == nil {
			t.Fatalf("%+v registered beside %s, want a refusal", setup, held)
		}
		for _, want := range []string{"1536 dimensions", "1024 dimensions", "vector set " + strconv.FormatInt(held.ID, 10)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not name %q", err, want)
			}
		}
	}
	if rows := catalog(t, database); len(rows) != 1 || rows[0] != held {
		t.Errorf("the refused registrations left the catalog %+v, want %s alone", rows, held)
	}
	other := current(t, database, key(identity, itemblocks.TextOne, 768))
	if other.ID == held.ID || other.Store != SetRowsStore || other.Dimension != 768 {
		t.Errorf("%s's text version 1 registered %s, want a set of the new store of its own at 768 dimensions", identity, other)
	}
}

// The current embedder at text version 1 and 1,536 dimensions lives in the embeddings store, as on
// main, whatever its identity: the one row of that store, with no identity of its own, since the
// identity of its vectors is embedder_active's. The process names it, and it needs no index of the
// function's.
func TestTheCurrentEmbedderAtTextOneAndFullSizeLivesInEmbeddings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sets := register(t, database, Setup{Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536)})
	set := *sets.State().Current
	if set.Store != EmbeddingsStore || set.Identity != "" || set.TextVersion != itemblocks.TextOne || set.Dimension != 1536 {
		t.Errorf("the current embedder at text version 1 and 1,536 dimensions registered %s, want the embeddings store's set", set)
	}
	var store string
	var identity *string
	if err := database.Pool.QueryRow(context.Background(), `select store, identity from embedding_sets where id = $1`, set.ID).Scan(&store, &identity); err != nil {
		t.Fatal(err)
	}
	if store != "embeddings" || identity != nil {
		t.Errorf("the catalog records store %q and identity %v, want embeddings and null", store, identity)
	}
	if ids := sets.IDs(); !slices.Equal(ids, []int64{set.ID}) {
		t.Errorf("the process names the sets %v, want [%d]", ids, set.ID)
	}
	if !isIndexed(t, database, set) {
		t.Errorf("%s is not indexed, though its migrations build its indexes", set)
	}
	bedrock := current(t, database, key("us.cohere.embed-v4:0", itemblocks.TextOne, 1536))
	if bedrock != set {
		t.Errorf("another identity at text version 1 and 1,536 dimensions registered %s, want the one embeddings store's set %s", bedrock, set)
	}
	if rows := catalog(t, database); len(rows) != 1 {
		t.Errorf("the catalog holds %+v, want the embeddings store's row alone", rows)
	}
}

// Every set but the current embedder's at text version 1 and 1,536 dimensions lives in the new
// store, each its own row under its identity and text version: a current embedder at text version
// 2, or at another size; a next embedder, whatever its text version and size, and so one at main's
// own; and, once the embeddings store's set is dropped, a current embedder at main's text and
// size too, which takes that one row of the new store again at its next registration.
func TestEveryOtherSetLivesInTheNewStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const v5 = "azure:example.services.ai.azure.com/embed-v-5-0"
	const v4 = "azure:example.services.ai.azure.com/embed-v-4-0"
	inNewStore := func(what string, set *Set, want Key) {
		t.Helper()
		if set == nil || set.Store != SetRowsStore || set.Identity != want.Identity || set.TextVersion != want.TextVersion || set.Dimension != want.Dimension {
			t.Errorf("%s registered %v, want a set of the new store at %+v", what, set, want)
		}
	}
	textTwo := key(v5, itemblocks.TextTwo, 1536)
	inNewStore("a current embedder at text version 2", register(t, database, Setup{Current: textTwo}).State().Current, *textTwo)
	smaller := key(v5, itemblocks.TextOne, 1024)
	inNewStore("a current embedder at 1,024 dimensions", register(t, database, Setup{Current: smaller}).State().Current, *smaller)

	next := key(v4, itemblocks.TextOne, 1536)
	beside := register(t, database, Setup{Current: key("us.cohere.embed-v4:0", itemblocks.TextOne, 1536), Next: next}).State()
	if beside.Current.Store != EmbeddingsStore {
		t.Errorf("the current embedder beside a next one registered %s, want the embeddings store's set", beside.Current)
	}
	inNewStore("a next embedder at main's text and size", beside.Next, *next)

	mustExec(t, database, `update embedding_sets set dropped_at = now() where store = 'embeddings'`)
	retired := key("us.cohere.embed-v4:0", itemblocks.TextOne, 1536)
	first := register(t, database, Setup{Current: retired}).State().Current
	inNewStore("a current embedder at main's text and size once the embeddings store's set is dropped", first, *retired)
	if again := register(t, database, Setup{Current: retired}).State().Current; first == nil || again.ID != first.ID {
		t.Errorf("a second registration of %+v took %s, want %v", *retired, again, first)
	}
	var embeddingsRows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from embedding_sets where store = 'embeddings'`).Scan(&embeddingsRows); err != nil {
		t.Fatal(err)
	}
	if embeddingsRows != 1 {
		t.Errorf("the catalog holds %d rows of the embeddings store, want the one dropped row", embeddingsRows)
	}
}

// An INVALID index of a set's own name, which a build that failed or was killed leaves, is dropped
// and built again by the next run of the builder, rather than skipped by IF NOT EXISTS: a new index
// of that name, valid, of the function's own definition.
func TestAnInvalidIndexOfTheSetIsBuiltAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	set := current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024))
	leftover := leaveInvalidKindProject(t, database, set)
	if isIndexed(t, database, set) {
		t.Fatalf("%s is indexed beside an INVALID index of its own", set)
	}
	buildIndexes(t, database)
	index := indexNamed(t, set, "_kind_project")
	var oid uint32
	var valid, unique bool
	if err := database.Pool.QueryRow(context.Background(), `select indexrelid, indisvalid, indisunique from pg_index where indexrelid = to_regclass($1)`, index.Name).
		Scan(&oid, &valid, &unique); err != nil {
		t.Fatalf("read %s from pg_index: %v", index.Name, err)
	}
	if oid == leftover || !valid || unique {
		t.Errorf("%s after the builder: oid %d (the leftover's %d), valid %v, unique %v; want the leftover dropped and the function's index built again, valid and not unique",
			index.Name, oid, leftover, valid, unique)
	}
	if !isIndexed(t, database, set) {
		t.Errorf("%s is not indexed once its INVALID index was built again", set)
	}
}

// The builder builds each index of a set under a marked migration's build settings
// (pgmigrate.SetIndexBuildSettings): pgmigrate.IndexBuildMaintenanceWorkMem, or more where the
// session's own maintenance_work_mem is larger, no parallel maintenance worker, statement_timeout
// and transaction_timeout 0 (a role's or a database's bound would end a long build before it
// commits, leaving the index INVALID) and client_min_messages error. An event trigger on each
// CREATE INDEX refuses a build under any other value of those five, so the builder fails unless
// every build of the set's five indexes ran under all of them. The builder's connection is its own
// and is closed after the builds, so no other session can read its settings; the build's own
// backend reads them in the trigger. Postgres lets only a superuser create an event trigger, so
// this test needs the test database's login to be one, as CI's is (as pgmigrate's
// TestALockingPinsItsTimeoutOnTheMigration does).
func TestTheBuilderBuildsWithTheMigrationsBuildSettings(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	set := current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024))
	mustExec(t, database, `create function test_check_build_memory() returns event_trigger language plpgsql as $fn$
		begin
			if pg_size_bytes(current_setting('maintenance_work_mem')) < pg_size_bytes('`+pgmigrate.IndexBuildMaintenanceWorkMem+`') then
				raise exception 'build ran under maintenance_work_mem %', current_setting('maintenance_work_mem');
			end if;
			if current_setting('max_parallel_maintenance_workers') <> '0' then
				raise exception 'build ran with % parallel maintenance workers', current_setting('max_parallel_maintenance_workers');
			end if;
			if current_setting('statement_timeout') <> '0' or current_setting('transaction_timeout') <> '0' then
				raise exception 'build ran under statement_timeout % and transaction_timeout %',
					current_setting('statement_timeout'), current_setting('transaction_timeout');
			end if;
			if current_setting('client_min_messages') <> 'error' then
				raise exception 'build ran with client_min_messages %', current_setting('client_min_messages');
			end if;
		end $fn$`)
	mustExec(t, database, `create event trigger test_check_build_memory on ddl_command_start when tag in ('CREATE INDEX')
		execute function test_check_build_memory()`)
	buildIndexes(t, database)
	if !isIndexed(t, database, set) {
		t.Errorf("%s is not indexed once the builder built its indexes under the event trigger", set)
	}
}

// A set is indexed only when pg_index holds every index of the function valid and ready: not with
// none, not with its HNSW index alone, not with its B-tree INVALID, and not with another set's
// indexes; once the builder has built them all it is, and it is not again while one of them is
// gone: the HNSW index of one kind's vectors, of each of the three kinds, or that of every kind's.
func TestASetIsIndexedOnlyWhenEveryIndexIsValid(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	set := current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024))
	other := current(t, database, key("vertex:us-west1/gemini-embedding-001", itemblocks.TextTwo, 1536))
	indexed := func(what string, want bool) {
		t.Helper()
		if got := isIndexed(t, database, set); got != want {
			t.Errorf("%s: %s indexed = %v, want %v", what, set, got, want)
		}
	}
	indexed("with no index", false)
	mustExec(t, database, indexNamed(t, set, "_cosine").Statement)
	indexed("with its HNSW index alone", false)
	leaveInvalidKindProject(t, database, set)
	indexed("with its B-tree INVALID", false)
	for _, index := range IndexStatements(other) {
		mustExec(t, database, index.Statement)
	}
	indexed("beside another set's valid indexes", false)
	buildIndexes(t, database)
	indexed("once the builder built every index", true)
	for _, kind := range []string{"issue", "ask_part", "message_block"} {
		own := indexNamed(t, set, "_cosine_"+kind)
		mustExec(t, database, `drop index `+own.Name)
		indexed("once its HNSW index of the "+kind+" vectors is gone", false)
		buildIndexes(t, database)
		indexed("once the builder built "+own.Name+" again", true)
	}
	mustExec(t, database, `drop index `+indexNamed(t, set, "_cosine").Name)
	indexed("once its HNSW index of every kind's vectors is gone", false)
	if !isIndexed(t, database, other) {
		t.Errorf("%s is not indexed, though its indexes stand", other)
	}
}

// A set restored from a night, its catalog row and its rows loaded with the table's triggers off as
// a restore loads them (pg_restore --disable-triggers), holds no counts and no index of its own.
// The boot (cmd/dispatch: RecountUncounted before the process serves, then BuildIndexes) counts it
// from its rows, class by class, and builds its indexes.
func TestARestoredSetGetsItsIndexesAndItsCountsAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const restored = 900
	vector := `(select array_fill(0.25::real, array[1024])::vector(1024))`
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table embedding_set_rows disable trigger user`,
			`insert into embedding_sets (id, store, identity, text_version, dimension, marked_at)
				values (900, 'embedding_set_rows', 'azure:example.services.ai.azure.com/embed-v-5-0', 2, 1024, now())`,
			`insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, embedding, dead) values
				(900, 'issue', 'RST-1', 'one', 'h1', 'h1', ` + vector + `, false),
				(900, 'issue', 'RST-2', 'two', 'h2', 'h2', ` + vector + `, false),
				(900, 'document_block', 'doc#b1', 'three', 'h3', 'h3', ` + vector + `, false),
				(900, 'document_block', 'doc#b2', 'four', 'h4', 'old', ` + vector + `, false),
				(900, 'document_block', 'doc#b3', 'five', 'h5', null, null, false),
				(900, 'comment_block', 'comment/x#b1', 'six', 'h6', null, null, true),
				(900, 'comment_block', 'comment/x#b2', '  ', 'h7', null, null, false)`,
			`alter table embedding_set_rows enable trigger user`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("restore a set with the triggers off: %v", err)
	}
	set := Set{ID: restored, Store: SetRowsStore, Identity: "azure:example.services.ai.azure.com/embed-v-5-0", TextVersion: itemblocks.TextTwo, Dimension: 1024}
	counts := func() map[string]int64 {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select kind || ' matched=' || matched || ' dead=' || dead, sum(items)::bigint
			from (select kind, matched, dead, items from embedding_set_counts where set_id = $1
			      union all select kind, matched, dead, items from embedding_set_count_deltas where set_id = $1) c
			group by 1 having sum(items) <> 0`, restored)
		if err != nil {
			t.Fatalf("read the restored set's counts: %v", err)
		}
		classes := map[string]int64{}
		var class string
		var items int64
		if _, err := pgx.ForEachRow(rows, []any{&class, &items}, func() error { classes[class] = items; return nil }); err != nil {
			t.Fatalf("read the restored set's counts: %v", err)
		}
		return classes
	}
	if got := counts(); len(got) != 0 {
		t.Fatalf("the restore left the counts %v, want none: the load fired no count trigger", got)
	}
	if isIndexed(t, database, set) {
		t.Fatalf("the restored %s is indexed before the boot", set)
	}

	if err := RecountUncounted(ctx, database); err != nil {
		t.Fatalf("recount the sets that hold no counts: %v", err)
	}
	buildIndexes(t, database)

	want := map[string]int64{
		"issue matched=true dead=false":           2,
		"document_block matched=true dead=false":  1,
		"document_block matched=false dead=false": 2,
		"comment_block matched=false dead=true":   1,
	}
	if got := counts(); !maps.Equal(got, want) {
		t.Errorf("the boot counted the restored set as %v, want %v", got, want)
	}
	if !isIndexed(t, database, set) {
		t.Errorf("the restored %s is not indexed after the boot", set)
	}
}

// A meaning read of one set, ordered by the set's order expression, reads that set's own HNSW index,
// at 1,024 and at 1,536 dimensions: never the other set's, and never embedding_set_rows by a
// sequential scan. Each set holds 2,000 windows, enough that the planner takes the index of its own
// costs, with no setting changed. The control is the same read ordered by the stored vector as it
// stands, uncast, which matches no index of the set, and the planner reads it without one.
func TestTheReadersOrderExpressionMatchesTheIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	sets := []Set{
		current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024)),
		current(t, database, key("vertex:us-west1/gemini-embedding-001", itemblocks.TextTwo, 1536)),
	}
	for _, set := range sets {
		mustExec(t, database, `
			insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedded_hash, embedding)
			select $1, 'document_block', 'doc' || i || '#b1', 'window ' || i, 'h' || i, 'h' || i,
			       (select array_agg(random())::real[] from generate_series(1, $2) g where g > i * 0)::vector
			from generate_series(1, 2000) i`, set.ID, set.Dimension)
	}
	buildIndexes(t, database)
	mustExec(t, database, `analyze embedding_set_rows`)

	plan := func(set Set, order string) []byte {
		t.Helper()
		query := "[" + strings.TrimSuffix(strings.Repeat("0.5,", set.Dimension), ",") + "]"
		statement := `select e.id, ` + order + ` as distance
			from embedding_set_rows e
			where e.kind = 'document_block' and e.set_id = ` + strconv.FormatInt(set.ID, 10) + ` and e.embedding is not null
			order by distance
			limit 10`
		var raw []byte
		if err := database.Pool.QueryRow(ctx, `explain (format json) `+statement, query).Scan(&raw); err != nil {
			t.Fatalf("explain the meaning read of %s: %v", set, err)
		}
		return raw
	}
	for i, set := range sets {
		other := sets[1-i]
		own := indexNamed(t, set, "_cosine").Name
		tree := explaintest.OnePlan(t, plan(set, OrderExpression(set, "e.embedding", "$1::vector")))
		var read []string
		for _, scan := range explaintest.IndexScans(t, tree) {
			read = append(read, scan.Index)
		}
		if !slices.Contains(read, own) {
			t.Errorf("the meaning read of %s reads the indexes %v, not its own %s:\n%s", set, read, own, tree)
		}
		for _, index := range IndexStatements(other) {
			if slices.Contains(read, index.Name) {
				t.Errorf("the meaning read of %s reads %s, the index of %s:\n%s", set, index.Name, other, tree)
			}
		}
		if explaintest.SeqScansRelation(t, tree, "embedding_set_rows") {
			t.Errorf("the meaning read of %s reads embedding_set_rows by a sequential scan:\n%s", set, tree)
		}

		control := explaintest.OnePlan(t, plan(set, "e.embedding <=> $1::vector"))
		for _, scan := range explaintest.IndexScans(t, control) {
			if scan.Index == own {
				t.Errorf("control: the read of %s ordered by its uncast vector reads %s, so this test cannot tell a matching expression from another:\n%s", set, own, control)
			}
		}
	}
}

// A process's state reads, at registration and at each Reload, whether a move from its current set
// to its next one is recorded, and search reads the next set from the moment it is.
func TestReloadReadsAMoveFromTheCurrentSetToTheNext(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sets := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
	})
	state := sets.State()
	if state.Moved || state.Read() != state.Current {
		t.Fatalf("before any move the state is %+v and search reads %s, want the current set", state, state.Read())
	}
	if ids := sets.IDs(); !slices.Equal(ids, []int64{state.Current.ID, state.Next.ID}) {
		t.Errorf("the process names the sets %v, want its current set's id and then its next one's", ids)
	}
	mustExec(t, database, `insert into embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed) values ($1, $2, 0, 0, 0)`,
		state.Current.ID, state.Next.ID)
	if sets.State().Moved {
		t.Fatal("the state moved before a Reload read the move")
	}
	if err := sets.Reload(context.Background()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if moved := sets.State(); !moved.Moved || *moved.Read() != *state.Next {
		t.Errorf("after the move and a reload the state is %+v and search reads %s, want the next set %s", moved, moved.Read(), state.Next)
	}
}

// MovedSet is what a measurement of a database reads to know which set a server of it searches
// (api's readsHeadSet): the set of the new store the newest recorded move went to, and no set
// where no move is recorded or the catalog row of the set it went to is dropped, where search
// reads the embeddings store's set again.
func TestMovedSetIsTheLiveSetTheNewestMoveWentTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	sets := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
	})
	state := sets.State()
	if set, ok, err := MovedSet(ctx, database); err != nil || ok {
		t.Fatalf("with no move recorded MovedSet is %s, %t, %v; want no set", set, ok, err)
	}
	mustExec(t, database, `insert into embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed) values ($1, $2, 0, 0, 0)`,
		state.Current.ID, state.Next.ID)
	set, ok, err := MovedSet(ctx, database)
	if err != nil || !ok || set != *state.Next {
		t.Fatalf("after the move MovedSet is %s, %t, %v; want the set it moved to, %s", set, ok, err, state.Next)
	}
	mustExec(t, database, `update public.embedding_sets set dropped_at = now() where id = $1`, state.Next.ID)
	if set, ok, err := MovedSet(ctx, database); err != nil || ok {
		t.Fatalf("once the set the move went to is dropped MovedSet is %s, %t, %v; want no set", set, ok, err)
	}
}

// Two reloads run at once - the listener's, on the notification a move makes (Follow), and the
// counts loop's, after each fold - so one can read the catalog before the move is recorded and
// publish after the other published it. The state the process keeps is the move: search never
// reads the current set again once it has read the next one (publish).
//
// The control is a publication that stores whatever it read: the older read lands last and the
// state reads the current set again.
func TestAReloadThatReadNoMoveLeavesTheMoveAnotherPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	sets := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
	})
	state := sets.State()
	// What a reload that started before the move reads, which it has yet to publish.
	before, err := loadState(ctx, database.Pool, sets.currentID, sets.nextID)
	if err != nil {
		t.Fatalf("read the state before the move: %v", err)
	}
	if before.Moved {
		t.Fatal("the read before the move read a move, so this test shows nothing")
	}
	mustExec(t, database, `insert into embedding_set_moves (from_set_id, to_set_id, to_lacking, to_failed, from_failed) values ($1, $2, 0, 0, 0)`,
		state.Current.ID, state.Next.ID)
	if err := sets.Reload(ctx); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if moved := sets.State(); !moved.Moved {
		t.Fatalf("the reload after the move read the state %+v, want the move", moved)
	}

	sets.publish(before)
	if after := sets.State(); !after.Moved || *after.Read() != *state.Next {
		t.Errorf("after the older reload published, the state is %+v and search reads %s, want the move kept and the next set %s read",
			after, after.Read(), state.Next)
	}
}

// windowedDocument is one document the backfill row below windows: its id, and the markdown and
// blocks the window arm windows it from (docs.windowDocument hands refs.WriteDocumentWindows the
// same).
type windowedDocument struct {
	id       string
	markdown string
	blocks   []model.ArtifactBlock
}

// markdownOf renders paragraphs, each a block id, a node type and a text, as one markdown
// document, a blank line between each, with each block's offsets into it, as a renderer hands
// them to the block index.
func markdownOf(paragraphs ...[3]string) (string, []model.ArtifactBlock) {
	var markdown strings.Builder
	blocks := make([]model.ArtifactBlock, len(paragraphs))
	for i, paragraph := range paragraphs {
		if i > 0 {
			markdown.WriteString("\n\n")
		}
		from := markdown.Len()
		markdown.WriteString(paragraph[2])
		blocks[i] = model.ArtifactBlock{ID: paragraph[0], Type: paragraph[1], From: from, To: markdown.Len()}
	}
	return markdown.String(), blocks
}

// readLines is every row statement answers, each as one line of text.
func readLines(t *testing.T, database *store.Store, statement string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return lines
}

// The state table's row "next set at text version 1 and 1,024 dimensions, registered; backfill and
// window arm to the end; every owner windowed in the next set at version 1, and no row of
// embeddings changes" (dispatch://INFRA-5538's plan). Owners written and windowed before the next
// set exists are owed nothing by any write after its registration, so only the backfill marks them
// (MarkOwners), and it marks them whatever the set's text version, then records marked_at. The
// window arm's walk over the marked owners (refs.DocumentsMarkedWindows, refs.ItemsMarkedWindows,
// and the writers it calls) then writes every owner's windows in the next set at main's text, under
// the embeddings store's ids, covers and texts, and leaves no mark; and nothing of it rewrites a row
// of embeddings, whose windows are main's already.
//
// The control is a backfill that marks the owners of a set at text version 2 alone: the next set
// here holds no window at all.
func TestANextSetAtTextOneAndAnotherSizeIsWindowedForEveryOwnerAndLeavesEmbeddings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	origins := text.NewOrigins("https://dispatch.example")
	var documents []windowedDocument
	items := map[refs.ItemKind][]string{}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('NEXT', 'NEXT project', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank)
			 values ('NEXT-1', 'NEXT', 1, 'Fill the next set', '{"kind":"user","id":"alice"}', 'U')`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		markdown, blocks := markdownOf(
			[3]string{"b1", "paragraph", "What the next set holds."},
			[3]string{"b2", "heading", "## Requirements"},
			[3]string{"b3", "paragraph", "Every owner is windowed in it."},
		)
		for _, insert := range []string{
			`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			 values ('NEXT-1', 'NEXT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id::text`,
			`insert into artifacts (project_key, slug, name, kind, created_by)
			 values ('NEXT', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`,
		} {
			document := windowedDocument{markdown: markdown, blocks: blocks}
			if err := tx.QueryRow(ctx, insert).Scan(&document.id); err != nil {
				return err
			}
			if _, _, _, err := refs.IndexBlocks(ctx, tx, document.id, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{}); err != nil {
				return err
			}
			documents = append(documents, document)
		}
		for _, item := range []struct {
			kind   refs.ItemKind
			insert string
		}{
			{refs.ItemComment, `insert into comments (issue_key, author, body) values ('NEXT-1', '{"kind":"user","id":"alice"}', 'A comment on the issue.') returning id::text`},
			{refs.ItemComment, `insert into comments (artifact_id, author, body) select id, '{"kind":"user","id":"alice"}', 'A comment on the notes.' from artifacts where ref_key = 'NEXT/notes' returning id::text`},
			{refs.ItemMessage, `insert into messages (issue_key, author, body) values ('NEXT-1', '{"kind":"session","id":"s1"}', 'A message on the issue.') returning id::text`},
			{refs.ItemMessage, `insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'A direct message.', 'session:s1') returning id::text`},
			{refs.ItemAsk, `insert into asks (issue_key, author, question) values ('NEXT-1', '{"kind":"user","id":"alice"}', 'Which size?') returning id::text`},
			{refs.ItemAsk, `insert into asks (artifact_id, author, question) select id, '{"kind":"user","id":"alice"}', 'Which model?' from artifacts where ref_key = 'NEXT/notes' returning id::text`},
		} {
			var id string
			if err := tx.QueryRow(ctx, item.insert).Scan(&id); err != nil {
				return err
			}
			if indexed, err := refs.IndexItemIfOwed(ctx, tx, item.kind, id, origins); err != nil || !indexed {
				return fmt.Errorf("index %s %s = %v: %w", item.kind, id, indexed, err)
			}
			items[item.kind] = append(items[item.kind], id)
		}
		return nil
	}); err != nil {
		t.Fatalf("write the owners: %v", err)
	}
	window := func(what string, write func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, write); err != nil {
			t.Fatalf("window %s: %v", what, err)
		}
	}
	windowDocument := func(id string) {
		t.Helper()
		for _, document := range documents {
			if document.id == id {
				window("document "+id, func(tx pgx.Tx) error {
					return refs.WriteDocumentWindows(ctx, tx, id, document.markdown, document.blocks)
				})
				return
			}
		}
		t.Fatalf("the window arm lists the document %s, which the test did not write", id)
	}
	windowItem := func(kind refs.ItemKind, id string) {
		t.Helper()
		window(string(kind)+" "+id, func(tx pgx.Tx) error {
			written, err := refs.WriteItemWindows(ctx, tx, kind, id)
			if err == nil && !written {
				err = fmt.Errorf("the write answered that it wrote no window")
			}
			return err
		})
	}
	// Main's windows, written before the next set exists, as the arm of the build before it wrote
	// them.
	for _, document := range documents {
		windowDocument(document.id)
	}
	kinds := []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk}
	for _, kind := range kinds {
		for _, id := range items[kind] {
			windowItem(kind, id)
		}
	}
	const embeddingsRows = `select kind || ' ' || id || ' ' || content_hash || ' ' || xmin::text from embeddings order by kind, id`
	before := readLines(t, database, embeddingsRows)
	const windows = `select kind || ' ' || id || ' ' || coalesce(array_to_string(covers, ','), '') || ' ' || text_snapshot from %s
		where kind in ` + refs.WindowKinds + ` order by kind, id`
	mainWindows := readLines(t, database, fmt.Sprintf(windows, "embeddings"))
	if len(mainWindows) < len(documents)+len(items[refs.ItemComment])+len(items[refs.ItemMessage])+len(items[refs.ItemAsk]) {
		t.Fatalf("main's windows are %q, want one or more for each owner", mainWindows)
	}

	next := *register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextOne, 1024),
	}).State().Next
	if err := MarkOwners(ctx, database); err != nil {
		t.Fatalf("mark the owners of the new sets: %v", err)
	}
	var marked bool
	if err := database.Pool.QueryRow(ctx, `select marked_at is not null from embedding_sets where id = $1`, next.ID).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Errorf("the backfill left %s without marked_at", next)
	}
	for pass := 0; ; pass++ {
		if pass > 10 {
			t.Fatalf("the window arm still lists marked owners after %d passes", pass)
		}
		listed := 0
		ids, err := refs.DocumentsMarkedWindows(ctx, database.Pool, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			windowDocument(id)
		}
		listed += len(ids)
		for _, kind := range kinds {
			ids, err := refs.ItemsMarkedWindows(ctx, database.Pool, kind, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				windowItem(kind, id)
			}
			listed += len(ids)
		}
		if listed == 0 {
			break
		}
	}

	if got := readLines(t, database, fmt.Sprintf(windows, "embedding_set_rows")); !slices.Equal(got, mainWindows) {
		t.Errorf("after the backfill and the window arm the next set holds the windows\n\t%s\nwant main's\n\t%s",
			strings.Join(got, "\n\t"), strings.Join(mainWindows, "\n\t"))
	}
	if got := readLines(t, database, `select set_id::text from embedding_set_rows where set_id <> $1 group by 1`, next.ID); len(got) != 0 {
		t.Errorf("the window arm wrote the sets %v beside the next set", got)
	}
	if after := readLines(t, database, embeddingsRows); !slices.Equal(after, before) {
		t.Errorf("the backfill and the window arm changed the embeddings store:\n\t%s\nthen\n\t%s",
			strings.Join(before, "\n\t"), strings.Join(after, "\n\t"))
	}
	if marks := readLines(t, database, `select kind || ' ' || owner_key from embedding_windows_owed`); len(marks) != 0 {
		t.Errorf("marks %v remain once the window arm has run to the end", marks)
	}
}

// relationsScanned is every relation a plan of statement, explained with args, reads.
func relationsScanned(t *testing.T, database *store.Store, statement string, args ...any) []string {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `explain (format json) `+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	var relations []string
	for _, scan := range explaintest.Scans(t, explaintest.OnePlan(t, raw)) {
		relations = append(relations, scan.Relation)
	}
	return relations
}

// The move's read at each fold (readyStatement) reads counts and the catalog alone
// (dispatch://INFRA-5538's plan, "The move"): its plan, from the embeddings store's set and from a
// set of the new store to a next set of the new store, reads no row of embeddings or of
// embedding_set_rows, whatever their size, so the fold that runs it every 10 s costs what the counts
// cost; the move's check of each item runs only where it holds (Move). The control is a read of one
// set's rows, whose plan the same check sees reading embedding_set_rows.
func TestTheMovesReadAtEachFoldReadsNoRowOfTheSets(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	main := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
	}).State()
	moved := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
		Next:    key("vertex:us-west1/gemini-embedding-001", itemblocks.TextTwo, 1536),
	}).State()
	for _, state := range []*State{main, moved} {
		statement, args := readyStatement(*state.Current, *state.Next, "azure:example.services.ai.azure.com/embed-v-4-0")
		relations := relationsScanned(t, database, statement, args...)
		if len(relations) == 0 {
			t.Fatalf("the plan of the move from %s reads no relation at all: the check reads nothing", state.Current)
		}
		for _, relation := range relations {
			if relation == "embeddings" || relation == "embedding_set_rows" {
				t.Errorf("the move from %s to %s reads %s, a store of the sets' rows; it reads %v", state.Current, state.Next, relation, relations)
			}
		}
	}
	if control := relationsScanned(t, database, `select count(*) from embedding_set_rows where set_id = $1`, moved.Current.ID); !slices.Contains(control, "embedding_set_rows") {
		t.Fatalf("control: a read of a set's rows reads %v, so the check cannot see a read of embedding_set_rows", control)
	}
}

// fold folds the counts of every set of the new store (Fold) in a transaction under CountsLock,
// as embedqueue's fold does.
func fold(t *testing.T, database *store.Store) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), CountsLock); err != nil {
			return err
		}
		return Fold(context.Background(), tx)
	}); err != nil {
		t.Fatalf("fold the sets' counts: %v", err)
	}
}

// keptClasses is set's counts as a reader sums them, the base rows and the delta rows not yet
// folded, by "kind matched dead", each class that holds any item.
func keptClasses(t *testing.T, database *store.Store, set Set) map[string]int64 {
	t.Helper()
	return classes(t, database, `
		select kind || ' ' || matched || ' ' || dead, sum(items)::bigint
		from (select kind, matched, dead, items from embedding_set_counts where set_id = $1
		      union all select kind, matched, dead, items from embedding_set_count_deltas where set_id = $1) c
		group by 1 having sum(items) <> 0`, set.ID)
}

// countedClasses is set's classes counted from its rows, as the count triggers class a row: an
// item where its text has something to embed, matched where it holds a vector of its current text.
func countedClasses(t *testing.T, database *store.Store, set Set) map[string]int64 {
	t.Helper()
	return classes(t, database, `
		select kind || ' ' || coalesce(embedding is not null and embedded_hash = content_hash, false) || ' ' || dead, count(*)
		from embedding_set_rows where set_id = $1 and text_snapshot ~ '[^[:space:]]'
		group by 1`, set.ID)
}

// classes reads statement's rows of (class, items) into a map.
func classes(t *testing.T, database *store.Store, statement string, args ...any) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the classes: %v", err)
	}
	read := map[string]int64{}
	var class string
	var items int64
	if _, err := pgx.ForEachRow(rows, []any{&class, &items}, func() error { read[class] = items; return nil }); err != nil {
		t.Fatalf("read the classes: %v", err)
	}
	return read
}

// A set's counts are exact from its creation (migration 20261130135509's statement triggers) and
// stay exact through every fold (Fold): after 400 writes drawn at random over two sets - new rows,
// new texts and blank ones, vectors of the current text and of an older one, rows made dead and
// alive again, and deletes - with a fold after every tenth, each set's counts, the base rows and
// the delta rows not yet folded, equal its classes counted from its rows. The control is a write
// with the table's triggers off, as a restore writes: the counts miss it until the set's recount
// (Recount), after which they equal its rows again.
func TestTheSetCountsEqualARecountAfterRandomWrites(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	sets := []Set{
		current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 4)),
		current(t, database, key("vertex:us-west1/gemini-embedding-001", itemblocks.TextOne, 4)),
	}
	kinds := []string{"issue", "document_block", "comment_block", "message_block", "ask_part"}
	random := rand.New(rand.NewPCG(5538, 4))
	for write := range 400 {
		set := sets[random.IntN(len(sets))]
		kind := kinds[random.IntN(len(kinds))]
		id := fmt.Sprintf("RND-%d", random.IntN(25))
		switch random.IntN(6) {
		case 0, 1:
			text := fmt.Sprintf("text %d", random.IntN(4))
			if random.IntN(5) == 0 {
				text = "  "
			}
			mustExec(t, database, `select embedding_set_enqueue($1, $2, $3, $4, null, null)`, set.ID, kind, id, text)
		case 2:
			mustExec(t, database, `update embedding_set_rows set embedding = '[1,2,3,4]', embedded_hash = content_hash where set_id = $1 and kind = $2 and id = $3`, set.ID, kind, id)
		case 3:
			mustExec(t, database, `update embedding_set_rows set embedded_hash = 'an older text' where set_id = $1 and kind = $2 and id = $3`, set.ID, kind, id)
		case 4:
			mustExec(t, database, `update embedding_set_rows set dead = not dead where set_id = $1 and kind = $2 and id = $3`, set.ID, kind, id)
		case 5:
			mustExec(t, database, `delete from embedding_set_rows where set_id = $1 and kind = $2 and id = $3`, set.ID, kind, id)
		}
		if write%10 == 9 {
			fold(t, database)
		}
	}
	for _, set := range sets {
		if kept, counted := keptClasses(t, database, set), countedClasses(t, database, set); !maps.Equal(kept, counted) {
			t.Errorf("after the random writes the counts of %s are %v, want its rows' %v", set, kept, counted)
		}
	}

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table embedding_set_rows disable trigger user`,
			`insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash) values (` + strconv.FormatInt(sets[0].ID, 10) + `, 'issue', 'UNSEEN-1', 'restored', 'h')`,
			`alter table embedding_set_rows enable trigger user`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write a row with the triggers off: %v", err)
	}
	if kept, counted := keptClasses(t, database, sets[0]), countedClasses(t, database, sets[0]); maps.Equal(kept, counted) {
		t.Fatalf("control: the counts %v equal the rows' %v after a write no trigger saw, so the comparison cannot fail", kept, counted)
	}
	if err := recount(ctx, database, sets[0]); err != nil {
		t.Fatalf("recount %s: %v", sets[0], err)
	}
	if kept, counted := keptClasses(t, database, sets[0]), countedClasses(t, database, sets[0]); !maps.Equal(kept, counted) {
		t.Errorf("after the recount the counts of %s are %v, want its rows' %v", sets[0], kept, counted)
	}
}

// ageNamed records each of sets named by its last registration longer ago than the drop's grace
// (namedGrace), as a set its process registered at a boot longer ago than that.
func ageNamed(t *testing.T, database *store.Store, sets ...Set) {
	t.Helper()
	ids := make([]int64, len(sets))
	for i, set := range sets {
		ids[i] = set.ID
	}
	mustExec(t, database, `update embedding_sets set named_at = now() - make_interval(secs => $2) where id = any($1)`, ids, 2*namedGrace.Seconds())
}

// drop runs the drop (Drop) with own as this process's own sets.
func drop(t *testing.T, database *store.Store, own ...int64) {
	t.Helper()
	if err := Drop(context.Background(), database, own); err != nil {
		t.Fatalf("drop the sets no process names: %v", err)
	}
}

// isDropped reads whether set's catalog row records its drop, failing the test when the catalog
// holds no row of it: the drop keeps the row.
func isDropped(t *testing.T, database *store.Store, set Set) bool {
	t.Helper()
	var dropped bool
	if err := database.Pool.QueryRow(context.Background(), `select dropped_at is not null from embedding_sets where id = $1`, set.ID).Scan(&dropped); err != nil {
		t.Fatalf("read whether %s is dropped: %v", set, err)
	}
	return dropped
}

// A set of the new store is dropped indexes first: the drop takes them away, concurrently, before
// its first delete of the set's rows, so no delete maintains them. A test trigger on
// embedding_set_rows records, at each delete statement, how many of the set's indexes the catalog
// still holds, and every delete the drop made saw none, where both stood before it. Once the drop
// ends the set holds no row, no owed mark and no count row, and its catalog row stays, recording
// the drop.
func TestANewStoreSetsIndexIsDroppedBeforeItsRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	set := current(t, database, key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024))
	for i := range 30 {
		mustExec(t, database, `select embedding_set_enqueue($1, 'issue', $2, 'An issue of the set', null, 'DROP')`, set.ID, fmt.Sprintf("DROP-%d", i+1))
	}
	mustExec(t, database, `insert into embedding_windows_owed (set_id, kind, owner_key) values ($1, 'comment_block', 'comment/6b8f0c1e-3a52-4d8e-9a43-2f2d5f8a1c70')`, set.ID)
	buildIndexes(t, database)
	if !isIndexed(t, database, set) {
		t.Fatalf("%s is not indexed before the drop: the test cannot tell its indexes went first", set)
	}
	names := "array['" + strings.Join(IndexNames(set), "', '") + "']"
	mustExec(t, database, `create table test_delete_seen (indexes bigint not null)`)
	mustExec(t, database, `
		create function test_delete_seen() returns trigger language plpgsql as $$
		begin
		  insert into test_delete_seen select count(*) from pg_class where relname = any(`+names+`);
		  return null;
		end $$`)
	mustExec(t, database, `create trigger test_delete_seen after delete on embedding_set_rows for each statement execute function test_delete_seen()`)
	ageNamed(t, database, set)
	drop(t, database)

	if !isDropped(t, database, set) {
		t.Fatalf("the drop kept %s, which no process names", set)
	}
	seen := readLines(t, database, `select indexes::text from test_delete_seen`)
	if len(seen) == 0 {
		t.Fatalf("the drop made no delete of the set's rows")
	}
	for _, indexes := range seen {
		if indexes != "0" {
			t.Errorf("a delete of the set's rows saw %s of its indexes standing (each delete saw %v), want none: the indexes are dropped first", indexes, seen)
		}
	}
	var rows, marks, counts int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from embedding_set_rows where set_id = $1),
		       (select count(*) from embedding_windows_owed where set_id = $1),
		       (select count(*) from embedding_set_counts where set_id = $1) + (select count(*) from embedding_set_count_deltas where set_id = $1)`,
		set.ID).Scan(&rows, &marks, &counts); err != nil {
		t.Fatalf("read what is left of %s: %v", set, err)
	}
	if rows != 0 || marks != 0 || counts != 0 {
		t.Errorf("the dropped %s keeps %d rows, %d owed marks and %d count rows, want none", set, rows, marks, counts)
	}
}

// A process registers its sets early in its boot and names them in server_processes only when the
// registry admits it, later (dispatch://INFRA-5538, the plan's "Drop"). So the drop keeps a set a
// registration named within its grace (namedGrace, embedding_sets.named_at), whatever the registry
// says: a set no live process names is kept while its registration is recent, and dropped once it
// is not; a registration that takes a set's row again names it anew, and the set is kept through
// that process's boot; and a live process that names the set keeps it, whenever it was registered.
func TestASetNamedWithinItsGraceIsKeptByTheDrop(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	unnamed := key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024)
	set := current(t, database, unnamed)
	drop(t, database)
	if isDropped(t, database, set) {
		t.Fatalf("the drop dropped %s, which a registration named a moment ago", set)
	}

	ageNamed(t, database, set)
	if again := current(t, database, unnamed); again.ID != set.ID {
		t.Fatalf("a second registration of %+v took %s, want %s's own row", *unnamed, again, set)
	}
	drop(t, database)
	if isDropped(t, database, set) {
		t.Fatalf("the drop dropped %s, whose row a registration took again a moment ago", set)
	}

	ageNamed(t, database, set)
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, signing_keys, owner_lock_protocol, vector_set_ids)
		values (gen_random_uuid(), '{fingerprint}', $1, $2) returning instance::text`,
		store.OwnerLockProtocol, []int64{set.ID}).Scan(&instance); err != nil {
		t.Fatalf("record a live process naming %s: %v", set, err)
	}
	drop(t, database)
	if isDropped(t, database, set) {
		t.Fatalf("the drop dropped %s, which a live process names", set)
	}

	mustExec(t, database, `delete from server_processes where instance = $1::uuid`, instance)
	drop(t, database)
	if !isDropped(t, database, set) {
		t.Errorf("the drop kept %s, which no live process names and no registration named within the grace", set)
	}
	if again := current(t, database, unnamed); again.ID == set.ID {
		t.Errorf("a registration after the drop took the dropped %s again, want a new row", set)
	}
}
