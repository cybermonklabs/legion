//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

const vectorPartsIssueGraph = "public.meaning_vectors_p_vlka_issue_hnsw"

func issueGraphsCurrent(t *testing.T, tx pgx.Tx, projects []string, note string) bool {
	t.Helper()
	var current bool
	if err := tx.QueryRow(t.Context(), searchkit.MeaningGraphCurrentSQLForTest("$1::text[]", "issue")+" /* "+note+" */", projects).Scan(&current); err != nil {
		t.Fatalf("read the issue graphs' check: %v", err)
	}
	return current
}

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

func vectorPartsProbeArm(name string) *searchkit.MeaningVectorArmKindForTest {
	return searchkit.NewMeaningVectorArmKindForTest(searchkit.MeaningVectorArmKindFieldsForTest{
		Name: name, Kind: "issue", Graph: searchkit.MeaningGraphKindForTest("issue"), ExactWhenUnwalkable: true, ExactWhenShort: true,
		Selection: "e.id",
		Live:      func(string) string { return "true" }, Readable: "true",
		Filters: func(searchkit.SearchWindowForTest) string { return "" },
		AtCut:   func(string, string) string { return "true" },
		Projection: name + ` as (
  select 'issue' as kind, 'meaning' as list, null::text, null::uuid, null::uuid, id, null::text, null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz, false, 1 - distance
    from ` + name + `_candidates
),
`,
	})
}

const (
	vectorPartsCut   = `'2026-01-01T00:00:00Z'::timestamptz`
	vectorPartsModel = "test"
)

func vectorPartsItem(t *testing.T, arm *searchkit.MeaningVectorArmKindForTest, kind core.MeaningItemKindForTest, cut string, model string, own ...any) explaintest.Statement {
	t.Helper()
	statement := searchkit.MeaningItemArmStatementForTest(*searchkit.NewMeaningItemArmForTest(searchkit.MeaningItemArmFieldsForTest{Arm: arm, Opener: searchkit.SearchQOpenerForTest(12, true), Window: searchkit.SearchSinceForTest, Seen: searchkit.SearchMeaningSeenParamForTest,
		Cut: cut, Projected: searchkit.MeaningVectorArmKindNameForTest(arm)}), kind)
	arguments := append(searchkit.SearchMeaningQueryArgumentsForTest(t.Context(), searchkit.SearchParameters{Viewer: apitest.EveryProjectViewer}, apitest.QueryVector(), model), own...)
	for _, unread := range searchkit.MeaningItemStatementUnreadForTest(&statement) {
		if unread <= len(arguments) {
			arguments[unread-1] = nil
		}
	}
	return explaintest.Statement{SQL: searchkit.MeaningItemStatementSqlForTest(&statement), Args: arguments}
}

