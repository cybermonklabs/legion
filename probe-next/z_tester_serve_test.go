package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type zSeen struct {
	mu      sync.Mutex
	count   int
	elapsed int64
}

// Write reads the request lines that the server writes: one JSON object, or key=value, on each line.
func (z *zSeen) Write(lines []byte) (int, error) {
	for line := range strings.Lines(string(lines)) {
		var request struct {
			Elapsed *int64 `json:"elapsed_ms"`
			Status  *int   `json:"status"`
		}
		if json.Unmarshal([]byte(line), &request) != nil || request.Elapsed == nil || request.Status == nil {
			continue
		}
		z.mu.Lock()
		z.count, z.elapsed = z.count+1, *request.Elapsed
		z.mu.Unlock()
	}
	return len(lines), nil
}

type zSent struct {
	PID   uint32  `json:"pid"`
	MS    float64 `json:"ms"`
	SQL   string  `json:"sql"`
	From  float64 `json:"from"`
	Plan  string  `json:"plan,omitempty"`
	Whole string  `json:"whole,omitempty"`
	at    time.Time
	whole *zKept
}

type zKept struct {
	sql  string
	args []any
}

type zTrace struct {
	longest float64
	held    zKept
	slow    zKept
	mu      sync.Mutex
	sent    []zSent
	kept    map[string]zKept
	sql     string
	args    []any

	words, page zKept
}

// zMeaningStatement is the statement of a search by meaning, whatever kinds it reads.
var zMeaningStatement = regexp.MustCompile(`meaning_[a-z]+_candidates as`)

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
	}
	name := data.SQL
	if strings.Contains(name, "_candidates as") {
		name = "the search"
	}
	return context.WithValue(ctx, zSent{}, zSent{PID: conn.PgConn().PID(), SQL: name[:min(len(name), 60)], at: time.Now(), whole: &zKept{data.SQL, data.Args}})
}
func (z *zTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sent, ok := ctx.Value(zSent{}).(zSent); ok {
		sent.MS = float64(time.Since(sent.at).Microseconds()) / 1000
		sent.From = float64(sent.at.UnixMicro()) / 1000
		z.mu.Lock()
		z.sent = append(z.sent, sent)
		if sent.MS > z.longest && !strings.HasPrefix(sent.whole.sql, "explain") {
			z.longest, z.slow = sent.MS, *sent.whole
		}
		z.mu.Unlock()
	}
}

type zBatch struct {
	at  time.Time
	pid uint32
}

func (z *zTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, zBatch{}, &zBatch{at: time.Now(), pid: conn.PgConn().PID()})
}

