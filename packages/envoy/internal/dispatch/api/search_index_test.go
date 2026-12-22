package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A meaning transaction must override an inherited generic-plan policy even after a
// statement is cached, and release the connection with its original policy intact.
func TestMeaningScanKeepsCachedStatementsValueAware(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	})
	deps.Store = database
	ctx := context.Background()
	parameters := searchParameters{text: "cached meaning", project: "CACHE", limit: 5, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), (&fakeEmbedder{}).Identity())
	tx, err := directServer(deps).beginMeaningScan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const prepared = "meaning_value_aware_cache"
	if _, err := tx.Conn().Prepare(ctx, prepared, searchKinds(0).statements().meaningScoped); err != nil {
		t.Fatal(err)
	}
	vector := embed.Literal(queryVector())
	literals := make([]string, len(arguments))
	for index, argument := range arguments {
		literals[index] = searchSplitLiteral(t, argument, vector)
	}
	explain := "explain (analyze, format json) execute " + prepared + "(" +
		strings.Join(searchSplitValues(literals, vector), ", ") + ")"
	for execution := 1; execution <= 6; execution++ {
		var raw []byte
		if err := tx.QueryRow(ctx, explain).Scan(&raw); err != nil {
			t.Fatalf("execution %d: %v", execution, err)
		}
		explaintest.OnePlan(t, raw)
	}
	var generic, custom int64
	if err := tx.QueryRow(ctx,
		"select generic_plans, custom_plans from pg_prepared_statements where name = $1", prepared).Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	if generic != 0 || custom != 6 {
		t.Errorf("after execution 6: generic=%d custom=%d, want 0 generic and 6 value-aware plans", generic, custom)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var restored string
	if err := database.Pool.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_generic_plan" {
		t.Fatalf("pooled plan policy = %q, want its original force_generic_plan", restored)
	}
	keyword, err := directServer(deps).beginKeywordRead(ctx, searchParameters{limit: searchDefaultLimit, viewer: everyProjectViewer}, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keyword.Rollback(ctx) }()
	if err := keyword.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_generic_plan" {
		t.Fatalf("keyword plan policy = %q, want its unchanged force_generic_plan", restored)
	}
}

// The same prepared origin read takes its tree policy and cut from its arguments, with no
// transaction setup. Both search argument builders bind them after the credential and the
// caller's viewer, which q binds here as a search's own q does.
func TestSearchSnippetOriginsAreStatementArguments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const text = "- [ ] <!-- -->"
	statement := `with q as (select $1::jsonb as viewer),
r as (select 'document'::text as kind, '00000000-0000-4000-8000-000000000001'::text as id),
txt as (select '` + text + `'::text as text),
src as (select txt.text from txt)
select origin.text, $3::timestamptz from q cross join r cross join txt cross join src
` + searchOriginLateral(0)
	cut := asof.CutAt(time.Unix(1700000000, 0))
	for _, atCut := range []bool{false, true} {
		ctx := t.Context()
		if atCut {
			ctx = asof.WithCut(ctx, cut)
		}
		for _, trees := range []bool{false, true} {
			parameters := searchParameters{trees: trees, viewer: everyProjectViewer}
			keyword := searchQueryArguments(ctx, parameters)
			meaning := searchMeaningQueryArguments(ctx, parameters, queryVector(), "origin-test")
			// Each from the viewer, the parameter after the credential, on.
			for _, arguments := range [][]any{keyword[searchSeenParam:], meaning[searchMeaningSeenParam:]} {
				var source *string
				var readCut *time.Time
				if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&source, &readCut); err != nil {
					t.Fatalf("trees=%t, atCut=%t: %v", trees, atCut, err)
				}
				if trees && (source == nil || *source != text) || !trees && source != nil {
					t.Errorf("trees=%t: origin = %v, want the source only for trees", trees, source)
				}
				if atCut && (readCut == nil || !readCut.Equal(cut.Time())) || !atCut && readCut != nil {
					t.Errorf("atCut=%t: cut = %v, want the request's cut or null", atCut, readCut)
				}
			}
		}
	}
}

// A large project among small ones: the vector arms' reach walks the message kind of its partition,
// and the meaning statement can serve that walk from the partition's graph.
//
// The large project, CACHE, holds five thousand message windows and twenty thousand windows of
// another kind, the windows of one long comment, in its partition of meaning_vectors, so its graph
// is large and the message kind holds a fifth of it; each of a hundred small projects holds one
// message window in a partition of its own. The reach is read under a bound of exact reads below
// CACHE's copies (a server's meaningVectorExactWindows, as the walk fixtures set it), since the
// production bound walks only above store.MeaningVectorExactWindows. Whether the planner takes the
// graph unforced is a matter of costs the walk measurement reads on the synthetic corpus
// (TestExactMeaningReadsCostOnASyntheticCorpus's graph scans); here the plan is taken with the
// sequential scan and the sort priced off, so it shows the graph can serve the walk. The control
// orders the walk by an expression the graph cannot serve, and the plan then reads no graph.
func TestMeaningMessageArmWalksItsPartitionGraphForALargeProject(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	const commentWindows = 20000
	const cacheMessages = 5000
	const messages = cacheMessages + 100
	// Identical vectors let HNSW pack many row IDs into one graph node; the
	// shared and partial graphs can then have inverted sizes on different runs.
	// Give every row a distinct, repeatable vector near the query instead.
	random := rand.New(rand.NewPCG(8426, 6601))
	vector := queryVector()
	vectors := make([]string, messages+101+commentWindows)
	for index := range vectors {
		for axis := 1; axis < 64; axis++ {
			vector[axis] = float32(0.08 * random.NormFloat64())
		}
		vectors[index] = embed.Literal(vector)
	}
	identity := (&fakeEmbedder{}).Identity()
	withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
		withMeaningVectorsFilledAfter(t, ctx, database, func() {
			for _, step := range []struct {
				sql  string
				args []any
				want int64
			}{
				{`insert into projects (key, name, default_assignee)
				  select key, key, 'alice' from (
				    select 'CACHE' as key union all
				    select 'CACHES' || n from generate_series(1, 100) n
				  ) p`, nil, 101},
				{`insert into issues (key, project_key, number, title, created_by, rank)
				  select key || '-1', key, 1, 'A cache-plan owner', '{"kind":"user","id":"alice"}', 'A'
				  from projects where key = 'CACHE' or key like 'CACHES%'`, nil, 101},
				{`insert into messages (issue_key, author, body)
				  select 'CACHE-1', '{"kind":"user","id":"alice"}'::jsonb, 'A cached window ' || n
				  from generate_series(1, $1) n
				  union all
				  select key || '-1', '{"kind":"user","id":"alice"}', 'A small scope'
				  from projects where key like 'CACHES%'`, []any{cacheMessages}, messages},
				// A subscript of the array parameter walks the array to its element for each row,
				// which doubled the time the twenty thousand comment vectors took to write.
				{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				  select 'message_block', 'message/' || m.id || '#b1', m.body, md5(m.body), md5(m.body),
				         $1, v.embedding::vector, now(), array['b1']
				  from (select m.*, row_number() over (order by m.issue_key, m.body) as n
				          from messages m join issues i on i.key = m.issue_key
				         where i.project_key = 'CACHE' or i.project_key like 'CACHES%') m
				  join unnest($2::text[]) with ordinality v(embedding, n) using (n)
				  order by m.issue_key, m.body`, []any{identity, vectors[:messages]}, messages},
				{`update embeddings e set embedding = v.embedding::vector, model = $1,
				         embedded_hash = e.content_hash, embedded_at = now()
				  from (select id, ($2::text[])[(row_number() over (order by id))::int] as embedding
				          from embeddings where kind = 'issue' and (id = 'CACHE-1' or id like 'CACHES%')) v
				  where e.kind = 'issue' and e.id = v.id`, []any{identity, vectors[messages : messages+101]}, 101},
				{`insert into comments (issue_key, author, body)
				  values ('CACHE-1', '{"kind":"user","id":"alice"}', 'Another vector kind')`, nil, 1},
				{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				  select 'comment_block', 'comment/' || c.id || '#b' || v.n, c.body || ' ' || v.n,
				         md5(c.body || ' ' || v.n), md5(c.body || ' ' || v.n), $1, v.embedding::vector, now(), array['b' || v.n]
				  from comments c cross join unnest($2::text[]) with ordinality v(embedding, n)
				  where c.issue_key = 'CACHE-1'
				  order by v.n`, []any{identity, vectors[messages+101:]}, commentWindows},
			} {
				tag, err := database.Pool.Exec(ctx, step.sql, step.args...)
				if err != nil {
					t.Fatal(err)
				}
				if tag.RowsAffected() != step.want {
					t.Fatalf("fixture wrote %d rows, want %d", tag.RowsAffected(), step.want)
				}
			}
		})
	})
	buildWalkTwinGraphs(t, database, "CACHE")
	drainThenAnalyze(t, ctx, database, "analyze")
	var fixture string
	if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
	  'settings', (select jsonb_object_agg(name, setting) from pg_settings where name in
	    ('random_page_cost','seq_page_cost','effective_cache_size','shared_buffers','work_mem',
	     'max_parallel_workers_per_gather','cpu_tuple_cost','cpu_index_tuple_cost',
	     'cpu_operator_cost','default_statistics_target','jit')),
	  'relations', (select jsonb_agg(jsonb_build_object('name', relname, 'pages', relpages, 'tuples', reltuples))
	    from pg_class where relname in (public.meaning_vectors_partition_name('CACHE'), public.meaning_vectors_partition_name('CACHE') || '_hnsw'))
	)`).Scan(&fixture); err != nil {
		t.Fatal(err)
	}
	t.Logf("analyzed planner fixture: %s", fixture)
	parameters := searchParameters{text: "unmatchedlexeme", project: "CACHE", limit: 5,
		kinds: searchNoKind &^ (1 << searchMessageKind), viewer: everyProjectViewer}
	statement := parameters.kinds.statements().meaningScoped
	settings := []string{
		"set local hnsw.ef_search = 400",
		"set local hnsw.iterative_scan = relaxed_order",
		"set local plan_cache_mode = force_custom_plan",
		"set local enable_seqscan = off",
		"set local enable_sort = off",
	}
	arguments := presentSearchArguments(t, ctx, database, parameters,
		searchMeaningQueryArguments(ctx, parameters, queryVector(), identity))
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatal(err)
	}
	reach, err := meaningVectorReachOf(ctx, tx, parameters, 1, func(string) bool { return true })
	_ = tx.Rollback(context.WithoutCancel(ctx))
	if err != nil {
		t.Fatalf("read the reach: %v", err)
	}
	if !slices.Equal(reach.walked[searchMessageKind], []string{"CACHE"}) {
		t.Fatalf("the reach walks %v of the message kind, want CACHE, which holds %d copies", reach.walked, cacheMessages)
	}
	arguments = append(arguments, meaningVectorBindings(reach)...)
	walksGraph := func(plan json.RawMessage) bool {
		for _, node := range explaintest.Nodes(t, plan) {
			if walkTwinPartitionGraph.MatchString(node.Index) && node.Loops > 0 && node.Rows > 0 {
				return true
			}
		}
		return false
	}
	// Compare the same statement with its access tests made true. This is the
	// pre-access-filter baseline, not a verbatim statement from main.
	withoutAccess := strings.ReplaceAll(statement, searchAccessTestMarker+"(", searchAccessTestMarker+"(true or ")
	baseline := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, withoutAccess, settings, arguments...)
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, settings, arguments...)
	for _, candidate := range []struct {
		name string
		plan json.RawMessage
	}{{"without access tests", baseline}, {"with access tests", plan}} {
		requireNoSharedGraph(t, candidate.name, explaintest.Nodes(t, candidate.plan), "cache")
		if !walksGraph(candidate.plan) {
			t.Errorf("%s: the large project's message arm never walked its partition's graph:\n%s", candidate.name, candidate.plan)
		}
	}
	// The control: the walk ordered by its distance plus nothing, which no graph serves.
	unserved := strings.Replace(statement, "order by "+meaningVectorPrefixDistance, "order by ("+meaningVectorPrefixDistance+") + 0", 1)
	if unserved == statement {
		t.Fatal("control: the statement's walk is not ordered by meaningVectorPrefixDistance")
	}
	if walksGraph(explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, unserved, settings, arguments...)) {
		t.Error("control: a walk ordered by an expression the graph cannot serve still scanned the partition's graph, so the check reads nothing")
	}
}

// withEmbeddingsGraphsBuiltAfter runs write with each HNSW index of embeddings dropped, then
// builds each again from the definition the catalog held for it. pgvector inserts a row into a
// live graph by searching the graph's pages for the row's neighbours, which is most of what
// writing a fixture of thousands of vectors costs; a build links the same rows in memory.
// maintenance_work_mem holds such a fixture's whole graph, and one process builds it: a parallel
// build keeps its graph in shared memory, of which the CI Postgres service has one gigabyte for
// every test beside this one.
func withEmbeddingsGraphsBuiltAfter(t *testing.T, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, pg_get_indexdef(c.oid)
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		 where i.indrelid = 'embeddings'::regclass and a.amname = 'hnsw'
		 order by c.relname`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var index [2]string
		return index, row.Scan(&index[0], &index[1])
	})
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	if len(indexes) == 0 {
		t.Fatal("embeddings has no HNSW index to build after the write")
	}
	for _, index := range indexes {
		if _, err := database.Pool.Exec(ctx, "drop index "+pgx.Identifier{index[0]}.Sanitize()); err != nil {
			t.Fatalf("drop %s: %v", index[0], err)
		}
	}
	write()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the build of the HNSW indexes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local maintenance_work_mem = '1GB'", "set local max_parallel_maintenance_workers = 0"} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, index := range indexes {
		if _, err := tx.Exec(ctx, index[1]); err != nil {
			t.Fatalf("build %s again: %v", index[0], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the build of the HNSW indexes: %v", err)
	}
}

