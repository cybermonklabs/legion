//go:build testhooks

package search_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The word of rank r stands in a text of n words with a chance of about n / (r * 12): the first ranks in most texts, as
// the common words of a log do, and the last in a handful of rows.
const measureRows = `
with kinds(kind, n, standing, sizes, words) as (values
  ('ask', 51009, 23846, '{150,1174,2196,4082,20000}'::float8[], 1060),
  ('comment', 1273939, 1202758, '{80,1470,3644,12850,90000}'::float8[], 1749),
  ('issue', 186971, 30785, '{400,5850,23528,93331,400000}'::float8[], 128),
  ('message', 49407, 49170, '{60,508,2816,7108,40000}'::float8[], 821)),
drawn as materialized (
  select k.kind, g as n, g <= k.standing as standing, k.sizes, random() as u, random() as at
    from kinds k cross join lateral generate_series(1, (k.n * $1::float8)::int) g
   where g % $2::int = $3::int),
sized as materialized (
  select d.*, exp(case
      when u < 0.5 then ln(sizes[1]) + (ln(sizes[2]) - ln(sizes[1])) * u / 0.5
      when u < 0.9 then ln(sizes[2]) + (ln(sizes[3]) - ln(sizes[2])) * (u - 0.5) / 0.4
      when u < 0.99 then ln(sizes[3]) + (ln(sizes[4]) - ln(sizes[3])) * (u - 0.9) / 0.09
      else ln(sizes[4]) + (ln(sizes[5]) - ln(sizes[4])) * (u - 0.99) / 0.01 * random() end) as bytes
    from drawn d)
insert into public.search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search, subject_project, ended_at)
select s.kind, md5(s.kind || s.n)::uuid::text, 'BULK-' || s.n % 9000, p.keys[1 + s.n % cardinality(p.keys)], 0, 1, b.newest - (s.at * interval '60 days'),
       left(repeat(t.words || ' ', 3), case when s.kind = 'issue' then 128 else (s.bytes * 0.8)::int end), 'event', to_tsvector('english', t.words), p.keys[1 + s.n % cardinality(p.keys)],
       case when s.standing then 'infinity'::timestamptz else b.newest - (s.at * interval '59 days') end
  from sized s
  cross join (select array_agg(key order by key) as keys from public.projects) p
  cross join (select max(started_at) as newest from public.search_text_versions) b
  cross join lateral (select string_agg('w' || (exp(random() * ln(400000)) * (1 + 0 * w.i))::int || 'q', ' ') as words
                        from generate_series(1, greatest(3, (s.bytes / 11)::int)) w(i)) t`

func TestMeasureASearchAtACutOnATableOfProductionsSize(t *testing.T) {
	scale := 1.0
	if given := os.Getenv("MEASURE_SCALE"); given != "" {
		if _, err := fmt.Sscan(given, &scale); err != nil {
			t.Fatal(err)
		}
	}
	built := newCutReadsCorpus(t, cutReadsFewerCounts.scaled(5), cutReadsCorpusOptions{})
	database, ctx := built.database, t.Context()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		started := time.Now()
		if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			if len(args) == 0 {
				args = []any{pgx.QueryExecModeSimpleProtocol}
			}
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("MEASURE step %s took %v", what, time.Since(started).Round(time.Millisecond))
	}
	maintain := func(sql string) {
		t.Helper()
		started := time.Now()
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		t.Logf("MEASURE step %s took %v", sql, time.Since(started).Round(time.Millisecond))
	}

	statements := &apitest.StatementCounter{}
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: statements, Embedder: embedder})
	defer api.ServerDetachedForTest(served).Wait()
	var words []string
	for _, rank := range []int{2, 20, 200, 2000, 20000, 200000} {
		words = append(words, fmt.Sprintf("w%dq", rank))
	}
	searches := append(words, "w2q w3q", `"w20q w21q"`, "w200q or w201q", "w2q w20000q", "nowherefound")
	sent := map[string]explaintest.Statement{}
	for _, text := range searches {
		target := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {text}, "keywords_only": {"true"}}.Encode(), built.cut)
		sent[text] = searchStatementSent(t, statements, handler, target, built.cut.String(), "statement of the words at a past time",
			func(sql string) bool { return strings.Contains(sql, "text_matched as") },
			func(displaymodel.SearchResponse) string { return "" })
	}

	exec("the column as release 3 leaves it", `alter table public.search_text_versions add column body text not null default '';
		alter table public.search_text_versions disable trigger user;
		drop index public.search_text_versions_search`)
	const parts = 20
	filling := time.Now()
	var fill errgroup.Group
	fill.SetLimit(6)
	for part := range parts {
		fill.Go(func() error {
			return storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, measureRows, scale, parts, part)
				return err
			})
		})
	}
	if err := fill.Wait(); err != nil {
		t.Fatalf("fill the table: %v", err)
	}
	t.Logf("MEASURE step the rows took %v", time.Since(filling).Round(time.Second))
	exec("the index of the words", `set local maintenance_work_mem = '2GB';
		create index search_text_versions_search on public.search_text_versions using gin (search) with (fastupdate = off)`)
	exec("the triggers again", `alter table public.search_text_versions enable trigger user`)

	state := func(name string) {
		t.Helper()
		maintain("vacuum analyze public.search_text_versions")
		var sizes string
		if err := database.Pool.QueryRow(ctx, `select string_agg(c.relname || ' ' || c.relpages || ' pages ' || c.reltuples::bigint || ' rows ' || pg_relation_size(c.oid) || ' bytes', ', ' order by c.relname)
			from pg_class c where c.oid = 'public.search_text_versions'::regclass or c.oid = (select reltoastrelid from pg_class where oid = 'public.search_text_versions'::regclass)
			or c.oid in (select indexrelid from pg_index where indrelid = 'public.search_text_versions'::regclass)`).Scan(&sizes); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURE SIZES %s: %s", name, sizes)
		if err := database.Pool.QueryRow(ctx, `select string_agg(format('%s %s rows, vector %s bytes, %s outside', kind, n, size, outside), '; ' order by kind) from (
			select v.kind, count(*) as n, avg(pg_column_size(v.search))::int as size, count(*) filter (where pg_column_toast_chunk_id(v.search) is not null) as outside
			  from public.search_text_versions v group by v.kind) k`).Scan(&sizes); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURE SIZES %s: %s", name, sizes)
		for _, text := range searches {
			measureStatement(t, built, sent[text], name, text)
		}
	}
	state("with the column")
	exec("the drop", `alter table public.search_text_versions drop column body`)
	state("dropped, not written anew")
	maintain("vacuum (full, analyze) public.search_text_versions")
	state("dropped and written anew")
}