func vectorPartsWalk(project string, limit int) []any {
	return []any{project, searchkit.MeaningWalkVectorForTest(searchkit.MeaningGraphKindForTest("issue"), apitest.QueryVector()), limit}
}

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
		query := `with meaning_vector_graphs as materialized (` + searchkit.MeaningGraphCurrentSQLForTest("$1::text[]", "issue") + `) select ` + searchkit.MeaningVectorGraphsGateForTest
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
	if _, err := search.Exec(ctx, searchkit.MeaningVectorLocksSQLForTest, []string{"VLKA"}); err != nil {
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
	walkSQL := `with meaning_vector_graphs as materialized (` + searchkit.MeaningGraphCurrentSQLForTest("$1::text[]", "issue") + `),
probe_walk as materialized (
 select v.id from public.meaning_vectors v
 where ` + searchkit.MeaningVectorGraphsGateForTest + ` and v.project_key = any($1::text[]) and v.kind = 'issue'
 order by v.embedding_prefix <=> ('[' || array_to_string(array_fill(0.01::real, array[1024]), ',') || ']')::halfvec(1024)
 limit 1)
select ` + searchkit.MeaningVectorGraphsGateForTest + `, array(select id from probe_walk)`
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
	if _, err := search.Exec(ctx, searchkit.MeaningVectorLocksSQLForTest, []string{"VLKA"}); err != nil {
		t.Fatal(err)
	}
	var old uint32
	if err := search.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := older.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "REINDEX to replace the graph", func() (uint32, bool) {
		var oid uint32
		if err := db.Pool.QueryRow(ctx, `select $1::regclass::oid`, vectorPartsIssueGraph).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid, oid != old
	})
	gate, ids := walk(search)
	if !gate && len(ids) != 0 {
		t.Errorf("a closed gate returned %v", ids)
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
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	near := embed.Literal(apitest.AngledVector(0.99, 2))
	far := embed.Literal(apitest.AngledVector(0.8, 3))
	stale := embed.Literal(apitest.AngledVector(1, 4))
	wideVector := make([]float32, embed.Dimension)
	wideVector[0], wideVector[1500] = 0.6, 0.8
	wide := embed.Literal(wideVector)
	narrow := embed.Literal(apitest.AngledVector(0.9, 5))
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
			vectorPartsItem(t, arm, searchkit.MeaningWalkItemForTest, "", vectorPartsModel, vectorPartsWalk(project, 10)...))
	}
	if gate, got := walk("VLKA"); !gate || !slices.Equal(got, []string{"near", "far"}) {
		t.Fatalf("the walk of VLKA answered its gate %t and %v, want it open and near then far, and no stale source", gate, got)
	}
	if gate, got := walk("MISSING"); gate || len(got) != 0 {
		t.Errorf("the walk of a project with no graph answered its gate %t and %v, want it closed and no rows", gate, got)
	}
	exact := vectorPartsItem(t, arm, searchkit.MeaningExactItemForTest, "", vectorPartsModel, []string{"VLKA"})
	if _, got := vectorPartsRun(t, vectorPartsTx(t, db), exact); !slices.Equal(got, []string{"near", "far"}) {
		t.Errorf("the exact read returned %v, want near then far and no stale source", got)
	}

	limit := *searchkit.SearchWindowLimitForTest()
	*searchkit.SearchWindowLimitForTest() = "limit 1"
	testcleanup.Add(t, func() { *searchkit.SearchWindowLimitForTest() = limit })
	candidates := vectorPartsItem(t, arm, searchkit.MeaningCandidatesItemForTest, "", vectorPartsModel,
		[]string{"VLKB", "VLKB"}, []string{"wide", "narrow"}, []string{"wide", "narrow"}, []string{"VLKB"},
		[]string{}, []string{}, []string{}, []float64{})
	if _, got := vectorPartsRun(t, vectorPartsTx(t, db), candidates); !slices.Equal(got, []string{"narrow"}) {
		t.Errorf("the rerank kept %v, want narrow, the nearer window by the full vector", got)
	}
}

// TestAKeywordCandidatesOwnWindowsGiveWayOnlyToAnArmThatReachesIt holds the own-window legs' test
// of a candidate whose windows give way to its kind's vector arm (meaningVectorReached), over what a
// page that binds its arms' rows binds in their place (meaningArmsBoundSQL): a candidate of a walked
// project while the page's gate is open, or of a project read exactly. A walked project's candidate keeps its own windows where the gate is closed.
func TestAKeywordCandidatesOwnWindowsGiveWayOnlyToAnArmThatReachesIt(t *testing.T) {
	db := vectorPartsDatabase(t)
	ctx := t.Context()
	arm := searchkit.NewMeaningVectorArmKindForTest(searchkit.MeaningVectorArmKindFieldsForTest{Name: "probe", Kind: "issue"})
	other := searchkit.NewMeaningVectorArmKindForTest(searchkit.MeaningVectorArmKindFieldsForTest{Name: "other", Kind: "issue"})
	saved := (*searchkit.MeaningVectorArmKindsForTest())
	(*searchkit.MeaningVectorArmKindsForTest()) = []*searchkit.MeaningVectorArmKindForTest{arm, other}
	testcleanup.Add(t, func() { (*searchkit.MeaningVectorArmKindsForTest()) = saved })
	p := *searchkit.NewMeaningVectorParamsForTest(searchkit.MeaningVectorParamsFieldsForTest{First: 1})
	query := `with ` + searchkit.MeaningArmsBoundSQLForTest(p, searchkit.MeaningVectorParamsNextForTest(p), nil) + `candidates(project) as (values ('VLKA'::text), ('VLKB'), ('OTHER'), (null))
select coalesce(project, '(none)'), ` + searchkit.MeaningVectorReachedForTest(arm, "project", p) + `
  from candidates`
	read := func(walked, exact []string, gate bool) map[string]bool {
		t.Helper()
		rows, err := db.Pool.Query(ctx, query, walked, exact, []string{}, []string{}, gate)
		if err != nil {
			t.Fatalf("read the give-way rule: %v", err)
		}
		reached := map[string]bool{}
		var project string
		var byArm bool
		if _, err := pgx.ForEachRow(rows, []any{&project, &byArm}, func() error {
			reached[project] = byArm
			return nil
		}); err != nil {
			t.Fatalf("read the give-way rule: %v", err)
		}
		return reached
	}
	reached := read([]string{"VLKA"}, []string{"VLKB"}, true)
	if want := map[string]bool{"VLKA": true, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with VLKA walked and VLKB read exactly, candidates gave way as %v, want %v", reached, want)
	}
	reached = read([]string{"VLKA"}, []string{"VLKB"}, false)
	if want := map[string]bool{"VLKA": false, "VLKB": true, "OTHER": false, "(none)": false}; !maps.Equal(reached, want) {
		t.Errorf("with the page's gate closed, candidates gave way as %v, want %v: a walk that does not start reaches nothing", reached, want)
	}
	reached = read([]string{}, []string{}, true)
	if slices.Contains(slices.Collect(maps.Values(reached)), true) {
		t.Errorf("with no project walked or read exactly, candidates gave way as %v", reached)
	}
}