// withMeaningVectorsFilledAfter runs write with the per-row copy of each vector into
// meaning_vectors paused (migration 20261212052521's meaning_vectors_insert), then copies every
// vector of embeddings there by the boot's fill (fillMeaningVectors). For each row it copies, the
// trigger plans each statement of meaning_vectors_sync with that row's values
// (force_custom_plan), and for a fixture of thousands of vectors that costs more than the rest of
// the fixture together; the fill copies the same rows two hundred at a time, and leaves
// meaning_vectors as a deployment's stands once its fill is done. The pause covers inserted rows
// alone: a vector set by an update still runs its own trigger, and the fill copies it again to no
// change.
func withMeaningVectorsFilledAfter(t testing.TB, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert")
	write()
	setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert")
	fillMeaningVectors(t, ctx, database)
}

// setEmbeddingsTriggers runs action, disable or enable, on each of triggers in one ALTER TABLE of
// embeddings, failing the test where a trigger is gone.
func setEmbeddingsTriggers(t testing.TB, ctx context.Context, database *store.Store, action string, triggers ...string) {
	t.Helper()
	actions := make([]string, len(triggers))
	for at, trigger := range triggers {
		actions[at] = action + " trigger " + trigger
	}
	if _, err := database.Pool.Exec(ctx, "alter table public.embeddings "+strings.Join(actions, ", ")); err != nil {
		t.Fatalf("%s the triggers %s of embeddings: %v", action, strings.Join(triggers, ", "), err)
	}
}

// fillMeaningVectors runs the fill of meaning_vectors (store.FillMeaningVectorsBatch, migration
// 20261212052520's meaning_vectors_fill_batch) over the whole of embeddings, as a deployment's
// boot runs it, from the first row and unpaused, and stops the test unless it then reads done.
// A database the migrations made with no vector records that fill done at once, so it is started
// again here; no other writer is on the database while it runs, so no batch yields to one.
func fillMeaningVectors(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill
		set kind = '', id = '', done = false, paused = false, requires_backup = false, backup_ref = null`); err != nil {
		t.Fatalf("start the fill of meaning_vectors from the first row of embeddings: %v", err)
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill meaning_vectors: %v", err)
		}
		if batch.Done {
			return
		}
	}
}

// TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan proves each meaning arm's walk - `order by
// embedding_prefix <=> $qvec limit` over meaning_vectors, under the walked projects, the kind and
// the query embedder's identity - is what lets pgvector's planner pick an Index Scan on the graph
// of the walked project's own partition (searchMeaningVectorArm), never a graph over every
// project's vectors. Searches at the present and at a cut leave out the document and comment arms
// (searchMeaningUnindexedKinds). This explains the actual BM25 meaning statement over every
// project with the BM25 read's answer and the vector arms' reach bound after its normal
// parameters. meaningPlanOf also checks that read and the statement's reads of search_items. The
// scoped shape's plan is TestTheScopedMeaningStatementReadsTheProjectPartition. meaningQueryPlan
// forces enable_seqscan and enable_sort off: a few rows are cheaper to read whole and sort, so
// this proves the walk's shape permits the graph's index scan, which is the claim under test.
// What a corpus of production's size makes the planner choose is
// dispatch://INFRA-6601/artifact/infra6601-meaning-plans-out-txt's: there it sorted every issue,
// ask window and message window exactly while embeddings_cosine was their only HNSW index.
func TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the index test", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "IDX1", title, spec)
	processAllPending(t, database, embedder)
	buildWalkTwinGraphs(t, database, "IDX1")
	requireUnfencedTotalsReadSearchItemsWhole(t, database, embedder, searchKinds(0).statements().meaningEvery, "",
		"set local enable_seqscan = off", "set local enable_sort = off")

	root, planJSON := meaningQueryPlan(t, database, embedder)

	// The kinds the present's statement of every kind ranks by meaning: each kind but the ones
	// it leaves out.
	kinds := searchKindsAsked(searchMeaningUnindexedKinds)
	if len(kinds) == 0 {
		t.Fatal("the present's meaning statement holds no meaning arm, so this test reads nothing")
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			alias := "meaning_" + kind + "_walk"
			leg := root.find(func(node planNode) bool {
				return node.SubplanName == "CTE "+alias || node.Alias == alias
			})
			if leg == nil {
				t.Fatalf("the plan has no node for %s:\n%s", alias, planString(t, planJSON))
			}
			legPlan, err := json.MarshalIndent(leg, "", "  ")
			if err != nil {
				t.Fatalf("re-encode %s: %v", alias, err)
			}
			if leg.find(func(node planNode) bool { return node.NodeType == "Seq Scan" }) != nil {
				t.Errorf("%s meaning leg's plan uses a Seq Scan, want an Index Scan on IDX1's partition graph:\n%s", kind, legPlan)
			}
			if shared := leg.find(func(node planNode) bool { return walkTwinSharedGraph(node.IndexName) }); shared != nil {
				t.Errorf("%s meaning leg walks %s, a graph of every project's vectors:\n%s", kind, shared.IndexName, legPlan)
			}
			scan := leg.find(func(node planNode) bool { return walkTwinPartitionGraph.MatchString(node.IndexName) })
			if scan == nil {
				t.Fatalf("%s meaning leg's plan names no partition's graph, want it to walk IDX1's:\n%s", kind, legPlan)
			}
			if !strings.Contains(scan.Filter+scan.IndexCond, "model") {
				t.Errorf("%s meaning leg's graph scan does not filter on meaning_vectors.model:\n%s", kind, legPlan)
			}
		})
	}
}

// meaningQueryPlan is the plan Postgres builds for the meaning statement of the present over every
// project, the unscoped shape, with every parameter bound as runMeaningSearch binds it for a
// search that names no project: $2 the empty project, $9 the vector every test query embeds to
// (queryVector), $11 the embedder's own identity, and the bm25 read's answer after them.
// enable_seqscan and enable_sort are off for the reason the test above gives: a fixture's handful
// of rows is read whole and sorted exactly however the statement is written, so without those two
// the plan says nothing about the statement's shape.
func meaningQueryPlan(t *testing.T, database *store.Store, embedder embed.Embedder) (planNode, []byte) {
	t.Helper()
	return meaningPlanOf(t, database, embedder, searchKinds(0).statements().meaningEvery, "",
		"set local enable_seqscan = off", "set local enable_sort = off")
}

// requireUnfencedTotalsReadSearchItemsWhole is the control of the totals' probe of search_items
// (searchBM25Totals): statement with the offset 0 that keeps the probe one per fused hit taken out,
// planned as meaningPlanOf plans it, must fail requireSearchItemsReadByKeyOrWord, since the planner
// then pulls the test up into an anti join that reads search_items whole.
func requireUnfencedTotalsReadSearchItemsWhole(t *testing.T, database *store.Store, embedder embed.Embedder, statement, project string, settings ...string) {
	t.Helper()
	unfenced := strings.Replace(statement, "::tsquery) offset 0))", "::tsquery)))", 1)
	if unfenced == statement {
		t.Fatal("control: the statement's totals hold no fenced probe of search_items to take the fence out of")
	}
	parameters := searchParameters{text: "index test", project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	_, planJSON := planTreeOf(t, database, unfenced,
		presentMeaningArguments(t, context.Background(), database, parameters, queryVector(), embedder.Identity()), settings...)
	plan := explaintest.OnePlan(t, planJSON)
	tree := newSearchPlanTree(t, plan)
	explaintest.RequireControlFails(t, "the totals without their fence", "the control",
		"a probe of search_items for each fused hit from a read of it whole", plan, func(tb testing.TB) {
			requireSearchItemsReadByKeyOrWord(tb, "the totals without their fence", tree)
		})
}

// meaningPlanOf is the plan Postgres builds for a meaning statement of the present with project
// bound as $2, under settings. It binds the parameters as runMeaningSearch does, the bm25 read's
// answer among them (presentMeaningArguments), and returns the plan's root and the EXPLAIN output
// itself, which a failing test prints. Every plan it reads is held to the reads of search_items a
// search of the present makes (requirePresentSearchReads): the bm25 read, explained under the same
// settings, through its ordered bm25 scans, and the statement through the count's index alone.
func meaningPlanOf(
	t *testing.T, database *store.Store, embedder embed.Embedder, statement, project string, settings ...string,
) (planNode, []byte) {
	t.Helper()
	const q = "index test"
	ctx := context.Background()
	parameters := searchParameters{text: q, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	root, planJSON := planTreeOf(t, database, statement,
		presentMeaningArguments(t, ctx, database, parameters, queryVector(), embedder.Identity()), settings...)
	requirePresentSearchReads(t, ctx, database, "the meaning statement", parameters, explaintest.OnePlan(t, planJSON), settings...)
	return root, planJSON
}

// planTreeOf is the plan Postgres builds for statement bound to arguments, under settings. It
// runs in a transaction of its own, rolled back when the test ends, and answers the plan's root
// node and the EXPLAIN output itself, which a failing test prints.
func planTreeOf(
	t *testing.T, database *store.Store, statement string, arguments []any, settings ...string,
) (planNode, []byte) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}

	var planJSON []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&planJSON); err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plan []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode explain output (%v): %s", err, planJSON)
	}
	return plan[0].Plan, planJSON
}

