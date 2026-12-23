package api

import (
	"cmp"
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

// vectorPartsTx is a read-only REPEATABLE READ transaction under a custom plan, as a search's, and
// settings after that.
func vectorPartsTx(t *testing.T, db *store.Store, settings ...string) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	for _, setting := range append([]string{`set local plan_cache_mode = force_custom_plan`}, settings...) {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	return tx
}

// vectorPartsProbeArm is a test-only arm of the issue kind named name, outside meaningVectorArmKinds,
// whose items read the issue graph of a partition (store.MeaningGraphKinds) and apply no test of
// their own, so what a test holds is the items' own reads. Its rows are the windows' source rows'
// ids, in the meaning arms' row shape (meaningArmRow) where its candidate statement answers them.
func vectorPartsProbeArm(name string) *meaningVectorArmKind {
	return &meaningVectorArmKind{
		name: name, kind: "issue", graph: meaningGraphKind("issue"), exactWhenUnwalkable: true, exactWhenShort: true,
		selection: "e.id",
		live:      func(string) string { return "true" }, readable: "true",
		filters: func(searchWindow) string { return "" },
		atCut:   func(string, string) string { return "true" },
		projection: name + ` as (
  select 'issue' as kind, 'meaning' as list, null::text, null::uuid, null::uuid, id, null::text, null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz, false, 1 - distance
    from ` + name + `_candidates
),
`,
	}
}

// vectorPartsCut is the cut the items at a cut read, and vectorPartsModel the model whose copies the
// fixtures write.
const (
	vectorPartsCut   = `'2026-01-01T00:00:00Z'::timestamptz`
	vectorPartsModel = "test"
)

// vectorPartsItem is the statement of the item of kind a meaning queue sends for arm
// (meaningItemArm.statement), at the present, or at the cut where cut is set, which reads the rows
// labelled with no project until the project_key fill is done (labelled), with its arguments: what
// a meaning statement binds before its own (searchMeaningQueryArguments), the query at
// queryVector and the copies of model, then own, each the statement reads nowhere bound null.
func vectorPartsItem(t *testing.T, arm *meaningVectorArmKind, kind meaningItemKind, cut string, labelled bool, model string, own ...any) explaintest.Statement {
	t.Helper()
	statement := meaningItemArm{arm: arm, opener: searchQOpener(12, true), window: searchSince, seen: searchMeaningSeenParam,
		cut: cut, labelled: labelled, projected: arm.name}.statement(kind)
	arguments := append(searchMeaningQueryArguments(t.Context(), searchParameters{viewer: everyProjectViewer}, queryVector(), model), own...)
	for _, unread := range statement.unread {
		if unread <= len(arguments) {
			arguments[unread-1] = nil
		}
	}
	return explaintest.Statement{SQL: statement.sql, Args: arguments}
}

// vectorPartsWalk is a walk item's own arguments for project: the project, the query's prefix
// (meaningWalkVector) and the walk's limit.
func vectorPartsWalk(project string, limit int) []any {
	return []any{project, meaningWalkVector(meaningGraphKind("issue"), queryVector()), limit}
}

// vectorPartsRun runs item in tx and answers its flag and the ids of the rows it handed up, in order
// of their distance, or for a candidate statement the ids of the rows it answered, in order of
// their similarity.
func vectorPartsRun(t *testing.T, tx pgx.Tx, item explaintest.Statement) (bool, []string) {
	t.Helper()
	var flag bool
	var answer string
	if err := tx.QueryRow(t.Context(), item.SQL, item.Args...).Scan(&flag, &answer); err != nil {
		t.Fatalf("run the item: %v\n%s", err, item.SQL)
	}
	type row struct {
		ID       string  `json:"meaning_id"`
		Distance float64 `json:"meaning_distance"`
		Arm      string  `json:"id"`
		R        float64 `json:"r"`
	}
	var rows []row
	if err := json.Unmarshal([]byte(answer), &rows); err != nil {
		t.Fatalf("read the item's rows %s: %v", answer, err)
	}
	candidates := strings.HasPrefix(item.SQL, "/* meaning candidates ")
	slices.SortStableFunc(rows, func(a, b row) int {
		if candidates {
			return cmp.Compare(b.R, a.R)
		}
		return cmp.Compare(a.Distance, b.Distance)
	})
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.ID
		if candidates {
			ids[index] = row.Arm
		}
	}
	return flag, ids
}

