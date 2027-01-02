//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestPageStatementOnCorpus is a measurement for the page statement of dispatch://INFRA-7302, not a check: it runs
// only where DISPATCH_BENCH_DATABASE_URL names a disposable corpus database (cmd/dispatch-seed).
//
// As a full member it runs each query of corpusReadsQueries, and one word no item holds, in two forms: today's
// search by meaning, and the search by the vector arms (MeaningVectorArmsHeader). It prints the time of each
// search, the time of each statement the search sent, and a digest of its hits, their order and its totals, so two
// builds can be compared on one database. It then runs the page statement (`fused_lists as (`) again PAGE_BENCH_RUNS
// times in a transaction of the search's kind with the settings the server sent, and prints its median and p95, and
// with PAGE_BENCH_PLANS its text and its plan under EXPLAIN (ANALYZE, BUFFERS). The corpus is made up.
func TestPageStatementOnCorpus(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_BENCH_DATABASE_URL must point at a disposable corpus database")
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	recorder := &pageBenchRecorder{settings: map[*pgx.Conn][]string{}, started: map[*pgx.Conn]time.Time{}}
	traced := storetest.TracedStore(t, database, recorder)
	handler, deps, served := newPageBenchHandler(t, traced, corpusQueryEmbedder(t, database))
	testserver.SeedMember(t, database, deps, pageBenchReader, "full", "")
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=reads&keywords_only=true", nil, pageBenchReader); response.Code != http.StatusOK {
		t.Fatalf("the search that drains the queue: status=%d", response.Code)
	}
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	logPageBenchCorpus(t, database)
	logPageBenchDiag(t, database, "restored")
	if os.Getenv("PAGE_BENCH_WARM") != "" {
		before, _ := database.SearchItemsUnwrittenRows(ctx)
		unwritten, err := database.SearchItemsUnwritten(ctx)
		if err != nil {
			t.Fatalf("read the notes of unwritten rows: %v", err)
		}
		if _, err := database.WriteOutSearchIndexes(ctx, unwritten, false); err != nil {
			t.Fatalf("write the search indexes out: %v", err)
		}
		after, _ := database.SearchItemsUnwrittenRows(ctx)
		t.Logf("DIAG warm unwritten_rows before=%d after=%d", before, after)
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("make the meaning vector partitions: %v", err)
		}
		if built, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
			t.Fatalf("build the meaning vector graphs: %v", err)
		} else {
			t.Logf("DIAG warm built=%d graphs", len(built))
		}
		searchkit.NewMeaningVectorResidency().Prewarm(ctx, database, time.Minute)
		if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
			t.Fatalf("analyze: %v", err)
		}
		logPageBenchDiag(t, database, "warmed")
	}

	queries := append(corpusReadsQueries(t, database), corpusReadsQuery{class: "meaning-only", text: "zqxvbnmeaningword"})
	queries = append(queries, corpusReadsQuery{class: "two-common", text: queries[0].text + " " + queries[1].text},
		corpusReadsQuery{class: "two-rare", text: queries[1].text + " " + queries[2].text})
	searches, runs := pageBenchCount("PAGE_BENCH_SEARCHES", 7), pageBenchCount("PAGE_BENCH_RUNS", 20)
	planned := map[string]bool{}
	forms := os.Getenv("PAGE_BENCH_FORMS")
	every := []pageBenchForm{
		{"today", "", nil},
		{"arms", "on", nil},
		{"walk150", "on", pageBenchAskWalk(0, 150, 400, 400)},
		{"wide1000", "on", pageBenchAskWalk(1000, 400, 400, 400)},
		{"all", "all", nil},
	}
	if rounds := pageBenchCount("PAGE_BENCH_INTERLEAVE", 0); rounds > 0 {
		search := func(form pageBenchForm, query corpusReadsQuery) (float64, float64, pageBenchAnswer) {
			served.Hooks.MeaningGraphTuning = form.ask
			values := url.Values{"q": {query.text}, "limit": {"20"}}
			request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search?"+values.Encode(), nil, pageBenchReader)
			if form.header != "" {
				request.Header.Set(searchkit.MeaningVectorArmsHeader, form.header)
			}
			response := httptest.NewRecorder()
			podBefore, _ := pageBenchPodCPU(database)
			started := time.Now()
			handler.ServeHTTP(response, request)
			route := pageBenchMS(time.Since(started))
			podAfter, _ := pageBenchPodCPU(database)
			recorder.reset()
			return route, podAfter - podBefore, readPageBenchAnswer(t, response)
		}
		for _, query := range queries {
			for _, form := range every {
				search(form, query)
			}
		}
		for round := range rounds {
			for index, query := range queries {
				for turn := range every {
					form := every[(round+index+turn)%len(every)]
					route, pod, answer := search(form, query)
					t.Logf("IEACH form=%s class=%s round=%d route_ms=%.1f pod_cpu_ms=%.1f status=%d degraded=%q", form.name, query.class, round, route, pod, answer.status, answer.degraded)
				}
			}
		}
	}
	for _, form := range every {
		if forms != "" && !slices.Contains(strings.Split(forms, ","), form.name) {
			continue
		}
		served.Hooks.MeaningGraphTuning = form.ask
		if form.ask != nil {
			for _, kind := range store.MeaningGraphKinds {
				tuned := form.ask(kind)
				t.Logf("DIAG form=%s graph_kind=%s exact_bound=%d L=%d D=%d one_project=%d search=%d", form.name, tuned.Key, tuned.ExactBound, tuned.L, tuned.D, tuned.OneProjectDepth, tuned.Search)
			}
		}
		for _, query := range queries {
			values := url.Values{"q": {query.text}, "limit": {"20"}}
			var routes, pods, sessions []float64
			var statements []pageBenchStatement
			var answer pageBenchAnswer
			for range searches {
				recorder.reset()
				request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search?"+values.Encode(), nil, pageBenchReader)
				if form.header != "" {
					request.Header.Set(searchkit.MeaningVectorArmsHeader, form.header)
				}
				response := httptest.NewRecorder()
				podBefore, podOK := pageBenchPodCPU(database)
				started := time.Now()
				handler.ServeHTTP(response, request)
				routes = append(routes, pageBenchMS(time.Since(started)))
				if podAfter, afterOK := pageBenchPodCPU(database); podOK && afterOK {
					pods = append(pods, podAfter-podBefore)
					t.Logf("EACH form=%s class=%s route_ms=%.1f pod_cpu_ms=%.1f", form.name, query.class, routes[len(routes)-1], podAfter-podBefore)
				}
				statements = recorder.take()
				sum := 0.0
				for _, statement := range statements {
					sum += statement.took
				}
				sessions = append(sessions, sum)
				answer = readPageBenchAnswer(t, response)
			}
			t.Logf("SEARCHCPU kinds=%s form=%s class=%s route_median_ms=%.1f pod_cpu_median_ms=%.1f pod_cpu_p95_ms=%.1f sessions_median_ms=%.1f sessions_p95_ms=%.1f",
				form.header, form.name, query.class, pageBenchPercentile(routes, 0.5), pageBenchPercentile(pods, 0.5), pageBenchPercentile(pods, 0.95),
				pageBenchPercentile(sessions, 0.5), pageBenchPercentile(sessions, 0.95))
			if answer.status == http.StatusOK && os.Getenv("PAGE_BENCH_PARTS") != "" {
				logPageBenchParts(t, database, form.header, form.name, query.class, statements, pageBenchCount("PAGE_BENCH_PART_RUNS", 10))
			}
			t.Logf("SEARCH form=%s class=%s status=%d route_median_ms=%.1f route_p95_ms=%.1f searches=%d results=%d total=%d reachable=%d degraded=%q hits=%s scores=%s",
				form.name, query.class, answer.status, pageBenchPercentile(routes, 0.5), pageBenchPercentile(routes, 0.95), len(routes),
				answer.results, answer.total, answer.reachable, answer.degraded, answer.hits, answer.scores)
			logPageBenchRecord(t, database, form.name, query.class)
			if answer.status != http.StatusOK && os.Getenv("PAGE_BENCH_PLANS") != "" {
				slowest := -1
				for index := range statements {
					if slowest < 0 || statements[index].took > statements[slowest].took {
						slowest = index
					}
				}
				if slowest >= 0 && !planned["failed "+query.class] {
					planned["failed "+query.class] = true
					for _, line := range strings.Split(statements[slowest].sql, "\n") {
						t.Logf("FAILSQL class=%s|%s", query.class, line)
					}
					plan, err := explainPageStatementWith(database, statements[slowest], "set local statement_timeout = '180s'")
					if err != nil {
						t.Logf("FAILPLAN class=%s error %v", query.class, err)
					}
					for _, line := range plan {
						t.Logf("FAILPLAN class=%s|%s", query.class, line)
					}
				}
			}
			var page *pageBenchStatement
			for index := range statements {
				statement := &statements[index]
				t.Logf("STATEMENT form=%s class=%s index=%d took_ms=%.2f conn=%d marker=%q", form.name, query.class, index,
					statement.took, statement.conn, pageBenchMarker(statement.sql))
				if strings.Contains(statement.sql, "fused_lists as (") {
					page = statement
				}
			}
			if page == nil {
				t.Logf("MISSING form=%s class=%s: no page statement", form.name, query.class)
				continue
			}
			var timings []float64
			var rows int
			for range runs {
				took, count, err := replayPageStatement(database, *page, "")
				if err != nil {
					t.Fatalf("replay the page statement of form %s, class %s: %v", form.name, query.class, err)
				}
				timings, rows = append(timings, took), count
			}
			t.Logf("PAGE form=%s class=%s median_ms=%.2f p95_ms=%.2f min_ms=%.2f runs=%d rows=%d", form.name, query.class,
				pageBenchPercentile(timings, 0.5), pageBenchPercentile(timings, 0.95), pageBenchPercentile(timings, 0), len(timings), rows)
			if os.Getenv("PAGE_BENCH_PLANS") == "" {
				continue
			}
			if !planned[form.name] {
				planned[form.name] = true
				for _, line := range strings.Split(page.sql, "\n") {
					t.Logf("SQL form=%s|%s", form.name, line)
				}
				for index, value := range page.args {
					t.Logf("ARG form=%s index=%d type=%T size=%d", form.name, index+1, value, len(fmt.Sprint(value)))
				}
			}
			plan, err := explainPageStatement(database, *page)
			if err != nil {
				t.Fatalf("explain the page statement of form %s, class %s: %v", form.name, query.class, err)
			}
			for _, line := range plan {
				t.Logf("PLAN form=%s class=%s|%s", form.name, query.class, line)
			}
		}
	}
}