// TestTheCrossProjectQuestionStatementReadsTheOtherProjectsPartitions holds relatedOtherProjectsSQL,
// the cross-project leg of the related-item check (relatedOtherProjects), to the partitions of
// meaning_vectors of the projects its reach gives it (relatedOtherProjectsReachOf), the other
// projects its caller may read: at production's bound it reads XPLOT's few copies exactly and walks
// no graph, and with a bound of exact reads below any count it walks XPLOT's graph; either way it
// walks no graph of every project's vectors and reads no partition of XPLAN, the project that asks,
// so a window its reader may not read takes no place in its candidates. Every table it reads is
// read through an index, and its reads of embeddings are probes of each copy's source row by the
// primary key, tested on the query embedder's identity (`e.model`), so it reads no other embedder's
// vectors. TestCrossProjectMeaningWalkKeepsExactSortReach holds its walk's reach to an exact sort's.
//
// enable_seqscan and enable_sort are off for this EXPLAIN only, for the reason the test at the
// top of this file gives: a fixture's handful of rows is read whole and sorted however the
// statement is written, so without those two the plan says nothing about the statement's shape.
func TestTheCrossProjectQuestionStatementReadsTheOtherProjectsPartitions(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	embedder.vectors[crossProjectQuestion] = queryVector()
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createSuggestionProject(t, handler, "XPLAN")
	createSuggestionProject(t, handler, "XPLOT")
	owner := createSearchIssue(t, handler, "XPLOT", "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)
	windows := embeddedAskWindows(t, database, offered)
	if windows == 0 {
		t.Fatalf("the answered question %s of XPLOT holds no embedded window, so the statement has nothing to plan for", offered)
	}
	buildWalkTwinGraphs(t, database, "XPLAN", "XPLOT")
	fillPlanEmbeddings(t, database, embedder.Identity(), "XPLAN")

	for _, read := range []struct {
		name  string
		exact int64
		walks bool
	}{{"at production's bound", store.MeaningVectorExactWindows, false}, {"with every resident graph walked", -1, true}} {
		what := "the cross-project statement " + read.name
		reach := testRelatedOtherProjectsReach(t, t.Context(), database, "XPLAN", everyProjectViewer, read.exact)
		statement := explaintest.Statement{SQL: relatedOtherProjectsSQL,
			Args: relatedOtherProjectsArguments(reach, queryVector(), "XPLAN", embedder.Identity(), everyProjectViewer)}
		plan := explainSearch(t, database, statement,
			append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off", "set local enable_sort = off"), "analyze", what, 1)
		nodes := explaintest.Nodes(t, plan)
		for _, node := range nodes {
			if node.Type == "Seq Scan" {
				t.Errorf("%s reads %s with a Seq Scan, want every table read through an index:\n%s", what, node.Relation, explaintest.Outline(t, plan))
			}
		}
		requireNoSharedGraph(t, what, nodes, "xplot")
		if read.walks {
			requireWalkedPartition(t, what, "other_project", nodes, true, "xplot")
		} else {
			requireWalkedPartition(t, what, "other_project", nodes, false, "xplot")
			requireExactRead(t, what, nodes)
		}
		probes := 0
		for _, node := range nodes {
			if node.Relation != "embeddings" || node.Loops == 0 {
				continue
			}
			probes++
			if node.Type != "Index Scan" || !strings.Contains(node.IndexCond, "kind =") || !strings.Contains(node.IndexCond, "id =") {
				t.Errorf("%s reads embeddings by %s under %q, want a probe of its primary key that binds the window's kind and id", what, node, node.IndexCond)
			}
			if !strings.Contains(node.Filter+" "+node.IndexCond, "model") {
				t.Errorf("%s reads embeddings by %s with no condition on embeddings.model, so it reads the vectors of every embedder", what, node)
			}
		}
		if probes == 0 {
			t.Errorf("%s probes no source row of embeddings:\n%s", what, explaintest.Outline(t, plan))
		}
		t.Logf("measured: with %d embedded ask window(s) of XPLOT, %s probes embeddings in %d scan(s)", windows, what, probes)
	}
}

// TestTheScopedMeaningStatementReadsTheProjectPartition holds a project-scoped search's message
// arm to its project's own partition of meaning_vectors. A project whose partition holds no valid
// graph is read exactly (meaningVectorReachOf, exactWhenUnwalkable): the arm's exact read takes that partition's
// rows alone, sorts them and cuts them to its limit, and reads no partition of another project and
// no graph, so another project's crowd of nearer windows takes no place in it. The statement
// explained is the one the read path itself picks for this project (meaningStatementFor) over the
// flag it itself reads (embeddingProjectKeysFilled), on each side of that flag: the arms over
// meaning_vectors take the copy's project from its owner, so both statements read the same
// partition. The present's statements hold no comment or document arm
// (searchMeaningUnindexedKinds).
//
// The fixture is one small project beside a crowd of another project's windows, analyzed so the
// planner's statistics hold the difference. enable_seqscan is off, as every plan test of this
// package reads its plan; enable_sort is left on, because the exact sort is half of the plan under
// test.
func TestTheScopedMeaningStatementReadsTheProjectPartition(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the scoped plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	ctx := context.Background()
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	issue := createInteractionIssue(t, handler, "SARM", title, spec)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "One message, so the arm has a window to read."}, "alice")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.8, 3))
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "Another project's message."}, "alice")
	crowdOneItemsWindows(t, database, embedder, "message", "message/"+crowd.ID, "LOUD", searchWindowCandidates+1, angledVector(0.9, 1))
	processAllPending(t, database, embedder)
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	const exact = "CTE meaning_message_exact"

	for _, filled := range []bool{true, false} {
		t.Run(fmt.Sprintf("project keys filled %t", filled), func(t *testing.T) {
			recordEmbeddingProjectKeyFill(t, database, filled)
			root, planJSON := meaningPlanOf(t, database, embedder, meaningStatementAsSearchPicksIt(t, database, "SARM"),
				"SARM", "set local enable_seqscan = off")
			nodes := explaintest.Nodes(t, explaintest.OnePlan(t, planJSON))
			requireNoSharedGraph(t, "the scoped statement", nodes, "sarm")
			requireExactRead(t, "the scoped statement", nodes)
			leg := root.find(func(node planNode) bool { return node.SubplanName == exact })
			if leg == nil {
				t.Fatalf("the plan has no node for %s:\n%s", exact, planString(t, planJSON))
			}
			if leg.find(func(node planNode) bool { return walkTwinPartition.MatchString(node.Relation) }) == nil {
				t.Errorf("the scoped message arm's exact read reads no partition of meaning_vectors:\n%s", planString(t, planJSON))
			}
			if leg.find(func(node planNode) bool { return node.NodeType == "Limit" }) == nil {
				t.Errorf("the scoped message arm's candidates are read under no limit:\n%s", planString(t, planJSON))
			}
		})
	}
}

// meaningStatementAsSearchPicksIt is the meaning statement a scoped search of project runs on
// this database right now: the read path's own choice (meaningStatementFor) over the read
// path's own reading of the fill's progress row (embeddingProjectKeysFilled), in a transaction
// of its own as a search reads it. A plan test explains what a search sends rather than a
// statement named by hand, so the switch between the two scoped shapes is under test with
// them.
//
// Unfiltered, as the search these plans are measured for is: a search narrowing by status,
// author or updated_since takes the joined statement whatever the fill's row says, and its plan
// is the joined one this test explains on the other side of the switch (meaningStatementFor,
// TestAFilteredMeaningSearchFindsTheMessageItsFiltersKeep).
func meaningStatementAsSearchPicksIt(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction to read the fill's progress in: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	filled, err := (&server{}).embeddingProjectKeysFilled(ctx, tx)
	if err != nil {
		t.Fatalf("read the fill's progress: %v", err)
	}
	// The statements of a search naming no kind, which is what this helper's callers run.
	statement, _ := meaningStatementFor(searchKinds(0).statements(), project, filled, false)
	return statement
}

// TestSearchMeaningCommentArmTakesItsWindowsBeforeItsJoins checks the shared arm generator
// directly while present-time statements mask comment meaning. No statement of this build runs
// the comment arm, and the all-kind graph it walks is retired (store.RetiredIndexes), so no
// database a test opens holds it: the test builds it again in its own clone, as a rollback's
// rebuild does, to hold the generator's arm to taking its windows through an index before its
// joins.
func TestSearchMeaningCommentArmTakesItsWindowsBeforeItsJoins(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the comment arm's plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	rebuildRetiredIndexes(t, database)
	issue := createInteractionIssue(t, handler, "CARM", title, spec)
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "One remark, so the arm has a window to read."}, "alice")
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.8, 3))
	processAllPending(t, database, embedder)
	statement := fullMeaningArmStatement(meaningEveryProject, 0)
	parameters := searchParameters{text: "index test", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := withMeaningVectorChoice(t, t.Context(), database, parameters,
		searchMeaningQueryArguments(t.Context(), parameters, queryVector(), embedder.Identity()))
	root, planJSON := planTreeOf(t, database, statement, arguments, "set local enable_seqscan = off", "set local enable_sort = off")
	path := root.pathTo(func(node planNode) bool {
		return node.IndexName == "embeddings_cosine" && strings.Contains(node.Filter+node.IndexCond, "comment_block")
	})
	if path == nil {
		t.Fatalf("no scan of embeddings_cosine reads the comment windows:\n%s", planString(t, planJSON))
	}
	for above := len(path) - 2; above >= 0; above-- {
		node := path[above]
		if node.NodeType == "Limit" {
			return
		}
		if seesEveryRow(node.NodeType) {
			t.Fatalf("a %s stands between the comment arm's scan of embeddings_cosine and its limit of %d windows:\n%s",
				node.NodeType, searchWindowCandidates, planString(t, planJSON))
		}
	}
	t.Fatalf("the comment arm's scan of embeddings_cosine feeds no limit:\n%s", planString(t, planJSON))
}

// TestSearchMeaningIssueArmTakesItsIssuesBeforeItsJoin holds the issue arm's walk of its
// partition's graph to feeding the walk's LIMIT in the graph's order. The owner, visibility and
// filter tests stand inside that limit (searchMeaningVectorArm), so each join on the way must take
// the scan's rows as its outer side, one at a time: a sort, a hash or merge join, or a nested loop
// whose inner side is the scan reads every vector of the partition before the limit cuts any. It
// explains the present's meaning statement (meaningQueryPlan) and the scoped statement a search
// picks (meaningStatementAsSearchPicksIt).
func TestSearchMeaningIssueArmTakesItsIssuesBeforeItsJoin(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the issue arm's plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "IARM", title, spec)
	processAllPending(t, database, embedder)
	// The fill's row reads done, as production's does, so the scoped search picks the statement
	// scoped on the vector's own column, not the joined one (meaningStatementFor).
	recordEmbeddingProjectKeyFill(t, database, true)
	buildWalkTwinGraphs(t, database, "IARM")
	requireUnfencedTotalsReadSearchItemsWhole(t, database, embedder, searchKinds(0).statements().meaningEvery, "",
		"set local enable_seqscan = off", "set local enable_sort = off")
	graph := func(node planNode) bool { return walkTwinPartitionGraph.MatchString(node.IndexName) }

	for _, row := range []struct {
		name      string
		statement string
		project   string
	}{
		{"every project", searchKinds(0).statements().meaningEvery, ""},
		{"one project", meaningStatementAsSearchPicksIt(t, database, "IARM"), "IARM"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, planJSON := meaningPlanOf(t, database, embedder, row.statement, row.project,
				"set local enable_seqscan = off", "set local enable_sort = off")
			walk := root.find(func(node planNode) bool { return node.SubplanName == "CTE meaning_issue_walk" })
			if walk == nil {
				t.Fatalf("the plan has no walk of the issue arm:\n%s", planString(t, planJSON))
			}
			path := walk.pathTo(graph)
			if path == nil {
				t.Fatalf("the issue arm's walk reads no partition's graph:\n%s", planString(t, planJSON))
			}
			for above := len(path) - 2; above >= 0; above-- {
				node := path[above]
				if node.NodeType == "Limit" {
					return
				}
				outer := node.NodeType == "Nested Loop" && len(node.Plans) > 0 && node.Plans[0].find(graph) != nil
				if seesEveryRow(node.NodeType) && !outer {
					t.Fatalf("a %s stands between the issue arm's scan of %s and its limit, so the arm reads every vector before the graph cuts its candidates:\n%s",
						node.NodeType, path[len(path)-1].IndexName, planString(t, planJSON))
				}
			}
			t.Fatalf("the issue arm's scan of %s feeds no limit, so it reads every issue vector:\n%s", path[len(path)-1].IndexName, planString(t, planJSON))
		})
	}
}

