package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A partition's document graph indexes a plain column with no predicate, so PostgreSQL marks its
// concurrent build safe, and another concurrent index build in the same database does not wait for
// it: the neighbour's build finishes while the pass's document graph build is still running. The
// control is the same build with the predicate `where not text_repeat` added, the way the graph
// could have left the repeats out, beside the same neighbour build, which then waits for the graph
// build (pg_blocking_pids names it). Each graph build is cancelled once it has shown what it shows,
// so neither runs to its end.
func TestMeaningVectorIndexBuildLetsOtherConcurrentBuildsFinish(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	// Random vectors, so each graph insert searches a graph with no structure to shortcut it, and
	// one owner a window, so no window repeats another.
	exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', o || '#b1', o, 'user', 'test',
		       (select array_agg((random() - 0.5)::real) from generate_series(1, 1536) where g > 0)::public.halfvec(1536)
		  from generate_series(1, 8000) g cross join lateral (select gen_random_uuid()::text o where g > 0) owner`)
	exec(`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	exec(`create table index_neighbour (k int); insert into index_neighbour select generate_series(1, 100)`)
	document, _ := MeaningGraphKindOf("document")
	graph := MeaningGraphName("meaning_vectors_p_labl", document.Key)

	// graphBuild waits until the build of index on LABL's partition is in its build phase, and
	// answers its backend.
	graphBuild := func(index string) int {
		t.Helper()
		var pid int
		testwait.Eventually(t, "the build of "+index+" to reach its build phase", func() bool {
			err := db.Pool.QueryRow(ctx, `select pid from pg_stat_progress_create_index
				where relid = 'public.meaning_vectors_p_labl'::regclass and index_relid = to_regclass('public.' || $1)
				  and phase like 'building index%'`, index).Scan(&pid)
			return err == nil
		})
		return pid
	}
	// stillBuilding reports whether the backend pid is still in the build phase of index, in which
	// it holds the snapshot an unsafe build makes every other concurrent build wait for; the pass's
	// builder can run its next graph on the same backend, so the backend alone tells nothing.
	stillBuilding := func(pid int, index string) bool {
		t.Helper()
		var running bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_progress_create_index
			where pid = $1 and index_relid = to_regclass('public.' || $2) and phase like 'building index%')`, pid, index).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return running
	}
	cancel := func(pid int) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `select pg_cancel_backend($1)`, pid); err != nil {
			t.Fatal(err)
		}
	}
	// neighbour starts a concurrent build on index_neighbour on a connection of its own, and
	// answers that connection's backend and the channel its error comes on.
	neighbour := func(index string) (int, <-chan error) {
		t.Helper()
		conn, err := db.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			conn.Release()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			defer conn.Release()
			_, err := conn.Exec(context.Background(), `create index concurrently `+index+` on index_neighbour (k)`)
			done <- err
		}()
		return pid, done
	}

	built := make(chan error, 1)
	go func() {
		_, err := db.BuildMeaningVectorIndexes(context.Background(), GraphBuildBudget{})
		built <- err
	}()
	buildPID := graphBuild(graph)
	began := time.Now()
	_, done := neighbour("index_neighbour_beside_graph")
	if err := testwait.Receive(t, "the neighbour build beside the graph build", done); err != nil {
		t.Fatalf("the neighbour build beside the graph build: %v", err)
	}
	t.Logf("the neighbour build beside the document graph build finished in %s", time.Since(began))
	if !stillBuilding(buildPID, graph) {
		t.Fatalf("the neighbour build finished only once the document graph's build phase had ended, so it waited for that build or the partition holds too few rows to show it did not")
	}
	cancel(buildPID)
	if err := testwait.Receive(t, "the cancelled graph build", built); err == nil {
		t.Fatalf("the graph build ran to its end; it was to be cancelled")
	}

	// Control: the same build with a predicate that leaves the repeats out holds the neighbour up.
	const control = "meaning_vectors_p_labl_document_predicate"
	controlDone := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(context.Background(), `create index concurrently `+control+` on public.meaning_vectors_p_labl `+
			meaningGraphIndexBuild("meaning_vectors_p_labl", document).Definition+` where not text_repeat`)
		controlDone <- err
	}()
	controlPID := graphBuild(control)
	began = time.Now()
	neighbourPID, done := neighbour("index_neighbour_beside_predicate")
	testwait.Eventually(t, "the neighbour build to wait for the build with a predicate", func() bool {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, controlPID, neighbourPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	cancel(controlPID)
	if err := testwait.Receive(t, "the cancelled build with a predicate", controlDone); err == nil {
		t.Fatalf("control: the build with a predicate ran to its end; it was to be cancelled")
	}
	if err := testwait.Receive(t, "the neighbour build once the build with a predicate ended", done); err != nil {
		t.Fatalf("the neighbour build once the build with a predicate ended: %v", err)
	}
	t.Logf("control: the neighbour build waited for the build with a predicate until it was cancelled, %s after it started", time.Since(began))
}
