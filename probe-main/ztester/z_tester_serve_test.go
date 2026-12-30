//go:build testhooks

package ztester_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var zMeaningScan, zKeywordScan = core.ZTesterScans()

type zSeen struct {
	mu      sync.Mutex
	count   int
	long    int
	elapsed int64
}

// Write reads the request lines that the server writes: one JSON object, or key=value, on each line.
func (z *zSeen) Write(lines []byte) (int, error) {
	for line := range strings.Lines(string(lines)) {
		if strings.Contains(line, `"level":"ERROR"`) {
			fmt.Print("SERVER " + line)
		}
		var request struct {
			Elapsed *int64 `json:"elapsed_ms"`
			Status  *int   `json:"status"`
		}
		if json.Unmarshal([]byte(line), &request) != nil || request.Elapsed == nil || request.Status == nil {
			continue
		}
		z.mu.Lock()
		z.count, z.elapsed = z.count+1, *request.Elapsed
		if *request.Elapsed >= 9_900 {
			z.long++
		}
		z.mu.Unlock()
	}
	return len(lines), nil
}

type zSent struct {
	PID uint32  `json:"pid"`
	MS  float64 `json:"ms"`
	SQL string  `json:"sql"`
	at  time.Time
}

type zKept struct {
	sql  string
	args []any
}

type zTrace struct {
	mu   sync.Mutex
	sent []zSent
	kept map[string]zKept
	sql  string
	args []any

	words, page, alone zKept
}

// zMeaningStatement is the statement of a search by meaning, whatever kinds it reads.
var zMeaningStatement = regexp.MustCompile(`meaning_[a-z]+_candidates as`)

// zWordsStatement is the statement of a search at a past time by words alone.
var zWordsStatement = regexp.MustCompile(`text_(posts|matched) as materialized \(`)

func (z *zTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "explain") {
	} else if strings.Contains(data.SQL, "'standing', (select") {
		z.mu.Lock()
		z.words = zKept{data.SQL, data.Args}
		z.mu.Unlock()
	} else if zMeaningStatement.MatchString(data.SQL) {
		z.mu.Lock()
		z.sql, z.args = data.SQL, data.Args
		z.page = zKept{data.SQL, data.Args}
		z.mu.Unlock()
		if wait, _ := strconv.Atoi(os.Getenv("Z_SLOW_MEANING")); wait > 0 {
			time.Sleep(time.Duration(wait) * time.Millisecond)
		}
	} else if zWordsStatement.MatchString(data.SQL) {
		z.mu.Lock()
		z.alone = zKept{data.SQL, data.Args}
		z.mu.Unlock()
	}
	name := data.SQL
	if strings.Contains(name, "_candidates as") {
		name = "the search"
	}
	return context.WithValue(ctx, zSent{}, zSent{PID: conn.PgConn().PID(), SQL: name[:min(len(name), 60)], at: time.Now()})
}

func (z *zTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sent, ok := ctx.Value(zSent{}).(zSent); ok {
		sent.MS = float64(time.Since(sent.at).Microseconds()) / 1000
		z.mu.Lock()
		z.sent = append(z.sent, sent)
		z.mu.Unlock()
	}
}

type zWay struct {
	way   string
	whole float64
}

// zPlans says how the last search by meaning reads the nearest texts of each kind: through the
// vector index, or by a sort of every text it keeps. The estimate is of the whole arm, its tests
// included, which is what the planner compares. Where it sorts, the estimate of the walk stands
// beside it, from a second plan with sorts off.
func (z *zTrace) zPlans(ctx context.Context, database *store.Store, name string) (map[string]string, error) {
	z.mu.Lock()
	if z.kept == nil {
		z.kept = map[string]zKept{}
	}
	if z.sql != "" {
		z.kept[name], z.sql = zKept{z.sql, z.args}, ""
	}
	sql, args := z.kept[name].sql, z.kept[name].args
	z.mu.Unlock()
	if sql == "" {
		return nil, fmt.Errorf("no search is kept as %q", name)
	}
	taken, err := zWays(ctx, database, sql, args)
	if err != nil {
		return nil, err
	}
	walked, err := zWays(ctx, database, sql, args, "set local enable_sort = off", "set local enable_incremental_sort = off")
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	for kind, one := range taken {
		found[kind] = fmt.Sprintf("%s, estimate %.0f, the other way %s %.0f", one.way, one.whole, walked[kind].way, walked[kind].whole)
	}
	return found, nil
}