const pageBenchReader = "bench-page@example.com"

func pageBenchCount(name string, otherwise int) int {
	if count, err := strconv.Atoi(os.Getenv(name)); err == nil && count > 0 {
		return count
	}
	return otherwise
}

func logPageBenchCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range []string{"search_items", "embeddings", "meaning_vectors", "issues", "artifacts", "comments", "projects"} {
		var count int64
		if err := database.Pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Logf("CORPUS %s unread: %v", table, err)
			continue
		}
		t.Logf("CORPUS %s=%d", table, count)
	}
}

type pageBenchAnswer struct {
	status                    int
	results, total, reachable int
	degraded, hits, scores    string
}

func readPageBenchAnswer(t *testing.T, response *httptest.ResponseRecorder) pageBenchAnswer {
	t.Helper()
	var body struct {
		Degraded  string `json:"degraded"`
		Total     int    `json:"total"`
		Reachable int    `json:"reachable"`
		Results   []struct {
			Kind  string  `json:"kind"`
			ID    string  `json:"id"`
			Score float64 `json:"score"`
		} `json:"results"`
	}
	if response.Code == http.StatusOK {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode a search: %v", err)
		}
	}
	hits, scores := sha256.New(), sha256.New()
	for _, result := range body.Results {
		fmt.Fprintf(hits, "%s:%s\n", result.Kind, result.ID)
		fmt.Fprintf(scores, "%s:%s:%.9f\n", result.Kind, result.ID, result.Score)
	}
	fmt.Fprintf(hits, "total=%d reachable=%d\n", body.Total, body.Reachable)
	return pageBenchAnswer{
		status: response.Code, results: len(body.Results), total: body.Total, reachable: body.Reachable, degraded: body.Degraded,
		hits: hex.EncodeToString(hits.Sum(nil))[:16], scores: hex.EncodeToString(scores.Sum(nil))[:16],
	}
}

