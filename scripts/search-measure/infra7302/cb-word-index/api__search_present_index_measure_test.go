//go:build measure

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The settings of one run of TestSearchPresentIndexOnTheSeededDatabase, each set by the Job's
// driver: the build under measurement (head or base), the phase (the form search_items_search is
// built in), a text the index's definition must hold, the file of the subjects the driver chose,
// and the directory the plans are written to.
const (
	presentIndexBuildEnv      = "DISPATCH_PRESENT_BUILD"
	presentIndexPhaseEnv      = "DISPATCH_PRESENT_PHASE"
	presentIndexDefinitionEnv = "DISPATCH_PRESENT_DEFINITION"
	presentIndexSubjectsEnv   = "DISPATCH_PRESENT_SUBJECTS"
	presentIndexOutEnv        = "DISPATCH_PRESENT_OUT"
)

const (
	// presentIndexWarm and presentIndexRuns are the untimed and the timed runs of each search in
	// each scope.
	presentIndexWarm = 1
	presentIndexRuns = 20
	// presentIndexName is the index whose readers the measurement lists.
	presentIndexName = "search_items_search"
	// presentIndexQuiet is how long the pool must send nothing after a request before the next
	// starts, so a statement a request leaves running is counted with it.
	presentIndexQuiet = 50 * time.Millisecond
	// presentIndexVectors is how many stored issue vectors presentIndexEmbedder answers with.
	presentIndexVectors = 1000
)

// presentIndexSubjects is what the driver chose on the restored seed (job.sh, subjects.sql): the
// reader the searches are sent as, the project whose stored vectors the embedder answers with,
// the searches and the scopes, and the item count of each chosen word, which the post prints.
type presentIndexSubjects struct {
	Reader          string               `json:"reader"`
	VectorsProject  string               `json:"vectors_project"`
	Searches        []presentIndexSearch `json:"searches"`
	Scopes          []presentIndexScope  `json:"scopes"`
	WordItemCounts  map[string]int64     `json:"word_item_counts"`
	ChosenBy        string               `json:"chosen_by"`
	PlantedRareWord bool                 `json:"planted_rare_word"`
}

// presentIndexSearch is one search: its name, its q, and its filters as query parameters.
type presentIndexSearch struct {
	Name    string            `json:"name"`
	Q       string            `json:"q"`
	Filters map[string]string `json:"filters"`
}

// presentIndexScope is one scope a search is sent in: its name and its project ("" for none).
type presentIndexScope struct {
	Name    string `json:"name"`
	Project string `json:"project"`
}

