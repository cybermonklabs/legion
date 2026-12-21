package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// vectorPartsDatabase gives each test two named project partitions with their real HNSW indexes.
func vectorPartsDatabase(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values
		('VLKA', 'Vector A', 'alice'), ('VLKB', 'Vector B', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from pg_index where indisvalid and indexrelid in
		('public.meaning_vectors_p_vlka_hnsw'::regclass, 'public.meaning_vectors_p_vlkb_hnsw'::regclass)`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("fixture has %d valid graphs, want 2: %v", count, err)
	}
	return db
}

func vectorPartsTx(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `set local plan_cache_mode = force_custom_plan`); err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestVectorLockKeepsOnlyTheRequestedPartitionAndGraph verifies the transaction's locks, not just
// its SQL text. Without the lock statement there is no partition lock; a rebuild can finish.
func TestVectorLockKeepsOnlyTheRequestedPartitionAndGraph(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	tx := vectorPartsTx(t, db)
	var pid int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, meaningVectorLocksSQL, []string{"VLKA"}); err != nil {
		t.Fatalf("lock selected partitions: %v", err)
	}
	var locks []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname order by c.relname), '{}')
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.mode = 'AccessShareLock' and l.granted
		  and c.relname in ('meaning_vectors_p_vlka', 'meaning_vectors_p_vlka_hnsw',
		                    'meaning_vectors_p_vlkb', 'meaning_vectors_p_vlkb_hnsw', 'meaning_vectors_default')`, pid).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(locks, []string{"meaning_vectors_p_vlka", "meaning_vectors_p_vlka_hnsw"}) {
		t.Errorf("selected transaction holds %v, want only VLKA's partition and graph", locks)
	}

	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	workerPID := conn.Conn().PgConn().PID()
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(workCtx, `reindex index public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	t.Cleanup(func() { cancel(); <-done })
	testwait.Until(t, "REINDEX to wait for the search", func() (bool, bool) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("REINDEX finished while the selected search was open: %v", err)
		default:
		}
		var blocked bool
		if err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2::int))`, pid, workerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "REINDEX after the search ends", done)
	done <- err
	if err != nil {
		t.Fatal(err)
	}
}

