package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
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
	parameters := SearchParameters{Text: "cached meaning", Project: "CACHE", limit: 5, Viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), (&fakeEmbedder{}).Identity())
	tx, err := directServer(deps).beginMeaningScan(ctx, false)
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
	keyword, err := directServer(deps).beginSearchRead(ctx, searchKeywordScan, 15*time.Second, true)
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

// A large project among small ones must retain the message HNSW walk without the
// artificial planner switches the one-row index-shape test below needs.
func TestMeaningMessageArmUsesItsKindIndexForALargeProject(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	// Identical vectors let HNSW pack many row IDs into one graph node; the
	// shared and partial graphs can then have inverted sizes on different runs.
	// Give every row a distinct, repeatable vector near the query instead.
	random := rand.New(rand.NewPCG(8426, 6601))
	vector := queryVector()
	vectors := make([]string, 25201)
	for index := range vectors {
		for axis := 1; axis < 64; axis++ {
			vector[axis] = float32(0.08 * random.NormFloat64())
		}
		vectors[index] = embed.Literal(vector)
	}
	identity := (&fakeEmbedder{}).Identity()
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
		  from generate_series(1, 5000) n
		  union all
		  select key || '-1', '{"kind":"user","id":"alice"}', 'A small scope'
		  from projects where key like 'CACHES%'`, nil, 5100},
		{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		  select 'message_block', 'message/' || m.id || '#b1', m.body, md5(m.body), md5(m.body),
		         $1, ($2::text[])[(row_number() over (order by m.issue_key, m.body))::int]::vector, now(), array['b1']
		  from messages m join issues i on i.key = m.issue_key
		  where i.project_key = 'CACHE' or i.project_key like 'CACHES%'
		  order by m.issue_key, m.body`, []any{identity, vectors[:5100]}, 5100},
		{`update embeddings e set embedding = v.embedding::vector, model = $1,
		         embedded_hash = e.content_hash, embedded_at = now()
		  from (select id, ($2::text[])[(row_number() over (order by id))::int] as embedding
		          from embeddings where kind = 'issue' and (id = 'CACHE-1' or id like 'CACHES%')) v
		  where e.kind = 'issue' and e.id = v.id`, []any{identity, vectors[5100:5201]}, 101},
		{`insert into comments (issue_key, author, body)
		  select 'CACHE-1', '{"kind":"user","id":"alice"}', 'Another vector kind ' || n
		  from generate_series(1, 20000) n`, nil, 20000},
		{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		  select 'comment_block', 'comment/' || c.id || '#b1', c.body, md5(c.body), md5(c.body),
		         $1, ($2::text[])[(row_number() over (order by c.body))::int]::vector, now(), array['b1']
		  from comments c where c.issue_key = 'CACHE-1'
		  order by c.body`, []any{identity, vectors[5201:]}, 20000},
	} {
		tag, err := database.Pool.Exec(ctx, step.sql, step.args...)
		if err != nil {
			t.Fatal(err)
		}
		if tag.RowsAffected() != step.want {
			t.Fatalf("fixture wrote %d rows, want %d", tag.RowsAffected(), step.want)
		}
	}
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatal(err)
	}
	var fixture string
	if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
	  'settings', (select jsonb_object_agg(name, setting) from pg_settings where name in
	    ('random_page_cost','seq_page_cost','effective_cache_size','shared_buffers','work_mem',
	     'max_parallel_workers_per_gather','cpu_tuple_cost','cpu_index_tuple_cost',
	     'cpu_operator_cost','default_statistics_target','jit')),
	  'relations', (select jsonb_agg(jsonb_build_object('name', relname, 'pages', relpages, 'tuples', reltuples))
	    from pg_class where oid in ('embeddings'::regclass, 'embeddings_cosine'::regclass,
	      'embeddings_cosine_message_block'::regclass)),
	  'kind_stats', (select jsonb_build_object('values', most_common_vals::text, 'frequencies', most_common_freqs::text)
	    from pg_stats where schemaname='public' and tablename='embeddings' and attname='kind')
	)`).Scan(&fixture); err != nil {
		t.Fatal(err)
	}
	t.Logf("analyzed planner fixture: %s", fixture)
	parameters := SearchParameters{Text: "unmatchedlexeme", Project: "CACHE", limit: 5,
		kinds: searchNoKind &^ (1 << searchMessageKind), Viewer: everyProjectViewer}
	statement := parameters.kinds.statements().meaningScoped
	settings := []string{
		"set local hnsw.ef_search = 400",
		"set local hnsw.iterative_scan = relaxed_order",
		"set local plan_cache_mode = force_custom_plan",
	}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), identity)
	opaque := strings.Replace(statement, searchQOpener(12, true), searchQOpener(12, false), 1)
	if opaque == statement {
		t.Fatal("the fixture did not replace the live query-parameter CTE")
	}
	control := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, opaque, settings, arguments...)
	for _, node := range explaintest.Nodes(t, control) {
		if node.Index == "embeddings_cosine_message_block" && node.Loops > 0 {
			t.Fatal("the fixture's materialized-parameter control already walks the kind index")
		}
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
		nodes := explaintest.Nodes(t, candidate.plan)
		found := false
		for _, node := range nodes {
			if node.Index == "embeddings_cosine_message_block" && node.Loops > 0 && node.Rows > 0 {
				t.Logf("%s: %s loops=%.0f rows=%.0f shared_hits=%.0f shared_reads=%.0f filter=%s",
					candidate.name, node.Index, node.Loops, node.Rows, node.SharedHitBlocks, node.SharedReadBlocks, node.Filter)
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s: the large project's message arm never walked embeddings_cosine_message_block:\n%s", candidate.name, candidate.plan)
		}
	}
}

// TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan proves each meaning candidate CTE's own
// shape - `order by embedding <=> $qvec limit $k` against embeddings alone, with no shared window
// spanning every kind, filtered to the query embedder's identity - is what lets pgvector's planner
// pick an Index Scan on each issue, ask and message arm's own HNSW index
// (searchMeaningArmIndexes). The present leaves out the document and comment arms
// (searchMeaningUnindexedKinds); a search at a cut still walks them, as
// TestASearchAtACutWalksEachArmThroughTheHNSWIndex checks. This explains the actual BM25 meaning
// statement over every project with the BM25 read's answer bound after its normal parameters.
// meaningPlanOf also checks that read and the statement's reads of search_items. The scoped
// shape's plan is TestTheScopedMeaningStatementReadsTheProjectIndex. meaningQueryPlan forces
// enable_seqscan and enable_sort off: a few rows are cheaper to read whole and sort, confirmed
// empirically: without enable_sort off, the planner chose exactly that plan, an Index Scan on
// embeddings_pkey feeding a Sort node, not embeddings_cosine at all), so this proves the query's
// shape permits an index scan and which index the planner takes among them, which is the claim
// under test. What a corpus of production's size makes the planner choose is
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

	root, planJSON := meaningQueryPlan(t, database, embedder)

	// The kinds the present's statement of every kind ranks by meaning: each kind but the ones
	// it leaves out.
	kinds := searchKindsAsked(searchMeaningUnindexedKinds)
	if len(kinds) == 0 {
		t.Fatal("the present's meaning statement holds no meaning arm, so this test reads nothing")
	}
	for _, kind := range kinds {
		index := searchMeaningArmIndexes[kind]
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
				t.Errorf("%s meaning leg's plan uses a Seq Scan, want an Index Scan on %s:\n%s", kind, index, legPlan)
			}
			scan := leg.find(func(node planNode) bool { return node.IndexName == index })
			if scan == nil {
				t.Fatalf("%s meaning leg's plan never names %s, want it to use that index:\n%s", kind, index, legPlan)
			}
			if !strings.Contains(scan.Filter+scan.IndexCond, "model") {
				t.Errorf("%s meaning leg's index scan does not filter on embeddings.model:\n%s", kind, legPlan)
			}
		})
	}
}