func zWays(ctx context.Context, database *store.Store, sql string, args []any, also ...string) (map[string]zWay, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(append([]string{}, zMeaningScan...), also...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	var text []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+sql, args...).Scan(&text); err != nil {
		return nil, err
	}
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal(text, &plans); err != nil {
		return nil, err
	}
	found := map[string]zWay{}
	var walk func(node map[string]any, sorted bool, whole float64)
	walk = func(node map[string]any, sorted bool, whole float64) {
		if node["Node Type"] == "Sort" || node["Node Type"] == "Incremental Sort" {
			sorted = sorted || strings.Contains(fmt.Sprint(node["Sort Key"]), "<=>")
		}
		if node["Relation Name"] == "embeddings" {
			index, condition := fmt.Sprint(node["Index Name"]), fmt.Sprint(node["Index Cond"], node["Filter"], node["Recheck Cond"], node["Order By"])
			for _, kind := range []string{"ask_part", "message_block", "issue"} {
				if strings.Contains(index, "cosine_"+kind) {
					found[kind] = zWay{"vector index", whole}
				} else if sorted && strings.Contains(condition, "'"+kind+"'") {
					found[kind] = zWay{"exact sort", whole}
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			next := child.(map[string]any)
			if node["Node Type"] == "Limit" {
				whole, _ = next["Total Cost"].(float64)
			}
			walk(next, sorted, whole)
		}
	}
	walk(plans[0].Plan, false, 0)
	return found, nil
}

// zExplains runs the statements of the last search again and gives the plan of each with its times and
// blocks: of a search by meaning the page, and the one that ranks by words where the build has it, and
// of a search by words alone its one statement, under the settings that the server gives each.
func (z *zTrace) zExplains(ctx context.Context, database *store.Store) (map[string]json.RawMessage, error) {
	z.mu.Lock()
	statements, settings, names := map[string]zKept{"words": z.words, "page": z.page}, zMeaningScan, []string{"words", "page"}
	if z.page.sql == "" {
		statements, settings, names = map[string]zKept{"alone": z.alone}, zKeywordScan, []string{"alone"}
	}
	z.words, z.page, z.alone = zKept{}, zKept{}, zKept{}
	z.mu.Unlock()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	found := map[string]json.RawMessage{}
	for _, name := range names {
		kept := statements[name]
		if kept.sql == "" {
			continue
		}
		var text []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+kept.sql, kept.args...).Scan(&text); err != nil {
			return nil, fmt.Errorf("explain the %s: %w", name, err)
		}
		found[name] = text
	}
	return found, nil
}

// zEmptyCaches takes the database out of PostgreSQL's buffers and out of the page cache of its machine.
func zEmptyCaches(ctx context.Context, database *store.Store) error {
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	for _, statement := range []string{"create extension if not exists pg_buffercache", "checkpoint", "select pg_buffercache_evict_all()"} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	var data string
	if err := conn.QueryRow(ctx, "select current_setting('data_directory')").Scan(&data); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `copy (select 1) to program 'cat > /dev/null; sync; find `+data+`/base `+data+`/global -type f -exec dd if={} of=/dev/null iflag=nocache count=0 status=none \;'`)
	return err
}