// The fixture's few copies are read whole and sorted unless index scans are forced, so this plan
// differs from the larger corpus's plan under normal settings below. With the partition's graph
// built and a bound of exact reads below any count (testMeaningVectorReach), each arm walks WALK's
// partition, whose walk holds every window that qualifies, and each must read the copies of
// meaning_vectors through its walk, probe each copy's source row once, and read the projects it
// reads exactly in the scans the state of the project_key fill gives it, which name no project it
// walks whole (requireCutWalkPlan). A second project, outside the search's reach, holds windows of
// each kind (planOtherProject), so a scan bound by the kind alone reads more rows than one bound by
// the project too. The statement is explained on the same rows with the fill recorded not done and
// then done (meaningVectorParams.labelled). One control writes the source row's probe with its id
// hidden from the index, so the probe reads embeddings by kind and filters the id; the other binds
// the walked projects in each exact read again (cutExactReadWalkedBack), in each state.
func TestASearchAtACutProbesEachWindowOnceUnderForcedIndexScans(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the cut's plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(title, spec): angledVector(0.9, 2)}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "WALK", title, spec)
	processAllPending(t, database, embedder)
	buildWalkTwinGraphs(t, database, "WALK")
	fillPlanEmbeddings(t, database, embedder.Identity(), "WALK")
	fillPlanEmbeddings(t, database, embedder.Identity(), planOtherProject)
	cut := asof.CutAt(time.Now())
	parameters := searchParameters{text: "index test", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := withMeaningVectorChoice(t, t.Context(), database, parameters,
		searchMeaningQueryArguments(t.Context(), parameters, queryVector(), embedder.Identity()))
	settings := append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off", "set local enable_sort = off")
	for _, labelled := range []bool{false, true} {
		recordEmbeddingProjectKeyFill(t, database, labelled)
		bound, err := asof.Bind(searchAsOfMeaningQuery(store.TextVersions{Cut: cut.Time()}, true, 0, false, labelled), cut)
		if err != nil {
			t.Fatal(err)
		}
		statement := explaintest.Statement{SQL: bound, Args: arguments}
		plan := explainSearch(t, database, statement, settings, "analyze", fmt.Sprintf("search at the cut, the fill done %t", labelled), 1)
		if !slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool {
			return node.Loops > 0 && walkTwinPartitionGraph.MatchString(node.Index)
		}) {
			t.Fatalf("the search at the cut walks no partition's graph, so its plan shows no walk:\n%s", explaintest.Outline(t, plan))
		}
		requireCutWalkPlan(t, database, plan, labelled, "WALK")
		requireCutWalkedBackFails(t, database, statement, settings, labelled, "WALK")
		if labelled {
			continue
		}
		control := statement
		control.SQL = strings.ReplaceAll(statement.SQL, "and e.id = v.id", "and e.id || '' = v.id")
		if control.SQL == statement.SQL {
			t.Fatal("the statement at the cut probes no source row by `e.id = v.id`, which the control rewrites")
		}
		controlPlan := explainSearch(t, database, control, settings, "analyze", "the control's search at the cut", 1)
		explaintest.RequireControlFails(t, "the search at the cut", "its source rows probed with their id hidden from the index",
			"a probe of embeddings by kind from one by its primary key", controlPlan, func(tb testing.TB) {
				for _, problem := range cutWalkPlanProblems(t, database, controlPlan, labelled, "WALK") {
					tb.Errorf("%s", problem)
				}
			})
	}
}

// The corpus at this scale once let a joined test read every window again for each item. Send
// the actual search as well as explaining it: a valid plan, each arm reading its partitions exactly
// at production's bound and probing each copy's source row once, must still answer normally. A
// second project, outside the search's reach, holds windows of each kind (planOtherProject), so a
// scan bound by the kind alone reads more rows than one bound by the corpus's project too, and a
// third, which the search walks whole, holds more copies than the server reads exactly
// (fillPlanWalkedProject), so each arm's exact read must name the corpus's project and not that
// one. The search runs on the same rows with the project_key fill recorded not done and then done,
// each state's statement in the scans that state gives it (requireCutWalkPlan). The control binds
// the walked projects in each exact read again (cutExactReadWalkedBack), in each state.
func TestASearchAtACutProbesEachWindowOnceAtSmallScale(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	buildAsOfSyntheticCorpus(t, database, asOfProductionCounts.scaled(0.01), "128MB", 0)
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(newest)
	var literal string
	if err := database.Pool.QueryRow(t.Context(), `select embedding::text from public.embeddings
		where kind = 'message_block' and embedded_at <= $1 order by id limit 1`, cut.Time()).Scan(&literal); err != nil {
		t.Fatal(err)
	}
	var vector []float32
	if err := json.Unmarshal([]byte(literal), &vector); err != nil {
		t.Fatal(err)
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: vector}}
	fillPlanEmbeddings(t, database, embedder.Identity(), planOtherProject)
	fillPlanWalkedProject(t, database, embedder.Identity(), cut)
	for _, labelled := range []bool{false, true} {
		recordEmbeddingProjectKeyFill(t, database, labelled)
		statements := &statementCounter{}
		// The test reads the search's answer and plan, not its speed, so the meaning statement's 9 s
		// share of the bound at a cut is a product bound it does not mean to race: it takes a value past
		// any run. The bound of exact reads lies below the walked project's copies and above the
		// corpus's.
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder, cutStatementBound: pastTheRun,
			meaningVectorExactWindows: planFillerRows - 1})
		statement := cutReadsMeaningStatement(t, statements, handler, "/api/v1/search/results?q="+searchAtCutQuery, cut)
		plan := explainSearch(t, database, statement, searchMeaningScan, "analyze", fmt.Sprintf("scale-0.01 search, the fill done %t", labelled), 1)
		reach := statement.Args[len(statement.Args)-(2*len(meaningVectorArmKinds)+1):]
		for arm := range meaningVectorArmKinds {
			walked, exact := reach[2*arm].([]string), reach[2*arm+1].([]string)
			if !slices.Contains(walked, planWalkedProject) || slices.Contains(exact, planWalkedProject) {
				t.Fatalf("the search at the cut walks %v and reads %v exactly for its arm %d, want %s walked", walked, exact, arm, planWalkedProject)
			}
		}
		requireCutWalkPlan(t, database, plan, labelled, planWalkedProject)
		requireCutWalkedBackFails(t, database, statement, searchMeaningScan, labelled, planWalkedProject)
	}
}

// cutExactReadArray finds where an exact read at a cut binds its one array, the exact projects and
// the projects whose walks came back short (searchMeaningVectorArmAt), by the exact projects'
// parameter.
var cutExactReadArray = regexp.MustCompile(`any\(\(\$(\d+)::text\[\] \|\| \(select coalesce\(array_agg\(project\), '\{\}'\) from `)

// cutExactReadWalkedBack is sql, a statement at a cut, with each exact read binding its arm's
// walked projects again beside its array, as the read bound them before it took the one array: the
// walked projects' parameter is the one before the exact projects' (meaningVectorParams).
func cutExactReadWalkedBack(t *testing.T, sql string) string {
	t.Helper()
	walkedBack := cutExactReadArray.ReplaceAllStringFunc(sql, func(match string) string {
		exact, err := strconv.Atoi(cutExactReadArray.FindStringSubmatch(match)[1])
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("any(($%d::text[] || $%d::text[] || (select coalesce(array_agg(project), '{}') from ", exact, exact-1)
	})
	if walkedBack == sql {
		t.Fatal("the statement at the cut binds no exact read's array of its exact and short projects, which the control rewrites")
	}
	return walkedBack
}

// requireCutWalkedBackFails fails the test unless the plan of statement with its walked projects
// bound in each exact read again (cutExactReadWalkedBack), explained under settings, fails
// cutWalkPlanProblems' test that no exact read names a project of walked, labelled being whether
// the statement is the one written once the project_key fill is done.
func requireCutWalkedBackFails(t *testing.T, database *store.Store, statement explaintest.Statement, settings []string, labelled bool, walked ...string) {
	t.Helper()
	control := statement
	control.SQL = cutExactReadWalkedBack(t, statement.SQL)
	controlPlan := explainSearch(t, database, control, settings, "analyze", "the walked-back control's search at the cut", 1)
	explaintest.RequireControlFails(t, "the search at the cut", "its walked projects bound in each exact read again",
		"an exact read that reads no project it walks whole from one that reads them all", controlPlan, func(tb testing.TB) {
			for _, problem := range cutWalkPlanProblems(t, database, controlPlan, labelled, walked...) {
				tb.Errorf("%s", problem)
			}
		})
}

// fillPlanEmbeddings writes planFillerRows rows of embeddings of each of the issue, ask and message
// window kinds under model's identity, each with a vector and of project, with their copy into
// meaning_vectors paused (meaning_vectors_insert), so no arm walks them and no read of the windows
// of no project reads them, then analyzes embeddings. A deployment's embeddings holds many rows of
// each kind under one model, where a plan test's fixture holds a handful, and the planner chooses
// each source row's probe by how many rows each index of embeddings would hand it: on a handful,
// an index of the model (embeddings_vector_model) or of the kind (embeddings_window_owner) costs it
// no more than the primary key does. Each row's id names its project, so a fixture can fill several.
func fillPlanEmbeddings(t *testing.T, database *store.Store, model, project string) {
	t.Helper()
	ctx := t.Context()
	setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert")
	if _, err := database.Pool.Exec(ctx, `
		insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, created_at, covers, project_key)
		select k.kind, k.kind || '/filler-' || $3 || '-' || n || '#0', 'filler', 'filler', 'filler', $1, $2::vector,
		       now() - interval '1 day', now() - interval '1 day', '{}'::text[], $3
		  from unnest(array['issue', 'ask_part', 'message_block']) k (kind), generate_series(1, $4::int) n`,
		model, embed.Literal(angledVector(0.1, 7)), project, planFillerRows); err != nil {
		t.Fatalf("write the filler rows of embeddings: %v", err)
	}
	setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert")
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze: %v", err)
	}
}

// planFillerRows is how many rows of each window kind fillPlanEmbeddings writes.
const planFillerRows = 1000

// planOtherProject is the project of the windows the cut's plan tests add outside the search's
// reach (fillPlanEmbeddings), no project of the projects table, so that an exact read bound by its
// kind alone reads more rows than one bound by the project it reads.
const planOtherProject = "PLANOTHER"

// planWalkedProject is the project the small-scale cut's plan test walks whole
// (fillPlanWalkedProject).
const planWalkedProject = "PLANWALK"

// fillPlanWalkedProject writes planWalkedProject, a project of the projects table, with
// planFillerRows windows of each of the issue, ask and message kinds under model's identity,
// embedded before cut, and their copies in its partition of meaning_vectors, and builds that
// partition's graph, so that a search at cut whose bound of exact reads lies below planFillerRows
// walks it. No item stands behind its windows, so none passes an arm's test, and its walk, holding
// every window that does, is whole: the search has nothing of it to read exactly.
func fillPlanWalkedProject(t *testing.T, database *store.Store, model string, cut asof.Cut) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Plan walked', 'alice')`, planWalkedProject); err != nil {
		t.Fatalf("create %s: %v", planWalkedProject, err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make %s's partition of meaning_vectors: %v", planWalkedProject, err)
	}
	setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert")
	if _, err := database.Pool.Exec(ctx, `
		insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, created_at, covers, project_key)
		select k.kind, k.kind || '/walked-' || n || '#0', 'walked', 'walked', 'walked', $1, $2::vector,
		       $3::timestamptz - interval '1 hour', $3::timestamptz - interval '1 hour', '{}'::text[], $4
		  from unnest(array['issue', 'ask_part', 'message_block']) k (kind), generate_series(1, $5::int) n`,
		model, embed.Literal(angledVector(0.2, 9)), cut.Time(), planWalkedProject, planFillerRows); err != nil {
		t.Fatalf("write %s's windows: %v", planWalkedProject, err)
	}
	setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert")
	if _, err := database.Pool.Exec(ctx, `insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select project_key, kind, id, id, model, embedding::halfvec(1536) from public.embeddings where project_key = $1`, planWalkedProject); err != nil {
		t.Fatalf("copy %s's windows into meaning_vectors: %v", planWalkedProject, err)
	}
	buildWalkTwinGraphs(t, database, planWalkedProject)
}

// cutArmNames is the name each meaning arm of a search at a cut writes its CTEs under
// (searchAsOfArm), by its kind: <name>_walk, <name>_exact, <name>_short and <name>_none.
var cutArmNames = map[string]string{"issue": "meaning_issue_cut", "ask": "meaning_ask_cut", "message": "meaning_message_cut"}

// meaningVectorCopies reports whether relation, as a plan names it, holds copies of meaning_vectors:
// a project's partition, or the default partition, where the copies of a project with no partition
// of its own stand until the maintenance pass makes it one (store/README.md, "Meaning vectors").
func meaningVectorCopies(relation string) bool {
	return walkTwinPartition.MatchString(relation) || relation == "meaning_vectors_default" || relation == "meaning_vectors"
}

// requireCutWalkPlan fails the test with each problem cutWalkPlanProblems finds in plan, labelled
// being whether its statement is the one written once the project_key fill is done and walked
// naming the projects the search walks whole, and prints the plan's outline where it finds one.
func requireCutWalkPlan(t *testing.T, database *store.Store, plan json.RawMessage, labelled bool, walked ...string) {
	t.Helper()
	problems := cutWalkPlanProblems(t, database, plan, labelled, walked...)
	for _, problem := range problems {
		t.Error(problem)
	}
	if len(problems) > 0 {
		t.Logf("the plan at the cut:\n%s", explaintest.Outline(t, plan))
	}
}

