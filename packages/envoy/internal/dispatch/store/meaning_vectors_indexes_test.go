package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func partitionGraphs(partition string) []string {
	names := make([]string, 0, len(MeaningGraphKinds))
	for _, kind := range MeaningGraphKinds {
		names = append(names, MeaningGraphName(partition, kind.Key))
	}
	slices.Sort(names)
	return names
}

func standingGraphs(t *testing.T, ctx context.Context, db *Store, partition string) []string {
	t.Helper()
	var standing []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n where to_regclass('public.' || n) is not null`,
		partitionGraphs(partition)).Scan(&standing); err != nil {
		t.Fatal(err)
	}
	return standing
}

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
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != 0 {
		t.Fatalf("before fill: built %v, error %v", built, err)
	}
	if standing := standingGraphs(t, ctx, db, "meaning_vectors_p_labl"); len(standing) != 0 {
		t.Fatalf("graphs before fill = %q, want none", standing)
	}
	exec(`update meaning_vectors_fill set done = true`)
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != 0 {
		t.Fatalf("paused after fill: built %v, error %v", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_smal') is not null`).Scan(&exists); err != nil || !exists {
		t.Fatalf("paused pass: partition=%t error=%v", exists, err)
	}
	if standing := standingGraphs(t, ctx, db, "meaning_vectors_p_labl"); len(standing) != 0 {
		t.Fatalf("graphs while paused = %q, want none", standing)
	}
	exec(`update meaning_vectors_fill set backup_ref = 'test backup', paused = false, done = true`)
	issueGraph := MeaningGraphName("meaning_vectors_p_labl", "issue")
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently `+issueGraph+` on meaning_vectors_p_labl (author_kind)`); err == nil {
		t.Fatal("control: duplicate user authors did not produce an invalid index")
	}
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if err != nil {
		t.Fatalf("build after fill and invalid leftover: %v", err)
	}
	slices.Sort(built)
	if want := slices.Sorted(slices.Values(append(partitionGraphs("meaning_vectors_p_labl"), partitionGraphs("meaning_vectors_p_smal")...))); !slices.Equal(built, want) {
		t.Fatalf("the pass built %q, want each graph of LABL and SMAL, %q", built, want)
	}
	if standing := standingGraphs(t, ctx, db, "meaning_vectors_default"); len(standing) != 0 {
		t.Fatalf("the default partition's graphs = %q, want none", standing)
	}
	var defaultRows int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_default`).Scan(&defaultRows); err != nil || defaultRows != 1 {
		t.Fatalf("default partition rows=%d error=%v, want 1", defaultRows, err)
	}
	for _, kind := range MeaningGraphKinds {
		name := MeaningGraphName("meaning_vectors_p_labl", kind.Key)
		var valid bool
		var predicate, expressions *string
		if err := db.Pool.QueryRow(ctx, `select i.indisvalid and i.indisready and i.indislive, pg_get_expr(i.indpred, i.indrelid), pg_get_expr(i.indexprs, i.indrelid)
			from pg_index i where i.indexrelid = $1::regclass`, name).Scan(&valid, &predicate, &expressions); err != nil {
			t.Fatal(err)
		}
		if !valid {
			t.Errorf("%s is invalid", name)
		}
		if kind.Key != "document" && kind.Key != "comment" {
			continue
		}
		for what, found := range map[string]*string{"predicate": predicate, "expression": expressions} {
			if found != nil {
				t.Errorf("%s has the %s %s, want none: every other concurrent build of the database, a release's migration among them, waits for the build of an index that has one", name, what, *found)
			}
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@d.example')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if standing := standingGraphs(t, ctx, db, "meaning_vectors_p_late"); len(standing) != 0 {
		t.Fatalf("new project's graphs before the next pass = %q, want none", standing)
	}
	built, err = db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	slices.Sort(built)
	if err != nil || !slices.Equal(built, partitionGraphs("meaning_vectors_p_late")) {
		t.Fatalf("new project's next pass built %v, error %v", built, err)
	}
}

