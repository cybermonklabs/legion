package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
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
	testcleanup.Add(t, conn.Release)
	workerPID := conn.Conn().PgConn().PID()
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(workCtx, `reindex index public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	testcleanup.Add(t, func() { cancel(); testwait.Receive(t, "the cancelled REINDEX to end at cleanup", done) })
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
	testcleanup.Add(t, conn.Release)
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(workCtx, `reindex index concurrently public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	testcleanup.Add(t, func() { cancel(); testwait.Receive(t, "the cancelled concurrent REINDEX to end at cleanup", done) })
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
	testcleanup.Add(t, conn.Release)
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
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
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
	testcleanup.Add(t, rebuild.Release)
	workCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := rebuild.Exec(workCtx, `reindex index concurrently public.meaning_vectors_p_vlka_hnsw`)
		done <- err
	}()
	testcleanup.Add(t, func() { cancel(); testwait.Receive(t, "the cancelled concurrent REINDEX to end at cleanup", done) })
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
	// Not parallel: it replaces the package variables meaningVectorArmKinds and searchWindowLimit,
	// which every search statement of the package reads.
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	near := embed.Literal(angledVector(0.99, 2))
	far := embed.Literal(angledVector(0.8, 3))
	stale := embed.Literal(angledVector(1, 4))
	// wide's first 1,024 dimensions point where the query does, and the rest of it does not, so it
	// is the nearest window by the prefix the walk orders by and the farther by the full vector the
	// candidates keep: cosine 1 and 0.6 against narrow's 0.9 and 0.9.
	wideVector := make([]float32, embed.Dimension)
	wideVector[0], wideVector[1500] = 0.6, 0.8
	wide := embed.Literal(wideVector)
	narrow := embed.Literal(angledVector(0.9, 5))
	if _, err := db.Pool.Exec(ctx, `insert into public.embeddings
		(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		values ('issue', 'near', 'near', 'same', 'same', 'test', $1::vector),
		       ('issue', 'far', 'far', 'same', 'same', 'test', $2::vector),
		       ('issue', 'stale', 'stale', 'new', 'old', 'test', $3::vector),
		       ('issue', 'wide', 'wide', 'same', 'same', 'test', $4::vector),
		       ('issue', 'narrow', 'narrow', 'same', 'same', 'test', $5::vector)`, near, far, stale, wide, narrow); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select case when id in ('wide', 'narrow') then 'VLKB' else 'VLKA' end, kind, id, id, model, embedding::halfvec(1536)
		  from public.embeddings where kind = 'issue' and id in ('near', 'far', 'stale', 'wide', 'narrow')`); err != nil {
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
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	params := meaningVectorParams{first: 12}
	statement := func() string {
		return `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(params) + searchMeaningVectorArm(arm, searchSince, 1, params) +
			`select coalesce(array_agg(id order by distance), '{}') from probe_rows`
	}
	query := statement()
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

	// The rerank: with one candidate kept, the walk of VLKB must keep narrow, the nearer by the full
	// vector, and not wide, the nearer by the prefix the walk orders by.
	limit := searchWindowLimit
	searchWindowLimit = "limit 1"
	testcleanup.Add(t, func() { searchWindowLimit = limit })
	query = statement()
	arguments[11], arguments[12] = []string{"VLKB"}, []string{}
	if got := run(); !slices.Equal(got, []string{"narrow"}) {
		t.Errorf("the rerank kept %v, want narrow, the nearer window by the full vector", got)
	}
}

// TestAKeywordCandidatesOwnWindowsGiveWayOnlyToAnArmThatReachesIt holds the own-window legs' test
// of a candidate whose windows give way to its kind's vector arm (meaningVectorReached,
// meaningVectorNoProjectReached): a candidate of a walked project while the walks start, or of a
// project read exactly, and a candidate of no project only where the statement reads the rows of no
// project. A walked project whose graph check fails keeps its own windows.
func TestAKeywordCandidatesOwnWindowsGiveWayOnlyToAnArmThatReachesIt(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which every search
	// statement of the package reads.
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	arm := &meaningVectorArmKind{name: "probe", kind: "issue"}
	other := &meaningVectorArmKind{name: "other", kind: "issue"}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{arm, other}
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	p := meaningVectorParams{first: 1}
	query := `with ` + meaningVectorGraphs(p) + `candidates(project) as (values ('VLKA'::text), ('VLKB'), ('OTHER'), (null))
select coalesce(project, '(none)'), ` + meaningVectorReached(arm, "project", p) + `, ` + meaningVectorNoProjectReached("project", p) + `
  from candidates`
	read := func(walked, exact []string, noProject bool) (reached, noProjectReached map[string]bool) {
		t.Helper()
		rows, err := db.Pool.Query(ctx, query, walked, exact, []string{}, []string{}, noProject)
		if err != nil {
			t.Fatalf("read the give-way rule: %v", err)
		}
		reached, noProjectReached = map[string]bool{}, map[string]bool{}
		var project string
		var byArm, byNoProject bool
		if _, err := pgx.ForEachRow(rows, []any{&project, &byArm, &byNoProject}, func() error {
			reached[project], noProjectReached[project] = byArm, byNoProject
			return nil
		}); err != nil {
			t.Fatalf("read the give-way rule: %v", err)
		}
		return reached, noProjectReached
	}
	reached, noProject := read([]string{"VLKA"}, []string{"VLKB"}, false)
	if want := map[string]bool{"VLKA": true, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with VLKA walked and VLKB read exactly, candidates gave way as %v, want %v", reached, want)
	}
	if slices.Contains(slices.Collect(maps.Values(noProject)), true) {
		t.Errorf("with no read of the rows of no project, candidates gave way to it as %v", noProject)
	}
	reached, _ = read([]string{"VLKA", "MISSING"}, []string{"VLKB"}, false)
	if want := map[string]bool{"VLKA": false, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with the walks' graph check failing, candidates gave way as %v, want %v: a walk that does not start reaches nothing", reached, want)
	}
	reached, noProject = read([]string{}, []string{}, true)
	if want := map[string]bool{"VLKA": false, "VLKB": false, "OTHER": false, "(none)": true}; !maps.Equal(noProject, want) {
		t.Errorf("with the rows of no project read, candidates gave way to that read as %v, want %v", noProject, want)
	}
	if slices.Contains(slices.Collect(maps.Values(reached)), true) {
		t.Errorf("with no project walked or read exactly, candidates gave way as %v", reached)
	}
}

