//go:build testhooks

// The times of a search on a copy of the database, before and after a change. One process serves the
// release's own search (GET /api/v1/search/results through the server's handler) on a unix socket, with read-only
// sessions; a driver asks the servers of two builds in turn. The output holds ids, times and counts alone.
package timesearch

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	timedCountStart = "select count(*) from (select 1 from search_items s"
	timedDelay      = 50 * time.Millisecond
	timedDelayed    = 60
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	if os.Getenv("TIMED_ROLE") == "seed" {
		os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
	}
	os.Exit(m.Run())
}

type noVisits struct{ auth.PeopleStore }

func (noVisits) Record(context.Context, string) error { return nil }

type givenVector struct {
	mu       sync.Mutex
	vector   []float32
	identity string
}

func (e *givenVector) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.vector == nil {
		return nil, errors.New("timesearch: this search has no vector")
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = e.vector
	}
	return out, nil
}
func (e *givenVector) Identity() string { return e.identity }
func (e *givenVector) Limits() embed.Limits {
	return embed.Limits{MaxBatchTexts: 96, MaxBatchBytes: 1 << 20, BackgroundTokensPerMinute: 1 << 30}
}
func (e *givenVector) set(vector []float32) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.vector = vector
}

type statementTimes struct {
	mu                          sync.Mutex
	began                       time.Time
	delay                       time.Duration
	page, count, read, pageDone time.Duration
	pages, counts               int
	readText                    string
	sent                        map[*pgx.Conn][]*pgx.QueuedQuery
	lookup                      time.Duration
	lookups                     int
	failed                      map[string]int
}

type timedStatement struct {
	kind string
	at   time.Time
}
type timedKey struct{}

func statementKind(sql string) string {
	switch {
	case strings.Contains(sql, searchkit.SearchHeadlineSelectSQLForTest):
		return "page"
	case strings.HasPrefix(sql, timedCountStart):
		return "count"
	case strings.HasPrefix(sql, "select s.ctid::text\n"), strings.HasPrefix(sql, "with readable as materialized ("):
		return "lookup"
	case strings.Contains(sql, "<@>"):
		return "read"
	}
	return ""
}

func (s *statementTimes) start(ctx context.Context, kind string) context.Context {
	s.mu.Lock()
	delay := s.delay
	s.mu.Unlock()
	at := time.Now()
	if kind == "count" && delay > 0 {
		time.Sleep(delay)
	}
	return context.WithValue(ctx, timedKey{}, timedStatement{kind, at})
}

func (s *statementTimes) end(ctx context.Context, err error) {
	one, _ := ctx.Value(timedKey{}).(timedStatement)
	s.mu.Lock()
	defer s.mu.Unlock()
	var refused *pgconn.PgError
	if errors.As(err, &refused) && s.failed != nil {
		s.failed[refused.Code]++
	}
	took := time.Since(one.at)
	switch one.kind {
	case "page":
		s.page, s.pageDone, s.pages = s.page+took, time.Since(s.began), s.pages+1
	case "count":
		s.count, s.counts = s.count+took, s.counts+1
	case "read":
		s.read += took
	case "lookup":
		s.lookup, s.lookups = s.lookup+took, s.lookups+1
	}
}

func (s *statementTimes) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	kind := statementKind(data.SQL)
	if kind == "read" {
		s.mu.Lock()
		s.readText += data.SQL + "\n"
		s.mu.Unlock()
	}
	s.keep(conn, &pgx.QueuedQuery{SQL: data.SQL, Arguments: data.Args})
	return s.start(ctx, kind)
}

func (s *statementTimes) keep(conn *pgx.Conn, statements ...*pgx.QueuedQuery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent != nil {
		s.sent[conn] = append(s.sent[conn], statements...)
	}
}
func (s *statementTimes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s.end(ctx, data.Err)
}
func (s *statementTimes) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	kind := ""
	for _, queued := range data.Batch.QueuedQueries {
		if one := statementKind(queued.SQL); one != "" {
			if kind != "" {
				one = "two in one batch"
			}
			kind = one
		}
		if statementKind(queued.SQL) == "read" {
			s.mu.Lock()
			s.readText += queued.SQL + "\n"
			s.mu.Unlock()
		}
	}
	s.keep(conn, data.Batch.QueuedQueries...)
	return s.start(ctx, kind)
}
func (*statementTimes) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (s *statementTimes) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	s.end(ctx, data.Err)
}

