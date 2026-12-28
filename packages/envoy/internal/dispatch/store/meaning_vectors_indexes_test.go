package store

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000010_ib_t.up.sql":   {Data: []byte("create table ib_t (k integer); insert into ib_t select generate_series(1, 100)")},
		"29991231000011_ib_t_k.up.sql": {Data: markedBuildText("ib_t_k", "ib_t (k)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	db.migrations = set
	db.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) { return math.MaxInt64, nil }
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate the extra set, recording ib_t_k owed: %v", err)
	}
	commit := lockTable(t, db, "ib_t", "share update exclusive")
	answered := startBuildOwedIndexes(ctx, db, nil, nil)
	testwait.UntilBeforeAnswer(t, "the job's build of ib_t_k to queue behind H", "BuildOwedIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.application_name = $1 and a.`+lockwaittest.WaitingOn("relation")+`)`,
			IndexBuildApplication).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued job answered %v, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := testwait.Receive(t, "the job's build of ib_t_k", answered); got.err != nil || !slices.Contains(got.built, IndexName{Schema: "public", Index: "ib_t_k"}) {
		t.Fatalf("the job answered %v, %v; want public.ib_t_k built", got.built, got.err)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("the pass once the job ended built %v (%v), want LABL's graph", built, err)
	}
}