// TestTheQueueTakesEachSliceByItsState holds the queue's choice for each slice the reach read
// (meaningQueue.build): a slice read exactly is an exact item; a walked slice is a walk item; a cold
// slice is a cold walk for an arm that reads an unwalkable slice exactly
// (meaningVectorArmKind.exactWhenUnwalkable: the issue, ask and message arms), and is left out,
// marked graph_cold, for the document and comment arms; and a missing graph is an exact item for
// the first and left out, marked graph_missing, for the others. The control is a reach that failed:
// no item but the mark reach_failed.
func TestTheQueueTakesEachSliceByItsState(t *testing.T) {
	t.Parallel()
	slice := func(arm *searchkit.MeaningVectorArmKindForTest, project string, state store.MeaningReachState) searchkit.MeaningSliceForTest {
		return *searchkit.NewMeaningSliceForTest(searchkit.MeaningSliceFieldsForTest{Arm: arm, Project: project, Reach: store.MeaningReach{State: state, Copies: 7000}})
	}
	queueOf := func(failed bool) *searchkit.MeaningQueueForTest {
		q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{}, (*searchkit.MeaningVectorArmKindsForTest()), nil, time.Now().Add(time.Minute), "test", nil)
		var read []searchkit.MeaningSliceForTest
		if !failed {
			for _, arm := range []*searchkit.MeaningVectorArmKindForTest{searchkit.MeaningVectorIssueArmForTest, searchkit.MeaningVectorDocumentArmForTest()} {
				read = append(read, slice(arm, "EXAC", store.MeaningReachExact), slice(arm, "WALK", store.MeaningReachWalked),
					slice(arm, "COLD", store.MeaningReachCold), slice(arm, "MISS", store.MeaningReachMissing))
			}
		}
		searchkit.MeaningQueueBuildForTest(q, read, failed)
		return q
	}
	describe := func(q *searchkit.MeaningQueueForTest) []string {
		var items []string
		for _, item := range searchkit.MeaningQueueSharedForTest(q) {
			described := searchkit.MeaningItemMarkerForTest[searchkit.MeaningItemKindFieldForTest(item)] + " " + searchkit.MeaningVectorArmKindGraphForTest(searchkit.MeaningItemArmFieldForTest(item)).Key + " " + strings.Join(searchkit.MeaningItemReadsForTest(item), ",")
			if searchkit.MeaningItemColdForTest(item) {
				described += " cold"
			}
			items = append(items, described)
		}
		slices.Sort(items)
		return items
	}
	q := queueOf(false)
	want := []string{"exact document EXAC", "exact issue EXAC", "exact issue MISS", "walk document WALK", "walk issue COLD cold", "walk issue WALK"}
	if got := describe(q); !slices.Equal(got, want) {
		t.Errorf("the queue holds %q, want %q", got, want)
	}
	if got := searchkit.MeaningQueueDegradedForTest(q); !slices.Equal(got, []string{searchkit.SearchCauseGraphCold, searchkit.SearchCauseGraphMissing}) {
		t.Errorf("the queue marked %q, want the document arm's cold and missing slices", got)
	}
	failed := queueOf(true)
	if got := describe(failed); len(got) != 0 || !slices.Equal(searchkit.MeaningQueueDegradedForTest(failed), []string{searchkit.SearchCauseReachFailed}) {
		t.Errorf("control: a queue whose reach failed holds %q marked %q, want nothing marked %s", got, searchkit.MeaningQueueDegradedForTest(failed), searchkit.SearchCauseReachFailed)
	}
}

