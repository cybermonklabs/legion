package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (w *zzWorld) emptyCaches() {
	w.t.Helper()
	ctx := w.t.Context()
	conn, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var evicted, flushed, skipped int
	if _, err := conn.Exec(ctx, "checkpoint"); err != nil {
		w.t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select buffers_evicted, buffers_flushed, buffers_skipped from pg_buffercache_evict_all()").Scan(&evicted, &flushed, &skipped); err != nil {
		w.t.Fatal(err)
	}
	if skipped > 100 {
		fmt.Printf("ZZKEPT %d evicted %d flushed %d skipped\n", evicted, flushed, skipped)
	}
	var data string
	if err := conn.QueryRow(ctx, "select current_setting('data_directory')").Scan(&data); err != nil {
		w.t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `copy (select 1) to program 'cat > /dev/null; sync; find `+data+`/base `+data+`/global -type f -exec dd if={} of=/dev/null iflag=nocache count=0 status=none \;'`); err != nil {
		w.t.Fatal(err)
	}
}

func TestZZSearchFloor(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	database.TextVersionsReachMargin = asOfReachMargin
	w.exec(`create extension if not exists pg_buffercache`)
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_ = conn.Conn().Close(t.Context())
		conn.Release()
	}
	w.emptyCaches()
	for _, step := range zzBuildSearchCorpus(t, database, counts.scaled(zzScale(t)), "4GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	w.stage("search corpus built")
	var newest time.Time
	if err := database.Pool.QueryRow(t.Context(), `select max(created_at) from public.events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	var middle, early time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1),
		(select created_at from public.events order by id offset (select count(*) / 4 from public.events) limit 1)`).Scan(&middle, &early); err != nil {
		t.Fatal(err)
	}
	var queries []string
	for index, words := range []int{2, 3, 5, 8, 2, 3, 5, 8} {
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint(index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		query := strings.Join(strings.Fields(body)[3:3+words], " ")
		queries = append(queries, query)
	}
	w.times = []zzTimes{{"8 minutes", newest.Add(-8 * time.Minute)}, {"an hour", newest.Add(-time.Hour)}, {"middle", middle}, {"early", early}}
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s documents with text, %s versions of texts, %s GB', (select count(*) from public.events), (select count(*) from public.issues),
		(select count(*) from public.document_search), (select count(*) from public.search_text_versions), pg_database_size(current_database()) / 1000000000)`)[0])
	fmt.Printf("ZZSIZE %s\n", w.texts(`select format('a stored document vector %s bytes at the median and %s on average; a post or issue vector %s and %s', percentile_cont(0.5) within group (order by d.b), avg(d.b)::int,
		(select percentile_cont(0.5) within group (order by p.b) from (select pg_column_size(search) as b from public.search_text_versions) p), (select avg(pg_column_size(search))::int from public.search_text_versions))
		from (select pg_column_size(search) as b from public.document_search) d`)[0])
	common := w.texts(`select word from (select distinct lower(x) as word from (select body from public.comments order by md5(id::text) limit 60) c, regexp_split_to_table(c.body, '[^A-Za-z]+') x where length(x) > 4) w
		where to_tsvector('english', word) <> '' order by (select count(*) from public.document_search d where d.search @@ plainto_tsquery('english', w.word)) desc, word limit 14`)
	type pair struct {
		words     string
		documents int
	}
	var pairs []pair
	for index, one := range common {
		for _, other := range common[index+1:] {
			var held int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.document_search d where d.search @@ websearch_to_tsquery('english', $1)`, one+" "+other).Scan(&held); err != nil {
				t.Fatal(err)
			}
			pairs = append(pairs, pair{one + " " + other, held})
		}
	}
	for _, want := range []float64{23_203, 35_286} {
		want *= zzScale(t)
		near := slices.MinFunc(pairs, func(a, b pair) int {
			return cmp.Compare(max(float64(a.documents), want)-min(float64(a.documents), want), max(float64(b.documents), want)-min(float64(b.documents), want))
		})
		fmt.Printf("ZZNEAR %q matches %d documents, wanted %.0f\n", near.words, near.documents, want)
		queries = append(queries, near.words)
	}
	w.stage("queries chosen")
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, name := range []string{"max_parallel_workers_per_gather", "work_mem", "jit", "hash_mem_multiplier", "effective_cache_size", "random_page_cost"} {
		var value string
		if err := conn.QueryRow(t.Context(), "select current_setting('"+name+"')").Scan(&value); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("ZZSETTING %s %s\n", name, value)
	}
	out, err := os.Create(os.Getenv("ZZ_OUT") + ".plans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	const page = 500
	const turns = 9
	for _, at := range w.times {
		cut := asof.CutAt(at.at).Literal()
		live := store.TextVersions{Cut: at.at}.SQL()
		texts := func(columns string) string {
			return "select " + columns + " from " + live + " v, q where v.match_search @@ q.tsq"
		}
		documents := func(columns string) string {
			return "select " + columns + " from public.document_search v, q where v.search @@ q.tsq and v.created_at <= " + cut + `
				union all select ` + columns + ` from q cross join public.document_search d cross join lateral (
					select d.artifact_id, n.created_at, ` + versions.SearchOf("n") + ` as search from public.artifact_versions n
					where n.artifact_id = d.artifact_id and n.created_at <= ` + cut + ` and ` + versions.IsDocument("n") + ` order by n.number desc limit 1) v
				where d.created_at > ` + cut + ` and v.search @@ q.tsq`
		}
		best := func(rows string) string {
			return fmt.Sprintf("select kind, id, r from (select *, row_number() over (partition by kind order by r desc) as place from (%s) every) ranked where place <= %d", rows, page)
		}
		count := func(rows string) string { return "select count(*) from (" + rows + ") found" }
		rank := searchKeywordRank("v.search")
		postRows, documentRows := texts("v.kind, v.id, "+rank+" as r"), documents("'document' as kind, v.artifact_id::text as id, "+rank+" as r")
		steps := []struct{ name, text, before string }{
			{"texts: find", "select count(*) from public.search_text_versions v, q where v.search @@ q.tsq and v.started_at <= " + cut, ""},
			{"texts: drop the replaced", count(texts("1 as one")), ""},
			{"texts: drop, hashed", count(texts("1 as one")), "set local enable_nestloop = off"},
			{"texts: read the vectors", "select sum(n) from (" + texts("length(v.search) as n") + ") found", ""},
			{"texts: rank", "select sum(r) from (" + postRows + ") found", ""},
			{"texts: best page", best(postRows), ""},
			{"documents: find", count(documents("1 as one")), ""},
			{"documents: read the vectors", "select sum(n) from (" + documents("length(v.search) as n") + ") found", ""},
			{"documents: rank", "select sum(r) from (" + documentRows + ") found", ""},
			{"documents: best page", best(documentRows), ""},
			{"all: best page", best(postRows + "\nunion all\n" + documentRows), ""},
			{"all: best page, 2 workers", best(postRows + "\nunion all\n" + documentRows), "set local max_parallel_workers_per_gather = 2"},
		}
		for index, query := range queries {
			opened := "with q as not materialized (select websearch_to_tsquery('english', '" + strings.ReplaceAll(query, "'", "''") + "') as tsq)\n"
			var found []string
			for _, step := range []int{0, 1, 6} {
				var n int
				if err := conn.QueryRow(t.Context(), opened+steps[step].text).Scan(&n); err != nil {
					t.Fatal(err)
				}
				found = append(found, fmt.Sprintf("%s %d", steps[step].name, n))
			}
			fmt.Printf("ZZFOUND %s | %d | %d words | %s | %s\n", at.name, index, len(strings.Fields(query)), strings.Join(found, ", "), query)
			for _, step := range steps {
				var took []float64
				tx, err := conn.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), cmp.Or(step.before, "set local max_parallel_workers_per_gather = 0")); err != nil {
					t.Fatal(err)
				}
				for turn := range turns + 1 {
					started := time.Now()
					rows, err := tx.Query(t.Context(), opened+step.text, pgx.QueryExecModeExec)
					if err != nil {
						t.Fatal(err)
					}
					for rows.Next() {
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					if turn > 0 {
						took = append(took, float64(time.Since(started).Microseconds())/1000)
					}
				}
				var plan json.RawMessage
				if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+opened+step.text, pgx.QueryExecModeExec).Scan(&plan); err != nil {
					t.Fatal(err)
				}
				line, _ := json.Marshal(map[string]any{"at": at.name, "query": index, "step": step.name, "plan": plan})
				fmt.Fprintln(out, string(line))
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				slices.Sort(took)
				fmt.Printf("ZZFLOOR %s | %d | %s | median %.1f slowest %.1f ms of %d\n", at.name, index, step.name, took[len(took)/2], took[len(took)-1], turns)
			}
		}
		w.stage(at.name + " read")
	}
}