// TestAPartitionsFirstGraphBuildRefreshesItsStatistics holds the pass to analyzing a partition with
// a slice past its kind's exact-read bound before the partition's first graph build. MVANL was
// analyzed when it held documents alone, and the fill then copied more issues than an exact read's
// bound: too few of them for an autovacuum to analyze it again. By the statistics of then a search
// reads the issue slice exactly; after the pass its reach counts the issues. Control: a pass that
// cannot lock the partition to analyze it goes on to its builds and leaves the statistics as they were.
func TestAPartitionsFirstGraphBuildRefreshesItsStatistics(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	partition := residencyPartition(t, db, "MVANL", map[string]int{"document_block": 20})
	readyMeaningFill(t, ctx, db)
	execFixture(t, ctx, db, "keep autovacuum off the partition", `alter table `+partition+` set (autovacuum_enabled = false)`)
	execFixture(t, ctx, db, "analyze the partition before its issues", `analyze `+partition)
	issue, _ := MeaningGraphKindOf("issue")
	execFixture(t, ctx, db, "copy the issues", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'MVANL', 'issue', 'MVANL-' || g, 'MVANL-' || g, 'user', 'test', v.embedding
		  from generate_series(1, $1::int) g cross join (select array_fill(0.01::real, array[1536])::halfvec(1536) as embedding) v`, issue.ExactBound+100)
	reach := func() MeaningReach {
		t.Helper()
		read, err := ReadMeaningReach(ctx, db.Pool, []string{"MVANL"}, []MeaningGraphKind{issue})
		if err != nil {
			t.Fatal(err)
		}
		return read[issue.Key]["MVANL"]
	}
	prepare := func(on *Store) {
		t.Helper()
		var awaited []MeaningGraphBuild
		if _, err := on.runMeaningGraphBuilds(ctx, GraphBuildBudget{}, func(ctx context.Context, conn *pgx.Conn) ([]MeaningGraphBuild, error) {
			var err error
			awaited, err = prepareAwaitedMeaningGraphs(ctx, conn)
			return nil, err
		}); err != nil {
			t.Fatalf("prepare the pass: %v", err)
		}
		if !slices.ContainsFunc(awaited, func(b MeaningGraphBuild) bool { return b.Partition == partition && b.Kind.Key == issue.Key }) {
			t.Fatalf("the pass goes on to %d builds, MVANL's issue graph not among them", len(awaited))
		}
	}
	if got := reach(); got.State != MeaningReachExact {
		t.Fatalf("control: by its old statistics the issue slice's reach is %+v, want Exact", got)
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table `+partition+` in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	prepare(db.onBounds(db.clk(), shortLockTimeout, time.Minute))
	if got := reach(); got.State != MeaningReachExact {
		t.Fatalf("control: beside a holder of the partition's lock the pass left the issue slice's reach %+v, want it unchanged, Exact", got)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	prepare(db)
	if got := reach(); got.State != MeaningReachMissing || got.Copies < int64(issue.ExactBound) {
		t.Errorf("after the pass the issue slice's reach is %+v, want its more than %d copies counted, and Missing until its graph is built", got, issue.ExactBound)
	}
}

func TestAPartitionsFirstGraphBuildFindsItsRepeatsMarked(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "finish the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	execFixture(t, ctx, db, "record the marks each index build finds", `create table first_build_marks (index_build integer generated always as identity, marks bigint);
		create function record_first_build_marks() returns event_trigger language plpgsql as $$
		begin insert into first_build_marks (marks) select count(*) from meaning_vectors_p_labl where text_repeat; end $$;
		create event trigger record_first_build_marks on ddl_command_start when tag in ('CREATE INDEX') execute function record_first_build_marks()`)
	if len(repeats(t, ctx, db)) != 0 {
		t.Fatalf("control: the fixture's windows are marked before the pass")
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != len(MeaningGraphKinds) {
		t.Fatalf("the first pass built %q (%v), want LABL's graphs", built, err)
	}
	var first int64
	if err := db.Pool.QueryRow(ctx, `select marks from first_build_marks order by index_build limit 1`).Scan(&first); err != nil || first != 3 {
		t.Fatalf("LABL's first index build found %d windows marked (%v), want the fixture's 3 repeats", first, err)
	}
	var queued int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_repeat_queue where project_key = 'LABL'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("after LABL's first build the queue holds %d of its rows (%v), want none", queued, err)
	}
	execFixture(t, ctx, db, "embed a window that repeats b1", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b5', 'text', 'same', 'same', `+readableCopiesVector+`, 'model', now())`, textRepeatDocument)
	execFixture(t, ctx, db, "drop LABL's document graph", `drop index `+MeaningGraphName("meaning_vectors_p_labl", "document"))
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Equal(built, []string{MeaningGraphName("meaning_vectors_p_labl", "document")}) {
		t.Fatalf("the pass after the drop built %q (%v), want LABL's document graph", built, err)
	}
	if got := repeats(t, ctx, db); len(got) != 3 {
		t.Errorf("a build on a partition that holds graphs marked %q, want the first build's 3 alone", got)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_repeat_queue where project_key = 'LABL'`).Scan(&queued); err != nil || queued == 0 {
		t.Fatalf("the new repeat's queue row is gone (%v), want it left for the repeat pass", err)
	}
}

// TestAGraphPassReadsNoPartitionWhileAnotherHoldsItsKey: another process's pass holds
// meaningVectorsIndexLockKey, and LABL's partition, which awaits its graphs and holds repeated
// windows, is locked against every read. A pass answers ErrMeaningVectorIndexBuildHeld at once,
// with no window marked. Once the key is free, the next pass marks them.
func TestAGraphPassReadsNoPartitionWhileAnotherHoldsItsKey(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "finish the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	release := holdSessionLock(t, ctx, db, fmt.Sprintf(`select pg_advisory_lock(%d)`, meaningVectorsIndexLockKey), false)
	unreadable, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer unreadable.Rollback(context.Background())
	if _, err := unreadable.Exec(ctx, `lock table meaning_vectors_p_labl in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) || len(built) != 0 {
		t.Fatalf("a pass beside another's built %q (%v), want nothing and ErrMeaningVectorIndexBuildHeld", built, err)
	}
	if err := unreadable.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if marked := repeats(t, ctx, db); len(marked) != 0 {
		t.Fatalf("a pass beside another's marked %q, want no window", marked)
	}
	release()
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != len(MeaningGraphKinds) {
		t.Fatalf("the pass once the key is free built %q (%v), want LABL's graphs", built, err)
	}
	if marked := repeats(t, ctx, db); len(marked) != 3 {
		t.Fatalf("the pass once the key is free marked %q, want the fixture's 3 repeats", marked)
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
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the pass beside S answered %v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_issue_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	end()
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_issue_hnsw") {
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
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "OwedIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued job answered %v, %v; want nothing built and ErrIndexBuildDeferred naming OwedIndexLockKey", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_issue_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	requireTheJobBuilt(t, commit, answered)
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_issue_hnsw") {
		t.Fatalf("the pass once the job ended built %v (%v), want LABL's graph", built, err)
	}
}