// TestTheQueueMarksASliceThatMoves holds the queue's choice for a slice whose project's copies are
// partly outside meaning_vectors (store.MeaningReachMoving): each arm marks the search
// graph_missing. The arm that reads an unwalkable slice exactly reads it at any size; the document
// arm reads it only within its kind's exact bound. A filter's items are listed first, and the slice is
// read exactly where the list passes its bound; that marks nothing more.
func TestTheQueueMarksASliceThatMoves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		arm    *searchkit.MeaningVectorArmKindForTest
		copies int64
		reads  int
	}{
		{"a small issue slice", searchkit.MeaningVectorIssueArmForTest, 1, 1},
		{"a large issue slice", searchkit.MeaningVectorIssueArmForTest, 1 << 20, 1},
		{"a small document slice", searchkit.MeaningVectorDocumentArmForTest(), 1, 1},
		{"a large document slice", searchkit.MeaningVectorDocumentArmForTest(), 1 << 20, 0},
	} {
		q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{}, (*searchkit.MeaningVectorArmKindsForTest()), nil, time.Now().Add(time.Minute), "test", nil)
		searchkit.MeaningQueueBuildForTest(q, []searchkit.MeaningSliceForTest{*searchkit.NewMeaningSliceForTest(searchkit.MeaningSliceFieldsForTest{
			Arm: row.arm, Project: "MOVE", Reach: store.MeaningReach{State: store.MeaningReachMoving, Copies: row.copies}})}, false)
		items := searchkit.MeaningQueueSharedForTest(q)
		if len(items) != row.reads || slices.ContainsFunc(items, func(item *searchkit.MeaningItemForTest) bool {
			return searchkit.MeaningItemMarkerForTest[searchkit.MeaningItemKindFieldForTest(item)] != "exact"
		}) {
			t.Errorf("%s: the queue holds %d items, want %d, each an exact read", row.name, len(items), row.reads)
		}
		if got := searchkit.MeaningQueueDegradedForTest(q); !slices.Equal(got, []string{searchkit.SearchCauseGraphMissing}) {
			t.Errorf("%s: the queue marked %q, want %s", row.name, got, searchkit.SearchCauseGraphMissing)
		}
	}
	filtered := searchkit.SearchParameters{Clock: clocktest.New(time.Now())}
	(*searchkit.SearchParametersAuthorForTest(&filtered)) = "alice"
	q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, filtered, (*searchkit.MeaningVectorArmKindsForTest()), nil, time.Now().Add(time.Minute), "test", nil)
	searchkit.MeaningQueueBuildForTest(q, []searchkit.MeaningSliceForTest{*searchkit.NewMeaningSliceForTest(searchkit.MeaningSliceFieldsForTest{
		Arm: searchkit.MeaningVectorIssueArmForTest, Project: "MOVE", Reach: store.MeaningReach{State: store.MeaningReachMoving, Copies: 1 << 20}})}, false)
	requireQueue := func(when string, want ...string) {
		t.Helper()
		var kinds []string
		for _, item := range searchkit.MeaningQueueSharedForTest(q) {
			kinds = append(kinds, searchkit.MeaningItemMarkerForTest[searchkit.MeaningItemKindFieldForTest(item)])
		}
		slices.Sort(kinds)
		if got := searchkit.MeaningQueueDegradedForTest(q); !slices.Equal(kinds, want) || !slices.Equal(got, []string{searchkit.SearchCauseGraphMissing}) {
			t.Fatalf("a filtered issue slice, %s: the queue was given %q marked %q, want %q marked %s once", when, kinds, got, want, searchkit.SearchCauseGraphMissing)
		}
	}
	requireQueue("as the search starts", "kept")
	list := searchkit.MeaningQueueSharedForTest(q)[0]
	(*searchkit.MeaningQueueRunningForTest(q))++
	searchkit.MeaningQueueSettleForTest(q, t.Context(), searchkit.MeaningConn0ForTest, list, *searchkit.NewMeaningItemAnswerForTest(searchkit.MeaningItemAnswerFieldsForTest{Flag: true, Rows: "null"}), nil)
	requireQueue("its list past the bound", "exact", "kept")
}