var pageBenchSpaces = regexp.MustCompile(`\s+`)

func pageBenchMarker(sql string) string {
	flat := strings.TrimSpace(pageBenchSpaces.ReplaceAllString(sql, " "))
	if len(flat) > 110 {
		flat = flat[:110]
	}
	return flat
}

func replayPageStatement(database *store.Store, statement pageBenchStatement, prefix string) (float64, int, error) {
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range replayedSettings(statement.settings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return 0, 0, fmt.Errorf("send the recorded settings: %w", err)
		}
	}
	started := time.Now()
	rows, err := tx.Query(ctx, prefix+statement.sql, statement.args...)
	if err != nil {
		return 0, 0, pageBenchFailure(err)
	}
	count := 0
	for rows.Next() {
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, pageBenchFailure(err)
	}
	return pageBenchMS(time.Since(started)), count, nil
}

func explainPageStatement(database *store.Store, statement pageBenchStatement) ([]string, error) {
	return explainPageStatementWith(database, statement)
}

func explainPageStatementWith(database *store.Store, statement pageBenchStatement, extra ...string) ([]string, error) {
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(replayedSettings(statement.settings), extra...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("send the recorded settings: %w", err)
		}
	}
	rows, err := tx.Query(ctx, "explain (analyze, buffers, settings) "+statement.sql, statement.args...)
	if err != nil {
		return nil, pageBenchFailure(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, pageBenchFailure(err)
	}
	return lines, nil
}

