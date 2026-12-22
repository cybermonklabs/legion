package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The settings of TestExactMeaningReadsCostOnASyntheticCorpus: the empty database it builds the
// corpus in (or times a corpus an earlier run built), the scale of production's counts it builds
// at, and how many timed runs each read takes after one untimed warm run.
const (
	exactReadCostURLEnv   = "DISPATCH_EXACT_READ_COST_URL"
	exactReadCostScaleEnv = "DISPATCH_EXACT_READ_COST_SCALE"
	exactReadCostRunsEnv  = "DISPATCH_EXACT_READ_COST_RUNS"
	// exactReadCostExplainEnv is how many times the newest-event message read of the largest
	// project is explained (EXPLAIN ANALYZE, BUFFERS) under each plan cache mode; 0 explains none.
	exactReadCostExplainEnv = "DISPATCH_EXACT_READ_COST_EXPLAIN"
	// exactReadCostWalkEnv, where set, then times the reads' walked forms too (measureWalkedReads).
	exactReadCostWalkEnv = "DISPATCH_EXACT_READ_COST_WALK"
	exactReadCostQuery   = "wibbleflorp"
)

// exactReadTiming is one read's timed runs, with the status and degraded mark of each run, and the
// server's CPU for one run where the test can read it (postgresCPU).
type exactReadTiming struct {
	name    string
	took    []time.Duration
	answers map[string]int
	cpu     time.Duration
	cpuRead bool
}

// percentile is the nearest-rank percentile p of the timed runs.
func (r exactReadTiming) percentile(p float64) time.Duration {
	sorted := slices.Sorted(slices.Values(r.took))
	at := max(0, int(float64(len(sorted))*p+0.999999)-1)
	return sorted[min(at, len(sorted)-1)]
}

// postgresCPU is the CPU time of the server whose processes /proc shows this test, named postgres:
// each one's own user and system time, and the time of its children it has reaped, so a parallel
// worker that ended between two reads still counts, in the postmaster that started it. A
// measurement Job's server runs in the test's own container, so the difference across a read's
// timed runs is the server's CPU for them. It answers false where /proc shows no such process, as
// for a server in another container.
func postgresCPU() (time.Duration, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, false
	}
	var ticks int64
	found := false
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		stat := string(raw)
		open, close := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
		if open < 0 || close < open || stat[open+1:close] != "postgres" {
			continue
		}
		// After the command come the state (field 3) and on, so utime, stime, cutime and cstime,
		// fields 14 to 17 of proc(5), are the 12th to the 15th here.
		fields := strings.Fields(stat[close+1:])
		if len(fields) < 15 {
			continue
		}
		for _, field := range fields[11:15] {
			value, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				continue
			}
			ticks += value
		}
		found = true
	}
	// Linux counts all four in USER_HZ, 100 a second.
	return time.Duration(ticks) * 10 * time.Millisecond, found
}