// TestSearchPresentIndexOnTheSeededDatabase drives present search through its handler
// (GET /api/v1/search) on the restored expert-press seed, with no load and no worker, and lists,
// from a statement trace and each statement's EXPLAIN, every statement that reads
// search_items_search, as cb-word-index of INFRA-7302's Verification v63 asks. It is built and run
// in the head's tree and in the base's, once in each phase the driver builds the index in: gin
// (search), the head's gin (project_key, kind, search), then gin (search) again, each as
// search_items_search in place of the other. It refuses a phase whose index's definition does not
// hold presentIndexDefinitionEnv.
//
// Each search of the subjects runs in each scope presentIndexWarm times untimed, then
// presentIndexRuns times timed. A tracer on the store's pool records every statement a request
// sends, each named by the function of this package that sent it and a hash of its text, with its
// time (a batch's whole time to each of its statements, since a batch's answers come at its end).
// Then each statement the timed runs sent, but a transaction's control and settings and a write,
// runs once more under EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) for the values its last
// run bound, after the settings its transaction made, in a transaction that rolls back; under
// EXPLAIN (GENERIC_PLAN, FORMAT JSON) where it has parameters; and the index's idx_scan is read
// before and after the analyzed run, which catches a read inside a function that the calling
// statement's plan does not show. Each statement and each request is printed as one
// PRESENT_RESULT line of JSON, with its times and the indexes of search_items each plan read; the
// driver's compare.py judges the phases against one another.
//
// It fails where a search answers other than 200 in a timed run, and where an EXPLAIN fails. Its
// readings are wall time, so it runs only where DISPATCH_BENCH_TIMING is set as well as
// DISPATCH_BENCH_DATABASE_URL, and CI sets neither.
func TestSearchPresentIndexOnTheSeededDatabase(t *testing.T) {
	// Not parallel: its statement times are read against another phase's, which another test's work beside it would move.
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	build, phase := os.Getenv(presentIndexBuildEnv), os.Getenv(presentIndexPhaseEnv)
	if build == "" || phase == "" || os.Getenv(presentIndexDefinitionEnv) == "" || os.Getenv(presentIndexOutEnv) == "" {
		t.Fatalf("set %s, %s, %s and %s: the driver names the build, the phase, the index's definition and the output directory",
			presentIndexBuildEnv, presentIndexPhaseEnv, presentIndexDefinitionEnv, presentIndexOutEnv)
	}
	subjects := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv))
	runner := benchtime.Open(t, databaseURL)
	ctx := context.Background()
	requirePresentIndexDefinition(t, ctx, runner.Conn(), os.Getenv(presentIndexDefinitionEnv))

	tracer := &presentIndexTracer{settings: map[*pgx.Conn][]presentIndexSent{}}
	database := storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
		tracer.next = config.ConnConfig.Tracer
		config.ConnConfig.Tracer = tracer
	})
	embedder := newPresentIndexEmbedder(t, ctx, runner.Conn(), subjects.VectorsProject, runner.Subjects().EmbeddingModel)
	handler := presentIndexServer(t, database, embedder)
	explainer := presentIndexExplainer(t, ctx, databaseURL)
	plans := openPresentIndexPlans(t, filepath.Join(os.Getenv(presentIndexOutEnv), build+"-"+phase+"-plans.jsonl"))

	t.Logf("present search on %s, build %s, phase %s: %d searches in %d scopes, %d untimed and %d timed runs each, as %s; word item counts %v (%s, planted rare word: %v)",
		presentIndexName, build, phase, len(subjects.Searches), len(subjects.Scopes), presentIndexWarm, presentIndexRuns, subjects.Reader,
		subjects.WordItemCounts, subjects.ChosenBy, subjects.PlantedRareWord)
	for _, search := range subjects.Searches {
		for _, scope := range subjects.Scopes {
			t.Logf("PHASE %s in %s", search.Name, scope.Name)
			target := presentIndexTarget(search, scope)
			for range presentIndexWarm {
				presentIndexRequest(t, handler, tracer, subjects.Reader, target)
			}
			var requests []time.Duration
			shapes := map[string]*presentIndexShape{}
			var order []string
			statuses := map[int]int{}
			for range presentIndexRuns {
				run := presentIndexRequest(t, handler, tracer, subjects.Reader, target)
				statuses[run.status]++
				requests = append(requests, run.took)
				for _, sent := range run.sent {
					shape, seen := shapes[sent.shape]
					if !seen {
						shape = &presentIndexShape{name: sent.shape, label: sent.label, sql: sent.sql}
						shapes[sent.shape] = shape
						order = append(order, sent.shape)
					}
					shape.last = sent
				}
				for _, name := range order {
					shapes[name].times = append(shapes[name].times, run.byShape[name])
				}
			}
			emitPresentIndexResult(t, presentIndexResult{
				Build: build, Phase: phase, Search: search.Name, Scope: scope.Name, Shape: "request", Target: target,
				TimesMS: presentIndexMillis(requests), Statuses: statuses,
			})
			for _, name := range order {
				shape := shapes[name]
				explained := explainPresentIndexShape(t, ctx, explainer, shape.last)
				plans.write(t, map[string]any{
					"build": build, "phase": phase, "search": search.Name, "scope": scope.Name, "shape": name,
					"sql": shape.sql, "custom_plan": explained.customPlan, "generic_plan": explained.genericPlan,
				})
				emitPresentIndexResult(t, presentIndexResult{
					Build: build, Phase: phase, Search: search.Name, Scope: scope.Name, Shape: name, Label: shape.label,
					SQLSHA256: presentIndexHash(shape.sql), Mode: shape.last.mode, Batched: shape.last.batched,
					TimesMS: presentIndexMillis(padPresentIndexTimes(shape.times, presentIndexRuns)),
					Custom:  explained.custom, Generic: explained.generic, GenericNote: explained.genericNote,
					GenericRuns: explained.genericRuns, IndexScans: explained.indexScans,
				})
			}
			if statuses[http.StatusOK] != presentIndexRuns {
				t.Errorf("%s in %s answered %v over its %d timed runs, not 200 each", search.Name, scope.Name, statuses, presentIndexRuns)
			}
		}
	}
}