type asked struct {
	Query  string    `json:"query"`
	Vector []float32 `json:"vector"`
	Delay  bool      `json:"delay"`
}

type answered struct {
	Code        int            `json:"code"`
	MS          float64        `json:"ms"`
	PageReadyMS float64        `json:"page_ready_ms"`
	PageMS      float64        `json:"page_ms"`
	CountMS     float64        `json:"count_ms"`
	ReadMS      float64        `json:"read_ms"`
	LookupMS    float64        `json:"lookup_ms"`
	Lookups     int            `json:"lookups"`
	Pages       int            `json:"pages"`
	Counts      int            `json:"counts"`
	Failed      map[string]int `json:"failed"`
	Total       int            `json:"total"`
	Reachable   int            `json:"reachable"`
	Capped      bool           `json:"capped"`
	Degraded    string         `json:"degraded"`
	Hits        int            `json:"hits"`
	HitsHash    string         `json:"hits_hash"`
	RanksHash   string         `json:"ranks_hash"`
	ReadText    string         `json:"read_text"`
}

func shortHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:12] }

func millis(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func quiet() {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	accesslog.SetOutput(io.Discard)
}

func TestTimedServer(t *testing.T) {
	if os.Getenv("TIMED_ROLE") != "serve" {
		t.Skip("TIMED_ROLE is not serve")
	}
	quiet()
	ctx := t.Context()
	opened, err := store.Open(ctx, os.Getenv("TIMED_DSN"))
	if err != nil {
		t.Fatalf("open: %T", err)
	}
	defer opened.Pool.Close()
	times := &statementTimes{}
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = "timesearch"
		config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
		config.ConnConfig.Tracer = times
	})
	var readOnly, model string
	if err := database.Pool.QueryRow(ctx, "show transaction_read_only").Scan(&readOnly); err != nil || readOnly != "on" {
		t.Fatal("the sessions are not read only")
	}
	if err := database.Pool.QueryRow(ctx, "select coalesce((select model from embeddings where kind = 'document_block' and embedding is not null order by embedded_at desc nulls last limit 1), (select model from embeddings where embedding is not null limit 1), 'none')").Scan(&model); err != nil {
		t.Fatalf("the model: %T", err)
	}
	apitest.SeedPeopleOff = true
	embedder := &givenVector{identity: model}
	options := testserver.TestServerOptions{Store: database}
	options.Embedder = embedder
	options.SearchItemsWorkerRuns = true
	options.SearchOneKeywordList = os.Getenv("TIMED_LIST") == "one"
	options.SearchOneListRestricted = options.SearchOneKeywordList
	options.Identity = identity.HeaderIdentity{People: noVisits{}}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	var person, versions string
	if err := database.Pool.QueryRow(ctx, `select coalesce((select email from people where email = 'alice' and member_kind = 'full'),
		(select email from people where member_kind = 'full' and email ~ '^[a-z0-9._-]{1,40}@[a-z0-9.-]{1,38}$' order by email limit 1), ''),
		(select count(*)::text || ' ' || max(version)::text from schema_migrations)`).Scan(&person, &versions); err != nil || person == "" {
		t.Fatalf("no full member to ask as: %T", err)
	}

	var indexes []string
	for _, index := range store.SearchIndexes() {
		indexes = append(indexes, index.Name)
	}
	missing := ""
	if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(name, ' '), '') from unnest($1::text[]) name
		where not exists (select from pg_index where indexrelid = to_regclass('public.' || name) and indisvalid and indisready)`, indexes).Scan(&missing); err != nil {
		t.Fatalf("the indexes: %T", err)
	}

	plain, err := pgx.ConnectConfig(ctx, opened.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("a connection for the plans: %T", err)
	}
	defer plain.Close(context.Background())

	stopped := make(chan struct{})
	var once sync.Once
	serve := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stop":
			once.Do(func() { close(stopped) })
			return
		case "/explain":
			times.mu.Lock()
			sent := times.sent
			times.sent = nil
			times.mu.Unlock()
			plans := map[string][]any{"count": {}, "lookup": {}, "read": {}, "count_with_workers": {}, "count_by_time": {}}
			for _, statements := range sent {
				if slices.ContainsFunc(statements, func(one *pgx.QueuedQuery) bool { return plans[statementKind(one.SQL)] != nil }) {
					explain(ctx, plain, statements, plans)
				}
			}
			if asked := r.URL.Query(); asked.Get("author") != "" {
				plans["author_words"] = []any{explainAuthorWords(ctx, plain, asked.Get("author"), asked.Get("q"), asked["kind"])}
			}
			_ = json.NewEncoder(w).Encode(plans)
			return
		case "/about":
			_ = json.NewEncoder(w).Encode(map[string]string{"versions": versions, "model": shortHash(model), "list": os.Getenv("TIMED_LIST"), "missing_indexes": missing})
			return
		}
		var ask asked
		if json.NewDecoder(r.Body).Decode(&ask) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		embedder.set(ask.Vector)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/search/results?"+ask.Query, nil)
		request.Header.Set("X-Dispatch-User", person)
		recorder := httptest.NewRecorder()
		times.mu.Lock()
		times.began, times.delay, times.failed = time.Now(), 0, map[string]int{}
		times.page, times.count, times.read, times.pageDone, times.pages, times.counts, times.readText = 0, 0, 0, 0, 0, 0, ""
		times.sent, times.lookup, times.lookups = map[*pgx.Conn][]*pgx.QueuedQuery{}, 0, 0
		if ask.Delay {
			times.delay = timedDelay
		}
		began := times.began
		times.mu.Unlock()
		handler.ServeHTTP(recorder, request.WithContext(ctx))
		took := time.Since(began)
		var page struct {
			Results []struct {
				Kind string          `json:"kind"`
				ID   string          `json:"id"`
				Rank json.RawMessage `json:"rank"`
			} `json:"results"`
			Total       int    `json:"total"`
			Reachable   int    `json:"reachable"`
			TotalCapped bool   `json:"total_capped"`
			Degraded    string `json:"degraded"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &page)
		var rows, ranks strings.Builder
		for _, row := range page.Results {
			fmt.Fprintf(&rows, "%s/%s\n", row.Kind, row.ID)
			fmt.Fprintf(&ranks, "%s\n", row.Rank)
		}
		times.mu.Lock()
		answer := answered{Code: recorder.Code, MS: millis(took), PageReadyMS: millis(times.pageDone), PageMS: millis(times.page),
			CountMS: millis(times.count), ReadMS: millis(times.read), LookupMS: millis(times.lookup), Lookups: times.lookups, Pages: times.pages, Counts: times.counts, Failed: times.failed,
			Total: page.Total, Reachable: page.Reachable, Capped: page.TotalCapped, Degraded: page.Degraded, Hits: len(page.Results),
			HitsHash: shortHash(rows.String()), RanksHash: shortHash(ranks.String()), ReadText: shortHash(times.readText)}
		times.mu.Unlock()
		_ = json.NewEncoder(w).Encode(answer)
	}
	listener, err := net.Listen("unix", os.Getenv("TIMED_SOCKET"))
	if err != nil {
		t.Fatalf("listen: %T", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(serve), ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	select {
	case <-stopped:
	case <-ctx.Done():
	}
	_ = server.Close()
}

// The plans of the counts, lookups and reads that the last search sent on one connection, each with the settings that the
// search had made in its transaction. Only names of nodes, tables and indexes, row counts, blocks and times stay: a condition
// in a plan holds words of the search.
func explain(ctx context.Context, conn *pgx.Conn, sent []*pgx.QueuedQuery, plans map[string][]any) {
	var tx pgx.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.Background())
		}
	}()
	begin := func() (err error) {
		if tx != nil {
			if err := tx.Rollback(ctx); err != nil {
				return err
			}
		}
		if tx, err = conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "select set_config('track_io_timing', 'on', true) where has_parameter_privilege('track_io_timing', 'set')")
		return err
	}
	for _, one := range sent {
		kind, text := statementKind(one.SQL), strings.ToLower(one.SQL)
		timed, starts := plans[kind] != nil, strings.HasPrefix(text, "begin")
		if !timed && !starts && !strings.HasPrefix(text, "set local ") && !strings.Contains(text, "set_config(") {
			continue
		}
		err := error(nil)
		if starts || tx == nil {
			err = begin()
		}
		var raw []byte
		switch {
		case starts || err != nil:
		case timed:
			if _, err = tx.Exec(ctx, "set local statement_timeout = '30s'"); err == nil {
				err = tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+one.SQL, one.Arguments...).Scan(&raw)
			}
		default:
			_, err = tx.Exec(ctx, one.SQL, one.Arguments...)
		}
		if err != nil {
			if !timed {
				kind = "count"
			}
			plans[kind] = append(plans[kind], plainAnswer(nil, err))
			return
		}
		if timed {
			plans[kind] = append(plans[kind], plainAnswer(raw, nil))
		}
		if kind == "count" {
			plans["count_with_workers"] = append(plans["count_with_workers"], plainAnswer(explainAgain(ctx, tx, one.SQL, one.Arguments, workerSettings...)))
			if byTime := withIndexedTime(one.SQL); byTime != one.SQL {
				plans["count_by_time"] = append(plans["count_by_time"], plainAnswer(explainAgain(ctx, tx, byTime, one.Arguments)))
			}
		}
	}
}

