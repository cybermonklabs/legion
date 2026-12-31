//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A meaning transaction must override an inherited generic-plan policy even after a
// statement is cached, and release the connection with its original policy intact.
// If this test fails because it is brittle, delete it.
func TestMeaningScanKeepsCachedStatementsValueAware(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	})
	deps.Store = database
	ctx := context.Background()
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "cached meaning", Project: "CACHE", Limit: 5, Viewer: apitest.EveryProjectViewer})
	arguments := testserver.PresentMeaningArguments(t, ctx, database, parameters, apitest.QueryVector(), (&apitest.FakeEmbedder{}).Identity())
	tx, err := api.ServerBeginMeaningScanForTest(testserver.DirectServer(deps), ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const prepared = "meaning_value_aware_cache"
	if _, err := tx.Conn().Prepare(ctx, prepared, searchkit.SearchStatementsMeaningScopedForTest(searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0)))); err != nil {
		t.Fatal(err)
	}
	vector := embed.Literal(apitest.QueryVector())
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
	keyword, err := api.ServerBeginKeywordReadForTest(testserver.DirectServer(deps), ctx, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer}), 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keyword.Rollback(ctx) }()
	if err := keyword.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_custom_plan" {
		t.Fatalf("keyword plan policy = %q, want force_custom_plan, so the BM25 read is planned for its values", restored)
	}
	if err := keyword.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_generic_plan" {
		t.Fatalf("pooled plan policy after the keyword read = %q, want its original force_generic_plan", restored)
	}
}

// The same prepared origin read takes its tree policy and cut from its arguments, with no
// transaction setup. Both search argument builders bind them after the credential and the
// caller's viewer, which q binds here as a search's own q does.
// If this test fails because it is brittle, delete it.
func TestSearchSnippetOriginsAreStatementArguments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const text = "- [ ] <!-- -->"
	statement := `with q as (select $1::jsonb as viewer),
r as (select 'document'::text as kind, '00000000-0000-4000-8000-000000000001'::text as id),
txt as (select '` + text + `'::text as text),
src as (select txt.text from txt)
select origin.text, $3::timestamptz from q cross join r cross join txt cross join src
` + searchkit.SearchOriginLateralForTest(0)
	cut := asof.CutAt(time.Unix(1700000000, 0))
	for _, atCut := range []bool{false, true} {
		ctx := t.Context()
		if atCut {
			ctx = asof.WithCut(ctx, cut)
		}
		for _, trees := range []bool{false, true} {
			parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Trees: trees, Viewer: apitest.EveryProjectViewer})
			keyword := searchkit.SearchQueryArgumentsForTest(ctx, parameters)
			meaning := searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, apitest.QueryVector(), "origin-test")
			for _, arguments := range [][]any{keyword[searchkit.SearchSeenParamForTest:], meaning[searchkit.SearchMeaningSeenParamForTest:]} {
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
	for _, statement := range []string{"set local maintenance_work_mem = '1GB'", "set local max_parallel_maintenance_workers = 0", "set local statement_timeout = 0"} {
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

func newPlanIndexCatalog(database *store.Store) *apitest.PlanIndexCatalog {
	return &apitest.PlanIndexCatalog{Database: database, Read: map[string][3]string{}}
}

var searchMeaningArmKinds = map[string]string{
	"issue": "issue", "document": "document_block", "comment": "comment_block", "ask": "ask_part", "message": "message_block",
}