func logPageBenchDiag(t *testing.T, database *store.Store, when string) {
	t.Helper()
	ctx := context.Background()
	for _, kind := range store.MeaningGraphKinds {
		t.Logf("DIAG %s graph_kind=%s exact_bound=%d", when, kind.Key, kind.ExactBound)
	}
	for _, query := range []struct{ name, sql string }{
		{"settings", `select string_agg(name || '=' || setting || coalesce(unit, ''), ' ' order by name) from pg_settings
			where name in ('shared_buffers', 'work_mem', 'effective_cache_size', 'max_parallel_workers_per_gather', 'jit', 'random_page_cost', 'statement_timeout')`},
		{"fill", `select coalesce(string_agg(to_jsonb(f)::text, ' '), 'none') from meaning_vectors_fill f`},
		{"residency", `select count(*)::text || ' rows: ' || coalesce(left(string_agg(to_jsonb(r)::text, ' '), 1500), '') from meaning_vectors_residency r`},
		{"copies", `select string_agg(project_key || '/' || kind || '=' || n, ' ' order by project_key, kind) from (select project_key, kind, count(*) as n from meaning_vectors group by 1, 2) x`},
		{"partitions", `select string_agg(format('%s rows=%s analyzed=%s hnsw_valid=%s hnsw_all=%s', c.relname, c.reltuples::bigint,
				coalesce(greatest(s.last_analyze, s.last_autoanalyze)::text, 'never'),
				(select count(*) from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam where i.indrelid = c.oid and am.amname = 'hnsw' and i.indisvalid),
				(select count(*) from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam where i.indrelid = c.oid and am.amname = 'hnsw')), ' | ' order by c.relname)
			from pg_inherits h join pg_class c on c.oid = h.inhrelid left join pg_stat_user_tables s on s.relid = c.oid
			where h.inhparent = 'public.meaning_vectors'::regclass`},
		{"search_indexes", `select string_agg(format('%s valid=%s', ic.relname, i.indisvalid), ' ' order by ic.relname)
			from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam where am.amname not in ('btree', 'hnsw', 'gin', 'gist', 'hash', 'brin', 'spgist')`},
	} {
		var text *string
		if err := database.Pool.QueryRow(ctx, query.sql).Scan(&text); err != nil {
			t.Logf("DIAG %s %s unread: %v", when, query.name, err)
			continue
		}
		value := "null"
		if text != nil {
			value = *text
		}
		t.Logf("DIAG %s %s %s", when, query.name, value)
	}
}

func logPageBenchRecord(t *testing.T, database *store.Store, form, class string) {
	t.Helper()
	time.Sleep(time.Second)
	var shape, degraded, cause, fallback, steps *string
	var status *int
	if err := database.Pool.QueryRow(context.Background(), `select shape, degraded, degraded_cause, fallback_reason, http_status, left(steps::text, 1500)
		from search_records order by searched_at desc limit 1`).Scan(&shape, &degraded, &cause, &fallback, &status, &steps); err != nil {
		t.Logf("RECORD form=%s class=%s unread: %v", form, class, err)
		return
	}
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	code := -1
	if status != nil {
		code = *status
	}
	t.Logf("RECORD form=%s class=%s shape=%s degraded=%s cause=%s fallback=%s http=%d steps=%s", form, class, text(shape), text(degraded), text(cause), text(fallback), code, text(steps))
}