// TestTheReachReadsTheProjectsItsSearchReads holds the projects a search's reach reads
// (meaningVectorReadProjects) to the ones the search names and its caller may read, and every
// project for a caller of every project.
func TestTheReachReadsTheProjectsItsSearchReads(t *testing.T) {
	t.Parallel()
	search := func(change func(*searchkit.SearchParameters)) searchkit.SearchParameters {
		parameters := searchkit.SearchParameters{Viewer: model.Viewer{Sees: []string{"VLKA", "VLKB"}}}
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
	equal("a search of every project reads the projects its caller may read", searchkit.MeaningVectorReadProjectsForTest(every), []string{"VLKA", "VLKB"})
	one := search(func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersProjectForTest(p)) = "VLKA" })
	equal("a search of one project reads only it", searchkit.MeaningVectorReadProjectsForTest(one), []string{"VLKA"})
	hidden := search(func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersProjectForTest(p)) = "VLKC" })
	equal("a search of one project its caller may not read reaches no project", searchkit.MeaningVectorReadProjectsForTest(hidden), []string{})
	several := search(func(p *searchkit.SearchParameters) {
		(*searchkit.SearchParametersProjectsForTest(p)), (*searchkit.SearchParametersViewerForTest(p)).Sees = []string{"VLKB", "VLKA"}, []string{"VLKA"}
	})
	equal("a search of several projects reads only those its caller may read", searchkit.MeaningVectorReadProjectsForTest(several), []string{"VLKA"})
	equal("a caller who may read no project reaches no project", searchkit.MeaningVectorReadProjectsForTest(search(func(p *searchkit.SearchParameters) { (*searchkit.SearchParametersViewerForTest(p)).Sees = nil })), []string{})
	equal("a caller who reads every project reads every project", searchkit.MeaningVectorReadProjectsForTest(search(func(p *searchkit.SearchParameters) {
		(*searchkit.SearchParametersViewerForTest(p)) = model.Viewer{All: true}
	})), []string(nil))
}