// zRows runs a kept search and says how many texts each kind's walk keeps.
func (z *zTrace) zRows(ctx context.Context, database *store.Store, name string) (map[string]float64, error) {
	z.mu.Lock()
	kept, held := z.kept[name]
	z.mu.Unlock()
	if !held {
		return nil, fmt.Errorf("no search is kept as %q", name)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range zMeaningScan {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	var text []byte
	if err := tx.QueryRow(ctx, "explain (analyze, timing off, format json) "+kept.sql, kept.args...).Scan(&text); err != nil {
		return nil, err
	}
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal(text, &plans); err != nil {
		return nil, err
	}
	found := map[string]float64{}
	var walk func(node map[string]any, rows float64)
	walk = func(node map[string]any, rows float64) {
		if node["Node Type"] == "Limit" {
			rows, _ = node["Actual Rows"].(float64)
		}
		if node["Relation Name"] == "embeddings" {
			said := fmt.Sprint(node["Index Name"], node["Index Cond"], node["Filter"], node["Recheck Cond"])
			for _, kind := range []string{"ask_part", "message_block", "issue"} {
				if strings.Contains(said, "cosine_"+kind) || strings.Contains(said, "'"+kind+"'") {
					found[kind] = rows
				}
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any), rows)
		}
	}
	walk(plans[0].Plan, 0)
	return found, nil
}

func zShapeQueries(t *testing.T, database *store.Store) ([]string, *apitest.FakeEmbedder) {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	var queries []string
	for index, words := range []int{2, 3, 5, 8, 2, 3, 5, 8} {
		var body, literal string
		if err := database.Pool.QueryRow(t.Context(), `select c.body from public.comments c where length(c.body) > 200 order by md5(c.id::text || $1) limit 1`, fmt.Sprint("tester ", index)).Scan(&body); err != nil {
			t.Fatal(err)
		}
		query := strings.Join(strings.Fields(body)[3:3+words], " ")
		if err := database.Pool.QueryRow(t.Context(), `select embedding::text from public.embeddings where kind = $1 and embedding is not null order by md5(id || 'tester') offset $2 limit 1`,
			[]string{"message_block", "ask_part", "issue"}[index%3], index).Scan(&literal); err != nil {
			t.Fatal(err)
		}
		var vector []float32
		if err := json.Unmarshal([]byte(literal), &vector); err != nil {
			t.Fatal(err)
		}
		queries, embedder.Vectors[query] = append(queries, query), vector
	}
	return queries, embedder
}

// TestTesterServe serves this build on a kept database until the file Z_STOP appears.
func TestTesterServe(t *testing.T) {
	database := zOpen(t)
	seen := &zSeen{}
	trace := &zTrace{}
	options := testserver.TestServerOptions{Store: database, Logger: slog.New(slog.NewJSONHandler(seen, nil)), Tracer: trace}
	options.CutStatementBound = apitest.PastTheRun
	if os.Getenv("Z_OWN_BOUND") != "" {
		options.CutStatementBound = 0
	}
	testcleanup.Add(t, accesslog.SetOutput(seen))
	var queries []string
	slow := &zSlowEmbedder{FakeEmbedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{}}}
	if replay := os.Getenv("Z_REPLAY"); replay != "" {
		text, err := os.ReadFile(replay)
		if err != nil {
			t.Fatal(err)
		}
		var rows []zReplayed
		if err := json.Unmarshal(text, &rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Vector != nil {
				slow.Vectors[row.Query] = row.Vector
			}
		}
		options.Embedder = slow
	} else if os.Getenv("Z_WORDS") == "" && os.Getenv("Z_NO_QUERIES") == "" {
		queries, options.Embedder = zShapeQueries(t, database)
	}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	if whole, _ := strconv.Atoi(os.Getenv("Z_WHOLE")); whole > 0 {
		if zSetWhole == nil {
			t.Fatal("this build has no limit to set")
		}
		zSetWhole(served, whole)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_empty", func(w http.ResponseWriter, r *http.Request) {
		if err := zEmptyCaches(r.Context(), database); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /_explain", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.zExplains(r.Context(), database)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_embed", func(_ http.ResponseWriter, r *http.Request) {
		wait, _ := strconv.ParseInt(r.URL.Query().Get("ms"), 10, 64)
		slow.wait.Store(wait)
	})
	mux.HandleFunc("GET /_queries", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(queries) })
	mux.HandleFunc("GET /_plan", func(w http.ResponseWriter, r *http.Request) {
		plans, err := trace.zPlans(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(plans)
	})
	mux.HandleFunc("GET /_rows", func(w http.ResponseWriter, r *http.Request) {
		rows, err := trace.zRows(r.Context(), database, r.URL.Query().Get("name"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("GET /_sent", func(w http.ResponseWriter, _ *http.Request) {
		trace.mu.Lock()
		sent := trace.sent
		trace.sent = nil
		trace.mu.Unlock()
		_ = json.NewEncoder(w).Encode(sent)
	})
	mux.HandleFunc("GET /_elapsed", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		for range 2000 {
			seen.mu.Lock()
			count, elapsed := seen.count, seen.elapsed
			seen.mu.Unlock()
			if count > after {
				fmt.Fprintf(w, `{"count":%d,"elapsed":%d}`, count, elapsed)
				return
			}
			time.Sleep(time.Millisecond)
		}
		http.Error(w, "no request line", http.StatusGatewayTimeout)
	})
	mux.HandleFunc("GET /_count", func(w http.ResponseWriter, _ *http.Request) {
		seen.mu.Lock()
		defer seen.mu.Unlock()
		fmt.Fprintf(w, `{"count":%d,"long":%d}`, seen.count, seen.long)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		target := *r.URL
		ctx, owed := r.Context(), (*zOwed)(nil)
		if wait, err := strconv.ParseInt(r.Header.Get("Z-Embed"), 10, 64); err == nil {
			ctx, owed = zOwing(ctx, time.Duration(wait)*time.Millisecond)
		}
		answer := httptest.NewRecorder()
		began := time.Now()
		request := apitest.NewDispatchRequest(t, r.Method, target.RequestURI(), nil, cmp.Or(r.Header.Get("Z-As"), "alice")).WithContext(ctx)
		if encoding := r.Header.Get("Z-Encoding"); encoding != "" {
			request.Header.Set("Accept-Encoding", encoding)
		}
		handler.ServeHTTP(answer, request)
		w.Header().Set("Z-Elapsed", strconv.FormatFloat(float64(time.Since(began).Microseconds())/1000, 'f', 1, 64))
		if held := owed.taken(); held > 0 {
			w.Header().Set("Z-Embedded", strconv.FormatFloat(float64(held.Microseconds())/1000, 'f', 3, 64))
		}
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	})
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("Z_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	for {
		if _, err := os.Stat(os.Getenv("Z_STOP")); err == nil {
			_ = server.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// zSlowEmbedder answers each query once the time that its request brought is over, or after wait.
type zSlowEmbedder struct {
	*apitest.FakeEmbedder
	wait atomic.Int64
}

type zOwedKey struct{}

// zOwed is the embedding time of one request. It begins with the request's first call and holds
// for each of its calls, since the server sends more than one and takes the first answer.
type zOwed struct {
	wait  time.Duration
	once  sync.Once
	began time.Time
	held  atomic.Int64
}

func zOwing(ctx context.Context, wait time.Duration) (context.Context, *zOwed) {
	owed := &zOwed{wait: wait}
	return context.WithValue(ctx, zOwedKey{}, owed), owed
}

// taken is the time from the request's first call to its first answer, and 0 where no call was answered.
func (z *zOwed) taken() time.Duration {
	if z == nil {
		return 0
	}
	return time.Duration(z.held.Load())
}

func (z *zSlowEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	due := time.Now().Add(time.Duration(z.wait.Load()) * time.Millisecond)
	owed, owes := ctx.Value(zOwedKey{}).(*zOwed)
	if owes {
		owed.once.Do(func() { owed.began = time.Now() })
		due = owed.began.Add(owed.wait)
	}
	select {
	case <-time.After(time.Until(due)):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	vectors, err := z.FakeEmbedder.Embed(ctx, texts, inputType)
	if owes && err == nil {
		owed.held.CompareAndSwap(0, max(1, int64(time.Since(owed.began))))
	}
	return vectors, err
}

// TestTesterOwes asks for one text in five requests at once, each through two calls as the server
// sends them, and holds each request to its own embedding time.
func TestTesterOwes(t *testing.T) {
	slow := &zSlowEmbedder{FakeEmbedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{"one": {1}}}}
	var asked sync.WaitGroup
	for _, wait := range []time.Duration{0, 100, 400, 900, 2632} {
		asked.Go(func() {
			began := time.Now()
			ctx, owed := zOwing(t.Context(), wait*time.Millisecond)
			if owed.taken() != 0 {
				t.Errorf("a request that owes %d ms reports a hold before its first call", int64(wait))
			}
			_, err := embed.FirstOf(slow, slow).Embed(ctx, []string{"one"}, embed.InputQuery)
			took, held := time.Since(began), owed.taken()
			fmt.Printf("ZZOWES %d ms owed, %d ms taken, %.3f ms reported, error %v\n", int64(wait), took.Milliseconds(), float64(held.Microseconds())/1000, err)
			if err != nil || took < wait*time.Millisecond || took > (wait+90)*time.Millisecond || held <= 0 || held < wait*time.Millisecond || held > took {
				t.Errorf("a request that owes %d ms took %s and reports %s, error %v", int64(wait), took, held, err)
			}
		})
	}
	asked.Wait()
}

// zReplayed is one search of production's table and the search of database S that stands for it.
type zReplayed struct {
	N           string    `json:"n"`
	Mode        string    `json:"mode"`
	Project     string    `json:"project"`
	Kinds       string    `json:"kinds"`
	Words       int       `json:"words"`
	Matching    int       `json:"matching"`
	ByWords     int       `json:"by_words"`
	WordsKnown  bool      `json:"words_known"`
	FoundWords  int       `json:"found_by_words"`
	FoundNear   int       `json:"found_by_meaning"`
	NearKinds   string    `json:"found_by_meaning_kinds"`
	Distinct    int       `json:"distinct_words"`
	EmbeddingMS int64     `json:"embedding_ms"`
	Production  string    `json:"production_ms"`
	Age         float64   `json:"age_seconds"`
	AsOf        time.Time `json:"as_of"`
	Query       string    `json:"query"`
	Target      string    `json:"target"`
	Route       string    `json:"route"`
	Raise       float64   `json:"raise"`
	Joined      string    `json:"joined"`
	UnionKnown  bool      `json:"union_known"`
	Vector      []float32 `json:"vector,omitempty"`
}

func zOpen(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Database = os.Getenv("Z_DB") })
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	return database
}

// TestTesterSearchRead sends every read of a kept history to this build at its past time, and writes
// each answer.
var zSetWhole func(*api.ServerForTest, int)