// The settings under which #20555 looks up the rows of a phrase.
var workerSettings = []string{"enable_bitmapscan = on", "work_mem = '64MB'", "max_parallel_workers_per_gather = 4", "min_parallel_table_scan_size = '64kB'",
	"parallel_setup_cost = 0", "parallel_tuple_cost = 0", "cpu_tuple_cost = 10"}

var timeTest = regexp.MustCompile(`\(\$(\d+)::timestamptz is null or case when s\.kind = 'issue' then \(select i\.updated_at from issues i where i\.key = s\.id\) else s\.written_at end (>=|<) \$\d+\)`)

// The same count with its start and end told a second time in a form that an index on the time of writing can serve. Every row
// that meets the first form meets the second.
func withIndexedTime(sql string) string {
	return timeTest.ReplaceAllString(sql, "$0 and ($$$1::timestamptz is null or s.kind = 'issue' or s.written_at $2 $$$1)")
}

func explainAgain(ctx context.Context, tx pgx.Tx, sql string, arguments []any, settings ...string) (raw []byte, err error) {
	apart, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = cmp.Or(err, apart.Rollback(ctx)) }()
	for _, setting := range settings {
		if _, err := apart.Exec(ctx, "set local "+setting); err != nil {
			return nil, err
		}
	}
	err = apart.QueryRow(ctx, "explain (analyze, buffers, format json) "+sql, arguments...).Scan(&raw)
	return raw, err
}