// A search build defers to a meaning vector index build while that build holds its key, as it does
// to the job: with LABL's partition awaiting its graph, the meaning vector build's statement queues
// behind H's SHARE UPDATE EXCLUSIVE on meaning_vectors_p_labl, holding its snapshot with no progress
// row; BuildSearchIndexesOn's try of the key MVECIDXB is not granted, so it answers
// ErrIndexBuildDeferred naming MVECIDXB and leaves search_items_kind_written_at unbuilt, and once H
// commits and LABL's graph is built, the next call builds it. The control is a search build that
// neither takes nor reads MVECIDXB: its last wait waits for the queued statement's snapshot until
// its 2 s lock bound ends it with a LockTimeoutError.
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
		built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
		if err != nil {
			t.Errorf("the meaning vector build behind H: %v", err)
		}
		answered <- built
	}()
	testwait.UntilBeforeAnswer(t, "the meaning vector build of LABL's graph to queue behind H", "BuildMeaningVectorIndexes", answered, func() (struct{}, bool) {
		var queued bool
		err := db.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query like '%meaning_vectors_p_labl_issue_hnsw%'
				and a.`+lockwaittest.WaitingOn("relation")+`)`).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	requireTheSearchBuildDefers(t, ctx, db, "MVECIDXB")
	if err := commit(); err != nil {
		t.Fatalf("commit H: %v", err)
	}
	if got := testwait.Receive(t, "the meaning vector build of LABL's graph", answered); !slices.Contains(got, "meaning_vectors_p_labl_issue_hnsw") {
		t.Fatalf("the meaning vector build answered %v; want LABL's graph built", got)
	}
	requireTheSearchBuildBuilds(t, ctx, db)
}

// A meaning vector index build defers to a search build of a process of the release before this
// one, which holds SearchIndexLockKey alone (a search build of this release also takes MVECIDXB
// while it builds, and the pass then finds its own key held): with LABL's partition awaiting its
// graph, that build's statement of search_items_kind_written_at queues behind H's SHARE UPDATE
// EXCLUSIVE on search_items, holding its snapshot with no progress row; BuildMeaningVectorIndexes
// then answers ErrIndexBuildDeferred naming SearchIndexLockKey and builds nothing, and once H
// commits and that build has ended, the next pass builds LABL's graph. The control is a pass that
// reads only the owed key: its last wait waits for the queued statement's snapshot until its 2 s
// lock bound ends it with a LockTimeoutError.
func TestAMeaningVectorIndexBuildDefersToAnEarlierReleasesQueuedSearchBuild(t *testing.T) {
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
	finish := queueABuildUnderKey(t, ctx, db, SearchIndexLockKey, "search_items", searchIndexNamed(t, "search_items_kind_written_at").Statement)
	built, err := db.onBounds(clock.Real(), 2*time.Second, time.Minute).BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "SearchIndexLockKey") || len(built) != 0 {
		t.Fatalf("the pass beside the queued search build answered %v, %v; want nothing built and ErrIndexBuildDeferred naming SearchIndexLockKey", built, err)
	}
	t.Logf("the deferral: %v", err)
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_issue_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("LABL's graph stands %t (%v) after the deferred pass, want no build started", exists, err)
	}
	finish()
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || !slices.Contains(built, "meaning_vectors_p_labl_issue_hnsw") {
		t.Fatalf("the pass once the search build ended built %v (%v), want LABL's graph", built, err)
	}
}

type searchBuildAnswer struct {
	built []SearchIndexBuildResult
	err   error
}

func requireTheSearchBuildDefers(t *testing.T, ctx context.Context, db *Store, keyWord string) {
	t.Helper()
	built, err := db.BuildSearchIndexesOn(ctx, clock.Real(), 2*time.Second, time.Minute)
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), keyWord) || len(built) != 0 {
		t.Fatalf("the search build answered %+v, %v; want nothing built and ErrIndexBuildDeferred naming %s", built, err, keyWord)
	}
	t.Logf("the deferral: %v", err)
	if _, _, found := indexValidity(t, db, "search_items_kind_written_at"); found {
		t.Fatal("search_items_kind_written_at stands after the deferred search build, want no build started")
	}
}

func requireTheSearchBuildBuilds(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	if built, err := db.BuildSearchIndexes(ctx); err != nil || !slices.Contains(built, SearchIndexBuildResult{Name: "search_items_kind_written_at", Outcome: SearchIndexBuilt}) {
		t.Fatalf("the search build once the other session's statement ended answered %+v, %v; want search_items_kind_written_at built", built, err)
	}
}

func queueABuildUnderKey(t *testing.T, ctx context.Context, db *Store, key int64, table, statement string) (finish func()) {
	t.Helper()
	commit := lockTable(t, db, table, "share update exclusive")
	runner := connectForTest(t, ctx, db)
	if _, err := runner.Exec(ctx, "select pg_advisory_lock($1)", key); err != nil {
		t.Fatalf("take the advisory key %#x on the build's session: %v", key, err)
	}
	built := startStatement(t, runner, db, statement)
	testwait.UntilBeforeAnswer(t, "the build on "+table+" to queue behind H", "the build on "+table, built, func() (struct{}, bool) {
		var queued bool
		err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks l
			where l.pid = $1 and l.locktype = 'relation' and not l.granted and l.relation = to_regclass($2))`, runner.PgConn().PID(), table).Scan(&queued)
		return struct{}{}, err == nil && queued
	})
	return func() {
		t.Helper()
		if err := commit(); err != nil {
			t.Fatalf("commit H: %v", err)
		}
		if err := testwait.Receive(t, "the build on "+table+" once H committed", built); err != nil {
			t.Fatalf("the build on %s once H committed: %v", table, err)
		}
		if _, err := runner.Exec(ctx, "select pg_advisory_unlock($1)", key); err != nil {
			t.Fatalf("free the advisory key %#x: %v", key, err)
		}
	}
}