// cutWalkPlanProblems is a phrase for each way plan, of a search at a cut, falls short of the walk's
// budget: each meaning arm reads the copies of meaning_vectors through its walk alone, reads each
// copy's source row in embeddings by one probe of its primary key, and reads the projects it reads
// exactly from embeddings in the scans the state of the project_key fill gives it. Every read of
// embeddings in an arm but its exact read and its read of the windows of no project is an index
// scan whose condition binds the window's kind and id, never a scan or a filter by kind, and those
// probes run no more times than the arm's reads of meaning_vectors hand up copies. The exact read,
// found by its shape (cutReadsExactTests), reads embeddings in scans that each run at most once
// and each bind the arm's kind and the projects it reads in their index conditions, since a scan
// bound by its kind alone reads every project's windows of that kind: once the fill is done
// (labelled), one scan of its projects' rows; before, that scan and one of the rows labelled with
// no project (meaningVectorParams.labelled). No condition names a project of walked, the projects
// the search walks whole: a walk that holds every window that qualifies leaves its project nothing
// to read exactly. The read of the windows of no project (<name>_none, cutArmNames) reads embeddings
// in one physical scan that runs at most once. A bitmap scan and its index children are one read,
// and each of those children's conditions is the read's. plan must be analyzed: without ANALYZE
// each node's loops are 0, and a repeated probe goes unseen.
func cutWalkPlanProblems(t *testing.T, database *store.Store, plan json.RawMessage, labelled bool, walked ...string) []string {
	t.Helper()
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the cut's plan holds no meaning arms:\n%s", explaintest.Outline(t, plan))
	}
	var problems []string
	for _, kind := range searchKindsAsked(searchMeaningUnindexedKinds) {
		window := searchMeaningArmKinds[kind]
		nodes := arms[window]
		none := map[int]bool{}
		for _, at := range nodes {
			if tree.nodes[at].SubplanName == "CTE "+cutArmNames[kind]+"_none" {
				for _, under := range explaintest.Subtree(tree.nodes, at) {
					none[under] = true
				}
			}
		}
		exactScans, _ := cutReadsExactTests(t, tree, catalog, nodes, func(at int) bool { return none[at] })
		underExact := func(at int) bool { return tree.above(at, func(above int) bool { return exactScans[above] }) }
		var copies, probes float64
		var noneScans, exactReads []int
		for _, at := range nodes {
			node := tree.nodes[at]
			relation := tree.relationOf(t, at, catalog)
			switch {
			case meaningVectorCopies(relation):
				if node.Type != "Bitmap Index Scan" {
					copies += node.Rows * node.Loops
				}
			case relation != "embeddings":
			case none[at]:
				if tree.physicalScanOf(t, at, "embeddings", catalog) {
					noneScans = append(noneScans, at)
				}
			case exactScans[at]:
				exactReads = append(exactReads, at)
			case underExact(at):
			case !cutReadsSourceProbe(node):
				problems = append(problems, fmt.Sprintf("SOURCE PROBE: the %s arm reads embeddings by %s under %q, not by a probe of its primary key that binds the window's kind and id",
					kind, node, node.IndexCond))
			default:
				probes += node.Loops
			}
		}
		if probes > copies {
			problems = append(problems, fmt.Sprintf("SOURCE PROBE: the %s arm probes embeddings %.0f times for the %.0f copies its reads of meaning_vectors hand up, want at most one probe for each",
				kind, probes, copies))
		}
		if len(noneScans) > 1 || len(noneScans) == 1 && tree.nodes[noneScans[0]].Loops > 1 {
			problems = append(problems, fmt.Sprintf("SINGLE READ: the %s arm's read of the windows of no project reads embeddings in %d scans, want one that runs at most once:\n%s",
				kind, len(noneScans), tree.describe(noneScans)))
		}
		problems = append(problems, cutExactReadProblems(tree, kind, window, exactReads, labelled, walked)...)
		t.Logf("the %s arm at the cut probes embeddings %.0f times for %.0f copies of meaning_vectors", kind, probes, copies)
	}
	return problems
}

// cutExactReadProblems is a phrase for each way exactReads, the physical scans of embeddings of the
// exact read of the arm of kind, whose windows are of kind window, falls short of its scans: once
// the project_key fill is done (labelled), one scan whose index conditions bind the window's kind
// and its projects (project_key = ANY); before, that scan and one whose conditions bind the kind
// and no project (project_key IS NULL). Each runs at most once, and no condition names a project of
// walked. A scan's conditions are an index scan's own, or every index condition of a bitmap scan's
// index children.
func cutExactReadProblems(tree searchPlanTree, kind, window string, exactReads []int, labelled bool, walked []string) []string {
	labels := []string{"project_key = ANY"}
	if !labelled {
		labels = append(labels, "project_key IS NULL")
	}
	if len(exactReads) != len(labels) {
		return []string{fmt.Sprintf("EXACT READ: the %s arm's exact read reads embeddings in %d scans, want %d (%s) with the project_key fill done %t:\n%s",
			kind, len(exactReads), len(labels), strings.Join(labels, ", "), labelled, tree.describe(exactReads))}
	}
	var problems []string
	bound := map[string]bool{}
	for _, at := range exactReads {
		read := tree.nodes[at]
		if read.Loops > 1 {
			problems = append(problems, fmt.Sprintf("EXACT READ: the %s arm's exact read runs its scan %s %.0f times, want once", kind, read, read.Loops))
		}
		conditions := []string{read.IndexCond}
		if read.Type == "Bitmap Heap Scan" {
			conditions = nil
			for _, under := range explaintest.Subtree(tree.nodes, at) {
				if tree.nodes[under].Type == "Bitmap Index Scan" {
					conditions = append(conditions, tree.nodes[under].IndexCond)
				}
			}
		}
		if len(conditions) == 0 {
			conditions = []string{""}
		}
		for _, condition := range conditions {
			label := ""
			for _, candidate := range labels {
				if strings.Contains(condition, candidate) {
					label = candidate
				}
			}
			if !strings.Contains(condition, "kind = '"+window+"'") || label == "" {
				problems = append(problems, fmt.Sprintf("EXACT READ: the %s arm's exact read reads embeddings by %s under %q, want an index condition that binds the kind %s and %s",
					kind, read, condition, window, strings.Join(labels, " or ")))
			}
			bound[label] = true
			for _, project := range walked {
				if strings.Contains(condition, project) {
					problems = append(problems, fmt.Sprintf("EXACT READ: the %s arm's exact read reads the windows of %s, a project the search walks whole, under %q",
						kind, project, condition))
				}
			}
		}
	}
	for _, label := range labels {
		if !bound[label] {
			problems = append(problems, fmt.Sprintf("EXACT READ: no scan of the %s arm's exact read binds %s", kind, label))
		}
	}
	return problems
}

// seesEveryRow answers whether a node standing between a window arm's index scan and its LIMIT
// would have to read every row that scan hands up: a join brings the item's tables in below the
// limit, and a sort re-orders what the index already ordered. Either is the shape INFRA-988
// measured, and either costs the index its ordering.
func seesEveryRow(nodeType string) bool {
	return strings.Contains(nodeType, "Join") || nodeType == "Nested Loop" ||
		nodeType == "Sort" || nodeType == "Incremental Sort"
}

// planNode is the part of one EXPLAIN (FORMAT JSON) plan node these tests read. A keyword arm's
// match can be written on any of the three condition fields - an index condition, the recheck a
// bitmap heap scan makes, or a filter - and the issue arm's test below asks which, so all three
// are read, with the join filter a node that names no relation of its own carries. Relation is
// the table a scan reads, which is how a test asks what stands inside an arm's own limit
// (TestTheScopedMeaningStatementReadsTheProjectPartition) rather than above it.
type planNode struct {
	NodeType    string     `json:"Node Type"`
	Alias       string     `json:"Alias,omitempty"`
	Relation    string     `json:"Relation Name,omitempty"`
	IndexName   string     `json:"Index Name,omitempty"`
	IndexCond   string     `json:"Index Cond,omitempty"`
	RecheckCond string     `json:"Recheck Cond,omitempty"`
	Filter      string     `json:"Filter,omitempty"`
	JoinFilter  string     `json:"Join Filter,omitempty"`
	SubplanName string     `json:"Subplan Name,omitempty"`
	Plans       []planNode `json:"Plans,omitempty"`
}

// conditions are every condition the node carries, in no particular order.
func (node planNode) conditions() []string {
	return []string{node.IndexCond, node.RecheckCond, node.Filter, node.JoinFilter}
}

// find answers the first node of the subtree rooted at node, depth first, that match accepts.
func (node *planNode) find(match func(planNode) bool) *planNode {
	if match(*node) {
		return node
	}
	for i := range node.Plans {
		if found := node.Plans[i].find(match); found != nil {
			return found
		}
	}
	return nil
}

// pathTo answers the nodes from this one down to the first node of its subtree, depth first,
// that match accepts - this node first, the matched one last - or nil when none does, so a
// caller can read what stands above a scan as well as that the scan is there.
func (node *planNode) pathTo(match func(planNode) bool) []planNode {
	if match(*node) {
		return []planNode{*node}
	}
	for i := range node.Plans {
		if found := node.Plans[i].pathTo(match); found != nil {
			return append([]planNode{*node}, found...)
		}
	}
	return nil
}

func planString(t *testing.T, planJSON []byte) string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(planJSON, &decoded); err != nil {
		t.Fatalf("decode explain output: %v", err)
	}
	pretty, err := json.MarshalIndent(decoded, "", "  ")
	if err != nil {
		t.Fatalf("re-encode explain output: %v", err)
	}
	return string(pretty)
}

// The related-item check's keyword legs match every kind through one match of search_items'
// vector (relatedKeywordMatches), which is an index condition of its own, so the planner reads
// search_items' GIN index (searchBM25CountIndex) for it. Before INFRA-1042 the issue arm of the
// keyword legs made one predicate do two jobs - `(i.search @@ q.tsq or i.key = any(q.own_keys))` -
// and the plan carried that OR whole, as a join filter over a sequential scan of issues or at best
// as the recheck of a BitmapOr, which re-tested every candidate row's vector on the heap. The
// check's legs carry no arm of the issues a query names by key, and the search of the present
// reads them in an arm of its own, through the primary key, beside the issues its bm25 read
// ranks.
//
// So four things are held. The check's match (relatedKeywordMatchesQuery), the statement of its
// own both stages take their keyword rows from, reads search_items_search under a condition
// naming nothing but the match. The check's keyword statement, bound with the match's rows, reads
// no row of search_items (requireNoSearchItemsRead). The search of the present reads search_items
// through its bm25 read's ordered scans and its statement's count alone
// (requirePresentSearchReads). And in none of the plans does a condition test the vector and the
// key together, which is the shape that cost the arm its index.
//
// Sequential scans are off for the plan, as every plan test in this package runs: a fixture of a
// handful of rows is read fastest whole whatever indexes exist, so this says the arm's shape
// permits the index scan, which is the claim under test. What a corpus of production's size
// makes the planner choose is scripts/search-measure's to measure.
func TestTheKeywordStatementsMatchTheirVectorsThroughAnIndex(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "The astrolabe measures altitude.\n")
	ctx := context.Background()

	terms := relatedTerms{Terms: []relatedTerm{{Lexeme: "astrolabe", IDF: 2.5}}, TSQuery: "'astrolabe'"}
	match := planWithoutSeqScans(t, database, relatedKeywordMatchesQuery, relatedMatchArguments("", everyProjectViewer, terms)...)
	matched := false
	for _, scan := range explaintest.IndexScans(t, match) {
		if scan.Index != searchBM25CountIndex {
			continue
		}
		matched = true
		if !strings.Contains(scan.Cond, "@@") {
			t.Errorf("%s is read under %q, want the tsquery match as its condition:\n%s", searchBM25CountIndex, scan.Cond, match)
		}
	}
	if !matched {
		t.Fatalf("no scan of the related-item check's match plan reads %s, so its vector match is no index condition:\n%s",
			searchBM25CountIndex, match)
	}

	drainSearchItems(t, ctx, database)
	relatedArguments := slices.Concat([]any{
		terms.TSQuery, "", suggestionSearchDepth, "astrolabe", headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
	}, relatedMatchesOver(t, database, "", everyProjectViewer, terms).arguments(), documentSearchSeen())
	related := planWithoutSeqScans(t, database, relatedKeywordQuery, relatedArguments...)
	requireNoSearchItemsRead(t, "the related-item check's keyword statement", related)

	parameters := searchParameters{text: "astrolabe", limit: searchDefaultLimit, viewer: everyProjectViewer}
	present := planWithoutSeqScans(t, database, searchKinds(0).statements().keyword, presentKeywordArguments(t, ctx, database, parameters)...)
	requirePresentSearchReads(t, ctx, database, "the keyword statement of the present", parameters, present, "set local enable_seqscan = off")

	for name, plan := range map[string]json.RawMessage{
		"the related-item check's match":             match,
		"the related-item check's keyword statement": related,
		"the keyword statement of the present":       present,
	} {
		var root planNode
		if err := json.Unmarshal(plan, &root); err != nil {
			t.Fatalf("decode the plan tree: %v", err)
		}
		both := root.find(func(node planNode) bool {
			for _, condition := range node.conditions() {
				if strings.Contains(condition, "@@") && strings.Contains(condition, "own_keys") {
					return true
				}
			}
			return false
		})
		if both != nil {
			t.Fatalf("%s's plan still tests the vector and the issue's key in one condition at %s, which no index serves:\n%s",
				name, both.NodeType, plan)
		}
	}
}