// TestVectorReachChoosesWhereEachArmWalksReadsExactlyOrSkips holds the reach (meaningVectorReachOf,
// store.ReadMeaningVectorReach): an arm reads a project exactly where its partition holds at most
// the exact bound's copies of the kind; above it, it walks the project's graph only where the graph
// is valid, ready and live, a prewarm record names its current files in the epoch of the server's
// start, and the process may walk it; and it skips the project otherwise. The projects are the ones
// the search reads and its caller may read, and the rows of no project are read only by a search
// that names no project, ranking an arm with such a read.
func TestVectorReachChoosesWhereEachArmWalksReadsExactlyOrSkips(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which the reach reads.
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	// One issue copy in VLKA and two in VLKB, against an exact bound of one: VLKA is read exactly
	// and VLKB needs its graph. No comment copy anywhere, so the comment arm reads both exactly.
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select v.project, 'issue', v.id, v.id, 'test',
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536)
		  from (values ('VLKA', 'a1'), ('VLKB', 'b1'), ('VLKB', 'b2')) v(project, id)`); err != nil {
		t.Fatal(err)
	}
	issues := &meaningVectorArmKind{name: "probe_issue", kind: "issue", search: searchIssueKind}
	comments := &meaningVectorArmKind{name: "probe_comment", kind: "comment_block", search: searchCommentKind, none: &meaningVectorNoProjectRead{}}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{issues, comments}
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	search := func(change func(*searchParameters)) searchParameters {
		parameters := searchParameters{viewer: model.Viewer{Sees: []string{"VLKA", "VLKB"}}}
		if change != nil {
			change(&parameters)
		}
		return parameters
	}
	reachOf := func(parameters searchParameters, walkable bool) meaningVectorReach {
		t.Helper()
		reach, err := meaningVectorReachOf(ctx, db.Pool, parameters, 1, func(string) bool { return walkable })
		if err != nil {
			t.Fatalf("read the reach: %v", err)
		}
		return reach
	}
	equal := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, want %#v", what, got, want)
		}
	}

	cold := reachOf(search(nil), true)
	equal("with no prewarm record, the issue arm's exact projects", cold.exact[searchIssueKind], []string{"VLKA"})
	equal("with no prewarm record, the issue arm's skipped projects", cold.skipped[searchIssueKind], []string{"VLKB"})
	equal("with no prewarm record, the walked projects", cold.walked, map[int][]string(nil))
	equal("the comment arm's exact projects", cold.exact[searchCommentKind], []string{"VLKA", "VLKB"})
	equal("a search of every project reads the rows of no project", cold.noProject, true)
	equal("the arguments, in the arms' order", cold.arguments(), []any{[]string{}, []string{"VLKA"}, []string{}, []string{"VLKA", "VLKB"}, true})

	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors_residency_epochs (epoch, server_started)
		values (gen_random_uuid(), pg_postmaster_start_time())`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors_residency
		(partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
		select c.oid, pg_relation_filenode(c.oid), x.oid, pg_relation_filenode(x.oid), e.epoch, now()
		  from pg_class c join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		  cross join public.meaning_vectors_residency_epochs e
		 where c.oid = 'public.meaning_vectors_p_vlkb'::regclass`); err != nil {
		t.Fatal(err)
	}
	warm := reachOf(search(nil), true)
	equal("with VLKB's graph recorded, the walked projects", warm.walked, map[int][]string{searchIssueKind: {"VLKB"}})
	equal("with VLKB's graph recorded, the skipped projects", warm.skipped, map[int][]string(nil))
	equal("the projects the gate reads", warm.walkedProjects(), []string{"VLKB"})
	equal("a process that may not walk VLKB skips it", reachOf(search(nil), false).skipped, map[int][]string{searchIssueKind: {"VLKB"}})
	// Each part of the record must still match: the epoch of the server's current start, the epoch
	// the record names, and the partition's current file. A change to one skips VLKB, and undoing it
	// walks VLKB again.
	for _, guard := range []struct{ what, change, undo string }{
		{"an epoch of an earlier server start",
			`update public.meaning_vectors_residency_epochs set server_started = server_started - interval '1 hour'`,
			`update public.meaning_vectors_residency_epochs set server_started = pg_postmaster_start_time()`},
		{"a record of another epoch",
			`update public.meaning_vectors_residency set epoch = gen_random_uuid()`,
			`update public.meaning_vectors_residency set epoch = (select epoch from public.meaning_vectors_residency_epochs)`},
		{"a record of another partition file",
			`update public.meaning_vectors_residency set partition_filenode = 0`,
			`update public.meaning_vectors_residency set partition_filenode = pg_relation_filenode(partition_oid)`},
	} {
		if _, err := db.Pool.Exec(ctx, guard.change); err != nil {
			t.Fatal(err)
		}
		equal("with "+guard.what+", the skipped projects", reachOf(search(nil), true).skipped, map[int][]string{searchIssueKind: {"VLKB"}})
		if _, err := db.Pool.Exec(ctx, guard.undo); err != nil {
			t.Fatal(err)
		}
		equal("with "+guard.what+" undone, the walked projects", reachOf(search(nil), true).walked, map[int][]string{searchIssueKind: {"VLKB"}})
	}

	tx := vectorPartsTx(t, db)
	equal("a reach that skips a project is partial", cold.partial(ctx, tx), true)
	equal("a reach whose read failed is partial", meaningVectorReach{failed: true}.partial(ctx, tx), true)
	equal("a reach whose walked graph is held is whole", warm.partial(ctx, tx), false)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Pool.Exec(ctx, `reindex index public.meaning_vectors_p_vlkb_hnsw`); err != nil {
		t.Fatal(err)
	}
	equal("a graph rebuilt since its record is skipped", reachOf(search(nil), true).skipped, map[int][]string{searchIssueKind: {"VLKB"}})

	one := reachOf(search(func(p *searchParameters) { p.project = "VLKA" }), true)
	equal("a search of one project reads only it", one.exact, map[int][]string{searchIssueKind: {"VLKA"}, searchCommentKind: {"VLKA"}})
	equal("a search of one project reads no rows of no project", one.noProject, false)
	several := reachOf(search(func(p *searchParameters) {
		p.projects, p.viewer.Sees = []string{"VLKB", "VLKA"}, []string{"VLKA"}
	}), true)
	equal("a search of several projects reads only those its caller may read", several.exact, map[int][]string{searchIssueKind: {"VLKA"}, searchCommentKind: {"VLKA"}})
	equal("a search of several projects reads no rows of no project", several.noProject, false)
	unread := reachOf(search(func(p *searchParameters) { p.viewer.Sees = nil }), true)
	equal("a caller who may read no project reaches no project", unread.exact, map[int][]string(nil))
	everything := reachOf(search(func(p *searchParameters) { p.viewer = model.Viewer{All: true} }), true)
	if !slices.Contains(everything.exact[searchIssueKind], "VLKA") || !slices.Contains(everything.skipped[searchIssueKind], "VLKB") || !everything.noProject {
		t.Errorf("a caller who reads every project reached %#v, want VLKA read exactly, VLKB skipped and the rows of no project", everything)
	}

	withoutComments := reachOf(search(func(p *searchParameters) { p.kinds = 1 << searchCommentKind }), true)
	equal("a set that leaves comments out reaches nothing through the comment arm", withoutComments.exact[searchCommentKind], []string(nil))
	equal("a set that leaves comments out reads no rows of no project", withoutComments.noProject, false)
	issuesAlone := reachOf(search(func(p *searchParameters) { p.kinds = 1<<searchDocumentKind | 1<<searchCommentKind }), true)
	equal("a set that ranks issues and neither documents nor comments reaches through the issue arm", issuesAlone.exact, map[int][]string{searchIssueKind: {"VLKA"}})
	equal("a set that ranks no registered arm's kind runs no arm",
		reachOf(search(func(p *searchParameters) { p.kinds = 1<<searchIssueKind | 1<<searchCommentKind }), true).runs(), false)
	atCut, present := reachOf(search(func(p *searchParameters) { p.versions = &store.TextVersions{} }), true), reachOf(search(nil), true)
	equal("a search at a cut walks the projects a search of the present walks", atCut.walked, present.walked)
	equal("a search at a cut reads exactly the projects a search of the present reads exactly", atCut.exact, present.exact)
	equal("a search at a cut skips the projects a search of the present skips", atCut.skipped, present.skipped)
	equal("a search at a cut reads the rows of no project as a search of the present does", atCut.noProject, present.noProject)
}

// TestExplainSearchBindsTheProjectChoiceOfTheArmsItRanks holds ExplainSearch's meaning branch to
// binding its arms' choice of projects (explainSearchReach) after the BM25 read: nothing where the
// set ranks no registered arm's kind, or for keywords alone, and, where the set ranks an arm, the
// arguments it binds without a choice followed by the choice of the arms registered then (each
// arm's walked and exact projects, and the no-project flag). Every arm of this build is in
// meaningVectorArmKinds once the package initializes, so no explain runs with none registered; the
// test swaps probe arms in to see the choice follow the registry. The statement keeps the
// parameters of the arms registered when this process first wrote it (searchStatements), so under
// the probes the explain of a set that ranks one is refused on its argument count, and the test
// reads what it sent from the pool's trace.
func TestExplainSearchBindsTheProjectChoiceOfTheArmsItRanks(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which the explain reads.
	const words = "celestial navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{words: queryVector()}}
	trace := &searchPlanTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: trace})
	ctx := t.Context()
	// A project, so the choice has a project to read exactly.
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "PLAN", "name": "Plan project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project PLAN: status=%d body=%s", response.Code, response.Body.String())
	}
	var projects []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from projects`).Scan(&projects); err != nil || !slices.Contains(projects, "PLAN") {
		t.Fatalf("read the projects: %v %v", projects, err)
	}
	meaning := func(kind string) SearchPlanRequest {
		return SearchPlanRequest{Words: words, Kind: kind, Vector: queryVector(), Embedder: embedder.Identity()}
	}
	keywords := SearchPlanRequest{Words: words, Kind: "issue", KeywordsOnly: true}
	if !slices.Equal(meaningVectorArmKinds, []*meaningVectorArmKind{meaningVectorIssueArm, meaningVectorAskArm, meaningVectorMessageArm, &meaningVectorDocumentArm, &meaningVectorCommentArm}) {
		t.Fatalf("the registered arms are %v, want the issue, ask and message arms, then the vector forms' document and comment arms, in that order, the choice the test is written for", meaningVectorArmKinds)
	}
	// Each explain succeeds, so each binds exactly the parameters its statement holds: a choice where
	// the set ranks an arm every statement holds, and none for documents, whose arm only a vector
	// form holds, which an explain of a server without those arms never answers, or for keywords
	// alone.
	bound := map[string][]any{}
	for name, request := range map[string]SearchPlanRequest{"issues by meaning": meaning("issue"), "documents by meaning": meaning("document"), "issues by keywords": keywords} {
		plan, err := ExplainSearch(ctx, database.Pool, request)
		if err != nil {
			t.Fatalf("control: the explain of %s with the registered arms: %v", name, err)
		}
		bound[name] = plan.Arguments
	}
	// The issue arm reads every project exactly, none holding a copy; the ask, message, document and
	// comment arms are not ranked, so they reach nothing, and nothing reads the rows of no project.
	registered := []any{[]string{}, projects, []string{}, []string{}, []string{}, []string{}, []string{}, []string{}, []string{}, []string{}, false}
	issuesByMeaning := bound["issues by meaning"]
	if len(issuesByMeaning) < len(registered) {
		t.Fatalf("the explain of issues by meaning with the registered arms bound %d arguments, fewer than the registered arms' choice of %d", len(issuesByMeaning), len(registered))
	}
	unchosen := issuesByMeaning[:len(issuesByMeaning)-len(registered)]
	if chosen := issuesByMeaning[len(unchosen):]; !reflect.DeepEqual(chosen, registered) {
		t.Errorf("the explain of issues by meaning with the registered arms ended its arguments with %#v, want the registered arms' choice %#v", chosen, registered)
	}
	issues := &meaningVectorArmKind{name: "probe_issue", kind: "issue", search: searchIssueKind}
	comments := &meaningVectorArmKind{name: "probe_comment", kind: "comment_block", search: searchCommentKind, none: &meaningVectorNoProjectRead{}}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{issues, comments}
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	for name, request := range map[string]SearchPlanRequest{"documents by meaning": meaning("document"), "issues by keywords": keywords} {
		if plan, err := ExplainSearch(ctx, database.Pool, request); err != nil || !reflect.DeepEqual(plan.Arguments, bound[name]) {
			t.Errorf("the explain of %s, a set that ranks no arm or no meaning, bound %#v and answered %v, want what it bound with the registered arms and no error",
				name, plan.Arguments, err)
		}
	}
	mark := trace.mark()
	if _, err := ExplainSearch(ctx, database.Pool, meaning("issue")); err == nil || !strings.Contains(err.Error(), "arguments") {
		t.Fatalf("the explain of issues by meaning with a probe issue arm registered answered %v, want the statement's refusal of the probes' arguments", err)
	}
	var sent []any
	for _, statement := range trace.since(mark) {
		if strings.HasPrefix(statement.sql, "explain (analyze, format json) ") {
			sent = statement.arguments
		}
	}
	// The probe issue arm reads every project exactly; the probe comment arm is not ranked, so it
	// reaches nothing, and nothing reads the rows of no project.
	want := append(slices.Clone(unchosen), []string{}, projects, []string{}, []string{}, false)
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("the explain of issues by meaning with a probe issue arm registered sent %#v, want what it bound before any choice, then the probes' choice: %#v", sent, want)
	}
}