// The time of the lookup that the keyword read already uses for an author's items, over each kind asked: how long a count
// that began with it would take at least.
func explainAuthorWords(ctx context.Context, conn *pgx.Conn, author, words string, kinds []string) map[string]any {
	if len(kinds) == 0 {
		kinds = []string{"issue", "document", "comment", "ask", "message"}
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return plainAnswer(nil, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "set local statement_timeout = '30s'"); err != nil {
		return plainAnswer(nil, err)
	}
	var raw []byte
	err = tx.QueryRow(ctx, `explain (analyze, buffers, format json) select count(*) from unnest($1::text[]) k(kind)
  cross join lateral timesearch.search_author_words($2, k.kind, replace(plainto_tsquery('english', $3)::text, ' & ', ' | ')::tsquery) w`, kinds, author, words).Scan(&raw)
	return plainAnswer(raw, err)
}

func plainAnswer(raw []byte, err error) map[string]any {
	if err != nil {
		reason := fmt.Sprintf("%T", err)
		if refused := (*pgconn.PgError)(nil); errors.As(err, &refused) {
			reason = refused.Code
		}
		return map[string]any{"failed": reason}
	}
	var held []map[string]any
	if err := json.Unmarshal(raw, &held); err != nil || len(held) != 1 {
		return map[string]any{"failed": "the plan does not parse"}
	}
	return map[string]any{"ms": held[0]["Execution Time"], "planning_ms": held[0]["Planning Time"], "plan": plainPlan(held[0]["Plan"])}
}

var plainPlanKeys = []string{"Node Type", "Relation Name", "Index Name", "Subplan Name", "Parent Relationship", "CTE Name", "Function Name", "Heap Fetches", "Actual Rows", "Actual Loops", "Actual Total Time", "Plan Rows", "Rows Removed by Filter",
	"Rows Removed by Index Recheck", "Exact Heap Blocks", "Lossy Heap Blocks", "Shared Hit Blocks", "Shared Read Blocks", "Shared I/O Read Time", "I/O Read Time", "Workers Launched", "Sort Space Type"}

func plainPlan(value any) map[string]any {
	node, _ := value.(map[string]any)
	out := map[string]any{}
	for _, key := range plainPlanKeys {
		if held, found := node[key]; found {
			out[key] = held
		}
	}
	if below, _ := node["Plans"].([]any); len(below) > 0 {
		kept := []any{}
		for _, one := range below {
			kept = append(kept, plainPlan(one))
		}
		out["Plans"] = kept
	}
	return out
}

type timedSearch struct {
	ID, Group, Text, Project, Author, Since, Drawn string
	Kinds                                          []string
	Vector                                         []float32
	Delayed, WordsOnly, Phrase                     bool
}

func jsonLines(t *testing.T, path string, each func(raw []byte) error) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("a file is missing: %s", filepath.Base(path))
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<26)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		if err := each(lines.Bytes()); err != nil {
			t.Fatalf("a line of %s does not parse", filepath.Base(path))
		}
	}
	if lines.Err() != nil {
		t.Fatalf("%s does not read to its end", filepath.Base(path))
	}
}