func measureStatement(t *testing.T, built cutReadsCorpus, sent explaintest.Statement, name, text string) {
	t.Helper()
	ctx := t.Context()
	tx, err := built.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(searchkit.SearchScanSettingsForTest((*searchkit.SearchKeywordScanForTest), 5*time.Minute), "set local plan_cache_mode = force_custom_plan", "set local jit = off",
		"set local effective_cache_size = '81GB'", "set local random_page_cost = 4", "set local max_parallel_workers_per_gather = 2") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var plan json.RawMessage
	var took []string
	for range 3 {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, settings, format json) "+sent.SQL, sent.Args...).Scan(&plan); err != nil {
			t.Fatalf("explain the search for %s: %v", text, err)
		}
		var read []struct {
			Time float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(plan, &read); err != nil {
			t.Fatal(err)
		}
		took = append(took, fmt.Sprintf("%.0f", read[0].Time))
	}
	var total float64
	var paths []string
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, plan)) {
		if total == 0 {
			total = node.SharedHitBlocks + node.SharedReadBlocks
		}
		if node.Relation == "search_text_versions" || strings.HasPrefix(node.Index, "search_text_versions") {
			paths = append(paths, fmt.Sprintf("%s %s%s rows=%.0f loops=%.0f blocks=%.0f", node.Type, node.Alias, node.Index, node.Rows, node.Loops, node.SharedHitBlocks+node.SharedReadBlocks))
		}
	}
	t.Logf("MEASURE BITMAP %s | %s | %s", name, text, bitmapOf(t, plan))
	t.Logf("MEASURE SEARCH %s | %s | ms %s | blocks %.0f | %s", name, text, strings.Join(took, "/"), total, strings.Join(paths, "; "))
}

func bitmapOf(t *testing.T, plan json.RawMessage) string {
	t.Helper()
	var whole any
	if err := json.Unmarshal(plan, &whole); err != nil {
		t.Fatal(err)
	}
	var found []string
	var walk func(any)
	walk = func(at any) {
		switch at := at.(type) {
		case []any:
			for _, one := range at {
				walk(one)
			}
		case map[string]any:
			if at["Node Type"] == "Bitmap Heap Scan" && at["Alias"] == "v" {
				found = append(found, fmt.Sprintf("exact=%v lossy=%v removed_by_recheck=%v rows=%v workers=%v", at["Exact Heap Blocks"], at["Lossy Heap Blocks"], at["Rows Removed by Index Recheck"], at["Actual Rows"], at["Workers Launched"]))
			}
			if at["Settings"] != nil {
				found = append(found, fmt.Sprintf("settings=%v", at["Settings"]))
			}
			for _, one := range at {
				walk(one)
			}
		}
	}
	walk(whole)
	return strings.Join(found, "; ")
}