// TestExactMeaningReadsCostOnASyntheticCorpus times the meaning reads that read exactly at
// production's bound wherever a project holds few copies of a kind: the issue, ask and message arms
// of a search of the present and at a past time, and the related-item check's cross-project leg
// (relatedOtherProjectsSQL), at production's counts times DISPATCH_EXACT_READ_COST_SCALE, on the
// synthetic corpus TestAsOfMeaningCostOnASyntheticCorpus builds (buildAsOfSyntheticCorpus), whose
// query shares no lexeme with the corpus, so a search's time is its meaning arms'. Each read is the
// one the server makes, walking a project's partition above store.MeaningVectorExactWindows copies
// of a kind. Each arm runs alone (its kind named), of every project and of the project with the
// most issues, at the present, at the plan's two cuts (asOfCostCuts) and at the corpus's newest
// event; the leg runs for a check of the project with the most issues and of the one with the
// fewest, for a reader of every project. Each read runs once untimed, then
// DISPATCH_EXACT_READ_COST_RUNS times (default 50), and the test prints each read's p50, p95, p99
// and maximum, the server's CPU for one run (postgresCPU), the statuses its runs answered, and the
// corpus's sizes. Where DISPATCH_EXACT_READ_COST_EXPLAIN is above 0, it then explains the
// newest-event message read of the largest project that many times under each plan cache mode
// (explainExactRead). Where DISPATCH_EXACT_READ_COST_WALK is set, it measures those reads and the
// same arms of a search of the present walked beside read exactly (measureWalkedReads).
//
// It is an opt-in measurement, run as TestAsOfMeaningCostOnASyntheticCorpus is: the variable
// DISPATCH_EXACT_READ_COST_URL names an empty database on a server with pgvector, which only this
// test reads; CI never sets it, and it fails no bound.
func TestExactMeaningReadsCostOnASyntheticCorpus(t *testing.T) {
	// Not parallel: it times reads with a wall clock, and the cores and Postgres's shared buffers are
	// the whole process's and server's, which the package's parallel tests would share.
	databaseURL := os.Getenv(exactReadCostURLEnv)
	if databaseURL == "" {
		t.Skip(exactReadCostURLEnv + " must name an empty database on a server with pgvector; the test builds a synthetic corpus " +
			"at production's counts there and times the exact meaning reads on it")
	}
	scale := asOfSyntheticSetting(t, exactReadCostScaleEnv, 1.0, func(value string) (float64, error) { return strconv.ParseFloat(value, 64) })
	runs := asOfSyntheticSetting(t, exactReadCostRunsEnv, 50, strconv.Atoi)
	explains := asOfSyntheticSetting(t, exactReadCostExplainEnv, 0, strconv.Atoi)
	if scale <= 0 || runs <= 0 {
		t.Fatalf("%s and %s must be above 0 (they are %v and %d)", exactReadCostScaleEnv, exactReadCostRunsEnv, scale, runs)
	}
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the synthetic corpus's database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database = storetest.Reopened(t, database, asOfJITOff)
	if err := asOfSyntheticCheckQueries(ctx, database, []string{exactReadCostQuery}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the synthetic corpus's database: %v", err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		t.Fatalf("retire the retired indexes of the synthetic corpus's database: %v", err)
	}
	steps := []string{fmt.Sprintf("migration and retirement %v", time.Since(started).Round(time.Millisecond))}
	var embedded bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from public.embeddings)`).Scan(&embedded); err != nil {
		t.Fatalf("read whether the database holds the synthetic corpus: %v", err)
	}
	if !embedded {
		counts := asOfProductionCounts.scaled(scale)
		t.Logf("building the synthetic corpus at scale %v: %+v", scale, counts)
		memory := cmp.Or(os.Getenv(asOfSyntheticMemoryEnv), "1GB")
		workers := asOfSyntheticSetting(t, asOfSyntheticWorkersEnv, 2, strconv.Atoi)
		steps = append(steps, buildAsOfSyntheticCorpus(t, database, counts, memory, workers)...)
	}
	steps = append(steps, fillAsOfSearchItems(t, database).steps...)
	t.Logf("steps: %s", strings.Join(steps, "; "))

	tracer := &walkTwinTracer{}
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: tracer,
		embedder: asOfSyntheticEmbedder([]string{exactReadCostQuery})})
	var largest, smallest string
	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `
		select (select project_key from issues group by project_key order by count(*) desc, project_key limit 1),
		       (select project_key from issues group by project_key order by count(*), project_key limit 1),
		       (select max(created_at) from events)`).Scan(&largest, &smallest, &newest); err != nil {
		t.Fatalf("read the corpus's largest and smallest projects and its newest event: %v", err)
	}
	cuts := append(asOfCostFixedCuts(t), asof.CutAt(newest))

	var timings []exactReadTiming
	measure := func(name string, read func() string) {
		timing := exactReadTiming{name: name, answers: map[string]int{}}
		read()
		before, readBefore := postgresCPU()
		for range runs {
			at := time.Now()
			answer := read()
			timing.took = append(timing.took, time.Since(at))
			timing.answers[answer]++
		}
		if after, readAfter := postgresCPU(); readBefore && readAfter {
			timing.cpu, timing.cpuRead = (after-before)/time.Duration(runs), true
		}
		timings = append(timings, timing)
		t.Logf("timed %s: p50 %v, p95 %v, p99 %v, server CPU a run %v", name, timing.percentile(0.50), timing.percentile(0.95),
			timing.percentile(0.99), timing.cpu)
	}
	searchRead := func(target string) func() string {
		return func() string {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, asOfCostReader)
			if response.Code != http.StatusOK {
				return strconv.Itoa(response.Code)
			}
			found := decodeBody[displaymodel.SearchResponse](t, response)
			return fmt.Sprintf("200 degraded=%q", found.Degraded)
		}
	}
	var armReads []walkedArmRead
	armRead := func(name, target, kind, arm, project string) {
		parameters := searchParameters{kinds: searchNoKind &^ (1 << searchKindByName[kind]), project: project, viewer: everyProjectViewer}
		armReads = append(armReads, walkedArmRead{name: name, target: target, kind: kind, arm: arm, parameters: parameters})
	}
	for _, kind := range []string{"issue", "ask", "message"} {
		for _, project := range []string{"", largest} {
			target := "/api/v1/search/results?" + url.Values{"q": {exactReadCostQuery}, "kind": {kind}, "limit": {strconv.Itoa(searchDefaultLimit)}}.Encode()
			form := "every project"
			if project != "" {
				target += "&project=" + project
				form = "project " + project
			}
			name := fmt.Sprintf("the %s arm of the present, %s", kind, form)
			armRead(name, target, kind, "meaning_"+kind, project)
			measure(name, searchRead(target))
		}
	}
	for _, cut := range cuts {
		for _, kind := range []string{"issue", "ask", "message"} {
			for _, project := range []string{"", largest} {
				target := "/api/v1/search/results?" + url.Values{"q": {exactReadCostQuery}, "kind": {kind}, "limit": {strconv.Itoa(searchDefaultLimit)}}.Encode()
				form := "every project"
				if project != "" {
					target += "&project=" + project
					form = "project " + project
				}
				target = withAsOf(t, target, cut)
				name := fmt.Sprintf("the %s arm at %s, %s", kind, cut, form)
				armRead(name, target, kind, cutArmNames[kind], project)
				measure(name, searchRead(target))
			}
		}
	}
	vector := asOfSyntheticQueryVector(exactReadCostQuery)
	for _, project := range []string{largest, smallest} {
		measure("the cross-project leg of a check of "+project, func() string {
			results, err := served.relatedOtherProjects(ctx, vector, project, deps.Embedder.Identity(), everyProjectViewer)
			if err != nil {
				return "error " + err.Error()
			}
			return fmt.Sprintf("answered, any offer %t", len(results) > 0)
		})
	}
	if explains > 0 {
		target := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {exactReadCostQuery}, "kind": {"message"},
			"limit": {strconv.Itoa(searchDefaultLimit)}}.Encode()+"&project="+largest, cuts[len(cuts)-1])
		tracer.take()
		if response := dispatchRequest(t, handler, http.MethodGet, target, nil, asOfCostReader); response.Code != http.StatusOK {
			t.Fatalf("the newest-event message read of %s answered %d: %s", largest, response.Code, response.Body.String())
		}
		sent := tracer.take()
		if len(sent) == 0 {
			t.Fatalf("the newest-event message read of %s sent no meaning statement", largest)
		}
		explainExactRead(t, ctx, served, fmt.Sprintf("the message arm at %s, project %s", cuts[len(cuts)-1], largest), sent[len(sent)-1], explains)
	}
	if os.Getenv(exactReadCostWalkEnv) != "" {
		legs := []walkedLegRead{
			{name: "the cross-project leg of a check of " + largest, project: largest},
			{name: "the cross-project leg of a check of " + smallest, project: smallest},
		}
		measureWalkedReads(t, ctx, database, handler, served, tracer, armReads, legs, vector, deps.Embedder.Identity(), runs)
	}

	var table strings.Builder
	writer := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintf(writer, "read\truns\tp50\tp95\tp99\tmax\tserver CPU a run\tanswers\n")
	for _, timing := range timings {
		answers := make([]string, 0, len(timing.answers))
		for answer, count := range timing.answers {
			answers = append(answers, fmt.Sprintf("%s x%d", answer, count))
		}
		slices.Sort(answers)
		cpu := "unread"
		if timing.cpuRead {
			cpu = timing.cpu.Round(time.Millisecond).String()
		}
		fmt.Fprintf(writer, "%s\t%d\t%v\t%v\t%v\t%v\t%s\t%s\n", timing.name, len(timing.took),
			timing.percentile(0.50).Round(time.Millisecond), timing.percentile(0.95).Round(time.Millisecond),
			timing.percentile(0.99).Round(time.Millisecond), timing.percentile(1).Round(time.Millisecond), cpu, strings.Join(answers, ", "))
	}
	_ = writer.Flush()
	t.Logf("scale %v, %d timed runs each, the largest project %s, the smallest %s:\n%s", scale, runs, largest, smallest, table.String())
	t.Logf("sizes:\n%s%s", asOfCorpusSizes(t, database), asOfSizes(t, database, `
		select 'the database (pg_database_size)', pg_database_size(current_database()), 0
		union all
		select 'embeddings, its indexes and its TOAST (pg_total_relation_size)', pg_total_relation_size('public.embeddings'), 1
		union all
		select 'meaning_vectors and its partitions (pg_total_relation_size)', coalesce(sum(pg_total_relation_size(inhrelid)), 0)::bigint, 2
		  from pg_inherits where inhparent = 'public.meaning_vectors'::regclass
		order by 3, 1`))
	var issues, asks, messages int64
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where kind = 'issue'), count(*) filter (where kind = 'ask_part'),
		count(*) filter (where kind = 'message_block') from public.embeddings where embedding is not null`).Scan(&issues, &asks, &messages); err != nil {
		t.Fatalf("count the windows the exact reads read: %v", err)
	}
	t.Logf("windows with a vector: %d issue, %d ask_part, %d message_block", issues, asks, messages)
}