func textsOf(value any) []string {
	out := []string{}
	switch held := value.(type) {
	case string:
		for _, one := range strings.Split(held, ",") {
			if one = strings.TrimSpace(one); one != "" {
				out = append(out, one)
			}
		}
	case []any:
		for _, one := range held {
			out = append(out, textsOf(one)...)
		}
	}
	return out
}

func firstText(line map[string]any, names ...string) string {
	for _, name := range names {
		if texts := textsOf(line[name]); len(texts) > 0 && name != "q" {
			return texts[0]
		}
		if text, held := line[name].(string); held && text != "" {
			return text
		}
	}
	return ""
}

var quotedPhrase = regexp.MustCompile(`"[^"]*[^\s"][^"]*"`)

func timedSearches(t *testing.T) []timedSearch {
	t.Helper()
	words, vectors := map[string]string{}, map[string][]float32{}
	jsonLines(t, os.Getenv("TIMED_SEARCHES")+"/searches.jsonl", func(raw []byte) error {
		var one struct{ ID, Text, Q, Query string }
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		for _, text := range []string{one.Query, one.Q, one.Text} {
			if text != "" {
				words[one.ID] = text
			}
		}
		return nil
	})
	jsonLines(t, os.Getenv("TIMED_VECTORS"), func(raw []byte) error {
		var one struct {
			ID     string
			Vector []float32
		}
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		vectors[one.ID] = one.Vector
		return nil
	})
	var out []timedSearch
	jsonLines(t, os.Getenv("TIMED_SEARCHES")+"/args.jsonl", func(raw []byte) error {
		var one struct{ ID, Project, Ranked string }
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		if one.Ranked == "" {
			return nil
		}
		if words[one.ID] == "" || vectors[one.ID] == nil {
			return errors.New("no words or no vector")
		}
		out = append(out, timedSearch{ID: one.ID, Group: "saved", Text: words[one.ID], Project: one.Project, Vector: vectors[one.ID], Delayed: len(out) < timedDelayed})
		return nil
	})
	for i := range out {
		out[i].Phrase = quotedPhrase.MatchString(out[i].Text)
	}
	saved := len(out)
	if saved == 0 {
		t.Fatal("UNKNOWN: no saved search was read")
	}
	if path := os.Getenv("TIMED_MORE"); path != "" {
		jsonLines(t, path, func(raw []byte) error {
			var line map[string]any
			if err := json.Unmarshal(raw, &line); err != nil {
				return err
			}
			one := timedSearch{ID: firstText(line, "id"), Group: os.Getenv("TIMED_GROUP"), Text: firstText(line, "q"), Author: firstText(line, "author"),
				Project: firstText(line, "project"), Since: firstText(line, "updated_since", "since"), Vector: out[len(out)%saved].Vector,
				Delayed: len(out)-saved < timedDelayed}
			for _, name := range []string{"kinds", "kind"} {
				if one.Kinds = textsOf(line[name]); len(one.Kinds) > 0 {
					break
				}
			}
			one.WordsOnly = line["keywords_only"] == true || line["keywords_only"] == "true"
			if one.ID == "" || one.Text == "" || one.Author == "" && one.Group == "author" {
				return errors.New("no id, words or author")
			}
			one.Phrase = quotedPhrase.MatchString(one.Text)
			switch drawn := firstText(line, "drawn"); drawn {
			case "", "random", "slow":
				one.Drawn = drawn
			default:
				return errors.New("drawn is random or slow")
			}
			if one.Group == "phrase" && !one.Phrase {
				return nil
			}
			if vectors[one.ID] != nil {
				one.Vector = vectors[one.ID]
			}
			out = append(out, one)
			return nil
		})
	}
	switch os.Getenv("TIMED_GROUP") {
	case "author":
		out = out[saved:]
	case "plans", "again":
		var chosen []timedSearch
		for _, id := range strings.Split(os.Getenv("TIMED_PLANS"), ",") {
			at := slices.IndexFunc(out[saved:], func(one timedSearch) bool { return one.ID == id })
			if at < 0 {
				t.Fatal("UNKNOWN: an id of TIMED_PLANS is not in the file")
			}
			chosen = append(chosen, out[saved+at])
		}
		out = chosen
	case "phrase":
		out = slices.DeleteFunc(out, func(one timedSearch) bool { return !one.Phrase })
		for i := range out {
			out[i].Group, out[i].Delayed = "phrase", i < timedDelayed
		}
	default:
		out = out[:saved]
	}
	if len(out) == 0 {
		t.Fatal("UNKNOWN: no search of this group was read")
	}
	return out
}