// searchMeaningArmIndexes is the HNSW index each meaning arm of search orders its candidates by:
// the document and comment arms, which a search at a cut alone runs (searchMeaningUnindexedKinds),
// read embeddings_cosine, the shared index that holds most of their vectors, and the issue, ask
// and message arms each read the index of its own kind's vectors alone (migrations
// 20261206023335 to 20261206023337), since a kind that holds a small share of the shared graph is
// sorted exactly rather than walked there at production's counts. Each of
// those three is partial on the arm's own `kind = '…' and embedding is not null`, so a plan that
// reads it is the arm's own.
var searchMeaningArmIndexes = map[string]string{
	"issue":    "embeddings_cosine_issue",
	"document": "embeddings_cosine",
	"comment":  "embeddings_cosine",
	"ask":      "embeddings_cosine_ask_part",
	"message":  "embeddings_cosine_message_block",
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
	parameters := SearchParameters{Text: q, Project: project, limit: searchDefaultLimit, Viewer: everyProjectViewer}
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

// TestTheCrossProjectQuestionStatementReadsTheHNSWIndex holds relatedOtherProjectsSQL to
// embeddings_cosine_ask_part, the HNSW index of the ask windows alone, as the test at the top of
// this file holds search's own ask arm to it. The statement is the cross-project leg of the
// related-item check (relatedOtherProjects): it reads the ask_part windows of the other projects,
// ordered by the cosine distance to the check's own vector and cut to searchWindowCandidates.
// Every test of its filters (`e.model`, `k.kind`, `k.state`, `k.answer` and the project) names a
// joined table or a column the HNSW index does not hold. The joins and those filters stand inside
// the ordered, limited candidate select, between the index scan and the limit, as they do in
// search's own ask arm (meaning_ask_candidates), so what keeps the index is the order alone: the
// windows are taken from embeddings by the cosine distance, which the ask windows' index serves.
//
// Nothing else in the suite would say that this order was lost. The failure is silent by the
// leg's design: a plan that reads embeddings whole takes far longer than the 300 ms grace of a
// question's check (crossProjectGrace), the stage then answers with no cross-project item and
// records no reason, since the leg is offered beside the check's own result and never decides it
// (TestCrossProjectRelatedQueryFailingKeepsTheOneProjectAnswer). This case catches a statement
// whose order the index cannot serve; it does not catch a planner that joins before ordering.
// TestSearchMeaningIssueArmTakesItsIssuesBeforeItsJoin checks that for the issue arm.
//
// enable_seqscan and enable_sort are off for this EXPLAIN only, for the reason the test at the
// top of this file gives: a fixture's handful of rows is read whole and sorted however the
// statement is written, so without those two the plan says nothing about the statement's shape.
// So this proves that the statement's shape permits the index scan, which is the claim under
// test, not what a real corpus's planner would choose. No test measures this statement on a real
// corpus: search_bench_test.go's TestSearchLatencyOnCorpus times GET /api/v1/search alone.
func TestTheCrossProjectQuestionStatementReadsTheHNSWIndex(t *testing.T) {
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

	root, planJSON := planTreeOf(t, database, relatedOtherProjectsSQL,
		relatedOtherProjectsArguments(queryVector(), "XPLAN", embedder.Identity(), searchMeaningFloor, everyProjectViewer),
		"set local enable_seqscan = off", "set local enable_sort = off")

	if scan := root.find(func(node planNode) bool { return node.NodeType == "Seq Scan" }); scan != nil {
		t.Errorf("the cross-project statement's plan reads %s with a Seq Scan, want every table read through an index:\n%s",
			scan.Relation, planString(t, planJSON))
	}
	index := searchMeaningArmIndexes["ask"]
	cosine := root.find(func(node planNode) bool { return node.IndexName == index })
	if cosine == nil {
		t.Fatalf("the cross-project statement's plan never names %s, so its windows are not taken by the vector order:\n%s",
			index, planString(t, planJSON))
	}
	if !strings.Contains(cosine.Filter+cosine.IndexCond, "model") {
		t.Errorf("the cross-project statement's scan of %s carries no condition on embeddings.model, so it reads the vectors of every embedder:\n%s",
			index, planString(t, planJSON))
	}
	t.Logf("measured: with %d embedded ask window(s) of XPLOT, the cross-project statement plans %q on %s under %q",
		windows, cosine.NodeType, index, cosine.Filter+cosine.IndexCond)
}

// TestEveryNewStoreArmReadsItsSetsIndex is TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan
// for a set of the new store (dispatch://INFRA-5538, RC4, "each set its own size"): over a set at
// 1,024 dimensions and text version 2, each meaning arm of search's statement of the present walks
// the HNSW index of the set that main's arm walks of main's set (searchMeaningArmIndexes): its
// index of the arm's own kind's vectors alone for the issue, ask and message arms
// (vectorsets.IndexStatements). That statement holds no document or comment arm over a set of the
// new store, as over main's (searchMeaningUnindexedKinds), and the test fails for a node of
// either. The related-item check's cross-project leg walks the set's index of the ask windows, as
// TestTheCrossProjectQuestionStatementReadsTheHNSWIndex holds main's to embeddings_cosine_ask_part.
// Each orders by the expression the index holds, reads embedding_set_rows by no sequential scan,
// and reads neither embeddings nor an index of the other set of the new store beside it, at 1,536
// dimensions, whose rows the corpus holds too. The test logs the index each arm walks.
//
// Each meaning arm of the as-of statement, in both of its readings (ranksFirst), walks the index
// main's arm walks, as TestASearchAtACutWalksEachArmThroughTheHNSWIndex holds the embeddings
// store's arms to: the set's index of every kind's vectors for the document and comment arms,
// which a search at a cut alone runs, and the issue, ask and message arms the index search's
// statement walks: a set of the new store must read as main's set does once search moves to it.
// Each
// meaning arm of the scoped as-of statement (searchAsOfMeaningScopedQuery), in both readings,
// bound with $2 the corpus's project, whose rows the set holds, walks the set through one of the
// set's own indexes (vectorsets.IndexNames): an HNSW index, or the B-tree on kind and project that
// its walk's `x.project_key = $2` can read, whichever the planner takes, which the test logs; it
// holds that walk to the same three refusals. The plans are read with enable_seqscan and
// enable_sort off, for the reason the test this follows gives: they prove that the statements'
// shape lets the planner take the set's index.
func TestEveryNewStoreArmReadsItsSetsIndex(t *testing.T) {
	t.Parallel()
	own := nextSetEmbedder{rest: 0.9}
	other := setEmbedder{identity: "vertex:us-west1/gemini-embedding-001", dimension: 1536}
	handler, database, deps, sets := vectorSetsServer(t, vectorsets.Setup{
		Current: searchKey(nextSetKey, own, nextSetFloor),
		Next:    searchKey(vectorsets.Key{Identity: other.identity, TextVersion: itemblocks.TextTwo, Dimension: 1536}, other, vectorsets.DefaultFloor),
	})
	set, beside := *sets.State().Current, *sets.State().Next
	if set.Store != vectorsets.SetRowsStore || beside.Store != vectorsets.SetRowsStore {
		t.Fatalf("registered %s and %s, want two sets of the new store", set, beside)
	}
	corpus := seedSearchCorpus(t, handler)
	windowOwedOwners(t, deps)
	embedSet(t, database, set, own, 0)
	embedSet(t, database, beside, other, 0)
	ctx := context.Background()
	if err := vectorsets.BuildIndexes(ctx, database); err != nil {
		t.Fatalf("build the sets' indexes: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "analyze embedding_set_rows"); err != nil {
		t.Fatalf("analyze embedding_set_rows: %v", err)
	}
	// cosine is the set's HNSW index of every kind's vectors, and armIndexes the HNSW index of set
	// each meaning arm of search walks, as searchMeaningArmIndexes is main's: cosine for the
	// document and comment arms, and the set's index of the arm's own kind's vectors alone for the
	// issue, ask and message arms. They are named here as vectorsets.IndexStatements names them,
	// so an index function that made none of the three would fail the three arms, not the setup.
	cosine := fmt.Sprintf("embedding_set_rows_%d_cosine", set.ID)
	armIndexes := map[string]string{
		"issue": cosine + "_issue", "document": cosine, "comment": cosine,
		"ask": cosine + "_ask_part", "message": cosine + "_message_block",
	}
	besides := vectorsets.IndexNames(beside)
	query := make([]float32, nextSetSize)
	query[0] = 1
	every := SearchParameters{Text: "index test", limit: searchDefaultLimit, Viewer: everyProjectViewer}
	arguments := searchMeaningQueryArguments(every, query, nextSetFloor, nextSetIdentity)
	settings := []string{"set local enable_seqscan = off", "set local enable_sort = off"}

	// requireNothingBeside fails t when the subtree of leg reads embedding_set_rows by a
	// sequential scan, reads embeddings, or reads an index of the set beside it.
	requireNothingBeside := func(name string, leg *planNode, planJSON []byte) {
		t.Helper()
		if leg.find(func(node planNode) bool {
			return (node.NodeType == "Seq Scan" && node.Relation == "embedding_set_rows") || node.Relation == "embeddings" ||
				slices.Contains(besides, node.IndexName)
		}) != nil {
			t.Errorf("%s reads embedding_set_rows by a sequential scan, reads embeddings, or reads an index of %s:\n%s", name, beside, planString(t, planJSON))
		}
	}
	// requireIndex fails t unless the subtree of leg reads index, and reads by no sequential scan
	// of embedding_set_rows, no embeddings and no index of the set beside it. It logs the node
	// that reads index.
	requireIndex := func(name, index string, leg *planNode, planJSON []byte) {
		t.Helper()
		if scan := leg.find(func(node planNode) bool { return node.IndexName == index }); scan == nil {
			t.Errorf("%s never reads %s, the HNSW index of %s it walks:\n%s", name, index, set, planString(t, planJSON))
		} else {
			t.Logf("%s reads %s by a %s of %s", name, set, scan.NodeType, index)
		}
		requireNothingBeside(name, leg, planJSON)
	}
	requireArms := func(name string, root planNode, planJSON []byte) {
		t.Helper()
		for _, kind := range searchIndexedKinds {
			alias := "meaning_" + kind + "_walk"
			if !slices.Contains(searchKindsAsked(searchMeaningUnindexedKinds), kind) {
				// The present leaves this kind's arm out over every set (searchMeaningUnindexedKinds);
				// the as-of statement below walks it.
				alias = "meaning_" + kind + "_candidates"
				if leg := root.find(func(node planNode) bool {
					return node.SubplanName == "CTE "+alias || node.Alias == alias
				}); leg != nil {
					t.Errorf("%s holds a node for %s, an arm the present leaves out:\n%s", name, alias, planString(t, planJSON))
				}
				continue
			}
			leg := root.find(func(node planNode) bool {
				return node.SubplanName == "CTE "+alias || node.Alias == alias
			})
			if leg == nil {
				t.Errorf("%s has no node for %s:\n%s", name, alias, planString(t, planJSON))
				continue
			}
			requireIndex(name+", "+alias, armIndexes[kind], leg, planJSON)
		}
	}

	// The statement of the present takes its keyword candidates from the bm25 read, whose answer it
	// binds after its own arguments (presentSetMeaningArguments); the as-of statements below bind
	// their own alone.
	root, planJSON := planTreeOf(t, database, searchKinds(0).statementsOf(set, 0).meaningEvery,
		presentSetMeaningArguments(t, ctx, database, every, query, nextSetFloor, nextSetIdentity), settings...)
	requireArms("search's meaning statement", root, planJSON)

	root, planJSON = planTreeOf(t, database, relatedMeaningStatementsOf(set).otherProjects,
		relatedOtherProjectsArguments(query, "XPLAN", nextSetIdentity, nextSetFloor, everyProjectViewer), settings...)
	requireIndex("the cross-project statement", armIndexes["ask"], &root, planJSON)

	// The as-of arms' candidate CTEs are pulled up into the arms that read them, so the plan names
	// no node by their alias: each arm is found by its walk's scan of embedding_set_rows, which
	// tests the arm's window kind (searchAsOfWindows), in its own conditions or, for a scan of an
	// index of one kind's vectors, which tests no condition the index's predicate implies, in that
	// predicate, read from the catalog (as meaningArms finds main's arms). The index a walk reads
	// is its scan's own, or for a bitmap heap scan that of the bitmap index scan beneath it.
	walkIndex := func(scan *planNode) string {
		if scan.IndexName != "" {
			return scan.IndexName
		}
		if bitmap := scan.find(func(node planNode) bool { return node.NodeType == "Bitmap Index Scan" }); bitmap != nil {
			return bitmap.IndexName
		}
		return ""
	}
	catalog := newPlanIndexCatalog(database)
	project, _, _ := strings.Cut(corpus.issueKey, "-")
	var labelled int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from embedding_set_rows where set_id = $1 and project_key = $2 and embedding is not null`, set.ID, project,
	).Scan(&labelled); err != nil {
		t.Fatalf("count the embedded rows of %s in %s: %v", set, project, err)
	}
	if labelled == 0 {
		t.Fatalf("%s holds no embedded row of %s, the project the scoped statement is bound with", set, project)
	}
	scopedArguments := searchMeaningQueryArguments(
		SearchParameters{Text: "index test", Project: project, limit: searchDefaultLimit, Viewer: everyProjectViewer},
		query, nextSetFloor, nextSetIdentity)
	cut := asof.CutAt(time.Now())
	for _, statement := range []struct {
		name      string
		build     func(vectorsets.Set, store.TextVersions, bool, searchKinds) string
		arguments []any
		indexes   func(kind string) []string // the indexes of set the kind's arm's walk may read
	}{
		{"the as-of meaning statement", searchAsOfMeaningQuery, arguments, func(kind string) []string { return []string{armIndexes[kind]} }},
		{"the scoped as-of meaning statement of " + project, searchAsOfMeaningScopedQuery, scopedArguments, func(string) []string { return vectorsets.IndexNames(set) }},
	} {
		for _, ranksFirst := range []bool{true, false} {
			name := fmt.Sprintf("%s (ranksFirst %t)", statement.name, ranksFirst)
			bound, err := asof.Bind(statement.build(set, store.TextVersions{Cut: cut.Time()}, ranksFirst, 0), cut)
			if err != nil {
				t.Fatalf("bind %s to %s: %v", name, cut, err)
			}
			root, planJSON = planTreeOf(t, database, bound, statement.arguments, settings...)
			requireNothingBeside(name, &root, planJSON)
			for _, kind := range searchIndexedKinds {
				test := "kind = '" + searchMeaningArmKinds[kind] + "'"
				scan := root.find(func(node planNode) bool {
					if node.Relation != "embedding_set_rows" {
						return false
					}
					tested := strings.Join(node.conditions(), " ")
					if index := walkIndex(&node); index != "" {
						tested += " " + catalog.predicate(t, index)
					}
					return strings.Contains(tested, test)
				})
				if scan == nil {
					t.Errorf("%s: the %s arm has no walk of %s:\n%s", name, kind, set, planString(t, planJSON))
					continue
				}
				index, want := walkIndex(scan), statement.indexes(kind)
				if !slices.Contains(want, index) {
					t.Errorf("%s: the %s arm's walk reads %s through %q (%s), not through one of %v:\n%s",
						name, kind, set, index, scan.NodeType, want, planString(t, planJSON))
					continue
				}
				t.Logf("%s: the %s arm's walk reads %s by a %s of %s", name, kind, set, scan.NodeType, index)
			}
		}
	}
}

// TestTheScopedMeaningStatementReadsTheProjectIndex is the other half of the pair above, and
// the reason there are three statements rather than one predicate (meaningProjectScope). A
// project-scoped search carries `e.project_key = $2` inside every candidate CTE, and for a
// project holding few of a kind's rows the plan that answers it is an exact read of those rows
// through embeddings_kind_project (migration 20261110155257) and a sort of them, not a walk of
// the kind's HNSW index filtered down to them (migration 20261109120000's header holds the
// measured plans). The unscoped statement's own plan is the test above, which reads each arm's
// HNSW index (searchMeaningArmIndexes); one "$2 is empty, or it matches" predicate would have to
// be planned once for all of them and can lose any. The arm this reads is the message arm's walk
// (meaning_message_walk, searchMeaningCandidates), which carries the predicate on the window row
// as every arm of the present does; the present's statements hold no comment or document arm
// (searchMeaningUnindexedKinds).
//
// It is also the switch's other side. The statement explained is the one the read path itself
// picks for this project (meaningStatementFor) over the flag it itself reads
// (embeddingProjectKeysFilled), so what the plan says is what a scoped search runs: with the
// fill's row recorded done that is the column's own predicate and this index, and with the
// same row not done it is the joined statement, whose message walk cuts its candidates by the
// project of the message's own issue inside the same limit, and tests no project on the window
// row. A search before the fill finishes is answered by the owner each arm joins
// (TestAProjectScopedSearchAnswersWhileTheFillIsStillLabelling); this exact read is what
// finishing the pass buys. Each side is the other's control: the scoped side's read of the
// window row's project is what the joined side must not hold, and the joined side's read of the
// issue's project is what the scoped side replaces.
//
// The fixture is the shape the measurement was taken on: one small project beside a crowd of
// another project's windows, analyzed so the planner's statistics hold the difference.
// enable_seqscan is off, as every plan test of this package reads its plan; enable_sort is left
// on, because the exact sort is half of the plan under test.
func TestTheScopedMeaningStatementReadsTheProjectIndex(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the scoped plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	issue := createInteractionIssue(t, handler, "SARM", title, spec)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "One message, so the arm has a window to read."}, "alice")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.8, 3))
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "Another project's message."}, "alice")
	crowdOneItemsWindows(t, database, embedder, "message", "message/"+crowd.ID, "LOUD", searchWindowCandidates+1, angledVector(0.9, 1))
	processAllPending(t, database, embedder)
	if _, err := database.Pool.Exec(context.Background(), "analyze embeddings"); err != nil {
		t.Fatalf("analyze embeddings: %v", err)
	}
	const walk = "CTE meaning_message_walk"
	// readsTheWindowsProject matches a read of embeddings that tests the window row's own
	// project: a scan naming the table, or an index of it, under a project_key condition.
	readsTheWindowsProject := func(node planNode) bool {
		return (node.Relation == "embeddings" || strings.HasPrefix(node.IndexName, "embeddings")) &&
			strings.Contains(strings.Join(node.conditions(), " "), "project_key")
	}

	recordEmbeddingProjectKeyFill(t, database, true)
	root, planJSON := meaningPlanOf(t, database, embedder, meaningStatementAsSearchPicksIt(t, database, "SARM"),
		"SARM", "set local enable_seqscan = off")
	leg := root.find(func(node planNode) bool { return node.SubplanName == walk })
	if leg == nil {
		t.Fatalf("the plan has no node for %s:\n%s", walk, planString(t, planJSON))
	}
	scan := leg.find(func(node planNode) bool { return node.IndexName == "embeddings_kind_project" })
	if scan == nil {
		t.Fatalf("the scoped message arm reads no index named embeddings_kind_project, so the project predicate is not what cuts its candidates:\n%s",
			planString(t, planJSON))
	}
	if !readsTheWindowsProject(*scan) {
		t.Errorf("the scoped message arm's scan of embeddings_kind_project carries no project_key condition:\n%s", planString(t, planJSON))
	}
	if leg.find(func(node planNode) bool { return node.NodeType == "Limit" }) == nil {
		t.Errorf("the scoped message arm's candidates are read under no limit:\n%s", planString(t, planJSON))
	}

	// The other side, on the same fixture: with the row back as a running fill leaves it, the
	// statement the read path picks cuts the message arm's candidates by the project of the
	// message's own issue inside that same limit, since `e.project_key = $2` loses every row the
	// fill has not labelled yet (meaningProjectScope's candidateProject).
	recordEmbeddingProjectKeyFill(t, database, false)
	joined := meaningStatementAsSearchPicksIt(t, database, "SARM")
	root, planJSON = meaningPlanOf(t, database, embedder, joined, "SARM", "set local enable_seqscan = off")
	leg = root.find(func(node planNode) bool { return node.SubplanName == walk })
	if leg == nil {
		t.Fatalf("the plan has no node for %s:\n%s", walk, planString(t, planJSON))
	}
	limit := leg.find(func(node planNode) bool { return node.NodeType == "Limit" })
	if limit == nil {
		t.Fatalf("the joined message arm's candidates are read under no limit:\n%s", planString(t, planJSON))
	}
	if cut := limit.find(func(node planNode) bool {
		return node.Relation == "issues" && strings.Contains(strings.Join(node.conditions(), " "), "project_key")
	}); cut == nil {
		t.Errorf("while the fill runs the joined message arm cuts its %d candidates by no issue's project inside its limit, so another project's crowd takes them:\n%s",
			searchWindowCandidates, planString(t, planJSON))
	}
	if window := limit.find(readsTheWindowsProject); window != nil {
		t.Errorf("while the fill runs the joined message arm tests the window row's project at %s, which loses every row the fill has not labelled:\n%s",
			window.NodeType, planString(t, planJSON))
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
	// The statements of a search naming no kind, which is what this helper's callers run.
	statement, _ := meaningStatementFor(searchKinds(0).statements(), project, embeddingProjectKeysFilled(ctx, tx), false)
	return statement
}

// TestSearchMeaningCommentArmTakesItsWindowsBeforeItsJoins checks the shared arm generator
// directly while present-time statements mask comment meaning.
func TestSearchMeaningCommentArmTakesItsWindowsBeforeItsJoins(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the comment arm's plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CARM", title, spec)
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "One remark, so the arm has a window to read."}, "alice")
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.8, 3))
	processAllPending(t, database, embedder)
	statement := fullMeaningArmStatement(meaningEveryProject, 0)
	arguments := searchMeaningQueryArguments(SearchParameters{Text: "index test", limit: searchDefaultLimit, Viewer: everyProjectViewer}, queryVector(), searchMeaningFloor, embedder.Identity())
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

// TestSearchMeaningIssueArmTakesItsIssuesBeforeItsJoin holds the issue arm's HNSW scan to
// feeding its own LIMIT before any join. A join inside the limit can cause a walk of the whole
// index and a sort instead. It explains the present's meaning statement (meaningQueryPlan) and
// the scoped statement a search picks (meaningStatementAsSearchPicksIt).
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
	index := searchMeaningArmIndexes["issue"]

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
			path := root.pathTo(func(node planNode) bool { return node.IndexName == index })
			if path == nil {
				t.Fatalf("no scan of %s reads the issue vectors:\n%s", index, planString(t, planJSON))
			}
			for above := len(path) - 2; above >= 0; above-- {
				node := path[above]
				if node.NodeType == "Limit" {
					return
				}
				if seesEveryRow(node.NodeType) {
					t.Fatalf("a %s stands between the issue arm's scan of %s and its limit, so the arm joins and orders before the index cuts its candidates:\n%s",
						node.NodeType, index, planString(t, planJSON))
				}
			}
			t.Fatalf("the issue arm's scan of %s feeds no limit, so it reads every issue vector:\n%s", index, planString(t, planJSON))
		})
	}
}

// The fixture's few vectors need forced index settings to test the query's shape. The large
// corpus check uses requireCutWalkPlan with the planner's normal settings as well. The statement
// is explained with ANALYZE under the meaning scan's settings (explainSearch), so the single-read
// check reads how often each arm's scan of embeddings ran.
func TestASearchAtACutWalksEachArmThroughTheHNSWIndex(t *testing.T) {
	t.Parallel()
	const title, spec = "A title to embed for the cut's plan", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{issueEmbeddingText(title, spec): angledVector(0.9, 2)}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "WALK", title, spec)
	processAllPending(t, database, embedder)
	cut := asof.CutAt(time.Now())
	bound, err := asof.Bind(searchAsOfMeaningQuery(searchEmbeddingsStore, store.TextVersions{Cut: cut.Time()}, true, 0), cut)
	if err != nil {
		t.Fatal(err)
	}
	statement := explaintest.Statement{SQL: bound, Args: searchMeaningQueryArguments(
		SearchParameters{Text: "index test", limit: searchDefaultLimit, Viewer: everyProjectViewer},
		queryVector(), searchMeaningFloor, embedder.Identity())}
	plan := explainSearch(t, database, statement,
		append(slices.Clone(searchMeaningScan), "set local enable_seqscan = off", "set local enable_sort = off"), "analyze", "search at the cut", 1)
	requireCutWalkPlan(t, database, plan, true)
}

// The corpus at this scale once let a joined test read every window again for each item. Send
// the actual search as well as explaining it: a valid one-read plan must still answer normally.
func TestASearchAtACutReadsEachArmOnceAtSmallScale(t *testing.T) {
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
		where kind = 'comment_block' and embedded_at <= $1 order by id limit 1`, cut.Time()).Scan(&literal); err != nil {
		t.Fatal(err)
	}
	var vector []float32
	if err := json.Unmarshal([]byte(literal), &vector); err != nil {
		t.Fatal(err)
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{searchAtCutQuery: vector}}
	statements := &statementCounter{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: statements, embedder: embedder})
	statement := cutReadsMeaningStatement(t, statements, handler, "/api/v1/search/results?q="+searchAtCutQuery, cut)
	plan := explainSearch(t, database, statement, searchMeaningScan, "analyze", "scale-0.01 search", 1)
	requireCutWalkPlan(t, database, plan, false)
}