// TestVectorLockKeepsOnlyTheRequestedPartitionAndGraph verifies the transaction's locks, not just
// its SQL text: the lock statement holds VLKA's partition and its indexes, its graphs among them,
// and no other partition. Without the lock statement there is no partition lock; a rebuild can
// finish.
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
	var want []string
	if err := db.Pool.QueryRow(ctx, `select array_agg(relname order by relname) from (
		select 'meaning_vectors_p_vlka'::text as relname
		union all
		select x.relname::text from pg_index i join pg_class x on x.oid = i.indexrelid
		 where i.indrelid = 'public.meaning_vectors_p_vlka'::regclass) r`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	for _, kind := range store.MeaningGraphKinds {
		if graph := store.MeaningGraphName("meaning_vectors_p_vlka", kind.Key); !slices.Contains(want, graph) {
			t.Fatalf("control: VLKA's partition holds no graph %s, so the check reads no graph's lock", graph)
		}
	}
	if !slices.Equal(locks, want) {
		t.Errorf("selected transaction holds %v, want only VLKA's partition and its indexes, its graphs among them, %v", locks, want)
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

// TestVectorArmCandidatesRunsItsGeneratedWalk runs the items a meaning queue sends for a test-only
// arm (vectorPartsProbeArm), each a statement of its own over one slice: the walk of VLKA's issue
// graph hands up its windows whose source holds the vector of its current text, nearest first, and
// a walk of a project with no graph answers its gate closed and hands up nothing; the exact read of
// VLKA answers the same windows; and the candidate statement, reading each kept walk row's full
// vector by key, keeps the window nearer by the full vector over the one nearer by the prefix the
// walk ordered by.
func TestVectorArmCandidatesRunsItsGeneratedWalk(t *testing.T) {
	// Not parallel: it replaces the package variable searchWindowLimit, which every item statement
	// reads.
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
	arm := vectorPartsProbeArm("probe")
	walk := func(project string) (bool, []string) {
		t.Helper()
		return vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"),
			vectorPartsItem(t, arm, meaningWalkItem, "", false, vectorPartsModel, vectorPartsWalk(project, 10)...))
	}
	if gate, got := walk("VLKA"); !gate || !slices.Equal(got, []string{"near", "far"}) {
		t.Fatalf("the walk of VLKA answered its gate %t and %v, want it open and near then far, and no stale source", gate, got)
	}
	if gate, got := walk("MISSING"); gate || len(got) != 0 {
		t.Errorf("the walk of a project with no graph answered its gate %t and %v, want it closed and no rows", gate, got)
	}
	exact := vectorPartsItem(t, arm, meaningExactItem, "", false, vectorPartsModel, "VLKA")
	if _, got := vectorPartsRun(t, vectorPartsTx(t, db), exact); !slices.Equal(got, []string{"near", "far"}) {
		t.Errorf("the exact read returned %v, want near then far and no stale source", got)
	}

	// The rerank: with one candidate kept, the candidate statement over VLKB's walk rows, wide
	// first as the walk handed them up, must keep narrow, the nearer by the full vector, and not
	// wide, the nearer by the prefix the walk orders by.
	limit := searchWindowLimit
	searchWindowLimit = "limit 1"
	testcleanup.Add(t, func() { searchWindowLimit = limit })
	candidates := vectorPartsItem(t, arm, meaningCandidatesItem, "", false, vectorPartsModel,
		[]string{"VLKB", "VLKB"}, []string{"wide", "narrow"}, []string{"wide", "narrow"}, []string{"VLKB"},
		[]string{}, []string{}, []string{}, []float64{})
	if _, got := vectorPartsRun(t, vectorPartsTx(t, db), candidates); !slices.Equal(got, []string{"narrow"}) {
		t.Errorf("the rerank kept %v, want narrow, the nearer window by the full vector", got)
	}
}

// TestAKeywordCandidatesOwnWindowsGiveWayOnlyToAnArmThatReachesIt holds the own-window legs' test
// of a candidate whose windows give way to its kind's vector arm (meaningVectorReached,
// meaningVectorNoProjectReached), over what a page that binds its arms' rows binds in their place
// (meaningArmsBoundSQL): a candidate of a walked project while the page's gate is open, or of a
// project read exactly, and a candidate of no project only where the statement reads the rows of no
// project. A walked project's candidate keeps its own windows where the gate is closed.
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
	query := `with ` + meaningArmsBoundSQL(p, p.noProject()+1, nil) + `candidates(project) as (values ('VLKA'::text), ('VLKB'), ('OTHER'), (null))
select coalesce(project, '(none)'), ` + meaningVectorReached(arm, "project", p) + `, ` + meaningVectorNoProjectReached("project", p) + `
  from candidates`
	read := func(walked, exact []string, noProject, gate bool) (reached, noProjectReached map[string]bool) {
		t.Helper()
		rows, err := db.Pool.Query(ctx, query, walked, exact, []string{}, []string{}, noProject, gate)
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
	reached, noProject := read([]string{"VLKA"}, []string{"VLKB"}, false, true)
	if want := map[string]bool{"VLKA": true, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with VLKA walked and VLKB read exactly, candidates gave way as %v, want %v", reached, want)
	}
	if slices.Contains(slices.Collect(maps.Values(noProject)), true) {
		t.Errorf("with no read of the rows of no project, candidates gave way to it as %v", noProject)
	}
	reached, _ = read([]string{"VLKA"}, []string{"VLKB"}, false, false)
	if want := map[string]bool{"VLKA": false, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with the page's gate closed, candidates gave way as %v, want %v: a walk that does not start reaches nothing", reached, want)
	}
	reached, noProject = read([]string{}, []string{}, true, true)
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
// (searchMeaningVectorArmAt), so it finds a vector meaning_vectors lacks, as one written
// before migration 20261212052520 is lacking until the fill copies it; once the record reads done,
// the arm's exact item (meaningItemArm.statement) reads meaning_vectors.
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
	statement := func(reach meaningVectorReach) (string, []any) {
		p := meaningVectorParams{first: 12}
		return `with q as materialized (select $1::text, $2::text, $3::text, $4::text,
	  $5::text, $6::text, $7::text, $8::text, $10::text),
` + meaningVectorGraphs(p) + searchMeaningVectorArm(arm, searchSince, 1, p) +
				`select coalesce(array_agg(id order by distance), '{}') from probe_rows`,
			append([]any{"", "", "", "", "", "", "", "", embed.Literal(queryVector()), "", embedder.Identity()}, meaningVectorBindings(reach)...)
	}
	read := func(reach meaningVectorReach) []string {
		t.Helper()
		query, arguments := statement(reach)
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
	if got := read(before); !slices.Equal(got, []string{earlier, later}) {
		t.Errorf("the exact read before the fill found %v, want %s then %s: %s's vector is in embeddings alone", got, earlier, later, earlier)
	}
	// The control: a read of the issues' vectors ordered by the bare distance takes the issue graph.
	if control := plan(`select id from public.embeddings where kind = 'issue' and embedding is not null order by embedding <=> $1::vector limit 10`,
		embed.Literal(queryVector())); !strings.Contains(control, issueGraph) {
		t.Fatalf("control: an ordered read of the issues' vectors did not take the issue graph, so the plan check sees nothing: %s", control)
	}
	if query, arguments := statement(before); strings.Contains(plan(query, arguments...), issueGraph) {
		t.Errorf("the exact read before the fill is served by the issue graph, an approximate walk")
	}

	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set done = true`); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the server to read the fill's record done", func() (bool, bool) {
		filled := served.meaningVectorsFilled(ctx)
		return filled, filled
	})
	exact := vectorPartsItem(t, vectorPartsProbeArm("probe"), meaningExactItem, "", false, embedder.Identity(), "VLKA")
	if _, got := vectorPartsRun(t, vectorPartsTx(t, database), exact); !slices.Equal(got, []string{later}) {
		t.Errorf("the exact item after the fill found %v, want only %s: it reads meaning_vectors", got, later)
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

// TestAWalkAtACutTestsTheCutInsideItsWalk holds a walk item at a cut (meaningItemArm.cut) to
// testing each copy's source row against the cut inside the walk, before the walk's limit: the
// window nearest the query was embedded after the cut, and a walk of one window that tested the
// cut after its limit would hand up that window alone and keep nothing. The walk of VLKA's issue
// graph must hand up the window embedded before the cut.
func TestAWalkAtACutTestsTheCutInsideItsWalk(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"before", 0.6, "2025-06-01T00:00:00Z"}})
	walk := vectorPartsItem(t, vectorPartsProbeArm("probe"), meaningWalkItem, vectorPartsCut, false, vectorPartsModel, vectorPartsWalk("VLKA", 1)...)
	gate, ids := vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"), walk)
	if !gate || !slices.Equal(ids, []string{"before"}) {
		t.Fatalf("the walk at the cut answered its gate %t and %v, want it open and before, the one window embedded at or before the cut", gate, ids)
	}
}

// vectorPartsShortWalk runs, in one transaction whose walks keep one candidate of the graph and
// scan no further, the walk item of VLKA's issue graph at the cut to a limit of 2, then the short
// item a queue sends after a walk that handed up fewer rows than its limit (meaningQueue.record),
// which reads the rows labelled with no project until the project_key fill is done (labelled). It
// answers what the walk handed up and the rows the queue keeps for the slice: the short item's
// where its count found more rows than the walk handed up, the walk's where it did not.
func vectorPartsShortWalk(t *testing.T, db *store.Store, labelled bool) (walked, kept []string) {
	t.Helper()
	arm := vectorPartsProbeArm("probe")
	tx := vectorPartsTx(t, db, "set local hnsw.ef_search = 1", "set local hnsw.iterative_scan = off",
		"set local enable_seqscan = off", "set local enable_sort = off")
	_, walked = vectorPartsRun(t, tx, vectorPartsItem(t, arm, meaningWalkItem, vectorPartsCut, labelled, vectorPartsModel, vectorPartsWalk("VLKA", 2)...))
	short, read := vectorPartsRun(t, tx, vectorPartsItem(t, arm, meaningShortItem, vectorPartsCut, labelled, vectorPartsModel, "VLKA", len(walked)))
	if !short {
		return walked, walked
	}
	return walked, read
}

// TestAWalkThatComesBackShortIsReadExactly holds the short item (meaningShortItem) to reading a
// slice exactly where its walk came back with fewer windows than its limit. The walk keeps one
// candidate with no iterative scan, and that candidate was embedded after the cut, so the walk
// hands up nothing; the two windows embedded before the cut must still be the slice's rows, each
// once.
func TestAWalkThatComesBackShortIsReadExactly(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"early", 0.7, "2025-06-01T00:00:00Z"}, {"earlier", 0.6, "2025-01-01T00:00:00Z"}})
	walked, kept := vectorPartsShortWalk(t, db, false)
	if len(walked) >= 2 {
		t.Fatalf("control: the walk of one candidate handed up %v, want fewer than its limit of 2", walked)
	}
	if !slices.Equal(kept, []string{"early", "earlier"}) {
		t.Fatalf("the slice whose walk came back short keeps %v, want early then earlier, read exactly", kept)
	}
}

// TestAWalkThatComesBackShortNeedsTheUnlabelledRows is the control of
// TestAWalkThatComesBackShortIsReadExactly's exact read of rows labelled with no project: the same
// fixture, whose rows carry no project_key and whose project_key fill is not done, read by the
// items written once that fill is done (meaningItemArm.labelled), which drop the read of those rows.
// The short walk's two windows before the cut are then no row of the slice, so that test's check
// fails.
func TestAWalkThatComesBackShortNeedsTheUnlabelledRows(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"after", 0.99, "2026-06-01T00:00:00Z"}, {"early", 0.7, "2025-06-01T00:00:00Z"}, {"earlier", 0.6, "2025-01-01T00:00:00Z"}})
	_, kept := vectorPartsShortWalk(t, db, true)
	explaintest.RequireControlFails(t, "the slice whose walk came back short", "written once the project_key fill is done",
		"an exact read that takes the rows labelled with no project from one that does not", nil, func(tb testing.TB) {
			if !slices.Equal(kept, []string{"early", "earlier"}) {
				tb.Errorf("the slice whose walk came back short keeps %v, want early then earlier, read exactly", kept)
			}
		})
}

// TestAnExactReadBeforeTheFillReadsEachUnlabelledRowOnce holds the items at a cut before the
// project_key fill is done (meaningItemArm.labelled false), whose exact read also takes the rows
// labelled with no project, to reading each such row once: the row of VLKB, which the exact item
// reads, is the exact item's; the row of VLKA, whose walk hands up its copy, stays the walk's; and
// the row of no project stays the read of no project's. The item each row stands for, and that
// item's project at the cut, are a table of the test's, which the arm reads
// (meaningVectorArmKind.projectAtCut). The control drops that test of the item's project: the
// walk's row and the row of no project are then read twice.
func TestAnExactReadBeforeTheFillReadsEachUnlabelledRowOnce(t *testing.T) {
	t.Parallel()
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
	read := func(projectAtCut string) []string {
		t.Helper()
		arm := vectorPartsProbeArm("probe")
		arm.none = &meaningVectorNoProjectRead{where: func(string) string { return project + " is null" }}
		arm.projectAtCut = projectAtCut
		var ids []string
		for _, item := range []explaintest.Statement{
			vectorPartsItem(t, arm, meaningWalkItem, vectorPartsCut, false, vectorPartsModel, vectorPartsWalk("VLKA", 10)...),
			vectorPartsItem(t, arm, meaningExactItem, vectorPartsCut, false, vectorPartsModel, "VLKB"),
			vectorPartsItem(t, arm, meaningNoneItem, vectorPartsCut, false, vectorPartsModel),
		} {
			_, rows := vectorPartsRun(t, vectorPartsTx(t, db), item)
			ids = append(ids, rows...)
		}
		slices.Sort(ids)
		return ids
	}
	want := []string{"exact", "ownerless", "walked"}
	check := func(tb testing.TB, ids []string) {
		if !slices.Equal(ids, want) {
			tb.Errorf("the slices' items read %v, want each row labelled with no project once: %v", ids, want)
		}
	}
	check(t, read(project))
	dropped := read("")
	explaintest.RequireControlFails(t, "the items before the project_key fill", "with no test of its item's project on a row labelled with none",
		"an exact read that leaves the walk's and the no-project read's rows to them from one that reads them again", nil, func(tb testing.TB) {
			check(tb, dropped)
		})
}

// TestAFullWalkTakesNoCountAndNoExactRead holds the full branch of the walk-or-exact choice
// (meaningVectorArmKind.exactWhenShort, meaningQueue.record): a walk that hands up its whole limit
// (meaningQueue.walkDepth) is used as it is, so the queue sends no short item, whose count and
// exact read would read the walked partition again. The control's walk hands up one window fewer,
// so the queue sends that item.
func TestAFullWalkTakesNoCountAndNoExactRead(t *testing.T) {
	t.Parallel()
	arm := vectorPartsProbeArm("probe")
	shortItems := func(handed int) []*meaningItem {
		t.Helper()
		q := (&server{}).newMeaningQueue(searchParameters{}, []*meaningVectorArmKind{arm}, nil, false, time.Now().Add(time.Minute), vectorPartsModel, nil)
		rows := make([]string, handed)
		for index := range rows {
			id := strconv.Itoa(index)
			rows[index] = `{"meaning_id": "w` + id + `", "meaning_owner": "w` + id + `", "meaning_distance": ` + id + `}`
		}
		walk := &meaningItem{kind: meaningWalkItem, arm: arm, project: "VLKA", copies: 7000}
		if err := q.record(walk, meaningItemAnswer{flag: true, held: true, rows: "[" + strings.Join(rows, ", ") + "]"}); err != nil {
			t.Fatalf("record the walk's rows: %v", err)
		}
		return slices.DeleteFunc(slices.Clone(q.shared), func(item *meaningItem) bool { return item.kind != meaningShortItem })
	}
	depth := (&meaningQueue{s: &server{}}).walkDepth(arm)
	check := func(tb testing.TB, handed int, short []*meaningItem) {
		if len(short) != 0 {
			tb.Errorf("after a walk that handed up %d windows, its limit %d, the queue sent %d short items, want none", handed, depth, len(short))
		}
	}
	check(t, depth, shortItems(depth))
	fewer := shortItems(depth - 1)
	explaintest.RequireControlFails(t, "the queue's record of the probe arm's walk", "the control",
		"a walk used because it handed up its whole limit from one that came back short", nil,
		func(tb testing.TB) { check(tb, depth-1, fewer) })
}

// TestACompleteShortWalkReadsItsPartitionOnlyInItsCount holds the complete branch of the
// walk-or-exact choice (meaningShortItem): the walk of the fixture's three windows hands up fewer
// than its limit, and every one of the three, so the short item sent after it counts at most one
// row more than the walk handed up and its exact read reads no partition, and the queue keeps the
// walk's rows. The control binds a walk that handed up one window fewer than qualify, as an
// incomplete walk does: the count then finds more, and the exact read reads the partition.
func TestACompleteShortWalkReadsItsPartitionOnlyInItsCount(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"near", 0.9, "2025-01-01T00:00:00Z"}, {"mid", 0.7, "2025-01-01T00:00:00Z"}, {"far", 0.5, "2025-01-01T00:00:00Z"}})
	arm := vectorPartsProbeArm("probe")
	gate, walked := vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"),
		vectorPartsItem(t, arm, meaningWalkItem, "", false, vectorPartsModel, vectorPartsWalk("VLKA", 10)...))
	if !gate || !slices.Equal(walked, []string{"near", "mid", "far"}) {
		t.Fatalf("the walk of VLKA answered its gate %t and %v, want it open and near, mid, far", gate, walked)
	}
	explain := func(handed int) (bool, json.RawMessage) {
		t.Helper()
		short := vectorPartsItem(t, arm, meaningShortItem, "", false, vectorPartsModel, "VLKA", handed)
		var raw []byte
		if err := vectorPartsTx(t, db, "set local enable_seqscan = off", "set local enable_sort = off").
			QueryRow(t.Context(), "explain (analyze, format json) "+short.SQL, short.Args...).Scan(&raw); err != nil {
			t.Fatalf("explain the short item: %v\n%s", err, short.SQL)
		}
		exactly, _ := vectorPartsRun(t, vectorPartsTx(t, db), short)
		return exactly, explaintest.OnePlan(t, raw)
	}
	check := func(tb testing.TB, handed int, exactly bool, plan json.RawMessage) {
		if exactly {
			tb.Errorf("the short item after a walk that handed up %d windows read the slice exactly", handed)
		}
		nodes := explaintest.Nodes(t, plan)
		counted := 0.0
		for at, node := range nodes {
			if node.SubplanName != "CTE counted" && node.SubplanName != "CTE probe_exact" {
				continue
			}
			for _, child := range explaintest.Subtree(nodes, at) {
				read := nodes[child]
				if !strings.HasPrefix(read.Relation, "meaning_vectors") || read.Loops == 0 {
					continue
				}
				if node.SubplanName == "CTE probe_exact" {
					tb.Errorf("a complete walk's exact read in its place read its partition: %s", read.String())
				} else {
					counted += read.Rows * read.Loops
				}
			}
		}
		if counted > float64(handed+1) {
			tb.Errorf("the completeness test counted %g rows of the partition, want at most %d, one more than the walk's %d", counted, handed+1, handed)
		}
	}
	exactly, plan := explain(len(walked))
	check(t, len(walked), exactly, plan)
	incomplete, incompletePlan := explain(len(walked) - 1)
	explaintest.RequireControlFails(t, "the probe arm's short item", "the control",
		"a walk used because it holds every qualifying row from one read exactly as well", incompletePlan,
		func(tb testing.TB) { check(tb, len(walked)-1, incomplete, incompletePlan) })
}

// TestAnUnregisteredArmReadsWhereItsStatementPlacesIt holds the items of an arm outside
// meaningVectorArmKinds, as the related-item check's cross-project leg's is
// (relatedOtherProjectsArm), to the slice each binds as its own: the walk of the project it binds
// and the exact read of the project it binds each read that project's windows.
func TestAnUnregisteredArmReadsWhereItsStatementPlacesIt(t *testing.T) {
	t.Parallel()
	db := vectorPartsDatabase(t)
	vectorPartsTimedWindows(t, db, []struct {
		id       string
		cosine   float64
		embedded string
	}{{"near", 0.99, "2025-06-01T00:00:00Z"}, {"far", 0.6, "2025-06-01T00:00:00Z"}})
	arm := vectorPartsProbeArm("leg")
	if slices.Contains(meaningVectorArmKinds, arm) {
		t.Fatal("control: the probe arm is registered")
	}
	for _, item := range []struct {
		name      string
		statement explaintest.Statement
	}{
		{"walked", vectorPartsItem(t, arm, meaningWalkItem, "", false, vectorPartsModel, vectorPartsWalk("VLKA", 10)...)},
		{"read exactly", vectorPartsItem(t, arm, meaningExactItem, "", false, vectorPartsModel, "VLKA")},
	} {
		if _, ids := vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"), item.statement); !slices.Equal(ids, []string{"near", "far"}) {
			t.Errorf("%s: the unregistered arm read %v, want near then far", item.name, ids)
		}
	}
}
