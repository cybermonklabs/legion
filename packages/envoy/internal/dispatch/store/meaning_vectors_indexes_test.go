package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestMeaningVectorIndexesWaitForFillAndRepairLeftovers(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
	      values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
	      values ('LABL-2', 'LABL', 2, 'Another', '{"kind":"user","id":"alice"}', '00000002')`)
	exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector,
	      model = 'test', embedded_at = now() where kind = 'issue' and id = 'LABL-2'`)
	exec(`insert into projects (key,name,default_assignee) values ('SMAL','Smaller','alice@example.test')`)
	exec(`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('ZUNK','issue','ZUNK-1','ZUNK-1','user','test',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`update meaning_vectors_fill set done = false, paused = true, requires_backup = true`)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("before fill: built %v, error %v", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("index before fill = %t (%v), want absent", exists, err)
	}
	exec(`update meaning_vectors_fill set done = true`)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("paused after fill: built %v, error %v", built, err)
	}
	var pausedIndex bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_smal') is not null, to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists, &pausedIndex); err != nil || !exists || pausedIndex {
		t.Fatalf("paused pass: partition=%t index=%t error=%v", exists, pausedIndex, err)
	}
	exec(`update meaning_vectors_fill set backup_ref = 'test backup', paused = false, done = true`)
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently meaning_vectors_p_labl_hnsw on meaning_vectors_p_labl (author_kind)`); err == nil {
		t.Fatal("control: duplicate user authors did not produce an invalid index")
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("build after fill and invalid leftover: %v", err)
	}
	if slices.Contains(built, "meaning_vectors_default_hnsw") ||
		slices.Index(built, "meaning_vectors_p_smal_hnsw") < 0 ||
		slices.Index(built, "meaning_vectors_p_labl_hnsw") < 0 ||
		slices.Index(built, "meaning_vectors_p_smal_hnsw") > slices.Index(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("default was built or smaller named partition was not first: %v", built)
	}
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_default_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("default HNSW exists=%t error=%v; want none", exists, err)
	}
	var defaultRows int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_default`).Scan(&defaultRows); err != nil || defaultRows != 1 {
		t.Fatalf("default partition rows=%d error=%v, want 1", defaultRows, err)
	}
	var valid bool
	var definition string
	var predicate *string
	if err := db.Pool.QueryRow(ctx, `select i.indisvalid and i.indisready and i.indislive, pg_get_indexdef(i.indexrelid), pg_get_expr(i.indpred,i.indrelid)
		from pg_index i where i.indexrelid = 'meaning_vectors_p_labl_hnsw'::regclass`).Scan(&valid, &definition, &predicate); err != nil {
		t.Fatal(err)
	}
	if !valid {
		t.Fatalf("the replacement index is invalid: %s", definition)
	}
	if predicate != nil {
		t.Fatalf("project HNSW unexpectedly has a row predicate: %s", *predicate)
	}
	for _, want := range []string{"USING hnsw", "(embedding_prefix halfvec_cosine_ops)", "m='48'", "ef_construction='400'"} {
		if !strings.Contains(definition, want) {
			t.Errorf("index definition %q does not contain %q", definition, want)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@d.example')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_late_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("new project's index before the next pass = %t (%v), want absent", exists, err)
	}
	built, err = db.BuildMeaningVectorIndexes(ctx)
	if err != nil || !slices.Contains(built, "meaning_vectors_p_late_hnsw") {
		t.Fatalf("new project's next pass built %v, error %v", built, err)
	}
}

// A meaning vector index build defers to another session's build of a partial index, whose table
// scan its own last wait would wait for: with LABL's partition awaiting its graph, S builds a
// partial index of scanned, held in its scan, and BuildMeaningVectorIndexes answers
// ErrIndexBuildDeferred and builds nothing; once S has ended, the next pass builds LABL's graph.
// The control is a pass with no deferral read, which builds the graph beside S.
func TestAMeaningVectorIndexBuildDefersToAPartialIndexBuild(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	fillScanned(t, db)
	_, end := startPartialScan(t, db, "scanned", "id")
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the pass beside S answered %v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	end()
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("the pass once S ended built %v (%v), want LABL's graph", built, err)
	}
}

// A meaning vector index build defers to the job while the job holds OwedIndexLockKey, as a search
// build does: the job's statement of a plain index, ib_t_k, queues behind H's SHARE UPDATE
// EXCLUSIVE on ib_t, holding its snapshot with no progress row, and with LABL's partition awaiting
// its graph, BuildMeaningVectorIndexes answers ErrIndexBuildDeferred naming OwedIndexLockKey and
// builds nothing; once H commits and the job has built ib_t_k, the next pass builds LABL's graph.
// The control is a pass that reads no owed key: its last wait waits for the queued statement's
// snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestAMeaningVectorIndexBuildDefersToTheJobsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	commit, answered := queueTheJobsBuild(t, ctx, db)
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued job answered %v, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	requireTheJobBuilt(t, commit, answered)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("the pass once the job ended built %v (%v), want LABL's graph", built, err)
	}
}

// A search build defers to a meaning vector index build while that build holds its key, as it does
// to the job: with LABL's partition awaiting its graph, the meaning vector build's statement queues
// behind H's SHARE UPDATE EXCLUSIVE on meaning_vectors_p_labl, holding its snapshot with no progress
// row; BuildSearchIndexesOn then answers ErrIndexBuildDeferred naming the key MVECIDXB and leaves
// search_items_kind_written_at unbuilt, and once H commits and LABL's graph is built, the next call
// builds it. The control is a search build that reads only the owed key: its last wait waits for the
// queued statement's snapshot until its 2 s lock bound ends it with a LockTimeoutError.
func TestASearchBuildDefersToTheMeaningVectorBuildsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false;
		drop index search_items_kind_written_at`); err != nil {
		t.Fatal(err)
	}
	commit := lockTable(t, db, "meaning_vectors_p_labl", "share update exclusive")
	answered := make(chan []string, 1)
	go func() {
		built, err := db.BuildMeaningVectorIndexes(ctx)
		if err != nil {
			t.Errorf("the meaning vector build behind H: %v", err)
		}
		answered <- built
	}()
	testwait.UntilBeforeAnswer(t, "the meaning vector build of LABL's graph to queue behind H", "BuildMeaningVectorIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query like '%meaning_vectors_p_labl_hnsw%'
				and a.`+lockwaittest.WaitingOn("relation")+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	built, err := db.BuildSearchIndexesOn(ctx, clock.Real(), 2*time.Second, time.Minute)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "MVECIDXB") || len(built) != 0 {
		t.Fatalf("the search build beside the queued meaning vector build answered %q, %v; want nothing built and ErrIndexBuildDeferred naming MVECIDXB", built, err)
	}
	t.Logf("the deferral: %v", err)
	if _, _, found := indexValidity(t, db, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the deferred search build, want no build started")
	}
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := testwait.Receive(t, "the meaning vector build of LABL's graph", answered); !slices.Contains(got, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("the meaning vector build answered %v; want LABL's graph built", got)
	}
	if built, err := db.BuildSearchIndexes(ctx); err != nil || !slices.Contains(built, "search_items_kind_written_at") {
		t.Fatalf("the search build once the meaning vector build ended answered %q, %v; want search_items_kind_written_at built", built, err)
	}
}

// A meaning vector index build defers to a search build while that build holds its key, the
// reverse of the order above: with LABL's partition awaiting its graph, the search build's
// statement of search_items_kind_written_at queues behind H's SHARE UPDATE EXCLUSIVE on
// search_items, holding its snapshot with no progress row; BuildMeaningVectorIndexes then answers
// ErrIndexBuildDeferred naming SearchIndexLockKey and builds nothing, and once H commits and the
// search build has built its index, the next pass builds LABL's graph. The control is a pass that
// reads only the owed key: its last wait waits for the queued statement's snapshot until its 2 s
// lock bound ends it with a LockTimeoutError.
func TestAMeaningVectorIndexBuildDefersToTheSearchBuildsQueuedBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false;
		drop index search_items_kind_written_at`); err != nil {
		t.Fatal(err)
	}
	commit, answered := queueASearchBuild(t, ctx, db)
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "SearchIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued search build answered %v, %v; want nothing built and ErrIndexBuildDeferred naming SearchIndexLockKey", built, err)
	}
	t.Logf("the deferral: %v", err)
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	requireTheSearchBuildBuilt(t, commit, answered)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("the pass once the search build ended built %v (%v), want LABL's graph", built, err)
	}
}

type searchBuildAnswer struct {
	built []string
	err   error
}

func queueASearchBuild(t *testing.T, ctx context.Context, db *Store) (commit func() error, answered <-chan searchBuildAnswer) {
	t.Helper()
	commit = lockTable(t, db, "search_items", "share update exclusive")
	answers := make(chan searchBuildAnswer, 1)
	go func() {
		built, err := db.BuildSearchIndexes(ctx)
		answers <- searchBuildAnswer{built, err}
	}()
	testwait.UntilBeforeAnswer(t, "the search build of search_items_kind_written_at to queue behind H", "BuildSearchIndexes", answers, func() (struct{}, bool) {
		var queued bool
		err := db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query like '%search_items_kind_written_at%'
				and a.`+lockwaittest.WaitingOn("relation")+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	return commit, answers
}

func requireTheSearchBuildBuilt(t *testing.T, commit func() error, answered <-chan searchBuildAnswer) {
	t.Helper()
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := testwait.Receive(t, "the search build of search_items_kind_written_at", answered); got.err != nil || !slices.Contains(got.built, "search_items_kind_written_at") {
		t.Fatalf("the search build answered %q, %v; want search_items_kind_written_at built", got.built, got.err)
	}
}
