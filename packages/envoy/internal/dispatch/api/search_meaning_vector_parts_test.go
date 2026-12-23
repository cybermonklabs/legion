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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// vectorPartsDatabase gives each test two named project partitions with their real graphs, one of
// each graph kind.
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
	if _, err := db.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from pg_index where indisvalid and indexrelid in
		(select c.oid from pg_class c where c.relname like 'meaning_vectors_p_vlk__%_hnsw')`).Scan(&count); err != nil || count != 2*len(store.MeaningGraphKinds) {
		t.Fatalf("fixture has %d valid graphs, want %d: %v", count, 2*len(store.MeaningGraphKinds), err)
	}
	return db
}

// vectorPartsIssueGraph is VLKA's issue graph, the graph the gate tests rebuild.
const vectorPartsIssueGraph = "public.meaning_vectors_p_vlka_issue_hnsw"

// issueGraphsCurrent is whether the issue graph of every project of projects is the one tx's
// snapshot names, read as a walk's graph check reads it (meaningGraphCurrentSQL), in a statement of
// its own whose comment is note.
func issueGraphsCurrent(t *testing.T, tx pgx.Tx, projects []string, note string) bool {
	t.Helper()
	var current bool
	if err := tx.QueryRow(t.Context(), meaningGraphCurrentSQL("$1::text[]", "issue")+" /* "+note+" */", projects).Scan(&current); err != nil {
		t.Fatalf("read the issue graphs' check: %v", err)
	}
	return current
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
		  and (c.relname like 'meaning_vectors_p_vlk%' or c.relname = 'meaning_vectors_default')`, pid).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	want := []string{"meaning_vectors_p_vlka"}
	for _, kind := range store.MeaningGraphKinds {
		want = append(want, store.MeaningGraphName("meaning_vectors_p_vlka", kind.Key))
	}
	slices.Sort(want)
	if !slices.Equal(locks, want) {
		t.Errorf("selected transaction holds %v, want only VLKA's partition and its graphs %v", locks, want)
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
		_, err := conn.Exec(workCtx, `reindex index `+vectorPartsIssueGraph)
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

// TestVectorGraphGate checks a walk's gate and its graph check (meaningGraphCurrentSQL) across a
// concurrent graph swap. TestCachedVectorWalkDoesNotReadANewGraph checks the actual walk with a
// reused connection.
func TestVectorGraphGate(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	read := func(tx pgx.Tx, projects []string) bool {
		t.Helper()
		var current bool
		query := `with meaning_vector_graphs as materialized (` + meaningGraphCurrentSQL("$1::text[]", "issue") + `) select ` + meaningVectorGraphsGate
		if err := tx.QueryRow(ctx, query, projects).Scan(&current); err != nil {
			t.Fatalf("read graph gate: %v", err)
		}
		return current
	}
	initial := vectorPartsTx(t, db)
	if !read(initial, []string{"VLKA", "VLKB"}) || !issueGraphsCurrent(t, initial, []string{"VLKA", "VLKB"}, "held") {
		t.Fatal("control: both existing graphs must be current before a rebuild")
	}
	for _, projects := range [][]string{{}, {"MISSING"}, {"VLKA", "MISSING"}} {
		if read(initial, projects) || issueGraphsCurrent(t, initial, projects, "held") {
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
		_, err := conn.Exec(workCtx, `reindex index concurrently `+vectorPartsIssueGraph)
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
	if err := search.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	swapped := testwait.Until(t, "concurrent REINDEX to swap the graph", func() (uint32, bool) {
		var now uint32
		if err := db.Pool.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, now != before
	})
	gate := read(search, []string{"VLKA"})
	held := issueGraphsCurrent(t, search, []string{"VLKA"}, "held")
	gateAgain := read(search, []string{"VLKA"})
	fresh := issueGraphsCurrent(t, search, []string{"VLKA"}, "fresh")
	if held || gateAgain || fresh {
		var version, details string
		err := search.QueryRow(ctx, `select current_setting('server_version'), concat_ws(' ',
		  x.oid, to_regclass(format('public.%I', x.relname))::oid,
		  x.relfilenode, pg_relation_filenode(x.oid),
		  c.relfilenode, pg_relation_filenode(c.oid))
		  from pg_class c join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_issue_hnsw'
		 where c.oid = 'public.meaning_vectors_p_vlka'::regclass`).Scan(&version, &details)
		t.Errorf("the search accepted a graph swapped in after its snapshot: gate=%t held=%t repeated=%t fresh=%t before=%d swapped=%d PostgreSQL=%s catalog=%s error=%v",
			gate, held, gateAgain, fresh, before, swapped, version, details, err)
	}
	if gate {
		t.Log("the first repeat of the standalone gate returned true; the cached-walk test checks the search's actual statement")
	}
	if !read(search, []string{"VLKB"}) || !issueGraphsCurrent(t, search, []string{"VLKB"}, "held") {
		t.Error("the unchanged project's graph must remain current")
	}
	if read(search, []string{"VLKA", "VLKB"}) || issueGraphsCurrent(t, search, []string{"VLKA", "VLKB"}, "held") {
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
	walkSQL := `with meaning_vector_graphs as materialized (` + meaningGraphCurrentSQL("$1::text[]", "issue") + `),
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
	if !strings.Contains(string(plan), `"Index Name": "meaning_vectors_p_vlka_issue_hnsw"`) {
		t.Fatalf("control: the fixture did not plan a graph walk: %s", plan)
	}
	var prepared int
	if err := warm.QueryRow(ctx, `select count(*) from pg_prepared_statements where statement = $1`, walkSQL).Scan(&prepared); err != nil || prepared != 1 {
		t.Fatalf("the connection has %d prepared copies of the walk, want one: %v", prepared, err)
	}
	var warmGraph uint32
	if err := warm.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&warmGraph); err != nil {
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
		_, err := rebuild.Exec(workCtx, `reindex index concurrently `+vectorPartsIssueGraph)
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
	if err := search.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	replacement := testwait.Until(t, "REINDEX to replace the graph", func() (uint32, bool) {
		var oid uint32
		if err := db.Pool.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&oid); err != nil {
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
	if issueGraphsCurrent(t, search, []string{"VLKA"}, "held") {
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

// TestTheQueueTakesEachSliceByItsState holds the queue's choice for each slice the reach read
// (meaningQueue.build): a slice read exactly is an exact item; a walked slice is a walk item; a cold
// slice is a cold walk for an arm that reads an unwalkable slice exactly
// (meaningVectorArmKind.exactWhenUnwalkable: the issue, ask and message arms), and is left out,
// marked graph_cold, for the document and comment arms; a missing graph is an exact item for the
// first and left out, marked graph_missing, for the others; and each arm with a read of the rows of
// no project queues that read where the search makes it. The control is a reach that failed: no item
// but the mark reach_failed, and no read of the rows of no project.
func TestTheQueueTakesEachSliceByItsState(t *testing.T) {
	t.Parallel()
	slice := func(arm *meaningVectorArmKind, project string, state store.MeaningReachState) meaningSlice {
		return meaningSlice{arm: arm, project: project, reach: store.MeaningReach{State: state, Copies: 7000}}
	}
	queueOf := func(failed bool) *meaningQueue {
		q := (&server{}).newMeaningQueue(searchParameters{}, meaningVectorArmKinds, nil, true, time.Now().Add(time.Minute), "test", nil)
		var read []meaningSlice
		if !failed {
			for _, arm := range []*meaningVectorArmKind{meaningVectorIssueArm, &meaningVectorDocumentArm} {
				read = append(read, slice(arm, "EXAC", store.MeaningReachExact), slice(arm, "WALK", store.MeaningReachWalked),
					slice(arm, "COLD", store.MeaningReachCold), slice(arm, "MISS", store.MeaningReachMissing))
			}
		}
		q.build(read, failed)
		return q
	}
	describe := func(q *meaningQueue) []string {
		var items []string
		for _, item := range q.shared {
			described := meaningItemMarker[item.kind] + " " + item.arm.graph.Key + " " + item.project
			if item.cold {
				described += " cold"
			}
			items = append(items, described)
		}
		slices.Sort(items)
		return items
	}
	q := queueOf(false)
	want := []string{"exact document EXAC", "exact issue EXAC", "exact issue MISS", "none ask ", "none comment ", "walk document WALK", "walk issue COLD cold", "walk issue WALK"}
	if got := describe(q); !slices.Equal(got, want) {
		t.Errorf("the queue holds %q, want %q", got, want)
	}
	if got := q.degraded(); !slices.Equal(got, []string{searchCauseGraphCold, searchCauseGraphMissing}) {
		t.Errorf("the queue marked %q, want the document arm's cold and missing slices", got)
	}
	failed := queueOf(true)
	if got := describe(failed); len(got) != 0 || !slices.Equal(failed.degraded(), []string{searchCauseReachFailed}) {
		t.Errorf("control: a queue whose reach failed holds %q marked %q, want nothing marked %s", got, failed.degraded(), searchCauseReachFailed)
	}
}

// TestTheReachReadsTheProjectsItsSearchReads holds the projects a search's reach reads
// (meaningVectorReadProjects) to the ones the search names and its caller may read, every project
// for a caller of every project, and the rows of no project (meaningVectorReadsNoProject) to a search
// that names no project and ranks a kind whose arm has such a read: asks or comments. The control is
// a search of every project leaving out both, which reads none.
func TestTheReachReadsTheProjectsItsSearchReads(t *testing.T) {
	t.Parallel()
	search := func(change func(*searchParameters)) searchParameters {
		parameters := searchParameters{viewer: model.Viewer{Sees: []string{"VLKA", "VLKB"}}}
		if change != nil {
			change(&parameters)
		}
		return parameters
	}
	equal := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, want %#v", what, got, want)
		}
	}
	every := search(nil)
	equal("a search of every project reads the projects its caller may read", meaningVectorReadProjects(every), []string{"VLKA", "VLKB"})
	equal("a search of every project reads the rows of no project", meaningVectorReadsNoProject(every), true)
	one := search(func(p *searchParameters) { p.project = "VLKA" })
	equal("a search of one project reads only it", meaningVectorReadProjects(one), []string{"VLKA"})
	equal("a search of one project reads no rows of no project", meaningVectorReadsNoProject(one), false)
	several := search(func(p *searchParameters) { p.projects, p.viewer.Sees = []string{"VLKB", "VLKA"}, []string{"VLKA"} })
	equal("a search of several projects reads only those its caller may read", meaningVectorReadProjects(several), []string{"VLKA"})
	equal("a search of several projects reads no rows of no project", meaningVectorReadsNoProject(several), false)
	equal("a caller who may read no project reaches no project", meaningVectorReadProjects(search(func(p *searchParameters) { p.viewer.Sees = nil })), []string{})
	equal("a caller who reads every project reads every project", meaningVectorReadProjects(search(func(p *searchParameters) { p.viewer = model.Viewer{All: true} })), []string(nil))
	equal("a search leaving out comments still reads the asks of no project",
		meaningVectorReadsNoProject(search(func(p *searchParameters) { p.kinds = 1 << searchCommentKind })), true)
	equal("control: a search leaving out asks and comments reads no rows of no project",
		meaningVectorReadsNoProject(search(func(p *searchParameters) { p.kinds = 1<<searchCommentKind | 1<<searchAskKind })), false)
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
			append([]any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", embedder.Identity()}, meaningVectorBindings(reach)...)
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