func pageBenchFailure(err error) error {
	if refused := store.ReadSQLState(err).PgError(); refused != nil {
		return fmt.Errorf("SQLSTATE %s %s", refused.Code, refused.Message)
	}
	return err
}

type pageBenchStatement struct {
	sql      string
	args     []any
	settings []string
	took     float64
	conn     int
}

type pageBenchRecorder struct {
	mu       sync.Mutex
	settings map[*pgx.Conn][]string
	started  map[*pgx.Conn]time.Time
	open     map[*pgx.Conn]int
	conns    map[*pgx.Conn]int
	captured []pageBenchStatement
}

func (r *pageBenchRecorder) connNumber(conn *pgx.Conn) int {
	if r.conns == nil {
		r.conns = map[*pgx.Conn]int{}
	}
	if _, ok := r.conns[conn]; !ok {
		r.conns[conn] = len(r.conns) + 1
	}
	return r.conns[conn]
}

func (r *pageBenchRecorder) begin(conn *pgx.Conn, sql string, args []any) {
	lower := strings.ToLower(strings.TrimSpace(sql))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = map[*pgx.Conn]int{}
	}
	switch {
	case strings.HasPrefix(lower, "begin"):
		r.settings[conn] = nil
	case strings.HasPrefix(lower, "set ") || strings.HasPrefix(lower, "reset "):
		r.settings[conn] = append(r.settings[conn], sql)
	}
	r.started[conn] = time.Now()
	r.captured = append(r.captured, pageBenchStatement{sql: sql, args: append([]any(nil), args...), settings: append([]string(nil), r.settings[conn]...), conn: r.connNumber(conn)})
	r.open[conn] = len(r.captured) - 1
}

func (r *pageBenchRecorder) end(conn *pgx.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	index, ok := r.open[conn]
	if !ok || index >= len(r.captured) {
		return
	}
	r.captured[index].took = pageBenchMS(time.Since(r.started[conn]))
	delete(r.open, conn)
}

func (r *pageBenchRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.begin(conn, data.SQL, data.Args)
	return ctx
}

func (r *pageBenchRecorder) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.end(conn)
}

func (r *pageBenchRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	r.begin(conn, "/* batch */", nil)
	return ctx
}

func (r *pageBenchRecorder) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.captured = append(r.captured, pageBenchStatement{sql: "/* in batch */ " + data.SQL, args: append([]any(nil), data.Args...), settings: append([]string(nil), r.settings[conn]...), conn: r.connNumber(conn)})
}

func (r *pageBenchRecorder) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.end(conn)
}

func (r *pageBenchRecorder) reset() {
	r.mu.Lock()
	r.captured, r.open = nil, nil
	r.mu.Unlock()
}

func (r *pageBenchRecorder) take() []pageBenchStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.captured
	r.captured, r.open = nil, nil
	return taken
}

type pageBenchForm struct {
	name   string
	header string
	ask    func(store.MeaningGraphKind) store.MeaningGraphKind
}

func pageBenchAskWalk(search, rows, merged, oneProject int) func(store.MeaningGraphKind) store.MeaningGraphKind {
	bound := pageBenchCount("PAGE_BENCH_ASK_BOUND", 4079)
	return func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == "ask" {
			kind.ExactBound, kind.Search, kind.L, kind.D, kind.OneProjectDepth = bound, search, rows, merged, oneProject
		}
		return kind
	}
}

func newPageBenchHandler(t *testing.T, database *store.Store, embedder embed.Embedder) (http.Handler, core.Deps, *api.ServerForTest) {
	t.Helper()
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: time.Hour,
	})
	apitest.ShutDownAtEnd(t, documentService)
	input := api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	}
	input.Embedder = embedder
	input.SearchOneKeywordList = true
	input.SearchLiveMean = true
	deps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("create the API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, api.ServerBackgroundForTest(served).Wait)
	return mux, deps, served
}

func pageBenchMS(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func pageBenchPercentile(values []float64, at float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	index := int(at * float64(len(sorted)-1))
	return sorted[index]
}