func (z *zTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, ok := ctx.Value(zBatch{}).(*zBatch)
	if !ok {
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	z.sent = append(z.sent, zSent{PID: batch.pid, SQL: "in a batch: " + data.SQL[:min(len(data.SQL), 60)], MS: float64(time.Since(batch.at).Microseconds()) / 1000, From: float64(batch.at.UnixMicro()) / 1000, whole: &zKept{data.SQL, data.Args}})
	batch.at = time.Now()
}

func (z *zTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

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
	for _, setting := range append(append([]string{}, searchMeaningScan...), also...) {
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

// zExplains runs the statements of the last search by meaning again, the one that ranks by words where
// the build has it, and gives the plan of each with its times and blocks.
func (z *zTrace) zExplains(ctx context.Context, database *store.Store) (map[string]json.RawMessage, error) {
	z.mu.Lock()
	statements := map[string]zKept{"words": z.words, "page": z.page}
	z.words, z.page = zKept{}, zKept{}
	z.mu.Unlock()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range searchMeaningScan {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	found := map[string]json.RawMessage{}
	for _, name := range []string{"words", "page"} {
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
	for _, setting := range searchMeaningScan {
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

func zShapeQueries(t *testing.T, database *store.Store) ([]string, *fakeEmbedder) {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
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
		queries, embedder.vectors[query] = append(queries, query), vector
	}
	return queries, embedder
}

// TestTesterServe serves this build on a kept database until the file Z_STOP appears.
func TestTesterServe(t *testing.T) {
	database := zOpen(t)
	seen := &zSeen{}
	trace := &zTrace{}
	options := testServerOptions{store: database, cutStatementBound: pastTheRun, logger: slog.New(slog.NewJSONHandler(seen, nil)), tracer: trace}
	testcleanup.Add(t, accesslog.SetOutput(seen))
	var queries []string
	slow := &zSlowEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{}}}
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
				slow.vectors[row.Query] = row.Vector
			}
		}
		options.embedder = slow
		if os.Getenv("Z_OWN_BOUND") != "" {
			options.cutStatementBound = 0
		}
	} else if os.Getenv("Z_WORDS") == "" && os.Getenv("Z_NO_QUERIES") == "" {
		queries, options.embedder = zShapeQueries(t, database)
	}
	handler, _, _, served := newRegisteredTestServer(t, options)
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
	mux.HandleFunc("GET /_statement", func(w http.ResponseWriter, _ *http.Request) {
		trace.mu.Lock()
		longest := trace.longest
		trace.held = trace.slow
		trace.longest, trace.slow = 0, zKept{}
		held := trace.held
		trace.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ms": longest, "sql": held.sql, "args": len(held.args)})
	})
	mux.HandleFunc("POST /_run", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			SQL      string
			Settings []string
			Times    int
			Plan     bool
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		trace.mu.Lock()
		args := trace.held.args
		trace.mu.Unlock()
		took, sum, count, plan, err := zRuns(r.Context(), database, asked.SQL, args, asked.Settings, asked.Times, asked.Plan)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ms": took, "sha": sum, "rows": count, "plan": plan})
	})
	mux.HandleFunc("GET /_slow", func(w http.ResponseWriter, r *http.Request) {
		trace.mu.Lock()
		longest, slow := trace.longest, trace.slow
		trace.longest, trace.slow = 0, zKept{}
		trace.mu.Unlock()
		found := map[string]any{"ms": longest, "sql": slow.sql, "args": fmt.Sprint(slow.args...)}
		if slow.sql != "" && r.URL.Query().Get("plan") != "" {
			var text []byte
			if err := database.Pool.QueryRow(r.Context(), "explain (analyze, buffers, format json) "+slow.sql, slow.args...).Scan(&text); err != nil {
				found["error"] = err.Error()
			}
			found["plan"] = json.RawMessage(text)
		}
		_ = json.NewEncoder(w).Encode(found)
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
	mux.HandleFunc("GET /_sent", func(w http.ResponseWriter, r *http.Request) {
		trace.mu.Lock()
		sent := trace.sent
		trace.sent = nil
		trace.mu.Unlock()
		for i := range sent {
			start := strings.ToLower(strings.TrimSpace(sent[i].whole.sql))
			if r.URL.Query().Get("plans") == "" || !strings.HasPrefix(start, "select") && !strings.HasPrefix(start, "with") {
				continue
			}
			sent[i].Whole = sent[i].whole.sql + "\n-- arguments: " + fmt.Sprintf("%+v", sent[i].whole.args)
			rows, err := database.Pool.Query(r.Context(), "explain (analyze, buffers) "+sent[i].whole.sql, sent[i].whole.args...)
			if err == nil {
				var lines []string
				lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
				sent[i].Plan = strings.Join(lines, "\n")
			}
			if err != nil {
				sent[i].Plan = "no plan: " + err.Error()
			}
		}
		if r.URL.Query().Get("plans") != "" {
			trace.mu.Lock()
			trace.sent = nil
			trace.mu.Unlock()
		}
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
		fmt.Fprintf(w, `{"count":%d}`, seen.count)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		target := *r.URL
		if wait, err := strconv.ParseInt(r.Header.Get("Z-Embed"), 10, 64); err == nil {
			slow.owe(target.Query().Get("q"), wait)
		}
		answer := httptest.NewRecorder()
		began := time.Now()
		request := newDispatchRequest(t, r.Method, target.RequestURI(), nil, cmp.Or(r.Header.Get("Z-As"), "alice")).WithContext(r.Context())
		if encoding := r.Header.Get("Z-Encoding"); encoding != "" {
			request.Header.Set("Accept-Encoding", encoding)
		}
		handler.ServeHTTP(answer, request)
		w.Header().Set("Z-Elapsed", strconv.FormatFloat(float64(time.Since(began).Microseconds())/1000, 'f', 1, 64))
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

// TestTesterBuildS builds database S with the implementer's builder at a scale and keeps it, with the
// reads that the checks name.
func TestTesterBuildS(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	database.TextVersionsReachMargin = asOfReachMargin
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_ = conn.Conn().Close(t.Context())
		conn.Release()
	}
	for _, step := range zzBuildSearchCorpus(t, database, counts.scaled(zzScale(t)), "4GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events, %s issues, %s asks, %s comments, %s messages, %s documents, %s windows, %s texts, %s GB', (select count(*) from public.events), (select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.comments), (select count(*) from public.messages), (select count(*) from public.artifacts), (select count(*) from public.embeddings), (select count(*) from public.search_text_versions), pg_database_size(current_database()) / 1000000000)`)[0])
	zKeepPlaces(t, w, database)
	zRenameTo(t, database, os.Getenv("Z_DB"))
}

func zRenameTo(t *testing.T, database *store.Store, name string) {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	built := config.Database
	database.Pool.Close()
	config.Database = "postgres"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + built + "' and pid <> pg_backend_pid()",
		"alter database " + pgx.Identifier{built}.Sanitize() + " rename to " + pgx.Identifier{name}.Sanitize(),
		"create database " + pgx.Identifier{built}.Sanitize(),
		"alter role current_user in database " + pgx.Identifier{name}.Sanitize() + " set statement_timeout = 0",
	} {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	fmt.Println("ZZKEPT", name)
}

func zKeepPlaces(t *testing.T, w *zzWorld, database *store.Store) {
	t.Helper()
	var newest, middle, early time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (select max(created_at) from public.events), (select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1),
		(select created_at from public.events order by id offset (select count(*) / 4 from public.events) limit 1)`).Scan(&newest, &middle, &early); err != nil {
		t.Fatal(err)
	}
	one := func(sql string, args ...any) string { return w.texts(sql, args...)[0] }
	filters := map[string]string{
		"project":  one(`select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1`),
		"smallest": one(`select i.project_key from public.issues i join public.comments c on c.issue_key = i.key group by 1 order by count(*), 1 limit 1`),
		"author":   one(`select author->>'id' from public.comments where created_at < $1 group by 1 order by count(*) desc, 1 limit 1`, early),
		"status":   one(`select status from public.issues group by 1 order by count(*) desc, 1 limit 1`),
	}
	filters["rare_author"] = one(`select author->>'id' from (select author from public.messages where created_at < $1 union all select author from public.asks where created_at < $1) p group by 1 order by count(*), 1 limit 1`, early)
	filters["middle_project"] = one(`select key from (select project_key as key, row_number() over (order by count(*), project_key) as n, count(*) over () as of from public.issues group by 1) p where n = 1 + of / 2`)
	filters["no_author"] = "nobody-wrote-this"
	filters["rare_status"] = one(`select status from public.issues group by 1 order by count(*), 1 limit 1`)
	for name, value := range filters {
		filters[name] = url.QueryEscape(value)
	}
	text, err := json.Marshal(map[string]any{"times": map[string]time.Time{"recent": newest.Add(-time.Hour), "8 minutes": newest.Add(-8 * time.Minute), "middle": middle, "early": early}, "filters": filters})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_PLACES"), text, 0o644); err != nil {
		t.Fatal(err)
	}
}

// zRuns runs one statement with the arguments of the server's own, once to warm it and then times
// more, and gives each time, the hash of its rows as they came, their number, and its plan.
func zRuns(ctx context.Context, database *store.Store, sql string, args []any, settings []string, times int, explain bool) ([]float64, string, int, json.RawMessage, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, "", 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, "", 0, nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	var took []float64
	var sum string
	var count int
	for turn := range times + 1 {
		began, hash, seen := time.Now(), sha256.New(), 0
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, "", 0, nil, err
		}
		for rows.Next() {
			seen++
			for _, value := range rows.RawValues() {
				fmt.Fprintf(hash, "%d:", len(value))
				hash.Write(value)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, "", 0, nil, err
		}
		if turn > 0 {
			took = append(took, float64(time.Since(began).Microseconds())/1000)
		}
		sum, count = fmt.Sprintf("%x", hash.Sum(nil))[:16], seen
	}
	var plan []byte
	if explain {
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+sql, args...).Scan(&plan); err != nil {
			return nil, "", 0, nil, err
		}
	}
	return took, sum, count, plan, nil
}
