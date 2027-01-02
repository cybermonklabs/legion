//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// wholeSizes are the vectors of issues, ask parts and message parts of each project.
var wholeSizes = [][3]int{{6000, 7000, 30000}, {4263, 6268, 20000}, {0, 0, 12000}, {2761, 3327, 12000}, {1450, 4282, 12000}, {2878, 457, 12000}, {1207, 1151, 1257}, {6772, 389, 12000},
	{340, 56, 388}, {23, 435, 181}, {53, 68, 100}, {113, 944, 87}, {43, 198, 42}, {78, 286, 37}, {25, 209, 27}, {47, 207, 19}, {26, 24, 19}, {9, 51, 15}, {14, 350, 14}, {12, 0, 11}, {23, 4, 7}, {5, 0, 7}, {22, 1, 5}, {6, 56, 1}}

// TestWholeSmall runs every step of the measure on a fiftieth of the data.
func TestWholeSmall(t *testing.T) { wholeAtSize(t, 50) }

func TestWholeSearchesAtSize(t *testing.T) { wholeAtSize(t, 1) }

func wholeAtSize(t *testing.T, part int) {
	tracer := &wholeTracer{}
	w := buildVectorArmWorld(t, "VMONE", testserver.TestServerOptions{Tracer: tracer, EmbedBudget: apitest.PastTheRun})
	started := time.Now()
	unbounded := func(statement string, arguments ...any) error {
		ctx := context.Background()
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true), set_config('idle_in_transaction_session_timeout', '0', true), set_config('transaction_timeout', '0', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	step := func(what, statement string, arguments ...any) {
		t.Helper()
		if err := unbounded(statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("%s after %v", what, time.Since(started))
	}
	var issues, asks, messages []int
	for _, size := range wholeSizes {
		issues, asks, messages = append(issues, size[0]/part), append(asks, size[1]/part), append(messages, size[2]/part)
	}
	step("sizes", `create table zz_sizes as select 'VMORE' || chr((64 + n)::int) as key, i, a, m from unnest($1::int[], $2::int[], $3::int[]) with ordinality u(i, a, m, n)`, issues, asks, messages)
	step("projects", `insert into projects (key, name, default_assignee) select key, 'More', 'alice' from zz_sizes`)
	step("issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
		select key || '-' || n, key, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', 'U' from zz_sizes cross join lateral generate_series(1, greatest(i, 1)) n`)
	step("asks", `insert into asks (issue_key, author, question) select key || '-' || 1 + n % greatest(i, 1), '{"kind":"user","id":"alice"}', 'question ' || n from zz_sizes cross join lateral generate_series(1, (a + 1) / 2) n`)
	step("messages", `insert into comments (issue_key, author, body) select key || '-' || 1 + n % greatest(i, 1), '{"kind":"user","id":"alice"}', 'message ' || n from zz_sizes cross join lateral generate_series(1, (m + 1) / 2) n`)
	step("base vectors", `create table zz_base as select n, (select array_agg((random() - 0.311)::real + 0 * n order by i) from generate_series(1, 1536) i)::vector(1536) as v from generate_series(0, 2999) n`)
	step("base key", `alter table zz_base add primary key (n)`)
	// The insert of an issue writes the row of its waiting text.
	for n := range 640 / part {
		project := "VMORE" + "ABCDEFGH"[n%8:n%8+1]
		apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+project+"-1", fmt.Sprintf("notes-%d.md", n), fmt.Sprintf("# Notes %d\n\nThe tides of day %d.\n", n, n))
	}
	t.Logf("documents after %v", time.Since(started))
	step("no text waits", `delete from embeddings where id not like '%VMONE%' and (project_key like 'VMORE%' or id like 'VMORE%' or split_part(split_part(id, '/', 2), '#', 1) in (select id::text from comments where body like 'message %' union all select id::text from asks where question like 'question %'))`)
	step("the queue is empty", `delete from embedding_queue`)
	if err := w.database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	var filling sync.WaitGroup
	slots := make(chan struct{}, 11)
	failed := make(chan error, 12*len(wholeSizes))
	for part := range 12 * len(wholeSizes) {
		n, kind, quarter := part/12, []string{"issue", "ask_part", "comment_block"}[part%3], part/3%4
		filling.Add(1)
		go func() {
			defer filling.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := unbounded(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select o.kind, o.id, 'window', 'h', 'h', (subvector(a.v, 1, 768)::vector || subvector(b.v, 769, 768)::vector)::vector(1536), $1, now(), '{}', o.project_key
		  from (select 'issue' as kind, i.key as id, i.project_key, i.number::bigint + $3 as n from issues i join zz_sizes z on z.key = i.project_key and z.i > 0 where i.project_key = $2
		        union all select 'ask_part', 'ask/' || k.id || '#w' || g, i.project_key, row_number() over (order by k.id, g) * 2 + g + $3 from asks k join issues i on i.key = k.issue_key cross join generate_series(1, 2) g where i.project_key = $2 and k.question like 'question %'
		        union all select 'comment_block', 'comment/' || m.id || '#w' || g, i.project_key, row_number() over (order by m.id, g) * 2 + g + $3 from comments m join issues i on i.key = m.issue_key cross join generate_series(1, 2) g where i.project_key = $2 and m.body like 'message %') o
		  join zz_base a on a.n = (o.n * 7 + length(o.kind)) % 3000 join zz_base b on b.n = (o.n * 11 + o.n / 3000) % 3000
		 where o.kind = $4 and o.n % 4 = $5`, w.embedder.Identity(), "VMORE"+string(rune('A'+n)), int64(n)*31337, kind, quarter); err != nil {
				failed <- err
			}
		}()
	}
	filling.Wait()
	for n := range 8 {
		project := "VMORE" + "ABCDEFGH"[n:n+1]
		step("pieces of the documents of "+project, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
			select 'document_block', o.id || '#p' || g, 'window', 'h', 'h', (subvector(a.v, 1, 768)::vector || subvector(b.v, 769, 768)::vector)::vector(1536), $1, now(), '{}', $2
			  from (select d.id::text as id, row_number() over (order by d.id) * $3::bigint as n from artifacts d where d.project_key = $2 and d.name like 'notes-%') o cross join generate_series(1, $3::int) g
			  join zz_base a on a.n = (o.n + g) * 7 % 3000 join zz_base b on b.n = ((o.n + g) * 11 + (o.n + g) / 3000) % 3000`, w.embedder.Identity(), project, 150)
	}
	select {
	case err := <-failed:
		var refused *pgconn.PgError
		if errors.As(err, &refused) {
			t.Logf("zz_whole: %s", refused.Detail)
		}
		t.Fatalf("fill the texts: %v", err)
	default:
	}
	t.Logf("texts after %v", time.Since(started))
	step("statistics of the texts", `analyze`)
	if _, err := w.database.BuildMeaningVectorIndexes(context.Background(), store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("graphs after %v", time.Since(started))
	watch, err := pgx.Connect(context.Background(), w.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close(context.Background()) }()
	if _, err := watch.Exec(context.Background(), `set statement_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Exec(context.Background(), `vacuum analyze`); err != nil {
		t.Fatal(err)
	}
	searchkit.NewMeaningVectorResidency().Prewarm(t.Context(), w.database, 5*time.Minute)
	t.Logf("warm after %v", time.Since(started))
	wholeSearches(t, w, tracer, watch, part)
}

type wholeTracer struct {
	mu    sync.Mutex
	took  time.Duration
	parts map[string]time.Duration
	shown map[string]bool
	sent  map[*pgx.Conn][]string
}

// see prints each statement over documents and comments once, as sent, with what its connection was sent before it.
func (w *wholeTracer) see(conn *pgx.Conn, sql string, args []any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sent == nil {
		w.shown, w.sent = map[string]bool{}, map[*pgx.Conn][]string{}
	}
	part := wholePart(sql)
	if strings.HasPrefix(part, "other ") {
		sent := append(w.sent[conn], sql[:min(len(sql), 600)])
		w.sent[conn] = sent[max(0, len(sent)-12):]
		return
	}
	before := w.sent[conn]
	w.sent[conn] = nil
	if strings.Contains(sql, "meaning_signs") {
		part += " with signs"
	}
	if w.shown[part] || !strings.Contains(part, "comment") && !strings.Contains(part, "document") {
		return
	}
	w.shown[part] = true
	short := make([]string, len(args))
	for n, arg := range args {
		switch arg := arg.(type) {
		case []string:
			short[n] = fmt.Sprintf("%d strings %.200q", len(arg), arg[:min(len(arg), 2)])
		case []float64:
			short[n] = fmt.Sprintf("%d floats %v", len(arg), arg[:min(len(arg), 2)])
		default:
			short[n] = fmt.Sprintf("%T %.160v", arg, arg)
		}
	}
	line, _ := json.Marshal(map[string]any{"part": part, "before": before, "sql": sql, "args": short})
	fmt.Printf("\nCAPTURE %s\n", line)
}

type wholeKey struct{}

// wholeStart holds the time of the settings before an item, where the wait for the item shows up.
type wholeStart struct {
	at   time.Time
	sql  string
	held time.Duration
}

var wholeMarker = regexp.MustCompile(`/\* meaning ([a-z ]+?) (issue|ask|message|comment|document)`)

// wholePart names the part of a search that a statement does: its marker, else how it begins.
func wholePart(sql string) string {
	if found := wholeMarker.FindStringSubmatch(sql); found != nil {
		return found[1] + " " + found[2]
	}
	sql = strings.Join(strings.Fields(sql), " ")
	return "other " + sql[:min(len(sql), 70)]
}

func (w *wholeTracer) add(sql string, d time.Duration) {
	w.mu.Lock()
	w.took += d
	if w.parts != nil {
		w.parts[wholePart(sql)] += d
	}
	w.mu.Unlock()
}

func (w *wholeTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.see(conn, data.SQL, data.Args)
	return context.WithValue(ctx, wholeKey{}, &wholeStart{at: time.Now(), sql: data.SQL})
}
func (w *wholeTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	started := ctx.Value(wholeKey{}).(*wholeStart)
	w.add(started.sql, time.Since(started.at))
}
func (w *wholeTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		w.see(conn, queued.SQL, queued.Arguments)
	}
	return context.WithValue(ctx, wholeKey{}, &wholeStart{at: time.Now(), sql: "the end of a batch"})
}
func (w *wholeTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	started := ctx.Value(wholeKey{}).(*wholeStart)
	started.held += time.Since(started.at)
	started.at = time.Now()
	if strings.Contains(data.SQL, "set_config($1") {
		return
	}
	w.add(data.SQL, started.held)
	started.held = 0
}
func (w *wholeTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	started := ctx.Value(wholeKey{}).(*wholeStart)
	w.add(started.sql, time.Since(started.at))
}

// wholeCPU reads the processor time of PostgreSQL in milliseconds: its container's counter, else its
// processes' own.
var wholeCPU = []struct{ name, sql string }{
	{"the container's counter", `select (regexp_match(pg_read_file('/sys/fs/cgroup/cpu.stat'), 'usage_usec (\d+)'))[1]::float8 / 1000`},
	{"the processes' nanoseconds", `select sum(split_part(pg_read_file('/proc/' || pid || '/schedstat', true), ' ', 1)::float8) / 1e6 from pg_stat_activity where pid <> pg_backend_pid()`},
	{"the processes' ticks", `select 10 * sum((f[12]::float8 + f[13]::float8)) from pg_ls_dir('/proc') p cross join lateral (select string_to_array(regexp_replace(pg_read_file('/proc/' || p || '/stat', true), '^.*\) ', ''), ' ') as f) s where p ~ '^\d+$'`},
}

// wholeWithoutExact takes the exact distance out of a walk, as it was before step 1. The parameter that
// it alone read keeps a type through a query that nothing runs.
func wholeWithoutExact(sql string) string {
	for _, column := range []string{", v.embedding <=> $9::vector::halfvec(1536) as meaning_exact", ", coalesce(v.item_vector, v.embedding) <=> $9::vector::halfvec(1536) as meaning_exact"} {
		if strings.Contains(sql, column) {
			sql = strings.Replace(strings.ReplaceAll(sql, column, ""), "meaning_vector_graphs as materialized (", "zz_nine as (select $9::text),\nmeaning_vector_graphs as materialized (", 1)
		}
	}
	return sql
}

// wholeBroken are the forms that answered an error: the run goes on without them.
var wholeBroken = map[string]bool{}

type wholeAnswer struct {
	Items    []json.RawMessage `json:"items"`
	Degraded json.RawMessage   `json:"degraded"`
	SearchID string            `json:"search_id"`
}

type wholeForm struct {
	name       string
	on, before bool
	rewrite    func(string) string
	wider      bool
	bound      int
	all        bool
	exact      int
}

var wholeForms = []wholeForm{{name: "off"}, {name: "on, step 1", on: true}, {name: "before", all: true, before: true, rewrite: func(sql string) string { return wholeEmbedding.Replace(wholeWithoutExact(sql)) }}, {name: "cut first", all: true}, {name: "cut first, walks from 2,500 rows", all: true, bound: 2500}, {name: "700 compared exactly", all: true, exact: 700}, {name: "300 compared exactly", all: true, exact: 300}}

// wholeWider takes 400 questions from each walked project; the hook before each item searches 1,000 for them.
func wholeWider(kind store.MeaningGraphKind) store.MeaningGraphKind {
	if kind.Key == "ask" {
		kind.L = 400
	}
	return kind
}

func wholeSearches(t *testing.T, w *vectorArmWorld, tracer *wholeTracer, watch *pgx.Conn, part int) {
	t.Helper()
	ctx := context.Background()
	testserver.EndSearchStatementsAt(t, w.served, time.Minute)
	warm, counted, rest, label := 6, 30, 12*time.Second, "WHOLE"
	if part > 1 {
		warm, counted, rest, label = 2, 4, time.Second, "SMALL"
	}
	cpuSQL := ""
	for _, source := range wholeCPU {
		var took float64
		err := watch.QueryRow(ctx, source.sql).Scan(&took)
		t.Logf(label+" processor time from %s: %.1f ms, %v", source.name, took, err)
		if err == nil && took > 0 && cpuSQL == "" {
			cpuSQL = source.sql
		}
	}
	number := func(sql string) (value float64) {
		t.Helper()
		if sql != "" {
			if err := watch.QueryRow(ctx, sql).Scan(&value); err != nil {
				t.Fatal(err)
			}
		}
		return value
	}
	source := rand.New(rand.NewPCG(7302, 7284))
	tuned := func(wider bool) func(store.MeaningGraphKind) store.MeaningGraphKind {
		if part == 1 && !wider {
			return nil
		}
		return func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			if wider {
				kind = wholeWider(kind)
			}
			kind.ExactBound /= part
			return kind
		}
	}
	var queries []string
	for n := range warm + counted {
		vector := make([]float32, 1536)
		for index := range vector {
			vector[index] = float32(0.189 + 0.289*source.NormFloat64())
		}
		query := fmt.Sprintf("tidewrack %d", n)
		if n%2 == 1 {
			query = fmt.Sprintf("question %d", n*131)
		}
		w.embedder.Vectors[query] = vector
		queries = append(queries, query)
	}
	var counting sync.Mutex
	items := map[string]int{}
	var counter map[string]int
	var wider atomic.Bool
	w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
		counting.Lock()
		defer counting.Unlock()
		if counter != nil {
			counter[searchkit.MeaningItemMarkerForTest[core.MeaningItemSeenKindForTest(&seen)]]++
		}
		if wider.Load() && core.MeaningItemSeenGraphForTest(&seen) == "ask" && core.MeaningItemSeenKindForTest(&seen) == searchkit.MeaningWalkItemForTest {
			return []string{"set local hnsw.ef_search = 1000"}
		}
		return nil
	}
	serve := func(form int, project string, kinds []string, query string, inline bool) (wholeAnswer, time.Duration) {
		t.Helper()
		of := wholeForms[form]
		w.served.Hooks.MeaningTestsFirst, w.served.Hooks.MeaningItemRewrite, w.served.Hooks.MeaningArmsInline = of.before, of.rewrite, inline
		w.served.Hooks.MeaningGraphTuning = tuned(of.wider)
		if of.bound > 0 {
			w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
				if of.wider {
					kind = wholeWider(kind)
				}
				kind.ExactBound /= part
				if kind.Key == "issue" || kind.Key == "ask" {
					kind.ExactBound = of.bound / part
				}
				return kind
			}
		}
		wider.Store(of.wider)
		values := url.Values{"q": {query}, "limit": {"20"}}
		if project != "" {
			values.Set("project", project)
		}
		if len(kinds) > 0 {
			values["kind"] = kinds
		}
		request := apitest.SearchAs("/api/v2/search-results?"+values.Encode(), "alice", "measure")
		if of.on {
			request.Header.Set(searchkit.MeaningVectorArmsHeader, "on")
		}
		if of.all {
			request.Header.Set(searchkit.MeaningVectorArmsHeader, "all")
		}
		if of.exact > 0 {
			request.Header.Set(searchkit.MeaningExactRowsHeader, fmt.Sprint(of.exact))
		}
		started := time.Now()
		response := apitest.ServeSearch(w.handler, request)
		elapsed := time.Since(started)
		if response.Code != http.StatusOK {
			t.Logf("DIFFER BROKEN %s: %d %s", of.name, response.Code, response.Body.String())
			wholeBroken[of.name] = true
			return wholeAnswer{}, elapsed
		}
		var answer wholeAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v: %s", of.name, err, response.Body.String())
		}
		return answer, elapsed
	}
	took, order, named := map[string][]float64{}, []string{}, map[string]string{}
	add := func(name string, value float64) {
		if took[name] == nil {
			order = append(order, name)
		}
		took[name] = append(took[name], value)
	}
	differ := 0
	searched := 0
	print := func(scope string) {
		t.Helper()
		slices.Sort(order)
		for _, name := range order {
			if !strings.HasPrefix(name, scope+" ") {
				continue
			}
			values, sum := took[name], 0.0
			for _, value := range values {
				sum += value
			}
			sorted := slices.Sorted(slices.Values(values))
			t.Logf(label+" %-64s mean %8.1f, median %8.1f, p95 %8.1f of %d", name, sum/float64(len(values)), sorted[len(sorted)/2], sorted[len(sorted)*95/100], len(values))
		}
	}
	for _, search := range []struct {
		scope, project string
		kinds          []string
	}{{"all", "", nil}, {"one", "VMOREA", nil}} {
		scope, project, kinds := search.scope, search.project, search.kinds
		var warmed time.Time
		for n, query := range queries {
			if n == warm {
				if err := watch.QueryRow(ctx, `select clock_timestamp()`).Scan(&warmed); err != nil {
					t.Fatal(err)
				}
			}
			answers := map[string][]string{}
			for turn := range wholeForms {
				form := (n + turn) % len(wholeForms)
				name := scope + " " + wholeForms[form].name
				if wholeBroken[wholeForms[form].name] {
					continue
				}
				for _, inline := range []bool{false, true} {
					tracer.mu.Lock()
					tracer.took, tracer.parts = 0, map[string]time.Duration{}
					tracer.mu.Unlock()
					before := number(cpuSQL)
					counting.Lock()
					if counter = nil; n >= warm && !inline {
						counter = items
					}
					counting.Unlock()
					answer, elapsed := serve(form, project, kinds, query, inline)
					if wholeBroken[wholeForms[form].name] {
						break
					}
					tracer.mu.Lock()
					work, parts := tracer.took, tracer.parts
					tracer.mu.Unlock()
					api.ServerDetachedForTest(w.served).Wait()
					cpu := number(cpuSQL) - before
					counting.Lock()
					for item, count := range items {
						add(name+" item "+item, float64(count))
					}
					clear(items)
					counting.Unlock()
					if mark := string(answer.Degraded); mark != "" && mark != "null" && mark != `""` {
						t.Errorf("DIFFER %s %q is marked %s", name, query, mark)
					}
					if len(answer.Items) == 0 {
						t.Errorf("DIFFER %s %q finds nothing", name, query)
					}
					if !inline {
						for _, item := range answer.Items {
							answers[wholeForms[form].name] = append(answers[wholeForms[form].name], string(item))
						}
					}
					switch {
					case n < warm:
					case inline:
						add(name+" one connection: processor", cpu)
						add(name+" one connection: work", float64(work.Microseconds())/1000)
						for part, took := range parts {
							if took >= time.Millisecond {
								add(name+" part "+part, float64(took.Microseconds())/1000)
							}
						}
					default:
						add(name+" elapsed", float64(elapsed.Microseconds())/1000)
						add(name+" processor", cpu)
						named[answer.SearchID] = name
					}
				}
			}
			for form, of := range wholeForms[1:] {
				first := wholeForms[1+slices.IndexFunc(wholeForms[1:], func(other wholeForm) bool { return other.wider == of.wider })]
				if first.name == of.name || wholeBroken[of.name] || wholeBroken[first.name] {
					continue
				}
				searched++
				if !slices.Equal(answers[of.name], answers[first.name]) {
					differ++
					t.Logf("DIFFER %s search %q: %s (form %d) answers other results than %s", scope, query, of.name, form, first.name)
					got, want := answers[of.name], answers[first.name]
					for at := range min(len(got), len(want)) {
						if got[at] != want[at] {
							t.Logf("DIFFER at %d of %d and %d: %.150s, want %.150s", at, len(got), len(want), got[at], want[at])
							break
						}
					}
				}
			}
		}
		var open, late int
		if err := watch.QueryRow(ctx, `select count(*), count(*) filter (where backend_start > $1) from pg_stat_activity where datname = current_database() and backend_type = 'client backend'`, warmed).Scan(&open, &late); err != nil {
			t.Fatal(err)
		}
		t.Logf(label+" %s: %d warm-up searches of each form, as many on one connection; %d connections, %d of them opened while the searches counted", scope, warm, open, late)
		for form, of := range wholeForms {
			if wholeBroken[of.name] {
				continue
			}
			time.Sleep(rest)
			before := number(`select (blks_hit + blks_read)::float8 from pg_stat_database where datname = current_database()`)
			for _, query := range queries[warm : warm+counted/2] {
				serve(form, project, kinds, query, false)
				api.ServerDetachedForTest(w.served).Wait()
			}
			time.Sleep(rest)
			add(scope+" "+of.name+" pages", (number(`select (blks_hit + blks_read)::float8 from pg_stat_database where datname = current_database()`)-before)/float64(counted/2))
		}
		print(scope)
	}
	for _, record := range testserver.SearchRecordsWhere(t, w.database, "true") {
		if name, ok := named[record.ID]; ok {
			for _, step := range record.Steps {
				add(name+" step "+step.Name, float64(step.US)/1000)
			}
		}
	}
	t.Logf(label+" searches whose first page differs from that of the form before step 1: %d of %d", differ, searched)
	for _, scope := range []string{"two-kinds-all", "two-kinds-one", "all", "one"} {
		for _, name := range slices.Clone(order) {
			if !strings.Contains(name, " step ") {
				order = slices.DeleteFunc(order, func(other string) bool { return other == name })
			}
		}
		print(scope)
	}
}

var wholeEmbedding = strings.NewReplacer("coalesce(v.item_vector, v.embedding)", "v.embedding", "coalesce(m.item_vector, m.embedding)", "m.embedding")