// TestASearchReadsEmbeddingsUntilTheVectorFillRecordsDone holds where a server with its vector arms
// on finds its vectors: until meaning_vectors_fill has recorded itself done, a search finds a vector
// that meaning_vectors lacks, as it lacks one written before the table existed until the fill copies
// it; while no read says whether the fill is done, a search leaves its meaning half out and says so;
// once the record reads done, the search reads meaning_vectors.
func TestASearchReadsEmbeddingsUntilTheVectorFillRecordsDone(t *testing.T) {
	t.Parallel()
	const earlierTitle, laterTitle = "Sextant calibration log", "Chronometer winding log"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(earlierTitle, ""): apitest.AngledVector(0.95, 2),
		apitest.IssueEmbeddingText(laterTitle, ""):   apitest.AngledVector(0.9, 3),
		"barometer": apitest.QueryVector(),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: true})
	ctx := t.Context()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "VLKA", "name": "Vector A",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VLKA: status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set done = false`); err != nil {
		t.Fatal(err)
	}
	earlier := apitest.CreateSearchIssue(t, handler, "VLKA", earlierTitle, "")
	later := apitest.CreateSearchIssue(t, handler, "VLKA", laterTitle, "")
	apitest.ProcessAllPending(t, database, embedder)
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
	found := func() (ids []string, degraded string) {
		t.Helper()
		const target = "/api/v1/search/results?q=barometer&kind=issue"
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, apitest.WantStatus(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return ids, answer.Degraded
	}

	if got, _ := found(); !slices.Equal(got, []string{earlier, later}) {
		t.Errorf("before the fill records done the search found %v, want %s then %s: %s's vector is in embeddings alone", got, earlier, later, earlier)
	}

	apitest.SeedExec(t, database, "end the fill and take its record away",
		`update public.meaning_vectors_fill set done = true; alter table public.meaning_vectors_fill rename to meaning_vectors_fill_away`)
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	if got, degraded := found(); len(got) != 0 || degraded != contracts.SearchDegradedMeaningPartial {
		t.Errorf("while the fill's record cannot be read the search found %v marked %q, want nothing marked %s", got, degraded, contracts.SearchDegradedMeaningPartial)
	}
	apitest.SeedExec(t, database, "bring the fill's record back", `alter table public.meaning_vectors_fill_away rename to meaning_vectors_fill`)
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(math.MaxInt64)
	if got, degraded := found(); len(got) != 0 || degraded != contracts.SearchDegradedMeaningPartial {
		t.Errorf("before the fill's record is read again the search found %v marked %q, want nothing marked %s", got, degraded, contracts.SearchDegradedMeaningPartial)
	}
	core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
	testwait.Until(t, "the server to read the fill's record done", func() (bool, bool) {
		filled := searchkit.ServerMeaningVectorsFillOnForTest(served.Server, ctx, database.Pool) == core.FillDoneForTest
		return filled, filled
	})
	if got, degraded := found(); !slices.Equal(got, []string{later}) || degraded != "" {
		t.Errorf("once the fill records done the search found %v marked %q, want only %s and no mark: it reads meaning_vectors", got, degraded, later)
	}
}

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
			window.id, embed.Literal(apitest.AngledVector(window.cosine, 2+axis)), window.embedded); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `update public.embeddings set project_key = 'VLKA' where kind = 'issue' and model = 'test'`); err != nil {
		t.Fatal(err)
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
	walk := vectorPartsItem(t, vectorPartsProbeArm("probe"), searchkit.MeaningWalkItemForTest, vectorPartsCut, vectorPartsModel, vectorPartsWalk("VLKA", 1)...)
	gate, ids := vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"), walk)
	if !gate || !slices.Equal(ids, []string{"before"}) {
		t.Fatalf("the walk at the cut answered its gate %t and %v, want it open and before, the one window embedded at or before the cut", gate, ids)
	}
}

func vectorPartsShortWalk(t *testing.T, db *store.Store) (walked, kept []string) {
	t.Helper()
	arm := vectorPartsProbeArm("probe")
	tx := vectorPartsTx(t, db, "set local hnsw.ef_search = 1", "set local hnsw.iterative_scan = off",
		"set local enable_seqscan = off", "set local enable_sort = off")
	_, walked = vectorPartsRun(t, tx, vectorPartsItem(t, arm, searchkit.MeaningWalkItemForTest, vectorPartsCut, vectorPartsModel, vectorPartsWalk("VLKA", 2)...))
	short, read := vectorPartsRun(t, tx, vectorPartsItem(t, arm, searchkit.MeaningShortItemForTest, vectorPartsCut, vectorPartsModel, []string{"VLKA"}, len(walked)))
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
	walked, kept := vectorPartsShortWalk(t, db)
	if len(walked) >= 2 {
		t.Fatalf("control: the walk of one candidate handed up %v, want fewer than its limit of 2", walked)
	}
	if !slices.Equal(kept, []string{"early", "earlier"}) {
		t.Fatalf("the slice whose walk came back short keeps %v, want early then earlier, read exactly", kept)
	}
}

// TestAFullWalkTakesNoCountAndNoExactRead holds the full branch of the walk-or-exact choice
// (meaningVectorArmKind.exactWhenShort, meaningQueue.record): a walk that hands up its whole limit
// (meaningQueue.walkDepth) is used as it is, so the queue sends no short item, whose count and
// exact read would read the walked partition again. The control's walk hands up one window fewer,
// so the queue sends that item.
func TestAFullWalkTakesNoCountAndNoExactRead(t *testing.T) {
	t.Parallel()
	arm := vectorPartsProbeArm("probe")
	shortItems := func(handed int) []*searchkit.MeaningItemForTest {
		t.Helper()
		q := searchkit.ServerNewMeaningQueueForTest(&core.Server{}, searchkit.SearchParameters{}, []*searchkit.MeaningVectorArmKindForTest{arm}, nil, time.Now().Add(time.Minute), vectorPartsModel, nil)
		rows := make([]string, handed)
		for index := range rows {
			id := strconv.Itoa(index)
			rows[index] = `{"meaning_id": "w` + id + `", "meaning_owner": "w` + id + `", "meaning_distance": ` + id + `}`
		}
		walk := searchkit.NewMeaningItemForTest(searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: "VLKA", Copies: 7000})
		if err := searchkit.MeaningQueueRecordForTest(q, walk, *searchkit.NewMeaningItemAnswerForTest(searchkit.MeaningItemAnswerFieldsForTest{Flag: true, Held: true, Rows: "[" + strings.Join(rows, ", ") + "]"})); err != nil {
			t.Fatalf("record the walk's rows: %v", err)
		}
		return slices.DeleteFunc(slices.Clone(searchkit.MeaningQueueSharedForTest(q)), func(item *searchkit.MeaningItemForTest) bool {
			return searchkit.MeaningItemKindFieldForTest(item) != searchkit.MeaningShortItemForTest
		})
	}
	depth := searchkit.MeaningQueueWalkDepthForTest((searchkit.NewMeaningQueueForTest(core.MeaningQueueFieldsForTest{S: &core.Server{}})), arm)
	check := func(tb testing.TB, handed int, short []*searchkit.MeaningItemForTest) {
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
	if slices.Contains((*searchkit.MeaningVectorArmKindsForTest()), arm) {
		t.Fatal("control: the probe arm is registered")
	}
	for _, item := range []struct {
		name      string
		statement explaintest.Statement
	}{
		{"walked", vectorPartsItem(t, arm, searchkit.MeaningWalkItemForTest, "", vectorPartsModel, vectorPartsWalk("VLKA", 10)...)},
		{"read exactly", vectorPartsItem(t, arm, searchkit.MeaningExactItemForTest, "", vectorPartsModel, []string{"VLKA"})},
	} {
		if _, ids := vectorPartsRun(t, vectorPartsTx(t, db, "set local enable_sort = off"), item.statement); !slices.Equal(ids, []string{"near", "far"}) {
			t.Errorf("%s: the unregistered arm read %v, want near then far", item.name, ids)
		}
	}
}

// TestTheSmallSlicesOfAKindAreReadInFewStatements holds the queue to one exact read for all the
// small slices of a kind that together fit the kind's exact-read bound, and to a second only past
// it: a statement costs its planning and a round trip however few copies it reads, and production
// holds about twenty small projects. A walked slice keeps an item of its own.
func TestTheSmallSlicesOfAKindAreReadInFewStatements(t *testing.T) {
	t.Parallel()
	arm := vectorPartsProbeArm("probe")
	served := &api.ServerForTest{Server: &core.Server{}}
	bound := int64(searchkit.ServerMeaningGraphKindOfForTest(served.Server, arm).ExactBound)
	q := searchkit.ServerNewMeaningQueueForTest(served.Server, searchkit.SearchParameters{}, []*searchkit.MeaningVectorArmKindForTest{arm}, nil, time.Now().Add(time.Minute), vectorPartsModel, nil)
	var read []searchkit.MeaningSliceForTest
	for _, slice := range []struct {
		project string
		copies  int64
		state   store.MeaningReachState
	}{
		{"EMPTY", 0, store.MeaningReachExact}, {"SMALL", 10, store.MeaningReachExact}, {"LARGE", bound - 10, store.MeaningReachExact},
		{"OTHER", 20, store.MeaningReachExact}, {"WALK", bound + 1, store.MeaningReachWalked},
	} {
		read = append(read, *searchkit.NewMeaningSliceForTest(searchkit.MeaningSliceFieldsForTest{Arm: arm, Project: slice.project, Reach: store.MeaningReach{Copies: slice.copies, State: slice.state}}))
	}
	searchkit.MeaningQueueBuildForTest(q, read, false)
	got := map[string]int64{}
	for _, item := range searchkit.MeaningQueueSharedForTest(q) {
		projects := slices.Sorted(slices.Values(searchkit.MeaningItemReadsForTest(item)))
		got[searchkit.MeaningItemMarkerForTest[searchkit.MeaningItemKindFieldForTest(item)]+" "+strings.Join(projects, ",")] = searchkit.MeaningItemCopiesForTest(item)
	}
	want := map[string]int64{
		searchkit.MeaningItemMarkerForTest[searchkit.MeaningExactItemForTest] + " EMPTY,LARGE,SMALL": bound,
		searchkit.MeaningItemMarkerForTest[searchkit.MeaningExactItemForTest] + " OTHER":             20,
		searchkit.MeaningItemMarkerForTest[searchkit.MeaningWalkItemForTest] + " WALK":               bound + 1,
	}
	if !maps.Equal(got, want) {
		t.Errorf("the queue's items read %v, want %v", got, want)
	}
}
