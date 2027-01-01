package store

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestMeaningVectorIndexBuildLetsOtherConcurrentBuildsFinish: while LABL's document graph builds, a
// concurrent build of another table finishes, because the document and comment graphs have no
// predicate and no expression, and PostgreSQL's last wait of a concurrent build passes over such a
// build. The control is the same graph on an expression, for which the other build waits.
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
	exec(`with base as materialized (
			select g, (select array_agg((random() - 0.5)::real) from generate_series(1, 1536) where g > 0)::public.halfvec(1536) as embedding
			  from generate_series(1, 200) g)
		insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', 'doc-' || a.g || '#b' || b.g, 'doc-' || a.g, 'user', 'test', a.embedding - b.embedding
		  from base a join base b on b.g <> a.g and b.g <= 60`)
	exec(`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
	exec(`create table index_neighbour (k int); insert into index_neighbour select generate_series(1, 100)`)

	graphBuild := func(index string) int {
		t.Helper()
		var pid int
		testwait.Eventually(t, "the build of "+index+" to reach its build phase", func() bool {
			err := db.Pool.QueryRow(ctx, `select pid from pg_stat_progress_create_index
				where index_relid = to_regclass('public.' || $1) and phase like 'building index%'`, index).Scan(&pid)
			return err == nil
		})
		return pid
	}
	stillBuilding := func(pid int) bool {
		t.Helper()
		var running bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_progress_create_index where pid = $1 and phase like 'building index%')`, pid).Scan(&running); err != nil {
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
	buildPID := graphBuild(MeaningGraphName("meaning_vectors_p_labl", "document"))
	began := time.Now()
	_, done := neighbour("index_neighbour_beside_graph")
	if err := testwait.Receive(t, "the neighbour build beside the graph build", done); err != nil {
		t.Fatalf("the neighbour build beside the graph build: %v", err)
	}
	t.Logf("the neighbour build beside the graph build finished in %s", time.Since(began))
	if !stillBuilding(buildPID) {
		t.Fatalf("the graph build left its build phase before the neighbour build ended: the neighbour waited for it, or the partition needs more rows")
	}
	cancel(buildPID)
	if err := testwait.Receive(t, "the cancelled graph build", built); err == nil {
		t.Fatalf("the graph build ran to its end; it was to be cancelled")
	}

	controlDone := make(chan error, 1)
	go func() {
		_, err := db.Pool.Exec(context.Background(), `create index concurrently meaning_vectors_p_labl_expression on public.meaning_vectors_p_labl
			using hnsw ((public.subvector(embedding, 1, 1024)::public.halfvec(1024)) public.halfvec_cosine_ops)
			with (m = 48, ef_construction = 400)`)
		controlDone <- err
	}()
	controlPID := graphBuild("meaning_vectors_p_labl_expression")
	began = time.Now()
	neighbourPID, done := neighbour("index_neighbour_beside_expression")
	testwait.Eventually(t, "the neighbour build to wait for the expression build", func() bool {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, controlPID, neighbourPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	cancel(controlPID)
	if err := testwait.Receive(t, "the cancelled expression build", controlDone); err == nil {
		t.Fatalf("control: the expression build ran to its end; it was to be cancelled")
	}
	if err := testwait.Receive(t, "the neighbour build once the expression build ended", done); err != nil {
		t.Fatalf("the neighbour build once the expression build ended: %v", err)
	}
	t.Logf("control: the neighbour build waited for the expression build until it was cancelled, %s after it started", time.Since(began))
}