// TestVectorGraphGate checks the catalog gate and held check across a concurrent graph swap.
// TestCachedVectorWalkDoesNotReadANewGraph checks the actual walk with a reused connection.
func TestVectorGraphGate(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	read := func(tx pgx.Tx, projects []string) bool {
		t.Helper()
		var current bool
		query := `with meaning_vector_graphs as materialized (` + meaningVectorGraphsSQL("$1::text[]") + `) select ` + meaningVectorGraphsGate
		if err := tx.QueryRow(ctx, query, projects).Scan(&current); err != nil {
			t.Fatalf("read graph gate: %v", err)
		}
		return current
	}
	initial := vectorPartsTx(t, db)
	if !read(initial, []string{"VLKA", "VLKB"}) || !meaningVectorGraphsHeld(ctx, initial, []string{"VLKA", "VLKB"}) {
		t.Fatal("control: both existing graphs must be current before a rebuild")
	}
	for _, projects := range [][]string{{}, {"MISSING"}, {"VLKA", "MISSING"}} {
		if read(initial, projects) || meaningVectorGraphsHeld(ctx, initial, projects) {
			t.Fatalf("an empty or missing graph set %v passed the gate", projects)
		}
	}
	if err := initial.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	older := vectorPartsTx(t, db)
	if _, err := older.Exec(ctx, `select 1 from pg_class limit 1`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(workCtx, `reindex index concurrently public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	t.Cleanup(func() { cancel(); <-done })
	testwait.Until(t, "concurrent REINDEX to wait for the older snapshot", func() (string, bool) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("concurrent REINDEX ended before the old snapshot was released: %v", err)
		default:
		}
		var phase string
		if err := db.Pool.QueryRow(ctx, `select coalesce((select phase from pg_stat_progress_create_index
			where relid = 'public.meaning_vectors_p_vlka'::regclass), '')`).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		return phase, phase == "waiting for old snapshots"
	})
	search := vectorPartsTx(t, db)
	if _, err := search.Exec(ctx, meaningVectorLocksSQL, []string{"VLKA"}); err != nil {
		t.Fatal(err)
	}
	if !read(search, []string{"VLKA"}) {
		t.Fatal("control: the search must see the original graph before the swap")
	}
	var before uint32
	if err := search.QueryRow(ctx, `select 'public.meaning_vectors_p_vlka_hnsw'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	swapped := testwait.Until(t, "concurrent REINDEX to swap the graph", func() (uint32, bool) {
		var now uint32
		if err := db.Pool.QueryRow(ctx, `select 'public.meaning_vectors_p_vlka_hnsw'::regclass::oid`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, now != before
	})
	gate := read(search, []string{"VLKA"})
	held := meaningVectorGraphsHeld(ctx, search, []string{"VLKA"})
	gateAgain := read(search, []string{"VLKA"})
	var fresh bool
	freshSQL := `with meaning_vector_graphs as materialized (` + meaningVectorGraphsSQL("$1::text[]") + `) select ` + meaningVectorGraphsGate + ` /* fresh */`
	if err := search.QueryRow(ctx, freshSQL, []string{"VLKA"}).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if held || gateAgain || fresh {
		var version, details string
		err := search.QueryRow(ctx, `select current_setting('server_version'), concat_ws(' ',
		  x.oid, to_regclass(format('public.%I', x.relname))::oid,
		  x.relfilenode, pg_relation_filenode(x.oid),
		  c.relfilenode, pg_relation_filenode(c.oid))
		  from pg_class c join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		 where c.oid = 'public.meaning_vectors_p_vlka'::regclass`).Scan(&version, &details)
		t.Errorf("the search accepted a graph swapped in after its snapshot: gate=%t held=%t repeated=%t fresh=%t before=%d swapped=%d PostgreSQL=%s catalog=%s error=%v",
			gate, held, gateAgain, fresh, before, swapped, version, details, err)
	}
	if gate {
		t.Log("the first repeat of the standalone gate returned true; the cached-walk test checks the search's actual statement")
	}
	if !read(search, []string{"VLKB"}) || !meaningVectorGraphsHeld(ctx, search, []string{"VLKB"}) {
		t.Error("the unchanged project's graph must remain current")
	}
	if read(search, []string{"VLKA", "VLKB"}) || meaningVectorGraphsHeld(ctx, search, []string{"VLKA", "VLKB"}) {
		t.Error("a set containing a replaced graph and a current graph passed the gate")
	}
	if err := search.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "concurrent REINDEX after the search ends", done)
	done <- err
	if err != nil {
		t.Fatal(err)
	}
}

// TestCachedVectorWalkDoesNotReadANewGraph primes the statement on a pooled connection in an
// earlier transaction, then starts one search transaction after REINDEX validation and executes
// the same gated walk once after the swap. A false gate must return no rows. If a cached plan
// keeps the gate true, the search must not have opened the replacement graph.
func TestCachedVectorWalkDoesNotReadANewGraph(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors
		(project_key, kind, id, owner_id, model, embedding)
		values ('VLKA', 'issue', 'probe', 'probe', 'test',
		  ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536))`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	pid := conn.Conn().PgConn().PID()
	locked := func(oid uint32) bool {
		t.Helper()
		var held bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = $2::oid and granted)`,
			pid, oid).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	walkSQL := `with meaning_vector_graphs as materialized (` + meaningVectorGraphsSQL("$1::text[]") + `),
probe_walk as materialized (
 select v.id from public.meaning_vectors v
 where ` + meaningVectorGraphsGate + ` and v.project_key = any($1::text[]) and v.kind = 'issue'
 order by v.embedding_prefix <=> ('[' || array_to_string(array_fill(0.01::real, array[1024]), ',') || ']')::halfvec(1024)
 limit 1)
select ` + meaningVectorGraphsGate + `, array(select id from probe_walk)`
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan; set local enable_seqscan = off; set local enable_sort = off`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	walk := func(tx pgx.Tx) (bool, []string) {
		t.Helper()
		var gate bool
		var ids []string
		if err := tx.QueryRow(ctx, walkSQL, []string{"VLKA"}).Scan(&gate, &ids); err != nil {
			t.Fatalf("run the gated walk: %v", err)
		}
		return gate, ids
	}
	warm := begin()
	if gate, ids := walk(warm); !gate || !slices.Equal(ids, []string{"probe"}) {
		t.Fatalf("control: before the rebuild the graph walk answered gate=%t ids=%v", gate, ids)
	}
	var plan []byte
	if err := warm.QueryRow(ctx, "explain (format json) "+walkSQL, []string{"VLKA"}).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plan), `"Index Name": "meaning_vectors_p_vlka_hnsw"`) {
		t.Fatalf("control: the fixture did not plan a graph walk: %s", plan)
	}
	var prepared int
	if err := warm.QueryRow(ctx, `select count(*) from pg_prepared_statements where statement = $1`, walkSQL).Scan(&prepared); err != nil || prepared != 1 {
		t.Fatalf("the connection has %d prepared copies of the walk, want one: %v", prepared, err)
	}
	var warmGraph uint32
	if err := warm.QueryRow(ctx, `select 'public.meaning_vectors_p_vlka_hnsw'::regclass::oid`).Scan(&warmGraph); err != nil {
		t.Fatal(err)
	}
	if !locked(warmGraph) {
		t.Fatal("control: the lock observer did not find the graph the warm walk opened")
	}
	if err := warm.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	older := vectorPartsTx(t, db)
	if _, err := older.Exec(ctx, `select 1 from pg_class limit 1`); err != nil {
		t.Fatal(err)
	}
	rebuild, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rebuild.Release)
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := rebuild.Exec(workCtx, `reindex index concurrently public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	t.Cleanup(func() { cancel(); <-done })
	testwait.Until(t, "concurrent REINDEX to finish validation", func() (string, bool) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("REINDEX ended while the older snapshot was open: %v", err)
		default:
		}
		var phase string
		if err := db.Pool.QueryRow(ctx, `select coalesce((select phase from pg_stat_progress_create_index
			where relid = 'public.meaning_vectors_p_vlka'::regclass), '')`).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		return phase, phase == "waiting for old snapshots"
	})
	search := begin()
	if _, err := search.Exec(ctx, meaningVectorLocksSQL, []string{"VLKA"}); err != nil {
		t.Fatal(err)
	}
	var old uint32
	if err := search.QueryRow(ctx, `select 'public.meaning_vectors_p_vlka_hnsw'::regclass::oid`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	replacement := testwait.Until(t, "REINDEX to replace the graph", func() (uint32, bool) {
		var oid uint32
		if err := db.Pool.QueryRow(ctx, `select 'public.meaning_vectors_p_vlka_hnsw'::regclass::oid`).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid, oid != old
	})
	gate, ids := walk(search)
	replacementLocked := locked(replacement)
	t.Logf("cached walk after swap: old=%d replacement=%d gate=%t rows=%v replacement_locked=%t",
		old, replacement, gate, ids, replacementLocked)
	if !gate && len(ids) != 0 {
		t.Errorf("a closed gate returned %v", ids)
	}
	if gate && replacementLocked {
		t.Errorf("an open gate acquired the replacement graph %d; snapshot named %d", replacement, old)
	}
	if meaningVectorGraphsHeld(ctx, search, []string{"VLKA"}) {
		t.Error("the post-walk check accepted the replaced graph")
	}
	if err := search.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "concurrent REINDEX after the cached walk", done)
	done <- err
	if err != nil {
		t.Fatal(err)
	}
}