// TestSearchPresentIndexReadiesTheSeededDatabase readies the restored seed for the present search
// measurement, as the head's boot would before it served: it migrates it to this build
// (store.Migrate) and builds this build's search indexes (BuildSearchIndexes), which put the head's
// index set on search_items, and prints how long each took. The Job runs it once, with the head's
// build, before any phase; the base's build never runs it, since a roll serves the base on the
// head's schema.
func TestSearchPresentIndexReadiesTheSeededDatabase(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	ctx := context.Background()
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the seed: %v", err)
	}
	migrated := time.Now()
	built, err := database.BuildSearchIndexes(ctx)
	if err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	t.Logf("migrated in %v; built the search indexes %v in %v", migrated.Sub(started).Round(time.Second), built, time.Since(migrated).Round(time.Second))
}

// readPresentIndexSubjects reads the driver's subjects from path; a missing file, or one with no
// reader, search or scope, fails the test.
func readPresentIndexSubjects(t *testing.T, path string) presentIndexSubjects {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the subjects %s names: %v", presentIndexSubjectsEnv, err)
	}
	var subjects presentIndexSubjects
	if err := json.Unmarshal(data, &subjects); err != nil {
		t.Fatalf("decode the subjects %s: %v", path, err)
	}
	if subjects.Reader == "" || subjects.VectorsProject == "" || len(subjects.Searches) == 0 || len(subjects.Scopes) == 0 {
		t.Fatalf("the subjects %s name no reader, vectors project, search or scope: %s", path, data)
	}
	return subjects
}