// searchPlanSettings is what the plans of the search statements below are read under.
// Sequential scans off alone is not enough, for the reason refs' planSettings gives: the planner
// can still hash or merge a whole relation into a join, reading it under a node that carries no
// index condition, so both are off as well, and what is left is the nested loop over an index
// each arm is written for. Sorts are off for the reason
// TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan gives: on a fixture's few rows a meaning
// arm is read through embeddings_pkey and sorted whatever its shape, rather than ordered by the
// HNSW index its shape permits. Incremental sorts are off with them, or the planner keeps a sort
// off a `distinct on` by reading the table it is keyed on whole in that key's order (the comment
// arm's comments, through comments_pkey) and sorting the rest of each group, where with both off
// it sorts what it read through the arm's own index. So a plan says what the statement's shape
// permits, not what a corpus's planner would choose.
var searchPlanSettings = []string{
	"set local enable_seqscan = off",
	"set local enable_hashjoin = off",
	"set local enable_mergejoin = off",
	"set local enable_sort = off",
	"set local enable_incremental_sort = off",
}

// searchStatementPlan is one plan of a statement the plan tests below read: mode names which.
type searchStatementPlan struct {
	mode string
	plan json.RawMessage
}

// searchStatementPlans is both plans of statement bound to arguments, each read under
// searchPlanSettings on connection: the generic plan a prepared statement settles on
// (explaintest.GenericPlan, prepared under name with the parameter types Postgres gives the
// statement and executed with arguments as literals of those types, statementLiterals), and the
// plan Postgres builds knowing the values bound (searchStatementPlanWithValues).
func searchStatementPlans(t *testing.T, connection *pgxpool.Conn, name, statement string, arguments []any) []searchStatementPlan {
	t.Helper()
	ctx := context.Background()
	types, literals := statementLiterals(t, connection, statement, arguments)
	generic := explaintest.GenericPlan(t, ctx, connection, name, statement, types, literals, searchPlanSettings...)
	return []searchStatementPlan{{"generic", generic}, {"with values", searchStatementPlanWithValues(t, connection, statement, arguments)}}
}

// searchStatementPlanWithValues is the plan Postgres builds for statement knowing the values of
// arguments, under searchPlanSettings and force_custom_plan, the plan mode every meaning search
// runs in (searchMeaningScan), in a transaction on connection that it rolls back.
func searchStatementPlanWithValues(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction a statement is explained with its values in: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(slices.Clone(searchPlanSettings), "set local plan_cache_mode = force_custom_plan") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement with its values: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

// statementLiterals is what explaintest.GenericPlan prepares statement under and executes it
// with: the type Postgres gives each of its parameters (statementTypes), and each of arguments
// written as a literal of that type, which Postgres writes itself (quote_nullable over the value
// cast to text), so no value is spelled by hand.
func statementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = statementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	for index, typeName := range types {
		var literal string
		if err := connection.QueryRow(ctx, "select quote_nullable(($1::"+typeName+")::text)", arguments[index]).Scan(&literal); err != nil {
			t.Fatalf("write $%d as a literal of %s: %v", index+1, typeName, err)
		}
		literals = append(literals, literal+"::"+typeName)
	}
	return types, literals
}

// statementTypes is the type Postgres gives each of statement's parameters, read from the
// server's own description of the statement as pgx reads it before it binds one.
func statementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	types := make([]string, len(description.ParamOIDs))
	for index, oid := range description.ParamOIDs {
		if err := connection.QueryRow(ctx, "select format_type($1, null)", oid).Scan(&types[index]); err != nil {
			t.Fatalf("name the type of $%d: %v", index+1, err)
		}
	}
	return types
}

// planIndexCatalog answers, from the catalog, the table an index a plan names is on, the access
// method it is built with (hnsw, gin, btree) and the predicate of a partial index, each index read
// once: a Bitmap Index Scan names its index and no relation, what kind of read an index scan is
// depends on its index, and a scan of a partial index carries no condition its predicate implies.
type planIndexCatalog struct {
	database *store.Store
	read     map[string][3]string
}

func newPlanIndexCatalog(database *store.Store) *planIndexCatalog {
	return &planIndexCatalog{database: database, read: map[string][3]string{}}
}

func (c *planIndexCatalog) of(t *testing.T, index string) (table, method string) {
	t.Helper()
	known := c.index(t, index)
	return known[0], known[1]
}

// predicate is the predicate of a partial index, as pg_get_expr writes it, and empty for an index
// that holds every row of its table.
func (c *planIndexCatalog) predicate(t *testing.T, index string) string {
	t.Helper()
	return c.index(t, index)[2]
}

func (c *planIndexCatalog) index(t *testing.T, index string) [3]string {
	t.Helper()
	if known, ok := c.read[index]; ok {
		return known
	}
	var known [3]string
	if err := c.database.Pool.QueryRow(context.Background(), `
		select i.indrelid::regclass::text, am.amname::text, coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		 where i.indexrelid = $1::regclass`, index).Scan(&known[0], &known[1], &known[2]); err != nil {
		t.Fatalf("read the table, access method and predicate of the index %s: %v", index, err)
	}
	c.read[index] = known
	return known
}

// searchPlanTree is a plan's nodes in the order explaintest.Nodes walks them, with each node's
// children (explaintest.Children), and the plan's JSON, which a failure outlines.
type searchPlanTree struct {
	nodes    []explaintest.Node
	children [][]int
	plan     json.RawMessage
}

func newSearchPlanTree(t testing.TB, plan json.RawMessage) searchPlanTree {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return searchPlanTree{nodes: nodes, children: explaintest.Children(nodes), plan: plan}
}

// relationOf is the table the node at position at reads: the relation it names, or, for a
// Bitmap Index Scan, which names none, the table its index is on.
func (tree searchPlanTree) relationOf(t *testing.T, at int, catalog *planIndexCatalog) string {
	t.Helper()
	node := tree.nodes[at]
	if node.Relation == "" && node.Index != "" {
		table, _ := catalog.of(t, node.Index)
		return table
	}
	return node.Relation
}

// reads reports whether any node of nodes reads relation.
func (tree searchPlanTree) reads(t *testing.T, nodes []int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return slices.ContainsFunc(nodes, func(at int) bool { return tree.relationOf(t, at, catalog) == relation })
}

// underRelation reports whether a node above at already accounts for a read of relation.
func (tree searchPlanTree) underRelation(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.above(at, func(above int) bool { return tree.relationOf(t, above, catalog) == relation })
}

// above reports whether holds is true of a node above at: its parent, or a parent of that node, up
// to the plan's root.
func (tree searchPlanTree) above(at int, holds func(above int) bool) bool {
	for above := tree.nodes[at].Parent; above >= 0; above = tree.nodes[above].Parent {
		if holds(above) {
			return true
		}
	}
	return false
}

// physicalScanOf counts a bitmap heap scan and its index children as one read. A correlated
// SubPlan below another scan is still a separate read, not part of that bitmap scan.
func (tree searchPlanTree) physicalScanOf(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.relationOf(t, at, catalog) == relation &&
		(tree.nodes[at].Type != "Bitmap Index Scan" || !tree.underRelation(t, at, relation, catalog))
}

// kindsArms is the arms of a meaning statement's kinds CTE: the children of the first Append
// under the plan named for the CTE that holds the kinds union, each the subtree of one select of
// its union, a keyword arm or a meaning arm, and false where the plan holds no such plan or
// Append. A weighted meaning statement reads kinds twice (ranked and totals), so Postgres plans it
// once as a CTE of its own, `CTE kinds`, which is how a plan without VERBOSE, naming no output,
// still tells the union's arms from the rest of it. A meaning statement of the present reads kinds
// once, through ranked, so Postgres plans both inline into the first CTE it reads more than once.
// That is `CTE ranked_legs` where the statement reads the own windows of the documents or
// comments its keyword arms keep, since legs and each kind's walk read ranked_legs; there `CTE
// legs` is the union of ranked_legs and the own-window reads, whose first Append holds no kinds
// arm. Elsewhere it is `CTE legs`, which the fused score and legs_unique both read
// (searchBM25MeaningPage, searchOwnWindowLegs).
func (tree searchPlanTree) kindsArms() ([]int, bool) {
	cte := -1
	for _, name := range []string{"CTE kinds", "CTE ranked_legs", "CTE legs"} {
		if cte = slices.IndexFunc(tree.nodes, func(node explaintest.Node) bool { return node.SubplanName == name }); cte >= 0 {
			break
		}
	}
	if cte < 0 {
		return nil, false
	}
	for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
		if tree.nodes[queue[0]].Type == "Append" {
			return tree.children[queue[0]], true
		}
		queue = append(queue, tree.children[queue[0]]...)
	}
	return nil, false
}

// embeddingsKind matches the window kind a scan of embeddings tests, as a plan writes it.
var embeddingsKind = regexp.MustCompile(`kind = '([a-z_]+)'`)

// meaningArms is every arm of the kinds CTE that reads embeddings or a partition of
// meaning_vectors, which only a meaning arm does, by the kind its scan tests (`issue`,
// `document_block`, ...), and false where the plan holds no kinds CTE. An arm of meaning_vectors
// reads its copies in CTEs it materializes (searchMeaningVectorArm's walk and exact read), so an
// arm's nodes are its subtree with the subtree of each CTE it scans. A scan of a partial index tests
// no condition the index's predicate implies, so the scan of a partial index on one kind, such as
// embeddings_cosine_issue, names its kind in that predicate alone, which is read from the catalog.
func (tree searchPlanTree) meaningArms(t *testing.T, catalog *planIndexCatalog) (map[string][]int, bool) {
	t.Helper()
	arms, found := tree.kindsArms()
	if !found {
		return nil, false
	}
	meaning := map[string][]int{}
	for _, arm := range arms {
		nodes := tree.throughCTEs(arm)
		for _, at := range nodes {
			relation := tree.relationOf(t, at, catalog)
			if relation != "embeddings" && relation != "meaning_vectors" && !walkTwinPartition.MatchString(relation) {
				continue
			}
			node := tree.nodes[at]
			tested := node.IndexCond + " " + node.RecheckCond + " " + node.Filter
			if node.Index != "" {
				tested += " " + catalog.predicate(t, node.Index)
			}
			if kind := embeddingsKind.FindStringSubmatch(tested); kind != nil {
				meaning[kind[1]] = nodes
				break
			}
		}
	}
	return meaning, true
}