// TestVectorArmCandidatesRunsItsGeneratedWalk executes a test-only arm with a second arm's
// parameters bound but unused. It checks the graph gate, exact read, source freshness and rerank.
func TestVectorArmCandidatesRunsItsGeneratedWalk(t *testing.T) {
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	near := embed.Literal(angledVector(0.99, 2))
	far := embed.Literal(angledVector(0.8, 3))
	stale := embed.Literal(angledVector(1, 4))
	if _, err := db.Pool.Exec(ctx, `insert into public.embeddings
		(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		values ('issue', 'near', 'near', 'same', 'same', 'test', $1::vector),
		       ('issue', 'far', 'far', 'same', 'same', 'test', $2::vector),
		       ('issue', 'stale', 'stale', 'new', 'old', 'test', $3::vector)`, near, far, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'VLKA', kind, id, id, model, embedding::halfvec(1536)
		  from public.embeddings where kind = 'issue' and id in ('near', 'far', 'stale')`); err != nil {
		t.Fatal(err)
	}
	arm := &meaningVectorArmKind{
		name: "probe", kind: "issue", selection: "v.id",
		live: func(string) string { return "true" }, readable: "true",
		filters:    func(searchWindow) string { return "" },
		projection: "probe_rows as (select id, distance from probe_candidates)\n",
	}
	other := &meaningVectorArmKind{name: "other", kind: "issue"}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{arm, other}
	t.Cleanup(func() { meaningVectorArmKinds = saved })
	params := meaningVectorParams{first: 12}
	query := `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(params) + searchMeaningVectorArm(arm, searchSince, 1, params) +
		`select coalesce(array_agg(id order by distance), '{}') from probe_rows`
	arguments := []any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", "test",
		[]string{"VLKA"}, []string{}, []string{}, []string{}, false}
	run := func() []string {
		t.Helper()
		var ids []string
		if err := db.Pool.QueryRow(ctx, query, arguments...).Scan(&ids); err != nil {
			t.Fatalf("run generated vector arm: %v", err)
		}
		return ids
	}
	if got := run(); !slices.Equal(got, []string{"near", "far"}) {
		t.Fatalf("the walk returned %v, want near then far and no stale source", got)
	}
	arguments[11] = []string{"VLKA", "MISSING"}
	if got := run(); len(got) != 0 {
		t.Errorf("a walk with a missing graph returned %v, want no rows", got)
	}
	arguments[11], arguments[12] = []string{}, []string{"VLKA"}
	if got := run(); !slices.Equal(got, []string{"near", "far"}) {
		t.Errorf("the exact read returned %v, want near then far and no stale source", got)
	}
}