// explainExactRead explains statement, the meaning statement a read sent, n times under each plan
// cache mode a server's prepared statement can run under: a custom plan, as the first five
// executions of a prepared statement take, and the generic plan a later one can switch to. It
// prepares the statement on one connection as the server's pool does, explains each EXECUTE of it
// with ANALYZE and BUFFERS in a read transaction under the meaning scan's settings, and logs each
// mode's execution times and its fastest and slowest plans with their buffers.
func explainExactRead(t *testing.T, ctx context.Context, served *server, name string, statement explaintest.Statement, n int) {
	t.Helper()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		tx, err := served.beginSearchScan(ctx, searchMeaningScan, time.Minute)
		if err != nil {
			t.Fatalf("begin the explained read's transaction: %v", err)
		}
		// The prepared statement is the session's, so each mode prepares its own; EXECUTE binds
		// the read's arguments at the types PREPARE inferred, as the server's prepared statement does.
		prepared := "exact_read_" + mode
		if _, err := tx.Exec(ctx, "prepare "+prepared+" as "+statement.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("prepare the explained read: %v", err)
		}
		var types []string
		if err := tx.QueryRow(ctx, `select parameter_types::text[] from pg_prepared_statements where name = $1`, prepared).Scan(&types); err != nil {
			t.Fatalf("read the explained read's parameter types: %v", err)
		}
		// A statement the pool bound to a cut was sent with pgx.QueryExecModeCacheDescribe before
		// its arguments (store's boundArgs), which the tracer records with them.
		recorded := statement.Args
		if _, mode := recorded[0].(pgx.QueryExecMode); mode {
			recorded = recorded[1:]
		}
		if len(types) != len(recorded) {
			t.Fatalf("the explained read takes %d parameters and was sent %d", len(types), len(recorded))
		}
		// Postgres answers EXPLAIN EXECUTE as a statement of no parameters, so the arguments go as
		// literals (the simple protocol), each cast to the type PREPARE inferred; that protocol
		// writes []byte as bytea, so the viewer's JSON goes as text.
		arguments := []any{pgx.QueryExecModeSimpleProtocol}
		for _, argument := range recorded {
			if encoded, ok := argument.([]byte); ok {
				argument = string(encoded)
			}
			arguments = append(arguments, argument)
		}
		placeholders := make([]string, len(types))
		for at, name := range types {
			placeholders[at] = "$" + strconv.Itoa(at+1) + "::" + name
		}
		execute := "explain (analyze, buffers, format json) execute " + prepared + "(" + strings.Join(placeholders, ", ") + ")"
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode); err != nil {
			t.Fatalf("set plan_cache_mode: %v", err)
		}
		type explained struct {
			took float64
			plan json.RawMessage
		}
		var runs []explained
		for range n {
			var plan json.RawMessage
			if err := tx.QueryRow(ctx, execute, arguments...).Scan(&plan); err != nil {
				t.Fatalf("explain the read under %s: %v", mode, err)
			}
			var root []struct {
				Execution float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(plan, &root); err != nil || len(root) != 1 {
				t.Fatalf("decode the explained plan (%v): %s", err, plan)
			}
			runs = append(runs, explained{took: root[0].Execution, plan: plan})
		}
		// The prepared statement is the connection's and outlives the transaction.
		if _, err := tx.Exec(ctx, "deallocate "+prepared); err != nil {
			t.Fatalf("deallocate the explained read: %v", err)
		}
		_ = tx.Rollback(context.WithoutCancel(ctx))
		times := make([]string, len(runs))
		for at, run := range runs {
			times[at] = strconv.FormatFloat(run.took, 'f', 0, 64)
		}
		fastest := slices.MinFunc(runs, func(a, b explained) int { return cmp.Compare(a.took, b.took) })
		slowest := slices.MaxFunc(runs, func(a, b explained) int { return cmp.Compare(a.took, b.took) })
		t.Logf("explained %s under %s, %d runs, execution ms in run order: %s", name, mode, n, strings.Join(times, " "))
		t.Logf("fastest under %s (%.0f ms):\n%s\n%s", mode, fastest.took, explaintest.Outline(t, explaintest.OnePlan(t, fastest.plan)), fastest.plan)
		t.Logf("slowest under %s (%.0f ms):\n%s\n%s", mode, slowest.took, explaintest.Outline(t, explaintest.OnePlan(t, slowest.plan)), slowest.plan)
	}
}