// TestVectorArmsReadEmbeddingsExactlyUntilTheFillRecordsDone holds the arms' source rule: until
// meaning_vectors_fill has recorded itself done (meaningVectorsFilled), an arm reads every project
// the search reads exactly (meaningVectorReachBeforeFill), from embeddings
// (meaningVectorParams.beforeFill), so it finds a vector meaning_vectors lacks, as one written
// before migration 20261212052520 is lacking until the fill copies it; once the record reads done,
// the arm reads meaning_vectors.
func TestVectorArmsReadEmbeddingsExactlyUntilTheFillRecordsDone(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which the arms read.
	const earlierTitle, laterTitle = "Sextant calibration log", "Chronometer winding log"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(earlierTitle, ""): angledVector(0.95, 2),
		issueEmbeddingText(laterTitle, ""):   angledVector(0.9, 3),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	ctx := t.Context()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "VLKA", "name": "Vector A",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VLKA: status=%d body=%s", response.Code, response.Body.String())
	}
	// The fill's record is set not done before the issues are created: each create's related-item
	// check reads the record (meaningVectorsFilled), and a done answer, once read, is kept for the
	// server's life (fillRecordRead.done).
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set done = false`); err != nil {
		t.Fatal(err)
	}
	earlier := createSearchIssue(t, handler, "VLKA", earlierTitle, "")
	later := createSearchIssue(t, handler, "VLKA", laterTitle, "")
	processAllPending(t, database, embedder)
	// earlier's copy is taken out of meaning_vectors, as a vector written before the migration has
	// none until the fill copies it.
	if _, err := database.Pool.Exec(ctx, `delete from public.meaning_vectors where kind = 'issue' and id = $1`, earlier); err != nil {
		t.Fatal(err)
	}
	var vectors, copies []string
	if err := database.Pool.QueryRow(ctx, `select
		  coalesce((select array_agg(id order by id) from public.embeddings where kind = 'issue' and embedding is not null), '{}'),
		  coalesce((select array_agg(id order by id) from public.meaning_vectors where kind = 'issue'), '{}')`).Scan(&vectors, &copies); err != nil {
		t.Fatal(err)
	}
	if want := []string{earlier, later}; !slices.Equal(vectors, slices.Sorted(slices.Values(want))) || !slices.Equal(copies, []string{later}) {
		t.Fatalf("fixture: embeddings holds %v and meaning_vectors %v, want both vectors and only %s's copy", vectors, copies, later)
	}
	arm := &meaningVectorArmKind{
		name: "probe", kind: "issue", search: searchIssueKind, selection: "v.id",
		live: func(string) string { return "true" }, readable: "true",
		filters:    func(searchWindow) string { return "" },
		projection: "probe_rows as (select id, distance from probe_candidates)\n",
	}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{arm}
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	parameters := searchParameters{viewer: model.Viewer{Sees: []string{"VLKA"}}}
	statement := func(beforeFill bool, reach meaningVectorReach) (string, []any) {
		p := meaningVectorParams{first: 12, beforeFill: beforeFill}
		return `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(p) + searchMeaningVectorArm(arm, searchSince, 1, p) +
				`select coalesce(array_agg(id order by distance), '{}') from probe_rows`,
			append([]any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", embedder.Identity()}, reach.arguments()...)
	}
	read := func(beforeFill bool, reach meaningVectorReach) []string {
		t.Helper()
		query, arguments := statement(beforeFill, reach)
		var ids []string
		if err := database.Pool.QueryRow(ctx, query, arguments...).Scan(&ids); err != nil {
			t.Fatalf("run the arm: %v", err)
		}
		return ids
	}
	// plan is the plan of query with every sequential scan and sort priced off, so the planner takes
	// any index that can serve an order.
	plan := func(query string, arguments ...any) string {
		t.Helper()
		tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_sort = off`); err != nil {
			t.Fatal(err)
		}
		var explained []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+query, arguments...).Scan(&explained); err != nil {
			t.Fatalf("explain: %v", err)
		}
		return string(explained)
	}
	const issueGraph = `"Index Name": "embeddings_cosine_issue"`

	if served.meaningVectorsFilled(ctx) {
		t.Fatal("the server read the fill done before it recorded done")
	}
	before, err := meaningVectorReachBeforeFill(ctx, database.Pool, parameters)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.exact, map[int][]string{searchIssueKind: {"VLKA"}}) || before.walked != nil || before.skipped != nil {
		t.Errorf("before the fill the reach is %#v, want VLKA read exactly and nothing walked or skipped", before)
	}
	if got := read(true, before); !slices.Equal(got, []string{earlier, later}) {
		t.Errorf("the exact read before the fill found %v, want %s then %s: %s's vector is in embeddings alone", got, earlier, later, earlier)
	}
	// The control: a read of the issues' vectors ordered by the bare distance takes the issue graph.
	if control := plan(`select id from public.embeddings where kind = 'issue' and embedding is not null order by embedding <=> $1::vector limit 10`,
		embed.Literal(queryVector())); !strings.Contains(control, issueGraph) {
		t.Fatalf("control: an ordered read of the issues' vectors did not take the issue graph, so the plan check sees nothing: %s", control)
	}
	if query, arguments := statement(true, before); strings.Contains(plan(query, arguments...), issueGraph) {
		t.Errorf("the exact read before the fill is served by the issue graph, an approximate walk")
	}

	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set done = true`); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server to read the fill's record done", func() (bool, bool) {
		filled := served.meaningVectorsFilled(ctx)
		return filled, filled
	})
	after, err := meaningVectorReachOf(ctx, database.Pool, parameters, store.MeaningVectorExactWindows, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if got := read(false, after); !slices.Equal(got, []string{later}) {
		t.Errorf("the exact read after the fill found %v, want only %s: it reads meaning_vectors", got, later)
	}
}