func (s timedSearch) query(keywordsOnly bool) string {
	query := url.Values{"q": {s.Text}, "keywords_only": {strconv.FormatBool(keywordsOnly)}}
	for name, value := range map[string]string{"project": s.Project, "author": s.Author, "updated_since": s.Since} {
		if value != "" {
			query.Set(name, value)
		}
	}
	for _, kind := range s.Kinds {
		query.Add("kind", kind)
	}
	return query.Encode()
}

const timedPlansOf = 8

// After the rounds: the plans of the searches whose count took longest, and of those whose keyword read took longest, on the
// list for each kind and on the one list.
func explainSlowest(say func(map[string]any), clients map[string]*http.Client, ask func(string, timedSearch, bool, bool) (answered, error),
	searches []timedSearch, slowest map[string]map[string]float64, until time.Time) {
	var chosen []timedSearch
	for _, step := range []string{"count", "read"} {
		ordered := slices.Clone(searches)
		slices.SortFunc(ordered, func(a, b timedSearch) int {
			return cmp.Or(cmp.Compare(slowest[step][b.ID], slowest[step][a.ID]), cmp.Compare(a.ID, b.ID))
		})
		for _, one := range ordered[:min(len(ordered), timedPlansOf)] {
			if !slices.ContainsFunc(chosen, func(held timedSearch) bool { return held.ID == one.ID }) {
				chosen = append(chosen, one)
			}
		}
	}
	explainEach(say, clients, ask, chosen, until)
}