// throughCTEs is the subtree of the node at root with the subtree of each CTE a node of it scans,
// and of each CTE those scan, each node once. A CTE defined inside a subtree it already holds is
// not followed by its name: the subtree holds it, and another arm can define a CTE of that name.
func (tree searchPlanTree) throughCTEs(root int) []int {
	var nodes []int
	held := map[int]bool{}
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		subtree := explaintest.Subtree(tree.nodes, queue[0])
		for _, at := range subtree {
			if !held[at] {
				held[at] = true
				nodes = append(nodes, at)
			}
		}
		for _, at := range subtree {
			name := tree.nodes[at].CTE
			if name == "" {
				continue
			}
			defined := func(node explaintest.Node) bool { return node.SubplanName == "CTE "+name }
			if slices.ContainsFunc(subtree, func(at int) bool { return defined(tree.nodes[at]) }) {
				continue
			}
			if cte := slices.IndexFunc(tree.nodes, defined); cte >= 0 && !held[cte] {
				queue = append(queue, cte)
			}
		}
	}
	return nodes
}

// describe is nodes one to a line, as a failure prints them.
func (tree searchPlanTree) describe(nodes []int) string {
	lines := make([]string, 0, len(nodes))
	for _, at := range nodes {
		lines = append(lines, tree.nodes[at].String())
	}
	return strings.Join(lines, "\n")
}

// meaningStatementPair compares the shared arm generator with a frozen statement and arguments.
type meaningStatementPair struct {
	name, live, main         string
	arguments, mainArguments []any
	documentArmExcluded      bool
}

// meaningStatementPairs covers all scopes and kind sets, plus the related-item exclusions.
// Actual present-time statements mask document arms; these pairs exercise the arm generator.
func (f documentSearchFixture) meaningStatementPairs(t *testing.T) []meaningStatementPair {
	t.Helper()
	// related is a related-item meaning statement's arguments over this fixture: this build's,
	// bound with the rows the check's match answered (relatedArgumentsFor) and the meaning vector
	// choice the check binds (relatedMeaningSearch), and main's, bound with the lexemes and their
	// idf that main's text matches itself (relatedLexemeArgumentsFor).
	related := func(project string, excluding bool) (live, main []any) {
		_, live = f.relatedArgumentsFor(t, project)
		_, lexemed := f.relatedLexemeArgumentsFor(project)
		if excluding {
			owners := []string{"issue:" + f.issueKey}
			live, lexemed = append(live, owners), append(lexemed, owners)
		}
		live = withMeaningVectorChoice(t, t.Context(), f.database, searchParameters{project: project, viewer: everyProjectViewer},
			append(live, documentSearchSeen()...))
		return live, withoutViewer(searchArgumentsWithoutOrigins(append(lexemed, documentSearchSeen()...)))
	}
	var pairs []meaningStatementPair
	for set := range searchKinds(len(searchStatementsByKinds)) {
		main := mainAt4975Statements(uint8(set)).fields()
		for i, field := range set.statements().fields() {
			if field.name == searchKeywordField {
				continue
			}
			project, scope := f.project, meaningOneProject
			switch field.name {
			case searchMeaningEveryField:
				project, scope = "", meaningEveryProject
			case searchMeaningJoinedField:
				scope = meaningOneProjectJoined
			}
			parameters := searchParameters{text: documentSearchWord, project: project, limit: searchDefaultLimit, kinds: set, viewer: everyProjectViewer}
			arguments := searchMeaningQueryArguments(t.Context(), parameters, queryVector(), f.embedder.Identity())
			pairs = append(pairs, meaningStatementPair{
				searchSetStatementName(set, field.name), fullMeaningArmStatement(scope, set), main[i].text,
				withMeaningVectorChoice(t, t.Context(), f.database, parameters, slices.Clip(arguments)), mainAt4975Arguments(arguments, true),
				set != searchNoKind && !slices.Contains(searchKindsAsked(set), "document"),
			})
		}
	}
	for _, pair := range []struct {
		name, live, main string
		project          string
		excluding        bool
	}{
		{"relatedMeaningQuery", fullRelatedMeaningArmStatement(meaningEveryProject, false), mainAt4975RelatedMeaningQuery, "", false},
		{"relatedMeaningScopedQuery", fullRelatedMeaningArmStatement(meaningOneProject, false), mainAt4975RelatedMeaningScopedQuery, f.project, false},
		{"relatedMeaningJoinedQuery", fullRelatedMeaningArmStatement(meaningOneProjectJoined, false), mainAt4975RelatedMeaningJoinedQuery, f.project, false},
		{"relatedMeaningExcludingQuery", fullRelatedMeaningArmStatement(meaningEveryProject, true), mainAt4975RelatedMeaningExcludingQuery, "", true},
		{"relatedMeaningScopedExcludingQuery", fullRelatedMeaningArmStatement(meaningOneProject, true), mainAt4975RelatedMeaningScopedExcludingQuery,
			f.project, true},
		{"relatedMeaningJoinedExcludingQuery", fullRelatedMeaningArmStatement(meaningOneProjectJoined, true), mainAt4975RelatedMeaningJoinedExcludingQuery,
			f.project, true},
	} {
		arguments, mainArguments := related(pair.project, pair.excluding)
		pairs = append(pairs, meaningStatementPair{pair.name, pair.live, pair.main, arguments, mainArguments, false})
	}
	for at := range pairs {
		if pairs[at].mainArguments == nil {
			pairs[at].mainArguments = withoutViewer(searchArgumentsWithoutOrigins(pairs[at].arguments))
		}
	}
	return pairs
}

// TestNoMeaningDocumentArmReadsArtifactVersions checks generic and custom plans of the shared
// arm generator against the frozen reference. The old arm must read artifact_versions; the new
// arm must not. Sets excluding documents must not plan that arm, except searchNoKind, which
// retains all typed arms and filters their rows after the union.
func TestNoMeaningDocumentArmReadsArtifactVersions(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	catalog := newPlanIndexCatalog(fixture.database)

	prepared := 0
	for _, statement := range fixture.meaningStatementPairs(t) {
		t.Run(statement.name, func(t *testing.T) {
			for _, side := range []struct {
				text, whose           string
				arguments             []any
				documentArmExcluded   bool
				readsArtifactVersions bool
			}{
				{statement.live, "this build's", statement.arguments, statement.documentArmExcluded, false},
				{statement.main, "main's at 497581c7", statement.mainArguments, false, true},
			} {
				prepared++
				for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("meaning_document_arm_%d", prepared), side.text, side.arguments) {
					tree := newSearchPlanTree(t, plan.plan)
					arms, found := tree.meaningArms(t, catalog)
					arm, documents := arms["document_block"]
					if !found || documents == side.documentArmExcluded {
						t.Fatalf("%s, %s text's %s plan: kinds union found=%t, document arm found=%t, want document arm=%t:\n%s",
							statement.name, side.whose, plan.mode, found, documents, !side.documentArmExcluded,
							tree.describe(explaintest.Subtree(tree.nodes, 0)))
					}
					if side.documentArmExcluded {
						continue
					}
					switch reads := tree.reads(t, arm, "artifact_versions", catalog); {
					case reads && !side.readsArtifactVersions:
						t.Errorf("%s, %s text's %s plan reads artifact_versions in its meaning document arm:\n%s",
							statement.name, side.whose, plan.mode, tree.describe(arm))
					case !reads && side.readsArtifactVersions:
						t.Errorf("%s, %s text's %s plan reads no artifact_versions in its meaning document arm, so the control decides nothing:\n%s",
							statement.name, side.whose, plan.mode, tree.describe(arm))
					}
				}
			}
		})
	}
}

// searchIndexScanTypes is every plan node that reads a relation through an index and so can
// carry an "Index Cond", as explaintest.ScansWithoutIndexCond reads them.
var searchIndexScanTypes = []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}