// TestAnArmThatAsksReadsAnUnwalkableProjectExactly holds the per-arm choice of the reach
// (meaningVectorArmKind.exactWhenUnwalkable): an arm registered with it reads exactly a project
// above the exact bound whose graph may not be walked, where an arm without it skips that project
// and leaves the search degraded. Both arms read the same project's copies: first with no prewarm
// record, then with one the process may not walk.
func TestAnArmThatAsksReadsAnUnwalkableProjectExactly(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which the reach reads.
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	// Two issue copies in VLKB, against an exact bound of one.
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'VLKB', 'issue', v.id, v.id, 'test',
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536)
		  from (values ('b1'), ('b2')) v(id)`); err != nil {
		t.Fatal(err)
	}
	skips := &meaningVectorArmKind{name: "probe_skip", kind: "issue", search: searchIssueKind}
	reads := &meaningVectorArmKind{name: "probe_exact", kind: "issue", search: searchAskKind, exactWhenUnwalkable: true}
	saved := meaningVectorArmKinds
	testcleanup.Add(t, func() { meaningVectorArmKinds = saved })
	parameters := searchParameters{viewer: model.Viewer{Sees: []string{"VLKB"}}}
	reachOf := func(arms []*meaningVectorArmKind, walkable bool) meaningVectorReach {
		t.Helper()
		meaningVectorArmKinds = arms
		reach, err := meaningVectorReachOf(ctx, db.Pool, parameters, 1, func(string) bool { return walkable })
		if err != nil {
			t.Fatalf("read the reach: %v", err)
		}
		return reach
	}
	tx := vectorPartsTx(t, db)
	check := func(when string, walkable bool) {
		t.Helper()
		both := reachOf([]*meaningVectorArmKind{skips, reads}, walkable)
		if !reflect.DeepEqual(both.exact, map[int][]string{searchAskKind: {"VLKB"}}) || !reflect.DeepEqual(both.skipped, map[int][]string{searchIssueKind: {"VLKB"}}) || both.walked != nil {
			t.Errorf("%s, the reach is %#v, want VLKB read exactly by the arm that asks and skipped by the other", when, both)
		}
		if !both.partial(ctx, tx) {
			t.Errorf("%s, the reach that skips VLKB for one arm is not partial", when)
		}
		alone := reachOf([]*meaningVectorArmKind{reads}, walkable)
		if !reflect.DeepEqual(alone.exact, map[int][]string{searchAskKind: {"VLKB"}}) || alone.skipped != nil || alone.partial(ctx, tx) {
			t.Errorf("%s, the arm that asks, alone, reaches %#v, want VLKB read exactly and a whole answer", when, alone)
		}
	}
	check("with no prewarm record", true)
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors_residency_epochs (epoch, server_started)
		values (gen_random_uuid(), pg_postmaster_start_time())`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors_residency
		(partition_oid, partition_filenode, graph_oid, graph_filenode, epoch, read_at)
		select c.oid, pg_relation_filenode(c.oid), x.oid, pg_relation_filenode(x.oid), e.epoch, now()
		  from pg_class c join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'
		  cross join public.meaning_vectors_residency_epochs e
		 where c.oid = 'public.meaning_vectors_p_vlkb'::regclass`); err != nil {
		t.Fatal(err)
	}
	if walked := reachOf([]*meaningVectorArmKind{skips, reads}, true).walked; !reflect.DeepEqual(walked, map[int][]string{searchIssueKind: {"VLKB"}, searchAskKind: {"VLKB"}}) {
		t.Fatalf("control: with VLKB's graph recorded and walkable, both arms walk it: got %#v", walked)
	}
	check("with a recorded graph this process may not walk", false)
}

// vectorPartsTimedWindows writes issue windows of VLKA with the times they were embedded, and
// their copies, for the tests of an arm at a cut: each name embedded at its time, at its cosine to
// the query on an axis of its own.
func vectorPartsTimedWindows(t *testing.T, db *store.Store, windows []struct {
	id       string
	cosine   float64
	embedded string
}) {
	t.Helper()
	ctx := t.Context()
	for axis, window := range windows {
		if _, err := db.Pool.Exec(ctx, `insert into public.embeddings
			(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
			values ('issue', $1, $1, 'same', 'same', 'test', $2::vector, $3::timestamptz)`,
			window.id, embed.Literal(angledVector(window.cosine, 2+axis)), window.embedded); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'VLKA', kind, id, id, model, embedding::halfvec(1536) from public.embeddings where kind = 'issue' and model = 'test'`); err != nil {
		t.Fatal(err)
	}
}