func explainEach(say func(map[string]any), clients map[string]*http.Client, ask func(string, timedSearch, bool, bool) (answered, error),
	chosen []timedSearch, until time.Time) {
	for place, one := range chosen {
		for _, arm := range []string{"after-kinds", "after-one"} {
			if time.Now().Add(20 * time.Second).After(until) {
				say(map[string]any{"plans_stopped": "the end", "place": place})
				return
			}
			got, err := ask(arm, one, true, false)
			if err != nil {
				say(map[string]any{"plans_stopped": "a server does not answer", "arm": arm})
				return
			}
			response, err := clients[arm].Get("http://timed/explain?" + url.Values{"author": {one.Author}, "q": {one.Text}, "kind": one.Kinds}.Encode())
			if err != nil {
				say(map[string]any{"plans_stopped": "a server does not answer", "arm": arm})
				return
			}
			var plans map[string]any
			_ = json.NewDecoder(response.Body).Decode(&plans)
			response.Body.Close()
			say(map[string]any{"plan_of": one.ID, "arm": arm, "place": place, "got": got, "plans": plans})
		}
	}
}

func TestTimedDriver(t *testing.T) {
	if os.Getenv("TIMED_ROLE") != "drive" {
		t.Skip("TIMED_ROLE is not drive")
	}
	quiet()
	file, err := os.OpenFile(os.Getenv("TIMED_OUT"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal("no output file")
	}
	defer file.Close()
	say := func(line map[string]any) {
		text, _ := json.Marshal(line)
		_, _ = file.Write(append(text, '\n'))
	}
	end, err := time.Parse(time.RFC3339, os.Getenv("TIMED_END"))
	if err != nil {
		t.Fatal("TIMED_END is no time")
	}
	rounds, err := strconv.Atoi(os.Getenv("TIMED_ROUNDS"))
	if err != nil || rounds < 1 {
		t.Fatal("TIMED_ROUNDS is no number")
	}
	searches := timedSearches(t)
	plainID := regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,80}$`)
	groups := map[string]int{}
	for _, one := range searches {
		groups[one.Group]++
		if !plainID.MatchString(one.ID) {
			t.Fatal("an id of a search is not plain")
		}
	}
	clients := map[string]*http.Client{}
	for _, arm := range strings.Split(os.Getenv("TIMED_ARMS"), ",") {
		socket := filepath.Join(os.Getenv("TIMED_SOCKETS"), arm)
		clients[arm] = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		}}}
	}
	ask := func(arm string, one timedSearch, keywordsOnly, delay bool) (answered, error) {
		body, _ := json.Marshal(asked{Query: one.query(keywordsOnly), Vector: one.Vector, Delay: delay})
		response, err := clients[arm].Post("http://timed/ask", "application/json", bytes.NewReader(body))
		if err != nil {
			return answered{}, err
		}
		defer response.Body.Close()
		var got answered
		return got, json.NewDecoder(response.Body).Decode(&got)
	}
	defer func() {
		for _, client := range clients {
			if response, err := client.Post("http://timed/stop", "", nil); err == nil {
				response.Body.Close()
			}
		}
	}()
	for arm, client := range clients {
		response, err := client.Get("http://timed/about")
		if err != nil {
			say(map[string]any{"stopped": "a server does not answer", "arm": arm})
			t.Fatalf("a server does not answer: %T", err)
		}
		about := map[string]string{}
		_ = json.NewDecoder(response.Body).Decode(&about)
		response.Body.Close()
		say(map[string]any{"server": arm, "about": about})
		if about["missing_indexes"] != "" {
			say(map[string]any{"stopped": "the database lacks an index that production has", "arm": arm})
			t.Fatal("the database lacks an index that production has")
		}
		for _, keywordsOnly := range []bool{true, false} {
			got, err := ask(arm, searches[0], keywordsOnly, false)
			say(map[string]any{"first_answer_of": arm, "keywords_only": keywordsOnly, "got": got})
			if err != nil || got.Code != http.StatusOK && len(got.Failed) == 0 || got.Failed["42703"]+got.Failed["42P01"]+got.Failed["42883"]+got.Failed["25006"] > 0 && got.Code != http.StatusOK {
				say(map[string]any{"stopped": "the first search of a server failed", "arm": arm})
				t.Fatal("the first search of a server failed")
			}
		}
	}
	slowest := map[string]map[string]float64{"count": {}, "read": {}}
	say(map[string]any{"about": "timesearch", "at": time.Now().UTC().Format(time.RFC3339), "searches": groups, "rounds": rounds,
		"end": end.Format(time.RFC3339), "delay_ms": timedDelay.Milliseconds()})
	if os.Getenv("TIMED_GROUP") == "plans" {
		explainEach(say, clients, ask, searches, end)
		say(map[string]any{"ended": time.Now().UTC().Format(time.RFC3339)})
		return
	}
	lastPlan := end
	if os.Getenv("TIMED_GROUP") == "phrase" {
		end = end.Add(-min(6*time.Minute, time.Until(end)/4))
		defer func() { explainSlowest(say, clients, ask, searches, slowest, lastPlan) }()
	}
	chance := rand.New(rand.NewPCG(20201, 4896))
	chance.Shuffle(len(searches), func(i, j int) { searches[i], searches[j] = searches[j], searches[i] })
	var longest time.Duration
	for round := 1; round <= rounds; round++ {
		began := time.Now()
		if round > 1 && round%2 == 1 && began.Add(2*longest).After(end) {
			say(map[string]any{"stopped": "no time for two more rounds", "before_round": round, "at": began.UTC().Format(time.RFC3339)})
			break
		}
		for n, one := range searches {
			for _, mode := range []string{"full", "words"} {
				keywordsOnly := mode == "words"
				if one.WordsOnly && !keywordsOnly {
					continue
				}
				if time.Now().After(end) {
					say(map[string]any{"stopped": "the end", "round": round, "n": n, "at": time.Now().UTC().Format(time.RFC3339)})
					return
				}
				lists := []string{"kinds", "one"}
				if chance.IntN(2) == 1 {
					lists = []string{"one", "kinds"}
				}
				for place, list := range lists {
					arms := []string{"before", "after"}
					if (n+round)%2 == 1 {
						arms = []string{"after", "before"}
					}
					if one.Group == "author" {
						arms = []string{"after"}
					}
					if list == "kinds" && round == 1 && (mode == "full" || one.WordsOnly) && one.Delayed {
						at := n % (len(arms) + 1)
						arms = append(arms[:at:at], append([]string{"delayed"}, arms[at:]...)...)
					}
					for turn, side := range arms {
						arm, delay := side+"-"+list, side == "delayed"
						if delay {
							arm = "after-" + list
						}
						got, err := ask(arm, one, keywordsOnly, delay)
						if err != nil {
							say(map[string]any{"stopped": "a server does not answer", "arm": arm, "search": one.ID})
							t.Fatalf("a server does not answer: %T", err)
						}
						if side == "after" {
							slowest["count"][one.ID] = max(slowest["count"][one.ID], got.CountMS)
							slowest["read"][one.ID] = max(slowest["read"][one.ID], got.ReadMS+got.LookupMS)
						}
						say(map[string]any{"round": round, "n": n, "search": one.ID, "group": one.Group, "project": one.Project != "", "kinds": len(one.Kinds), "since": one.Since != "", "phrase": one.Phrase, "drawn": one.Drawn, "mode": mode,
							"list": list, "side": side, "list_place": place, "turn": turn, "got": got})
					}
				}
			}
		}
		longest = max(longest, time.Since(began))
		say(map[string]any{"round_ended": round, "seconds": int(time.Since(began).Seconds())})
	}
	say(map[string]any{"ended": time.Now().UTC().Format(time.RFC3339)})
}
