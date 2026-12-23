package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// partitionGraphs is the name of each graph of MeaningGraphKinds on partition, sorted.
func partitionGraphs(partition string) []string {
	names := make([]string, 0, len(MeaningGraphKinds))
	for _, kind := range MeaningGraphKinds {
		names = append(names, MeaningGraphName(partition, kind.Key))
	}
	slices.Sort(names)
	return names
}

// standingGraphs is each of partition's graphs of MeaningGraphKinds that stands, readable or not.
func standingGraphs(t *testing.T, ctx context.Context, db *Store, partition string) []string {
	t.Helper()
	var standing []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n where to_regclass('public.' || n) is not null`,
		partitionGraphs(partition)).Scan(&standing); err != nil {
		t.Fatal(err)
	}
	return standing
}

// An index before the fill completes makes the fill pay HNSW maintenance row by row. Once the fill
// is done and unpaused, a pass builds each graph of MeaningGraphKinds on each project's partition,
// one that stood invalid among them, at m 16 and ef_construction 64: the three prefix graphs partial
// on their kind, the two bit graphs on their columns with no predicate. The default partition gets
// none, and a project's partition made later gets its graphs at the next pass.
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
		var definition string
		var predicate *string
		if err := db.Pool.QueryRow(ctx, `select i.indisvalid and i.indisready and i.indislive, pg_get_indexdef(i.indexrelid), pg_get_expr(i.indpred, i.indrelid)
			from pg_index i where i.indexrelid = $1::regclass`, name).Scan(&valid, &definition, &predicate); err != nil {
			t.Fatal(err)
		}
		if !valid {
			t.Errorf("%s is invalid: %s", name, definition)
		}
		for _, want := range []string{"USING hnsw", "(" + kind.Column + " " + kind.OpClass + ")", "m='16'", "ef_construction='64'"} {
			if !strings.Contains(definition, want) {
				t.Errorf("%s's definition %q does not contain %q", name, definition, want)
			}
		}
		switch {
		case kind.Predicate == "" && predicate != nil:
			t.Errorf("%s has the predicate %s, want none: its column is null on every row it leaves out", name, *predicate)
		case kind.Predicate != "" && (predicate == nil || *predicate != "(kind = '"+kind.VectorKind+"'::text)"):
			t.Errorf("%s has the predicate %v, want its kind's, %s", name, predicate, kind.Predicate)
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

// Before a partition's first graph build the pass sets the text_repeat mark of every window of the
// partition (markPartitionRepeats) and deletes the queue rows the marks answer, so the bit graphs
// are built without the repeats: the first CREATE INDEX on the partition finds the three repeats of
// the fixture marked. A later build on a partition that holds a graph sets no mark: a repeat made
// since is the repeat pass's, and its queue row stays for it.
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