// TestEverySearchStatementReadsEachGrowingTableThroughAnIndex checks the keyword and meaning
// statements of the present for each kind set, and their preceding BM25 reads. It checks generic
// and value-aware plans for index conditions on growing tables, except ordered HNSW and BM25
// scans and bitmap GIN scans. Whole reads of projects and the single-row fill markers
// session_projects_filled and embeddings_project_key_backfill are also allowed. It checks the
// count's search_items index and meaning arms.
//
// The fixture is newDocumentSearchFixture's two thousand documents, and two thousand each of
// issues, comments, asks and messages and ten thousand document blocks beside them
// (growWithTheData): a table of a few rows is cheapest read whole whatever the statement says,
// whether as the side of a join or as the hash a subplan tests each row against, so a plan of
// such a fixture says nothing of the statement.
//
// The keyword statement is read for a search of every project and of one; each meaning statement
// for the project form meaningStatementFor picks it for. Its meaning arms are the arms of the
// kinds CTE that read embeddings (meaningArms), three in set 0, since the present's statements
// leave the document and comment arms out (searchMeaningUnindexedKinds), and a plan in which the
// arm of a kind the set ranks and the present reads by meaning is not found fails, since it would
// say nothing of that arm. The arm of a kind the set leaves out may be in the plan or not - the
// set drops its rows above the union either way - and is held to the same when it is. The
// windows of the documents and comments the keyword arms keep (searchOwnWindowLegs) are read
// outside the kinds CTE, and are held to an index condition as every other read is. Each set's
// statements are prepared under names of their own, and each failure names the set
// (`set 5 meaningScoped`). The control is set 0's meaningEvery, which reads own windows, with its
// issue arm taken out of the union: the check must find the issue arm missing, so it reads the
// union the statement ranks by and not the own-window reads beside it.
//
// A meaning statement tests each meaning candidate against the conditions the query writes, one
// search_items row by the candidate's kind and id (searchBM25MeaningPage), and only for a query
// that writes an operator: for documentSearchWord the conditions are empty, and the plan with
// values folds the test away. Every meaning search runs its plan with values (searchMeaningScan
// sets force_custom_plan), so each meaning statement this test reads (meaningEvery, meaningScoped
// and meaningJoined) is also planned with its values bound, as a custom plan, for a query of each
// operator (searchOperatorQueries), and so is its BM25 read. These plans are read under
// searchPlanSettings, as the test's other plans are, not under searchMeaningScan's settings, and
// held to the checks of each read's index (requireKeyed, requireSearchItemsReadThroughTheCount,
// requireBM25ReadThroughItsIndexes).
// meaningScoped and meaningJoined search one project and bind the same BM25 read and answer for a
// query, so a set's read for a project and query is checked and run once. Their control is set
// 0's meaningEvery for each of searchOperatorQueries, with the test planted on an expression no
// index holds (searchMeaningConditionTest): for each query the check must find search_items read
// without its key, so a query that stops writing its operator fails here rather than passing as a
// plain word does.
//
// Each read is planned and checked once. Every statement of a set for one project binds the same
// BM25 read for documentSearchWord, so that read is checked once for the project, as each operator
// query's is. The generic plan of a text is one plan whatever values it is executed with, so the
// keyword text's generic plan is read once for its two project forms, and each form is planned
// with its own values.
func TestEverySearchStatementReadsEachGrowingTableThroughAnIndex(t *testing.T) {
	t.Parallel()
	fixture := newDocumentSearchFixture(t)
	growWithTheData(t, fixture)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	catalog := newPlanIndexCatalog(fixture.database)

	// requireKeyed holds every read of a growing table in plan to an index condition, but for the
	// reads the comment above allows without one; bm25 allows the bm25 read's ordered scans too.
	requireKeyed := func(t *testing.T, name, mode string, plan json.RawMessage, bm25 bool) searchPlanTree {
		t.Helper()
		tree := newSearchPlanTree(t, plan)
		unkeyed := 0
		for at, node := range tree.nodes {
			if node.Type != "Seq Scan" && (!slices.Contains(searchIndexScanTypes, node.Type) || node.IndexCond != "") {
				continue
			}
			unkeyed++
			relation := tree.relationOf(t, at, catalog)
			method := ""
			if node.Index != "" {
				_, method = catalog.of(t, node.Index)
			}
			switch {
			case relation == "projects", relation == "session_projects_filled", relation == "embeddings_project_key_backfill":
			case node.Type == "Index Scan" && method == "hnsw" && strings.Contains(node.OrderBy, "<=>"):
			case node.Type == "Bitmap Index Scan" && method == "gin":
			case bm25 && node.Type == "Index Scan" && method == "bm25" && strings.Contains(node.OrderBy, "<@>"):
			default:
				t.Errorf("%s, %s plan: %s reads %s with no index condition (under %q)",
					name, mode, node, relation, node.Subplan)
			}
		}
		// ScansWithoutIndexCond decodes the plan on its own, so it counts the unkeyed scans apart
		// from this walk of the tree every other check reads.
		if listed := explaintest.ScansWithoutIndexCond(t, plan); len(listed) != unkeyed {
			t.Fatalf("%s, %s plan: explaintest.ScansWithoutIndexCond names %d scans (%s) and this walk met %d",
				name, mode, len(listed), strings.Join(listed, ", "), unkeyed)
		}
		return tree
	}
	// missingArms is the arms of ranked the plan's kinds union does not hold, beside the arms it
	// does hold.
	missingArms := func(t *testing.T, tree searchPlanTree, ranked []string) ([]string, map[string][]int) {
		t.Helper()
		arms, _ := tree.meaningArms(t, catalog)
		return slices.DeleteFunc(slices.Clone(ranked), func(kind string) bool {
			_, planned := arms[kind]
			return planned
		}), arms
	}
	{
		const issueArm = "\n  union all select * from meaning_issue"
		text := searchKinds(0).statements().meaningEvery
		control := strings.Replace(text, issueArm, "", 1)
		if control == text {
			t.Fatalf("set 0's meaningEvery holds no %q for the control to take out", issueArm)
		}
		parameters := searchParameters{text: documentSearchWord, limit: searchDefaultLimit, viewer: everyProjectViewer}
		arguments := presentMeaningArguments(t, ctx, fixture.database, parameters, queryVector(), fixture.embedder.Identity())
		for _, plan := range searchStatementPlans(t, connection, "growing_reads_control", control, arguments) {
			tree := newSearchPlanTree(t, plan.plan)
			explaintest.RequireControlFails(t, "set 0 meaningEvery without its issue arm, "+plan.mode+" plan", "the control",
				"a kinds union that holds each arm the set ranks from one that lacks one", plan.plan, func(tb testing.TB) {
					if missing, arms := missingArms(t, tree, []string{"issue", "ask_part", "message_block"}); len(missing) > 0 {
						tb.Errorf("found the meaning arms %v and none of %v", slices.Sorted(maps.Keys(arms)), missing)
					}
				})
		}
	}
	{
		text := searchKinds(0).statements().meaningEvery
		if planted := len(searchMeaningConditionTest.FindAllStringIndex(text, -1)); planted != 1 {
			t.Fatalf("set 0's meaningEvery holds %d tests of a meaning candidate against the query's conditions, want 1 for the control to plant", planted)
		}
		control := searchMeaningConditionTest.ReplaceAllString(text, `s.kind || '/' || s.id = k.kind || '/' || k.id${1}and to_tsvector('english', s.text) @@ ${2}::tsquery`)
		for _, query := range searchOperatorQueries {
			parameters := searchParameters{text: query, limit: searchDefaultLimit, viewer: everyProjectViewer}
			plan := searchStatementPlanWithValues(t, connection, control,
				presentMeaningArguments(t, ctx, fixture.database, parameters, queryVector(), fixture.embedder.Identity()))
			tree := newSearchPlanTree(t, plan)
			explaintest.RequireControlFails(t, fmt.Sprintf("set 0 meaningEvery for %s with its condition test planted unindexed, with values plan", query),
				"the control", "a condition test read by its key from one that reads search_items whole", plan, func(tb testing.TB) {
					requireSearchItemsReadByKeyOrWord(tb, "the control", tree)
				})
		}
	}
	for set := range searchKinds(len(searchStatementsByKinds)) {
		// The kinds whose meaning arm the set's statements hold: each the set ranks but the ones
		// the present leaves out.
		var ranked []string
		for _, kind := range searchKindsAsked(set | searchMeaningUnindexedKinds) {
			ranked = append(ranked, searchMeaningArmKinds[kind])
		}
		number := 0
		// operatorArguments are the arguments of the meaning statements for each project and
		// operator query, keyed by both: the statements of one project bind the same BM25 read.
		operatorArguments := map[[2]string][]any{}
		// bm25Answers is, for each project, the arguments the BM25 read for documentSearchWord and
		// its capped count add after a statement's own (presentSearchArguments, given none of a
		// statement's own): the read depends on the search's parameters alone, which the set's
		// statements of one project share, so it runs once for the project rather than once for
		// each statement.
		bm25Answers := map[string][]any{}
		// bm25Read is each project whose BM25 read for documentSearchWord has been planned and
		// checked: every statement of one project binds that one read, so it is checked once, as
		// each operator query's read is below. genericRead is each text whose generic plan has
		// been read: the generic plan of a text is one plan whatever values the text is executed
		// with, so the keyword text's two project forms share it.
		bm25Read, genericRead := map[string]bool{}, map[string]bool{}
		run := func(field searchStatementField, form, project string, meaning bool) {
			name := searchSetStatementName(set, field.name) + form
			parameters := searchParameters{text: documentSearchWord, project: project, limit: searchDefaultLimit, kinds: set, viewer: everyProjectViewer}
			arguments := searchQueryArguments(ctx, parameters)
			if meaning {
				arguments = searchMeaningQueryArguments(ctx, parameters, queryVector(), fixture.embedder.Identity())
			}
			answers, read := bm25Answers[project]
			if !read {
				answers = presentSearchArguments(t, ctx, fixture.database, parameters, nil)
				bm25Answers[project] = answers
			}
			arguments = withMeaningVectorChoiceWhere(t, ctx, fixture.database, parameters, meaning, slices.Concat(arguments, answers))
			t.Run(name, func(t *testing.T) {
				if !bm25Read[project] {
					bm25Read[project] = true
					read, path := bm25ReadPlan(t, ctx, fixture.database, parameters, searchPlanSettings...)
					requireBM25ReadThroughItsIndexes(t, name, requireKeyed(t, name+", its bm25 read", "with values", read, true),
						set.candidateKinds(), path)
					// The count is a statement of its own, which pgx prepares and a keyword
					// transaction leaves to plan_cache_mode's default, so both its plans count.
					count := parameters.bm25Count()
					engine, err := readSearchEngine(ctx, connection, parameters.text)
					if err != nil {
						t.Fatalf("read %q: %v", parameters.text, err)
					}
					for _, plan := range searchStatementPlans(t, connection, fmt.Sprintf("growing_count_%d_%d", set, number), count,
						searchBM25CountArguments(parameters, engine)) {
						requireCountReadsTheGINIndex(t, name+", "+plan.mode+" plan", newSearchPlanTree(t, plan.plan))
					}
				}
				prepared := fmt.Sprintf("growing_reads_%d_%d", set, number)
				var plans []searchStatementPlan
				if genericRead[field.text] {
					plans = []searchStatementPlan{{"with values", searchStatementPlanWithValues(t, connection, field.text, arguments)}}
				} else {
					genericRead[field.text] = true
					plans = searchStatementPlans(t, connection, prepared, field.text, arguments)
				}
				for _, plan := range plans {
					tree := requireKeyed(t, name, plan.mode, plan.plan, false)
					requireSearchItemsReadByKeyOrWord(t, name+", "+plan.mode+" plan", tree)
					if !meaning {
						continue
					}
					missing, arms := missingArms(t, tree, ranked)
					if len(missing) > 0 {
						t.Fatalf("%s, %s plan: found the meaning arms %v in the kinds CTE and none of %v, which the set ranks:\n%s",
							name, plan.mode, slices.Sorted(maps.Keys(arms)), missing, tree.describe(explaintest.Subtree(tree.nodes, 0)))
					}
					for _, kind := range slices.Sorted(maps.Keys(arms)) {
						if tree.reads(t, arms[kind], "artifact_versions", catalog) {
							t.Errorf("%s, %s plan: the meaning arm of %s reads artifact_versions:\n%s",
								name, plan.mode, kind, tree.describe(arms[kind]))
						}
					}
				}
				if !meaning {
					return
				}
				for _, query := range searchOperatorQueries {
					operator := parameters
					operator.text = query
					mode := fmt.Sprintf("with values for %s", query)
					arguments, cached := operatorArguments[[2]string{project, query}]
					if !cached {
						read, path := bm25ReadPlan(t, ctx, fixture.database, operator, searchPlanSettings...)
						requireBM25ReadThroughItsIndexes(t, name+" for "+query, requireKeyed(t, name+", its bm25 read", mode, read, true),
							set.candidateKinds(), path)
						arguments = presentMeaningArguments(t, ctx, fixture.database, operator, queryVector(), fixture.embedder.Identity())
						operatorArguments[[2]string{project, query}] = arguments
					}
					plan := searchStatementPlanWithValues(t, connection, field.text, arguments)
					tree := requireKeyed(t, name, mode, plan, false)
					requireSearchItemsReadByKeyOrWord(t, name+", "+mode+" plan", tree)
				}
			})
			number++
		}
		for _, field := range set.statements().fields() {
			switch {
			case field.name == searchKeywordField:
				run(field, ", every project", "", false)
				run(field, ", one project", fixture.project, false)
			case field.name == searchMeaningEveryField:
				run(field, "", "", true)
			default:
				run(field, "", fixture.project, true)
			}
		}
	}
}

// searchMeaningArmKinds is the window kind the meaning arm of each of searchIndexedKinds tests on
// embeddings, which is how meaningArms keys the arm.
var searchMeaningArmKinds = map[string]string{
	"issue": "issue", "document": "document_block", "comment": "comment_block", "ask": "ask_part", "message": "message_block",
}

// searchOperatorQueries are queries that write each operator a search reads (searchEngine): a
// quoted phrase, an excluded word and an OR. Each gives the query conditions, so a meaning
// statement's test of each meaning candidate against them stays in the plan with values.
var searchOperatorQueries = []string{`"zebra census"`, documentSearchWord + " -" + documentSearchOldWord, documentSearchWord + " OR herd"}

// searchMeaningConditionTest is a meaning statement's test of a meaning candidate against the
// query's conditions (searchBM25MeaningPage): the candidate's search_items row by its kind and id,
// and the row's vector against the conditions, the parameter it captures.
var searchMeaningConditionTest = regexp.MustCompile(`s\.kind = k\.kind and s\.id = k\.id(\s+)and s\.search @@ (\$[0-9]+)::tsquery`)

// growWithTheData adds to fixture two thousand issues of its project and two thousand each of
// comments, asks and messages on them, none holding documentSearchWord, and five blocks of each of
// its two thousand documents, and analyzes the database once search_items holds them
// (drainThenAnalyze), so each of those tables holds as many rows as its documents do or more and
// the planner's statistics say so. They are written as SQL, as newDocumentSearchFixture writes its
// documents, and the tables' own triggers fill each row's search vector. A block written so names
// no graph node, which the ask arms' test of a block (askBlockNodeSQL) does not read.
//
// The drain leaves the rows it took from search_items_queue dead, and every later drain
// (presentSearchArguments, explainBM25Read) reads them all, also where it takes no row, under the
// one lock every writer of search_items takes, hundreds of times in a run of
// TestEverySearchStatementReadsEachGrowingTableThroughAnIndex. So the queue is vacuumed after the
// drain. No statement the plans are read of reads the queue.
func growWithTheData(t *testing.T, fixture documentSearchFixture) {
	t.Helper()
	ctx := context.Background()
	for _, bulk := range []struct{ what, statement string }{
		{"the other issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || n, $1, n, 'Routine survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n
			from generate_series(2, 2001) n
		`},
		{"their comments", `
			insert into comments (issue_key, author, body)
			select $1 || '-' || (n % 2000 + 2), '{"kind":"user","id":"alice"}', 'Routine remark ' || n
			from generate_series(1, 2000) n
		`},
		{"their asks", `
			insert into asks (issue_key, author, question)
			select $1 || '-' || (n % 2000 + 2), '{"kind":"user","id":"alice"}', 'Routine question ' || n
			from generate_series(1, 2000) n
		`},
		{"their messages", `
			insert into messages (issue_key, author, body)
			select $1 || '-' || (n % 2000 + 2), '{"kind":"user","id":"alice"}', 'Routine message ' || n
			from generate_series(1, 2000) n
		`},
		{"their documents' blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'block-' || n, a.id || '#block-' || n, 'paragraph', '', 'Routine survey notes', 1, now()
			from artifacts a cross join generate_series(1, 5) n
			where a.project_key = $1 and a.slug like 'sheet-%'
		`},
	} {
		if _, err := fixture.database.Pool.Exec(ctx, bulk.statement, fixture.project); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}
	drainThenAnalyze(t, ctx, fixture.database, "analyze")
	if _, err := fixture.database.Pool.Exec(ctx, "vacuum search_items_queue"); err != nil {
		t.Fatalf("vacuum search_items_queue: %v", err)
	}
}