// requirePresentIndexDefinition fails the test where search_items_search's definition does not
// hold want, and prints every index of search_items with its definition and validity.
func requirePresentIndexDefinition(t *testing.T, ctx context.Context, conn *pgx.Conn, want string) {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select c.relname::text, pg_get_indexdef(i.indexrelid), i.indisvalid and i.indisready and i.indislive
		  from pg_index i join pg_class c on c.oid = i.indexrelid
		 where i.indrelid = 'search_items'::regclass order by c.relname`)
	if err != nil {
		t.Fatalf("read the indexes of search_items: %v", err)
	}
	type index struct {
		name, definition string
		usable           bool
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (index, error) {
		var one index
		err := row.Scan(&one.name, &one.definition, &one.usable)
		return one, err
	})
	if err != nil {
		t.Fatalf("read the indexes of search_items: %v", err)
	}
	found := false
	for _, one := range indexes {
		t.Logf("index %s (valid, ready and live: %v): %s", one.name, one.usable, one.definition)
		if one.name == presentIndexName {
			found = true
			if !one.usable || !strings.Contains(one.definition, want) {
				t.Fatalf("%s is %q (usable: %v), and this phase measures it as %q", presentIndexName, one.definition, one.usable, want)
			}
		}
	}
	if !found {
		t.Fatalf("search_items has no index %s", presentIndexName)
	}
}

// presentIndexServer is the API on database as newCorpusSearchHandler serves it, but with
// embedder and without its migration and index build: the driver builds each phase's index, and
// a build of the server's own would put its own index back.
func presentIndexServer(t *testing.T, database *store.Store, embedder embed.Embedder) http.Handler {
	t.Helper()
	deps, err := NewDeps(presentIndexInput(t, database, embedder))
	if err != nil {
		t.Fatalf("build the present search server: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

// presentIndexInput is what presentIndexServer builds its server from.
func presentIndexInput(t *testing.T, database *store.Store, embedder embed.Embedder) DepsInput {
	t.Helper()
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker, Origins: testOrigins, Settle: time.Hour})
	shutDownAtEnd(t, documentService)
	return DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		Embedder:    embedder,
	}
}

// presentIndexTarget is the request of search in scope.
func presentIndexTarget(search presentIndexSearch, scope presentIndexScope) string {
	query := url.Values{"q": {search.Q}}
	for name, value := range search.Filters {
		query.Set(name, value)
	}
	if scope.Project != "" {
		query.Set("project", scope.Project)
	}
	return "/api/v1/search?" + query.Encode()
}

// presentIndexRun is one request: its status, its time, the statements it sent and each shape's
// time summed over its statements of that shape.
type presentIndexRun struct {
	status  int
	took    time.Duration
	sent    []presentIndexSent
	byShape map[string]time.Duration
}

// presentIndexRequest sends target as reader and answers its run, once the pool has sent nothing
// for presentIndexQuiet after the answer.
func presentIndexRequest(t *testing.T, handler http.Handler, tracer *presentIndexTracer, reader, target string) presentIndexRun {
	t.Helper()
	tracer.begin()
	started := time.Now()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, reader)
	run := presentIndexRun{status: response.Code, took: time.Since(started)}
	tracer.awaitQuiet(presentIndexQuiet)
	run.sent = tracer.end()
	run.byShape = map[string]time.Duration{}
	for _, sent := range run.sent {
		run.byShape[sent.shape] += sent.took
	}
	return run
}

// presentIndexShape is one statement shape a search sent in its timed runs: its name, the function
// that sent it, its text, its time in each run (0 in a run that did not send it), and its last
// statement as sent.
type presentIndexShape struct {
	name, label, sql string
	times            []time.Duration
	last             presentIndexSent
}

// padPresentIndexTimes is times with a 0 for each run before the shape's first, so each shape has
// one time a run.
func padPresentIndexTimes(times []time.Duration, runs int) []time.Duration {
	if len(times) >= runs {
		return times
	}
	return append(make([]time.Duration, runs-len(times)), times...)
}

// presentIndexSent is one statement as a request sent it: its shape (presentIndexShapeOf), the
// function that sent it, its text and arguments, the query mode it was sent in, whether it was one
// of a batch, the begin and settings of its transaction before it, and its time.
type presentIndexSent struct {
	shape, label, sql string
	args              []any
	mode              string
	batched           bool
	setup             []presentIndexSent
	took              time.Duration
}

// presentIndexTracer is the pool's tracer. Between begin and end it keeps every statement sent,
// with its time; it keeps each connection's transaction's begin and settings, which an EXPLAIN of
// a statement of that transaction makes first; and it hands every call on to the tracer the
// store's own pool runs, so the pool reads and releases as production's does.
type presentIndexTracer struct {
	next     pgx.QueryTracer
	mu       sync.Mutex
	on       bool
	inflight int
	lastAt   time.Time
	sent     []presentIndexSent
	settings map[*pgx.Conn][]presentIndexSent
}

type presentIndexStartedKey struct{}

type presentIndexStarted struct {
	sent presentIndexSent
	at   time.Time
}

type presentIndexBatch struct {
	at   time.Time
	sent []presentIndexSent
}

func (p *presentIndexTracer) begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on, p.sent = true, nil
}

func (p *presentIndexTracer) end() []presentIndexSent {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.on = false
	return p.sent
}

// awaitQuiet waits until no statement has been in flight for quiet.
func (p *presentIndexTracer) awaitQuiet(quiet time.Duration) {
	for {
		p.mu.Lock()
		idle := p.inflight == 0 && time.Since(p.lastAt) >= quiet
		p.mu.Unlock()
		if idle {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// note keeps sent for conn: a transaction's begin and settings in the connection's setup, any
// other statement, but its end and a savepoint's set, release or rollback, in the request's
// statements. A savepoint statement cannot run under EXPLAIN, and leaves the transaction open.
func (p *presentIndexTracer) note(conn *pgx.Conn, sent presentIndexSent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastAt = time.Now()
	switch presentIndexControlOf(sent.sql) {
	case "begin":
		p.settings[conn] = []presentIndexSent{sent}
		return
	case "set":
		p.settings[conn] = append(p.settings[conn], sent)
		return
	case "end":
		delete(p.settings, conn)
		return
	case "savepoint":
		return
	}
	sent.setup = slices.Clone(p.settings[conn])
	if p.on {
		p.sent = append(p.sent, sent)
	}
}

func (p *presentIndexTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.next != nil {
		ctx = p.next.TraceQueryStart(ctx, conn, data)
	}
	p.mu.Lock()
	p.inflight++
	p.mu.Unlock()
	return context.WithValue(ctx, presentIndexStartedKey{}, presentIndexStarted{sent: presentIndexSentOf(conn, data.SQL, data.Args, false), at: time.Now()})
}

func (p *presentIndexTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if started, ok := ctx.Value(presentIndexStartedKey{}).(presentIndexStarted); ok {
		started.sent.took = time.Since(started.at)
		p.note(conn, started.sent)
		p.mu.Lock()
		p.inflight--
		p.mu.Unlock()
	}
	if p.next != nil {
		p.next.TraceQueryEnd(ctx, conn, data)
	}
}

func (p *presentIndexTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if next, ok := p.next.(pgx.BatchTracer); ok {
		ctx = next.TraceBatchStart(ctx, conn, data)
	}
	p.mu.Lock()
	p.inflight++
	p.mu.Unlock()
	return context.WithValue(ctx, presentIndexStartedKey{}, &presentIndexBatch{at: time.Now()})
}

func (p *presentIndexTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(presentIndexStartedKey{}).(*presentIndexBatch); ok {
		batch.sent = append(batch.sent, presentIndexSentOf(conn, data.SQL, data.Args, true))
	}
	if next, ok := p.next.(pgx.BatchTracer); ok {
		next.TraceBatchQuery(ctx, conn, data)
	}
}

func (p *presentIndexTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if batch, ok := ctx.Value(presentIndexStartedKey{}).(*presentIndexBatch); ok {
		took := time.Since(batch.at)
		for _, sent := range batch.sent {
			sent.took = took
			p.note(conn, sent)
		}
		p.mu.Lock()
		p.inflight--
		p.mu.Unlock()
	}
	if next, ok := p.next.(pgx.BatchTracer); ok {
		next.TraceBatchEnd(ctx, conn, data)
	}
}

func (p *presentIndexTracer) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if next, ok := p.next.(pgxpool.ReleaseTracer); ok {
		next.TraceRelease(pool, data)
	}
}

func (p *presentIndexTracer) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireStartData) context.Context {
	if next, ok := p.next.(pgxpool.AcquireTracer); ok {
		return next.TraceAcquireStart(ctx, pool, data)
	}
	return ctx
}

func (p *presentIndexTracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if next, ok := p.next.(pgxpool.AcquireTracer); ok {
		next.TraceAcquireEnd(ctx, pool, data)
	}
}

// presentIndexSentOf is a statement as conn sends it: its arguments without the query options pgx
// reads from their head, the mode those options or conn's configuration send it in, and the
// function of this package that sent it.
func presentIndexSentOf(conn *pgx.Conn, sql string, args []any, batched bool) presentIndexSent {
	mode := conn.Config().DefaultQueryExecMode
	for len(args) > 0 {
		switch option := args[0].(type) {
		case pgx.QueryExecMode:
			mode = option
		case pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
		default:
			label := presentIndexCaller()
			return presentIndexSent{shape: label + "#" + presentIndexShapeOf(sql), label: label, sql: sql, args: slices.Clone(args), mode: mode.String(), batched: batched}
		}
		args = args[1:]
	}
	label := presentIndexCaller()
	return presentIndexSent{shape: label + "#" + presentIndexShapeOf(sql), label: label, sql: sql, mode: mode.String(), batched: batched}
}

// presentIndexCaller is the function of this package, outside this file's measurement, nearest the
// statement on the stack: the server's function that sent it.
func presentIndexCaller() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		name := frame.Function
		if at := strings.Index(name, "/internal/dispatch/api."); at >= 0 && !strings.Contains(name, "presentIndex") &&
			!strings.HasSuffix(frame.File, "_test.go") {
			return strings.TrimPrefix(name[at+len("/internal/dispatch/api."):], "(*server).")
		}
		if !more {
			return "unknown"
		}
	}
}

// presentIndexShapeOf names a statement's text by the first 8 hex digits of its FNV-1a hash.
func presentIndexShapeOf(sql string) string {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(sql))
	return fmt.Sprintf("%08x", hash.Sum32())
}

// presentIndexControlOf answers "begin", "set" or "end" for a transaction's begin, a setting and a
// transaction's end, "savepoint" for a savepoint's set, release or rollback, and "" for any other
// statement.
func presentIndexControlOf(sql string) string {
	head := strings.ToLower(strings.TrimSpace(sql))
	switch {
	case strings.HasPrefix(head, "savepoint "), strings.HasPrefix(head, "release "), strings.HasPrefix(head, "rollback to "):
		return "savepoint"
	case strings.HasPrefix(head, "begin"), strings.HasPrefix(head, "start transaction"):
		return "begin"
	case strings.HasPrefix(head, "set "), strings.HasPrefix(head, "select set_config("):
		return "set"
	case head == "commit", head == "rollback", head == "end", strings.HasPrefix(head, "commit "), strings.HasPrefix(head, "rollback "):
		return "end"
	}
	return ""
}

// presentIndexWrite reports a statement that writes, which the measurement does not explain.
func presentIndexWrite(sql string) bool {
	head := strings.ToLower(strings.TrimSpace(sql))
	for _, verb := range []string{"insert", "update", "delete", "merge", "with "} {
		if strings.HasPrefix(head, verb) {
			if verb != "with " {
				return true
			}
			return strings.Contains(head, " insert into ") || strings.Contains(head, " update ") || strings.Contains(head, " delete from ")
		}
	}
	return false
}

// presentIndexExplainer is a connection of its own for the EXPLAINs, with JIT off as the store's
// connections run.
func presentIndexExplainer(t *testing.T, ctx context.Context, databaseURL string) *pgx.Conn {
	t.Helper()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the measurement database's configuration: %v", err)
	}
	config.RuntimeParams["jit"] = "off"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect for the EXPLAINs: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// presentIndexExplained is what explainPresentIndexShape read of one statement: the indexes of
// search_items its plan for its values and its generic plan read, with why a generic plan was not
// read, whether a generic plan can run for it, the index's idx_scan over its analyzed run, and
// both plans.
type presentIndexExplained struct {
	custom, generic         []string
	genericNote             string
	genericRuns             bool
	indexScans              int64
	customPlan, genericPlan json.RawMessage
}

// explainPresentIndexShape explains sent, as TestSearchPresentIndexOnTheSeededDatabase describes,
// or answers it as not explained where it is a write.
func explainPresentIndexShape(t *testing.T, ctx context.Context, conn *pgx.Conn, sent presentIndexSent) presentIndexExplained {
	t.Helper()
	var explained presentIndexExplained
	if presentIndexWrite(sent.sql) {
		explained.genericNote = "a write, not explained"
		return explained
	}
	before := readPresentIndexScans(t, ctx, conn)
	explained.customPlan = presentIndexExplain(t, ctx, conn, sent, "explain (analyze, buffers, settings, format json) ", sent.args)
	explained.indexScans = readPresentIndexScans(t, ctx, conn) - before
	explained.custom = presentIndexPlanIndexes(explained.customPlan)
	forced := slices.ContainsFunc(sent.setup, func(setting presentIndexSent) bool {
		return strings.Contains(strings.ToLower(setting.sql), "force_custom_plan")
	})
	explained.genericRuns = sent.mode == pgx.QueryExecModeCacheStatement.String() && !forced
	if len(sent.args) == 0 {
		explained.genericNote = "no parameters"
		return explained
	}
	plan, err := presentIndexTryExplain(ctx, conn, sent, "explain (generic_plan, format json) ", nil)
	if err != nil {
		explained.genericNote = "generic plan not read: " + err.Error()
		return explained
	}
	explained.genericPlan = plan
	explained.generic = presentIndexPlanIndexes(plan)
	return explained
}

// presentIndexExplain is presentIndexTryExplain, failing the test on an error.
func presentIndexExplain(t *testing.T, ctx context.Context, conn *pgx.Conn, sent presentIndexSent, explain string, args []any) json.RawMessage {
	t.Helper()
	plan, err := presentIndexTryExplain(ctx, conn, sent, explain, args)
	if err != nil {
		t.Fatalf("%s %s (%s): %v", strings.TrimSpace(explain), sent.shape, presentIndexCut(sent.sql), err)
	}
	return plan
}

// presentIndexTryExplain runs explain and sent's text with args in a transaction that makes sent's
// begin and settings first and rolls back, and answers the plan. A statement with no arguments
// goes as its text stands over the simple protocol (presentIndexExplainText), which leaves a
// generic plan's $n for the server.
func presentIndexTryExplain(ctx context.Context, conn *pgx.Conn, sent presentIndexSent, explain string, args []any) (json.RawMessage, error) {
	query := explain + strings.TrimRight(strings.TrimSpace(sent.sql), ";")
	var plan json.RawMessage
	err := presentIndexReplay(ctx, conn, sent, func() (err error) {
		if len(args) == 0 {
			plan, err = presentIndexExplainText(ctx, conn, query)
			return err
		}
		return conn.QueryRow(ctx, query, presentIndexArguments(args)...).Scan(&plan)
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// presentIndexReplay runs read in a transaction that begins as sent's did, makes the settings sent's
// made before it, bounds a statement at 10 minutes, and rolls back.
func presentIndexReplay(ctx context.Context, conn *pgx.Conn, sent presentIndexSent, read func() error) error {
	begin := "begin"
	settings := sent.setup
	if len(settings) > 0 && presentIndexControlOf(settings[0].sql) == "begin" {
		begin, settings = settings[0].sql, settings[1:]
	}
	if _, err := conn.Exec(ctx, begin, pgx.QueryExecModeSimpleProtocol); err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), "rollback", pgx.QueryExecModeSimpleProtocol) }()
	for _, setting := range slices.Concat(settings, []presentIndexSent{{sql: "set local statement_timeout = '10min'"}}) {
		if _, err := conn.Exec(ctx, setting.sql, presentIndexArguments(setting.args)...); err != nil {
			return fmt.Errorf("setting %q: %w", setting.sql, err)
		}
	}
	return read()
}

// presentIndexExplainText runs query over the simple protocol through the connection's wire layer,
// which sends the text as it stands: pgx's own simple protocol substitutes each $n on the client
// and refuses a $n it has no value for.
func presentIndexExplainText(ctx context.Context, conn *pgx.Conn, query string) (json.RawMessage, error) {
	results, err := conn.PgConn().Exec(ctx, query).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		return nil, fmt.Errorf("explain answered %d results, not one plan", len(results))
	}
	return slices.Clone(results[0].Rows[0][0]), nil
}

// presentIndexArguments is args after the query mode they are sent in: the extended protocol's
// unnamed statement, described first so that each value is encoded as its parameter's type (a
// []byte for a json parameter is json, not bytea) and planned for its values, where there are any,
// and the simple protocol where there are none.
func presentIndexArguments(args []any) []any {
	if len(args) == 0 {
		return []any{pgx.QueryExecModeSimpleProtocol}
	}
	return append([]any{pgx.QueryExecModeDescribeExec}, args...)
}

// readPresentIndexScans is search_items_search's idx_scan, with this backend's counts flushed.
func readPresentIndexScans(t *testing.T, ctx context.Context, conn *pgx.Conn) int64 {
	t.Helper()
	var scans int64
	for _, statement := range []string{`select pg_stat_force_next_flush()`, `select pg_stat_clear_snapshot()`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := conn.QueryRow(ctx, `select coalesce(sum(idx_scan), 0)::bigint from pg_stat_user_indexes where indexrelname = $1`, presentIndexName).
		Scan(&scans); err != nil {
		t.Fatalf("read the idx_scan of %s: %v", presentIndexName, err)
	}
	return scans
}

// presentIndexPlanIndexes is every index a plan names, sorted, each once.
func presentIndexPlanIndexes(plan json.RawMessage) []string {
	var tree any
	if err := json.Unmarshal(plan, &tree); err != nil {
		return []string{"unreadable plan: " + err.Error()}
	}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if name, ok := value["Index Name"].(string); ok {
				seen[name] = true
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(tree)
	indexes := make([]string, 0, len(seen))
	for name := range seen {
		indexes = append(indexes, name)
	}
	slices.Sort(indexes)
	return indexes
}

// presentIndexResult is one PRESENT_RESULT line: a request's or a statement's times in one search,
// scope, phase and build, and for a statement what its plans read.
type presentIndexResult struct {
	Build       string      `json:"build"`
	Phase       string      `json:"phase"`
	Search      string      `json:"search"`
	Scope       string      `json:"scope"`
	Shape       string      `json:"shape"`
	Label       string      `json:"label,omitempty"`
	Target      string      `json:"target,omitempty"`
	SQLSHA256   string      `json:"sql_sha256,omitempty"`
	Mode        string      `json:"mode,omitempty"`
	Batched     bool        `json:"batched,omitempty"`
	TimesMS     []float64   `json:"times_ms"`
	Statuses    map[int]int `json:"statuses,omitempty"`
	Custom      []string    `json:"custom_plan_indexes,omitempty"`
	Generic     []string    `json:"generic_plan_indexes,omitempty"`
	GenericNote string      `json:"generic_note,omitempty"`
	GenericRuns bool        `json:"generic_plan_can_run,omitempty"`
	IndexScans  int64       `json:"index_scans,omitempty"`
}

func emitPresentIndexResult(t *testing.T, result presentIndexResult) {
	t.Helper()
	line, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encode a result: %v", err)
	}
	t.Logf("PRESENT_RESULT %s", line)
}

func presentIndexMillis(times []time.Duration) []float64 {
	millis := make([]float64, len(times))
	for index, took := range times {
		millis[index] = float64(took.Microseconds()) / 1000
	}
	return millis
}

func presentIndexHash(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

func presentIndexCut(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if len(sql) > 200 {
		return sql[:200] + "…"
	}
	return sql
}

// presentIndexPlans is the file each statement's plans are written to, one JSON object a line.
type presentIndexPlans struct{ file *os.File }

func openPresentIndexPlans(t *testing.T, path string) *presentIndexPlans {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create the plans file: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return &presentIndexPlans{file: file}
}

func (p *presentIndexPlans) write(t *testing.T, record map[string]any) {
	t.Helper()
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode a plan record: %v", err)
	}
	if _, err := p.file.Write(append(line, '\n')); err != nil {
		t.Fatalf("write a plan record: %v", err)
	}
}

// presentIndexEmbedder answers each call at once with one of the stored issue vectors of a project,
// chosen by each text's hash, under the model those vectors carry, so the meaning half finds rows
// as production's does and waits on no provider.
type presentIndexEmbedder struct {
	identity string
	vectors  [][]float32
}

func newPresentIndexEmbedder(t *testing.T, ctx context.Context, conn *pgx.Conn, project, model string) *presentIndexEmbedder {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select e.embedding::real[]
		  from embeddings e join issues i on i.key = e.id
		 where e.kind = 'issue' and e.model = $2 and e.embedding is not null and i.project_key = $1
		 order by e.id limit $3`, project, model, presentIndexVectors)
	if err != nil {
		t.Fatalf("read the stored vectors of %s's issues: %v", project, err)
	}
	vectors, err := pgx.CollectRows(rows, pgx.RowTo[[]float32])
	if err != nil || len(vectors) == 0 {
		t.Fatalf("read the stored vectors of %s's issues under %s: %d vectors, %v", project, model, len(vectors), err)
	}
	return &presentIndexEmbedder{identity: model, vectors: vectors}
}

func (e *presentIndexEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for index, text := range texts {
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(text))
		vectors[index] = e.vectors[hash.Sum64()%uint64(len(e.vectors))]
	}
	return vectors, nil
}

func (e *presentIndexEmbedder) Identity() string { return e.identity }

func (e *presentIndexEmbedder) Limits() embed.Limits { return embed.Limits{MaxBatchTexts: 96} }