// requireCutWalkPlan counts physical reads rather than a bitmap scan and its index child as
// two reads. For the large kinds, only streaming nodes may separate the ordered scan from its
// LIMIT; a sort or join there makes the planner retrieve the whole walk instead. plan is an
// analyzed plan: the single-read check reads how often each scan ran, which a plan explained
// without ANALYZE gives as 0 (explaintest.Scan).
func requireCutWalkPlan(t *testing.T, database *store.Store, plan json.RawMessage, ordered bool) {
	t.Helper()
	tree := newSearchPlanTree(t, plan)
	catalog := newPlanIndexCatalog(database)
	arms, found := tree.meaningArms(t, catalog)
	if !found {
		t.Fatalf("the cut's plan holds no meaning arms:\n%s", explaintest.Outline(t, plan))
	}
	for _, kind := range searchIndexedKinds {
		var scans []int
		for _, at := range arms[searchMeaningArmKinds[kind]] {
			if tree.physicalScanOf(t, at, "embeddings", catalog) {
				scans = append(scans, at)
			}
		}
		if len(scans) != 1 {
			t.Errorf("SINGLE READ: the %s arm reads embeddings in %d scans, want one", kind, len(scans))
			continue
		}
		scan := tree.nodes[scans[0]]
		if scan.Loops > 1 {
			t.Errorf("SINGLE READ: the %s arm's %s runs %.0f times, want at most once", kind, scan, scan.Loops)
		}
		if !ordered || (kind != "comment" && kind != "document") {
			continue
		}
		if want := searchMeaningArmIndexes[kind]; scan.Type != "Index Scan" || scan.Index != want {
			t.Errorf("ORDERED WALK: the %s arm reads embeddings by %s, want %s", kind, scan, want)
		}
		limited := false
		for above := scan.Parent; above >= 0; above = tree.nodes[above].Parent {
			node := tree.nodes[above]
			if !slices.Contains([]string{"Subquery Scan", "Limit", "Result"}, node.Type) {
				t.Errorf("ORDERED WALK: a %s stands between the %s arm's ordered scan and its LIMIT; keep the test a scalar subquery", node.Type, kind)
				break
			}
			if node.Type == "Limit" {
				limited = true
				break
			}
		}
		if !limited {
			t.Errorf("ORDERED WALK: the %s arm has no streaming path from its ordered scan to its LIMIT", kind)
		}
	}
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
// (TestTheScopedMeaningStatementReadsTheProjectIndex) rather than above it. Rows is the planner's
// estimate of the rows the node answers, which TestTheDeletedPostProbeLeavesTheCountsEstimateAsItIs
// reads of the count's scan.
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
	Rows        float64    `json:"Plan Rows,omitempty"`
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

// issuesSearchIndex is the GIN index over issues.search that the issue arm of the keyword legs
// the related-item check ranks reads (0010, and 20261108015800 takes its pending list off).
const issuesSearchIndex = "issues_search"

// The issue arm's vector match is an index condition of its own, which is what lets the planner
// read issues_search for it. Before INFRA-1042 the arm made one predicate do two jobs -
// `(i.search @@ q.tsq or i.key = any(q.own_keys))` - and the plan carried that OR whole, as a
// join filter over a sequential scan of issues or at best as the recheck of a BitmapOr, which
// re-tested every candidate row's vector on the heap. Split, the match stands alone and the
// index answers it; the issues the query names by key are a second arm, read through the
// primary key.
//
// A search of the present matches no issue through issues_search: its
// bm25 read ranks search_items, and its issue arm joins the read's answer to issues, beside the
// second arm of the issues the query names by key. The arm buildSearchKeywordLegs writes, split as
// above, is the related-item check's keyword statement's (relatedKeywordQuery). So three things
// are held. That statement's vector match is read from issues_search under a condition naming
// nothing but the match. The search of the present reads search_items through its bm25 read's
// ordered scans and its statement's count alone (requirePresentSearchReads). And in neither plan
// does a condition test the vector and the key together, which is the shape that cost the arm its
// index.
//
// Sequential scans are off for the plan, as every plan test in this package runs: a fixture of a
// handful of rows is read fastest whole whatever indexes exist, so this says the arm's shape
// permits the index scan, which is the claim under test. What a corpus of production's size
// makes the planner choose is scripts/search-measure's to measure.
func TestTheIssueKeywordArmMatchesItsVectorThroughIssuesSearch(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "The astrolabe measures altitude.\n")
	ctx := context.Background()

	relatedArguments := append([]any{
		"'astrolabe'", "", suggestionSearchDepth, "astrolabe", headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
		[]string{"astrolabe"}, []float64{2.5},
	}, documentSearchSeen()...)
	related := planWithoutSeqScans(t, database, relatedKeywordQuery, relatedArguments...)
	matched := false
	for _, scan := range explaintest.IndexScans(t, related) {
		if scan.Index != issuesSearchIndex {
			continue
		}
		matched = true
		if !strings.Contains(scan.Cond, "@@") {
			t.Errorf("%s is read under %q, want the tsquery match as its condition:\n%s", issuesSearchIndex, scan.Cond, related)
		}
	}
	if !matched {
		t.Fatalf("no scan of the related-item check's keyword plan reads %s, so the issue arm's vector match is no index condition:\n%s",
			issuesSearchIndex, related)
	}

	parameters := SearchParameters{Text: "astrolabe", limit: searchDefaultLimit, Viewer: everyProjectViewer}
	present := planWithoutSeqScans(t, database, searchKinds(0).statements().keyword, presentKeywordArguments(t, ctx, database, parameters)...)
	requirePresentSearchReads(t, ctx, database, "the keyword statement of the present", parameters, present, "set local enable_seqscan = off")

	for name, plan := range map[string]json.RawMessage{"the related-item check's keyword statement": related, "the keyword statement of the present": present} {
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
// plan Postgres builds knowing the values bound, under force_custom_plan.
func searchStatementPlans(t *testing.T, connection *pgxpool.Conn, name, statement string, arguments []any) []searchStatementPlan {
	t.Helper()
	ctx := context.Background()
	types, literals := statementLiterals(t, connection, statement, arguments)
	generic := explaintest.GenericPlan(t, ctx, connection, name, statement, types, literals, searchPlanSettings...)

	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction %s is explained with its values in: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(slices.Clone(searchPlanSettings), "set local plan_cache_mode = force_custom_plan") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s with its values: %v", name, err)
	}
	return []searchStatementPlan{{"generic", generic}, {"with values", explaintest.OnePlan(t, raw)}}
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
// children (explaintest.Children).
type searchPlanTree struct {
	nodes    []explaintest.Node
	children [][]int
}

func newSearchPlanTree(t *testing.T, plan json.RawMessage) searchPlanTree {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return searchPlanTree{nodes: nodes, children: explaintest.Children(nodes)}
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

// meaningArms is every arm of the kinds CTE that reads embeddings, which only a meaning arm
// does, by the kind its scan of embeddings tests (`issue`, `document_block`, ...), and false where
// the plan holds no kinds CTE. A scan of a partial index tests no condition the index's predicate
// implies, so the scan of an arm's own kind's HNSW index (searchMeaningArmIndexes) names its kind
// in that predicate alone, which is read from the catalog.
func (tree searchPlanTree) meaningArms(t *testing.T, catalog *planIndexCatalog) (map[string][]int, bool) {
	t.Helper()
	arms, found := tree.kindsArms()
	if !found {
		return nil, false
	}
	meaning := map[string][]int{}
	for _, arm := range arms {
		nodes := explaintest.Subtree(tree.nodes, arm)
		for _, at := range nodes {
			if tree.relationOf(t, at, catalog) != "embeddings" {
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
	related := func(project string, excluding bool) []any {
		word := documentSearchWord
		arguments := slices.Concat(
			[]any{"'" + word + "'", project, suggestionSearchDepth, word, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK},
			f.meaningArguments(), []any{[]string{word}, []float64{2.5}})
		if excluding {
			arguments = append(arguments, []string{"issue:" + f.issueKey})
		}
		return append(arguments, documentSearchSeen()...)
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
			parameters := SearchParameters{Text: documentSearchWord, Project: project, limit: searchDefaultLimit, kinds: set, Viewer: everyProjectViewer}
			arguments := searchMeaningQueryArguments(parameters, queryVector(), searchMeaningFloor, f.embedder.Identity())
			pairs = append(pairs, meaningStatementPair{
				searchSetStatementName(set, field.name), fullMeaningArmStatement(scope, set), main[i].text,
				arguments, mainAt4975Arguments(arguments, true),
				set != searchNoKind && !slices.Contains(searchKindsAsked(set), "document"),
			})
		}
	}
	pairs = append(pairs, []meaningStatementPair{
		{"relatedMeaningQuery", fullRelatedMeaningArmStatement(meaningEveryProject, false), mainAt4975RelatedMeaningQuery, related("", false), nil, false},
		{"relatedMeaningScopedQuery", fullRelatedMeaningArmStatement(meaningOneProject, false), mainAt4975RelatedMeaningScopedQuery, related(f.project, false), nil, false},
		{"relatedMeaningJoinedQuery", fullRelatedMeaningArmStatement(meaningOneProjectJoined, false), mainAt4975RelatedMeaningJoinedQuery, related(f.project, false), nil, false},
		{"relatedMeaningExcludingQuery", fullRelatedMeaningArmStatement(meaningEveryProject, true), mainAt4975RelatedMeaningExcludingQuery, related("", true), nil, false},
		{"relatedMeaningScopedExcludingQuery", fullRelatedMeaningArmStatement(meaningOneProject, true), mainAt4975RelatedMeaningScopedExcludingQuery,
			related(f.project, true), nil, false},
		{"relatedMeaningJoinedExcludingQuery", fullRelatedMeaningArmStatement(meaningOneProjectJoined, true), mainAt4975RelatedMeaningJoinedExcludingQuery,
			related(f.project, true), nil, false},
	}...)
	for at := range pairs {
		if pairs[at].mainArguments == nil {
			pairs[at].mainArguments = withoutViewer(pairs[at].arguments)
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
		parameters := SearchParameters{Text: documentSearchWord, limit: searchDefaultLimit, Viewer: everyProjectViewer}
		arguments := presentSearchArguments(t, ctx, fixture.database, parameters,
			searchMeaningQueryArguments(parameters, queryVector(), searchMeaningFloor, fixture.embedder.Identity()))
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
	for set := range searchKinds(len(searchStatementsByKinds)) {
		// The kinds whose meaning arm the set's statements hold: each the set ranks but the ones
		// the present leaves out.
		var ranked []string
		for _, kind := range searchKindsAsked(set | searchMeaningUnindexedKinds) {
			ranked = append(ranked, searchMeaningArmKinds[kind])
		}
		number := 0
		run := func(field searchStatementField, form, project string, meaning bool) {
			name := searchSetStatementName(set, field.name) + form
			parameters := SearchParameters{Text: documentSearchWord, Project: project, limit: searchDefaultLimit, kinds: set, Viewer: everyProjectViewer}
			arguments := searchQueryArguments(parameters)
			if meaning {
				arguments = searchMeaningQueryArguments(parameters, queryVector(), searchMeaningFloor, fixture.embedder.Identity())
			}
			arguments = presentSearchArguments(t, ctx, fixture.database, parameters, arguments)
			t.Run(name, func(t *testing.T) {
				read := bm25ReadPlan(t, ctx, fixture.database, parameters, searchPlanSettings...)
				requireKeyed(t, name+", its bm25 read", "with values", read, true)
				requireBM25ReadThroughItsIndexes(t, name, read, set.candidateKinds())
				prepared := fmt.Sprintf("growing_reads_%d_%d", set, number)
				for _, plan := range searchStatementPlans(t, connection, prepared, field.text, arguments) {
					tree := requireKeyed(t, name, plan.mode, plan.plan, false)
					requireSearchItemsReadThroughTheCount(t, name+", "+plan.mode+" plan", plan.plan)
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

// growWithTheData adds to fixture two thousand issues of its project and two thousand each of
// comments, asks and messages on them, none holding documentSearchWord, and five blocks of each of
// its two thousand documents, and analyzes the database, so each of those tables holds as many
// rows as its documents do or more. They are written as SQL, as newDocumentSearchFixture writes
// its documents, and the tables' own triggers fill each row's search vector. A block written so
// names no graph node, which the ask arms' test of a block (askBlockNodeSQL) does not read.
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
	if _, err := fixture.database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze the grown fixture: %v", err)
	}
}