// vectorPartsProbe registers a test-only arm of the issue kind whose rows the statement reads from
// its CTE source, probe_walk or probe_candidates, and answers the arm, the statement and its
// arguments with walked the projects it walks. The arm's own test at the cut is true; the cut's
// test of the copy's source row (meaningVectorParams.cut) is what the tests hold.
func vectorPartsProbe(t *testing.T, params meaningVectorParams, source string, walked []string) (string, []any) {
	t.Helper()
	arm := &meaningVectorArmKind{
		name: "probe", kind: "issue", selection: "v.id", exactWhenShort: true,
		live: func(string) string { return "true" }, readable: "true",
		filters:    func(searchWindow) string { return "" },
		atCut:      func(string, string) string { return "true" },
		projection: "probe_rows as (select id, distance from " + source + ")\n",
	}
	saved := meaningVectorArmKinds
	meaningVectorArmKinds = []*meaningVectorArmKind{arm}
	t.Cleanup(func() { meaningVectorArmKinds = saved })
	statement := `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(params) + searchMeaningVectorArm(arm, searchSince, 1, params) +
		`select coalesce(array_agg(id order by distance), '{}') from probe_rows`
	return statement, []any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", "test", walked, []string{}, false}
}

// TestAWalkAtACutTestsTheCutInsideItsWalk holds an arm at a cut (meaningVectorParams.cut) to
// testing each copy's source row against the cut inside the walk, before the walk's limit: the
// window nearest the query was embedded after the cut, and a walk of one window per project that
// tested the cut after its limit would hand up that window alone and keep nothing. The walk itself
// (probe_walk) must hold the window embedded before the cut.
func TestAWalkAtACutTestsTheCutInsideItsWalk(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds, which every search
	// statement of the package reads.
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"before", 0.6, "2025-06-01T00:00:00Z"}})
	statement, arguments := vectorPartsProbe(t, meaningVectorParams{first: 12, cut: `'2026-01-01T00:00:00Z'::timestamptz`, perProject: 1},
		"probe_walk", []string{"VLKA"})
	var ids []string
	if err := db.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&ids); err != nil {
		t.Fatalf("run the walk at the cut: %v\n%s", err, statement)
	}
	if !slices.Equal(ids, []string{"before"}) {
		t.Fatalf("the walk at the cut holds %v, want before, the one window embedded at or before the cut", ids)
	}
}

// TestAWalkThatComesBackShortIsReadExactly holds an arm that walks each project alone to its
// limit (meaningVectorParams.perProject) to reading a project exactly where the project's walk came
// back with fewer windows than that limit. The walk is held to one candidate with no iterative
// scan, and that candidate was embedded after the cut, so the walk hands up nothing; the two
// windows embedded before the cut must still be the arm's candidates, each once.
func TestAWalkThatComesBackShortIsReadExactly(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds.
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"early", 0.7, "2025-06-01T00:00:00Z"}, {"earlier", 0.6, "2025-01-01T00:00:00Z"}})
	statement, arguments := vectorPartsProbe(t, meaningVectorParams{first: 12, cut: `'2026-01-01T00:00:00Z'::timestamptz`, perProject: 2},
		"probe_candidates", []string{"VLKA"})
	tx := vectorPartsTx(t, db)
	for _, setting := range []string{"set local hnsw.ef_search = 1", "set local hnsw.iterative_scan = off",
		"set local enable_seqscan = off", "set local enable_sort = off"} {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	var walkedIDs []string
	walkOnly := strings.Replace(statement, "probe_rows as (select id, distance from probe_candidates)", "probe_rows as (select id, distance from probe_walk)", 1)
	if err := tx.QueryRow(t.Context(), walkOnly, arguments...).Scan(&walkedIDs); err != nil {
		t.Fatalf("run the short walk: %v", err)
	}
	if len(walkedIDs) >= 2 {
		t.Fatalf("control: the walk of one candidate handed up %v, want fewer than its limit of 2", walkedIDs)
	}
	var ids []string
	if err := tx.QueryRow(t.Context(), statement, arguments...).Scan(&ids); err != nil {
		t.Fatalf("run the arm: %v\n%s", err, statement)
	}
	if !slices.Equal(ids, []string{"early", "earlier"}) {
		t.Fatalf("the arm whose walk came back short keeps %v, want early then earlier, read exactly", ids)
	}
}

// TestAWalkThatComesBackShortNeedsTheUnlabelledRows is the control of
// TestAWalkThatComesBackShortIsReadExactly's exact read of rows labelled with no project: the same
// fixture, whose rows carry no project_key and whose project_key fill is not done, read by the
// statement written once that fill is done (meaningVectorParams.labelled), which drops the read of
// those rows. The short walk's two windows before the cut are then no candidate, so that test's
// check fails.
func TestAWalkThatComesBackShortNeedsTheUnlabelledRows(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds.
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"early", 0.7, "2025-06-01T00:00:00Z"}, {"earlier", 0.6, "2025-01-01T00:00:00Z"}})
	statement, arguments := vectorPartsProbe(t, meaningVectorParams{first: 12, cut: `'2026-01-01T00:00:00Z'::timestamptz`, perProject: 2, labelled: true},
		"probe_candidates", []string{"VLKA"})
	tx := vectorPartsTx(t, db)
	for _, setting := range []string{"set local hnsw.ef_search = 1", "set local hnsw.iterative_scan = off",
		"set local enable_seqscan = off", "set local enable_sort = off"} {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	if err := tx.QueryRow(t.Context(), statement, arguments...).Scan(&ids); err != nil {
		t.Fatalf("run the arm: %v\n%s", err, statement)
	}
	explaintest.RequireControlFails(t, "the arm whose walk came back short", "written once the project_key fill is done",
		"an exact read that takes the rows labelled with no project from one that does not", nil, func(tb testing.TB) {
			if !slices.Equal(ids, []string{"early", "earlier"}) {
				tb.Errorf("the arm whose walk came back short keeps %v, want early then earlier, read exactly", ids)
			}
		})
}

// TestAnExactReadBeforeTheFillReadsEachUnlabelledRowOnce holds an arm at a cut before the
// project_key fill is done (meaningVectorParams.labelled false), whose exact read also takes the
// rows labelled with no project, to reading each such row once: the row of VLKB, which the arm
// reads exactly, is the exact read's; the row of VLKA, whose walk hands up its copy and its whole
// limit, stays the walk's; and the row of no project stays the read of no project's. The item each
// row stands for, and that item's project at the cut, are a table of the test's, which the arm reads
// (meaningVectorArmKind.projectAtCut). The control drops that test of the item's project: the walk's
// row and the row of no project are then read twice.
func TestAnExactReadBeforeTheFillReadsEachUnlabelledRowOnce(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds.
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `create table vector_parts_items (id text primary key, project text);
		insert into vector_parts_items values ('walked', 'VLKA'), ('exact', 'VLKB'), ('ownerless', null)`); err != nil {
		t.Fatal(err)
	}
	for axis, window := range []struct {
		id     string
		cosine float64
	}{{"walked", 0.9}, {"exact", 0.8}, {"ownerless", 0.7}} {
		if _, err := db.Pool.Exec(ctx, `insert into public.embeddings
			(kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
			values ('issue', $1, $1, 'same', 'same', 'test', $2::vector, '2025-01-01T00:00:00Z')`,
			window.id, embed.Literal(angledVector(window.cosine, 2+axis))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'VLKA', kind, id, id, model, embedding::halfvec(1536) from public.embeddings where kind = 'issue' and id = 'walked'`); err != nil {
		t.Fatal(err)
	}
	var unlabelled int
	if err := db.Pool.QueryRow(ctx, `select count(*) from public.embeddings where kind = 'issue' and project_key is null`).Scan(&unlabelled); err != nil || unlabelled != 3 {
		t.Fatalf("the fixture holds %d rows labelled with no project (%v), want 3", unlabelled, err)
	}
	project := "(select i.project from vector_parts_items i where i.id = e.id)"
	params := meaningVectorParams{first: 12, cut: `'2026-01-01T00:00:00Z'::timestamptz`, perProject: 1}
	read := func(projectAtCut string) []string {
		t.Helper()
		arm := &meaningVectorArmKind{
			name: "probe", kind: "issue", selection: "e.id", exactWhenShort: true,
			live: func(string) string { return "true" }, readable: "true",
			filters:      func(searchWindow) string { return "" },
			atCut:        func(string, string) string { return "true" },
			none:         &meaningVectorNoProjectRead{where: func(string) string { return project + " is null" }},
			projection:   "probe_rows as (select id, distance from probe_candidates)\n",
			projectAtCut: projectAtCut,
		}
		saved := meaningVectorArmKinds
		meaningVectorArmKinds = []*meaningVectorArmKind{arm}
		defer func() { meaningVectorArmKinds = saved }()
		statement := `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(params) + searchMeaningVectorArm(arm, searchSince, 1, params) +
			`select coalesce(array_agg(id order by id), '{}') from probe_rows`
		var ids []string
		if err := vectorPartsTx(t, db).QueryRow(ctx, statement, "", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", "test",
			[]string{"VLKA"}, []string{"VLKB"}, true).Scan(&ids); err != nil {
			t.Fatalf("run the arm: %v\n%s", err, statement)
		}
		return ids
	}
	want := []string{"exact", "ownerless", "walked"}
	check := func(tb testing.TB, ids []string) {
		if !slices.Equal(ids, want) {
			tb.Errorf("the arm reads %v, want each row labelled with no project once: %v", ids, want)
		}
	}
	check(t, read(project))
	dropped := read("")
	explaintest.RequireControlFails(t, "the arm before the project_key fill", "with no test of its item's project on a row labelled with none",
		"an exact read that leaves the walk's and the no-project read's rows to them from one that reads them again", nil, func(tb testing.TB) {
			check(tb, dropped)
		})
}

// TestAFullWalkTakesNoCountAndNoExactRead holds the full branch of the walk-or-exact choice
// (meaningVectorArmKind.exactWhenShort): a walk that hands up its whole limit is used as it is, so
// the completeness test's count never runs (probe_walk_full) and the exact read of the walked
// project (probe_walk_exact) reads no partition. The limit, meaningVectorWalkDepth, is lowered
// below the fixture's three windows; the control raises it past them, so the walk comes back short
// and the count reads the partition.
func TestAFullWalkTakesNoCountAndNoExactRead(t *testing.T) {
	// Not parallel: it replaces the package variables meaningVectorWalkDepth and
	// meaningVectorArmKinds, which every search statement of the package reads.
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"near", 0.9, "2025-01-01T00:00:00Z"}, {"mid", 0.7, "2025-01-01T00:00:00Z"}, {"far", 0.5, "2025-01-01T00:00:00Z"}})
	saved := meaningVectorWalkDepth
	t.Cleanup(func() { meaningVectorWalkDepth = saved })
	explain := func(depth int) json.RawMessage {
		meaningVectorWalkDepth = depth
		statement, arguments := vectorPartsProbe(t, meaningVectorParams{first: 12}, "probe_candidates", []string{"VLKA"})
		tx := vectorPartsTx(t, db)
		for _, setting := range []string{"set local enable_seqscan = off", "set local enable_sort = off"} {
			if _, err := tx.Exec(t.Context(), setting); err != nil {
				t.Fatal(err)
			}
		}
		var raw []byte
		if err := tx.QueryRow(t.Context(), "explain (analyze, format json) "+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the walk of depth %d: %v\n%s", depth, err, statement)
		}
		return explaintest.OnePlan(t, raw)
	}
	check := func(tb testing.TB, plan json.RawMessage) {
		nodes := explaintest.Nodes(t, plan)
		for at, node := range nodes {
			if node.SubplanName != "CTE probe_walk_full" && node.SubplanName != "CTE probe_walk_exact" {
				continue
			}
			for _, child := range explaintest.Subtree(nodes, at) {
				if read := nodes[child]; strings.HasPrefix(read.Relation, "meaning_vectors") && read.Loops > 0 {
					tb.Errorf("a walk that handed up its whole limit still read its partition in %s: %s", node.SubplanName, read.String())
				}
			}
		}
	}
	full := explain(2)
	walked := slices.IndexFunc(explaintest.Nodes(t, full), func(node explaintest.Node) bool { return node.SubplanName == "CTE probe_walk" })
	if walked < 0 || explaintest.Nodes(t, full)[walked].Rows != 2 {
		t.Fatalf("the walk of depth 2 did not hand up 2 windows:\n%s", explaintest.Outline(t, full))
	}
	check(t, full)
	short := explain(10)
	explaintest.RequireControlFails(t, "the probe arm's walk", "the control",
		"a walk used because it handed up its whole limit from one that came back short", short,
		func(tb testing.TB) { check(tb, short) })
}

// TestACompleteShortWalkReadsItsPartitionOnlyInItsCount holds the complete branch of the
// walk-or-exact choice (meaningVectorArmKind.exactWhenShort): the walk of the fixture's three
// windows hands up fewer than meaningVectorWalkDepth, and every one of the three, so the
// completeness test counts at most one row more than the walk handed up (probe_walk_full) and the
// exact read in the walk's place (probe_walk_exact) reads no partition. The control's walk is never
// complete, so the exact read in its place reads the partition.
func TestACompleteShortWalkReadsItsPartitionOnlyInItsCount(t *testing.T) {
	// Not parallel: it replaces the package variable meaningVectorArmKinds.
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"near", 0.9, "2025-01-01T00:00:00Z"}, {"mid", 0.7, "2025-01-01T00:00:00Z"}, {"far", 0.5, "2025-01-01T00:00:00Z"}})
	statement, arguments := vectorPartsProbe(t, meaningVectorParams{first: 12}, "probe_candidates", []string{"VLKA"})
	explain := func(statement string) json.RawMessage {
		tx := vectorPartsTx(t, db)
		for _, setting := range []string{"set local enable_seqscan = off", "set local enable_sort = off"} {
			if _, err := tx.Exec(t.Context(), setting); err != nil {
				t.Fatal(err)
			}
		}
		var raw []byte
		if err := tx.QueryRow(t.Context(), "explain (analyze, format json) "+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the walk: %v\n%s", err, statement)
		}
		return explaintest.OnePlan(t, raw)
	}
	check := func(tb testing.TB, plan json.RawMessage) {
		nodes := explaintest.Nodes(t, plan)
		handed, counted := -1.0, 0.0
		for at, node := range nodes {
			switch node.SubplanName {
			case "CTE probe_walk":
				handed = node.Rows * node.Loops
			case "CTE probe_walk_full", "CTE probe_walk_exact":
				for _, child := range explaintest.Subtree(nodes, at) {
					read := nodes[child]
					if !strings.HasPrefix(read.Relation, "meaning_vectors") || read.Loops == 0 {
						continue
					}
					if node.SubplanName == "CTE probe_walk_exact" {
						tb.Errorf("a complete walk's exact read in its place read its partition: %s", read.String())
					} else {
						counted += read.Rows * read.Loops
					}
				}
			}
		}
		if handed != 3 {
			tb.Fatalf("the walk handed up %g windows, want the fixture's 3", handed)
		}
		if counted > handed+1 {
			tb.Errorf("the completeness test counted %g rows of the partition, want at most %g, one more than the walk's %g", counted, handed+1, handed)
		}
	}
	check(t, explain(statement))
	full := "case when walked.n = " + strconv.Itoa(meaningVectorWalkDepth) + " then true else walked.n = ("
	if !strings.Contains(statement, full) {
		t.Fatalf("the statement holds no completeness test %q", full)
	}
	alwaysShort := explain(strings.Replace(statement, full, "case when false then true else false and walked.n = (", 1))
	explaintest.RequireControlFails(t, "the probe arm's walk", "the control",
		"a walk used because it holds every qualifying row from one read exactly as well", alwaysShort,
		func(tb testing.TB) { check(tb, alwaysShort) })
	var ids []string
	if err := db.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&ids); err != nil {
		t.Fatalf("run the arm: %v", err)
	}
	if !slices.Equal(ids, []string{"near", "mid", "far"}) {
		t.Errorf("the arm whose complete walk was used keeps %v, want near, mid, far", ids)
	}
}

// TestAnUnregisteredArmReadsWhereItsStatementPlacesIt holds searchMeaningVectorArmAt, the arm of a
// kind outside meaningVectorArmKinds bound at parameters its statement chooses, as the
// related-item check's cross-project leg is: it walks the projects at walked and reads the ones at
// exact.
func TestAnUnregisteredArmReadsWhereItsStatementPlacesIt(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"near", 0.99, "2025-06-01T00:00:00Z"}, {"far", 0.6, "2025-06-01T00:00:00Z"}})
	arm := &meaningVectorArmKind{
		name: "leg", kind: "issue", selection: "v.id",
		live: func(string) string { return "true" }, readable: "true",
		filters:    func(searchWindow) string { return "" },
		projection: "leg_rows as (select id, distance from leg_candidates)\n",
	}
	statement := `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
meaning_vector_graphs as materialized (select g.current from (` + meaningVectorGraphsSQL("$12::text[]") + `) g),
` + searchMeaningVectorArmAt(arm, searchSince, 1, 12, 13, 14, meaningVectorParams{}) +
		`select coalesce(array_agg(id order by distance), '{}') from leg_rows`
	for _, bound := range []struct {
		name          string
		walked, exact []string
	}{{"walked", []string{"VLKA"}, []string{}}, {"read exactly", []string{}, []string{"VLKA"}}} {
		var ids []string
		// The arm has no no-project read, so its statement names no $14.
		arguments := []any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", "test", bound.walked, bound.exact}
		if err := db.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&ids); err != nil {
			t.Fatalf("%s: run the unregistered arm: %v\n%s", bound.name, err, statement)
		}
		if !slices.Equal(ids, []string{"near", "far"}) {
			t.Errorf("%s: the unregistered arm read %v, want near then far", bound.name, ids)
		}
	}
}

// TestThePresentArmsWalkEveryWalkedProjectUnderOneLimit holds an arm of the present, the issue,
// ask and message arms' and the document and comment arms', to one walk of every walked project
// under one limit of meaningVectorWalkDepth, with no test of the time a copy was embedded and no
// read of a project whose walk came back short, which only the forms at a cut and of one project
// at a time write.
func TestThePresentArmsWalkEveryWalkedProjectUnderOneLimit(t *testing.T) {
	t.Parallel()
	arm := &meaningVectorArmKind{
		name: "present", kind: "comment_block", selection: "v.id",
		live: func(string) string { return "true" }, readable: "true",
		filters:    func(searchWindow) string { return "" },
		projection: "present_rows as (select id, distance from present_candidates)\n",
	}
	text := searchMeaningVectorArmAt(arm, searchSince, 1, 12, 13, 14, meaningVectorParams{first: 12})
	for _, absent := range []string{"walk_project", "embedded_at", "present_short", "cross join lateral"} {
		if strings.Contains(text, absent) {
			t.Errorf("the present arm names %q, which only the forms at a cut or of one project at a time write:\n%s", absent, text)
		}
	}
	for _, present := range []string{"v.project_key = any($12::text[])", "limit " + strconv.Itoa(meaningVectorWalkDepth),
		"v.project_key = any($13::text[])"} {
		if !strings.Contains(text, present) {
			t.Errorf("the present arm names no %q:\n%s", present, text)
		}
	}
}
