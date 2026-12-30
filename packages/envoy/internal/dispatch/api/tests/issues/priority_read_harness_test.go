//go:build !race && testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type prioritiesReadForm struct {
	name, called string
	summary      bool
}

func storedPrioritiesText(summary bool) string {
	if summary {
		return api.PrioritySummaryQueryForTest
	}
	return api.PriorityReadQueryForTest
}

func readStoredPriorities(t *testing.T, reader http.Handler, trace *testserver.SpeedTrace, target string, summary bool) []byte {
	t.Helper()
	trace.Take()
	response := testserver.ListRead(t, reader, target, apitest.ListReadOptions{Counted: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	statements, _ := trace.Take()
	if len(statements) == 0 || statements[len(statements)-1].Sql != storedPrioritiesText(summary) {
		t.Fatalf("read %s did not end with its statement over the stored membership, of the %d the trace saw", target, len(statements))
	}
	return response.Body.Bytes()
}

var prioritiesReadForms = []prioritiesReadForm{
	{name: "full", called: "the full read"},
	{name: "summary", called: "the summary", summary: true},
}

func (f prioritiesReadForm) Target(projects []string) string {
	values := url.Values{}
	for _, project := range projects {
		values.Add("project", project)
	}
	if f.summary {
		values.Set("summary", "true")
	}
	if encoded := values.Encode(); encoded != "" {
		return "/api/v1/priorities?" + encoded
	}
	return "/api/v1/priorities"
}

type prioritiesReadPlan struct {
	name, mode, called string
}

var prioritiesReadPlans = []prioritiesReadPlan{
	{name: "generic", mode: "force_generic_plan", called: "the generic plan"},
	{name: "custom", mode: "force_custom_plan", called: "the plan made for its values"},
}

const prioritiesReadWarmReads = 10

type prioritiesReadServer struct {
	plan    prioritiesReadPlan
	handler http.Handler
	server  *api.ServerForTest
	store   *store.Store
	trace   *testserver.SpeedTrace
	calls   map[int64]int64
}

func newPrioritiesReadServer(t *testing.T, database *store.Store, plan prioritiesReadPlan) prioritiesReadServer {
	t.Helper()
	held := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.MaxConnLifetime, config.MaxConnIdleTime = 24*time.Hour, 24*time.Hour
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = plan.mode
		config.ConnConfig.RuntimeParams["pg_stat_statements.track_planning"] = "on"
	})
	trace := &testserver.SpeedTrace{}
	handler, served, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: held, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
	ctx, requests := testserver.AsRequest(server), api.ServerDepsForTest(server).Store.Pool
	requireReadCorpusJITOff(t, ctx, requests, "the one connection the reads under "+plan.called+" run on")
	var mode string
	if err := requests.QueryRow(ctx, "show plan_cache_mode").Scan(&mode); err != nil {
		t.Fatalf("show plan_cache_mode on the connection of %s: %v", plan.called, err)
	}
	if mode != plan.mode {
		t.Fatalf("the connection of %s runs plan_cache_mode = %s, want %s", plan.called, mode, plan.mode)
	}
	return prioritiesReadServer{plan: plan, handler: handler, server: server, store: served, trace: trace, calls: map[int64]int64{}}
}

func (s prioritiesReadServer) counted(t *testing.T, target string) (*httptest.ResponseRecorder, []apitest.SpeedStatement, int) {
	t.Helper()
	s.trace.Take()
	response := testserver.ListRead(t, s.handler, target, apitest.ListReadOptions{Counted: true, Trees: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, s.plan.called, response.Code, response.Body.String())
	}
	sent, roundTrips := s.trace.Take()
	if len(sent) == 0 {
		t.Fatalf("read %s under %s: the trace saw no statement, so nothing would be read of it", target, s.plan.called)
	}
	return response, sent, roundTrips
}

func (s prioritiesReadServer) Read(t *testing.T, target string) time.Duration {
	t.Helper()
	began := time.Now()
	response := testserver.ListRead(t, s.handler, target, apitest.ListReadOptions{Trees: true})
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s under %s: status=%d body=%.300s", target, s.plan.called, response.Code, response.Body.String())
	}
	return took
}

func (s prioritiesReadServer) warm(t *testing.T, target string) (*httptest.ResponseRecorder, prioritiesRequest) {
	t.Helper()
	clear(s.calls)
	for id, calls := range prioritiesReadCalls(t, s.store) {
		s.calls[id] = calls
	}
	s.Read(t, target)
	response, sent, roundTrips := s.counted(t, target)
	for range prioritiesReadWarmReads - 1 {
		s.Read(t, target)
	}
	return response, newPrioritiesRequest(t, sent, roundTrips)
}

type prioritiesRequest struct {
	sent       []prioritiesReadStatement
	own        []prioritiesReadStatement
	resolve    prioritiesReadStatement
	roundTrips int
}

func newPrioritiesRequest(t *testing.T, sent []apitest.SpeedStatement, roundTrips int) prioritiesRequest {
	t.Helper()
	texts := make([]string, len(sent))
	for index, statement := range sent {
		texts[index] = statement.Sql
	}
	apitest.WithoutViewerResolve(t, texts)
	request := prioritiesRequest{sent: prioritiesReadStatements(sent), roundTrips: roundTrips}
	for _, statement := range request.sent {
		if apitest.IsViewerResolve(statement.Sql) {
			request.resolve = statement
			continue
		}
		request.own = append(request.own, statement)
	}
	return request
}

type prioritiesReadStatement struct {
	name string
	apitest.SpeedStatement
}

func prioritiesReadStatements(sent []apitest.SpeedStatement) []prioritiesReadStatement {
	named := make([]prioritiesReadStatement, 0, len(sent))
	own := 0
	for place, statement := range sent {
		name := fmt.Sprintf("statement %d", place+1)
		switch {
		case apitest.IsViewerResolve(statement.Sql):
			name = "the sight gate's resolve of what the caller sees (access.Resolve)"
		case statement.Sql == api.PriorityReadQueryForTest:
			name = "the full statement"
		case statement.Sql == api.PrioritySummaryQueryForTest:
			name = "the summary statement"
		case own == 0 && strings.Contains(statement.Sql, "from priority_nodes"):
			name = "the live priorities"
		}
		if !apitest.IsViewerResolve(statement.Sql) {
			own++
		}
		named = append(named, prioritiesReadStatement{name: name, SpeedStatement: statement})
	}
	return named
}

func (s prioritiesReadServer) requirePlansRun(t *testing.T, statements []prioritiesReadStatement, runs int) {
	t.Helper()
	ctx := testserver.AsRequest(s.server)
	for _, statement := range statements {
		var generic, custom int64
		var parameters int
		err := api.ServerDepsForTest(s.server).Store.Pool.QueryRow(ctx,
			`select generic_plans, custom_plans, cardinality(parameter_types) from pg_prepared_statements where statement = $1`,
			statement.Sql).Scan(&generic, &custom, &parameters)
		if errors.Is(err, pgx.ErrNoRows) {
			s.requireUnnamedPlansRun(t, statement, runs)
			continue
		}
		if err != nil {
			t.Fatalf("read how the connection of %s planned %s: %v", s.plan.called, statement.name, err)
		}
		ran, other := custom, generic
		if s.plan.mode == "force_generic_plan" {
			ran, other = generic, custom
		}
		if parameters == 0 || ran < int64(runs) || other != 0 {
			t.Fatalf("the connection of %s ran %s (%d parameters) under %d generic and %d custom plans, want all of at least %d runs under %s: the reads were not all on that connection under that plan",
				s.plan.called, statement.name, parameters, generic, custom, runs, s.plan.called)
		}
	}
}

func (s prioritiesReadServer) requireUnnamedPlansRun(t *testing.T, statement prioritiesReadStatement, runs int) {
	t.Helper()
	if len(statement.Arguments) == 0 {
		t.Fatalf("the connection of %s holds no prepared statement of %s, which the read sent with no value bound, so plan_cache_mode does not decide its plan", s.plan.called, statement.name)
	}
	var mode string
	if err := api.ServerDepsForTest(s.server).Store.Pool.QueryRow(testserver.AsRequest(s.server), "show plan_cache_mode").Scan(&mode); err != nil || mode != s.plan.mode {
		t.Fatalf("the connection of %s ran %s unnamed under plan_cache_mode %q (%v), want %s", s.plan.called, statement.name, mode, err, s.plan.mode)
	}
	ids := prioritiesReadQueryIDs(t, s.store, []prioritiesReadStatement{statement})
	if calls := prioritiesReadStatementTimes(t, s.store, ids)[ids[0]].calls - s.calls[ids[0]]; calls < int64(runs) {
		t.Fatalf("the connection of %s ran %s unnamed %d times since its first read, want at least %d: the read did not send it every time, or its runs count under another query id than EXPLAIN names", s.plan.called, statement.name, calls, runs)
	}
}

type prioritiesStatementPlan struct {
	milliseconds, planning float64
	hit, read              float64
	walks                  int
	walkMilliseconds       float64
	walkBuffers            float64
	eventProbes            float64
	parts                  []prioritiesPlanPart
	indexOnlyScans         []prioritiesIndexOnlyScan
	text                   string
}

type prioritiesPlanPart struct {
	name, node            string
	loops                 float64
	milliseconds, buffers float64
}

type prioritiesIndexOnlyScan struct {
	part, index string
	heapFetches int64
}

func (p prioritiesStatementPlan) partsRead() string {
	if len(p.parts) == 0 {
		return "no subplan"
	}
	described := make([]string, 0, len(p.parts))
	for _, part := range p.parts {
		described = append(described, fmt.Sprintf("%s (%s, %.0f loops) %.1f ms, %.0f shared buffers",
			part.name, part.node, part.loops, part.milliseconds, part.buffers))
	}
	return strings.Join(described, "; ")
}

func (p prioritiesStatementPlan) buffers() float64 { return p.hit + p.read }

func (p prioritiesStatementPlan) walk() string {
	if p.walks == 0 {
		return "the statement holds no walk"
	}
	return fmt.Sprintf("%d walk of %.1f ms (%.0f%% of %.1f) and %.0f shared buffers (%.0f%% of %.0f)",
		p.walks, p.walkMilliseconds, percentOf(p.walkMilliseconds, p.milliseconds), p.milliseconds,
		p.walkBuffers, percentOf(p.walkBuffers, p.buffers()), p.buffers())
}

func percentOf(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * part / whole
}

func (s prioritiesReadServer) explain(t *testing.T, statement prioritiesReadStatement) prioritiesStatementPlan {
	t.Helper()
	ctx := context.Background()
	tx, err := beginAsRequest(s.server)
	if err != nil {
		t.Fatalf("begin on the connection of %s: %v", s.plan.called, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "prepare priorities_read_statement as "+statement.Sql); err != nil {
		t.Fatalf("prepare %s: %v", statement.name, err)
	}
	defer func() {
		if _, err := tx.Exec(ctx, "deallocate priorities_read_statement"); err != nil {
			t.Errorf("deallocate %s: %v", statement.name, err)
		}
	}()
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) execute priorities_read_statement"+speedLiterals(t, statement.Arguments)).Scan(&raw); err != nil {
		t.Fatalf("explain %s under %s: %v", statement.name, s.plan.called, err)
	}
	var plans []struct {
		Plan          prioritiesPlanNode `json:"Plan"`
		Planning      float64            `json:"Planning Time"`
		ExecutionTime float64            `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan of %s under %s: %d plans, %v", statement.name, s.plan.called, len(plans), err)
	}
	top := plans[0].Plan
	reading := prioritiesStatementPlan{
		milliseconds: plans[0].ExecutionTime, planning: plans[0].Planning,
		hit: top.SharedHitBlocks, read: top.SharedReadBlocks,
	}
	var visit func(node prioritiesPlanNode, part string)
	visit = func(node prioritiesPlanNode, part string) {
		if node.SubplanName == newestEventWalkCTE {
			reading.walks++
			reading.walkMilliseconds += node.TotalTime * node.Loops
			reading.walkBuffers += node.SharedHitBlocks + node.SharedReadBlocks
		}
		if node.SubplanName != "" {
			part = node.SubplanName
			reading.parts = append(reading.parts, prioritiesPlanPart{
				name: node.SubplanName, node: node.NodeType, loops: node.Loops,
				milliseconds: node.TotalTime * node.Loops, buffers: node.SharedHitBlocks + node.SharedReadBlocks,
			})
		}
		if node.IndexName == newestEventIndex {
			reading.eventProbes += node.Loops
		}
		if node.NodeType == "Index Only Scan" {
			reading.indexOnlyScans = append(reading.indexOnlyScans, prioritiesIndexOnlyScan{
				part: part, index: node.IndexName, heapFetches: node.HeapFetches,
			})
		}
		for _, child := range node.Plans {
			visit(child, part)
		}
	}
	visit(top, statement.name)
	var text strings.Builder
	top.render(&text, 0)
	reading.text = text.String()
	if reading.buffers() == 0 {
		t.Fatalf("the plan of %s under %s reads no shared buffer: the plan was not read, so nothing was measured:\n%s", statement.name, s.plan.called, reading.text)
	}
	return reading
}

type prioritiesPlanNode struct {
	NodeType         string               `json:"Node Type"`
	Strategy         string               `json:"Strategy"`
	JoinType         string               `json:"Join Type"`
	Relationship     string               `json:"Parent Relationship"`
	SubplanName      string               `json:"Subplan Name"`
	RelationName     string               `json:"Relation Name"`
	Alias            string               `json:"Alias"`
	CTEName          string               `json:"CTE Name"`
	IndexName        string               `json:"Index Name"`
	FunctionName     string               `json:"Function Name"`
	IndexCond        string               `json:"Index Cond"`
	RecheckCond      string               `json:"Recheck Cond"`
	HashCond         string               `json:"Hash Cond"`
	MergeCond        string               `json:"Merge Cond"`
	JoinFilter       string               `json:"Join Filter"`
	Filter           string               `json:"Filter"`
	SortMethod       string               `json:"Sort Method"`
	PlanRows         float64              `json:"Plan Rows"`
	StartupTime      float64              `json:"Actual Startup Time"`
	TotalTime        float64              `json:"Actual Total Time"`
	Rows             float64              `json:"Actual Rows"`
	Loops            float64              `json:"Actual Loops"`
	RemovedByFilter  float64              `json:"Rows Removed by Filter"`
	RemovedByJoin    float64              `json:"Rows Removed by Join Filter"`
	SharedHitBlocks  float64              `json:"Shared Hit Blocks"`
	SharedReadBlocks float64              `json:"Shared Read Blocks"`
	HeapFetches      int64                `json:"Heap Fetches"`
	TempReadBlocks   float64              `json:"Temp Read Blocks"`
	TempWritten      float64              `json:"Temp Written Blocks"`
	Plans            []prioritiesPlanNode `json:"Plans"`
}

func (node prioritiesPlanNode) render(to *strings.Builder, depth int) {
	indent := strings.Repeat("  ", depth)
	label := node.NodeType
	if node.Strategy != "" && node.Strategy != "Plain" {
		label = node.Strategy + " " + label
	}
	if node.JoinType != "" && node.JoinType != "Inner" {
		label += " " + node.JoinType
	}
	if node.IndexName != "" {
		label += " using " + node.IndexName
	}
	switch {
	case node.RelationName != "":
		label += " on " + node.RelationName
		if node.Alias != "" && node.Alias != node.RelationName {
			label += " " + node.Alias
		}
	case node.CTEName != "":
		label += " on " + node.CTEName
	case node.FunctionName != "":
		label += " on " + node.FunctionName
	}
	if node.SubplanName != "" {
		label = "[" + node.Relationship + " " + node.SubplanName + "] " + label
	}
	fmt.Fprintf(to, "%s-> %s (est %.0f rows; actual %.3f..%.3f ms, %.0f rows, %.0f loops; shared hit %.0f read %.0f",
		indent, label, node.PlanRows, node.StartupTime, node.TotalTime, node.Rows, node.Loops, node.SharedHitBlocks, node.SharedReadBlocks)
	if node.TempReadBlocks+node.TempWritten > 0 {
		fmt.Fprintf(to, "; temp read %.0f written %.0f", node.TempReadBlocks, node.TempWritten)
	}
	to.WriteString(")")
	for _, condition := range []struct{ name, value string }{
		{"index", node.IndexCond}, {"recheck", node.RecheckCond}, {"hash", node.HashCond}, {"merge", node.MergeCond},
		{"join filter", node.JoinFilter}, {"filter", node.Filter}, {"sort", node.SortMethod},
	} {
		if condition.value != "" {
			fmt.Fprintf(to, " %s: %s", condition.name, condition.value)
		}
	}
	if node.RemovedByFilter+node.RemovedByJoin > 0 {
		fmt.Fprintf(to, " (removed %.0f by filter, %.0f by join filter)", node.RemovedByFilter, node.RemovedByJoin)
	}
	to.WriteString("\n")
	for _, child := range node.Plans {
		child.render(to, depth+1)
	}
}

type prioritiesStatementTime struct {
	calls              int64
	executing, planned float64
}

func requirePgStatStatements(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var libraries string
	if err := database.Pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		t.Fatalf("cannot read pg_stat_statements: the server does not preload it (shared_preload_libraries = %q)", libraries)
	}
	if _, err := database.Pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("cannot read pg_stat_statements: create the extension, which the server preloads: %v", err)
	}
}

func prioritiesReadCalls(t *testing.T, database *store.Store) map[int64]int64 {
	t.Helper()
	requirePgStatStatements(t, database)
	rows, err := database.Pool.Query(context.Background(), `
		select queryid, sum(calls)::bigint
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel and queryid is not null
		group by queryid`)
	if err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	calls := map[int64]int64{}
	for rows.Next() {
		var id, counted int64
		if err := rows.Scan(&id, &counted); err != nil {
			t.Fatalf("read a row of pg_stat_statements: %v", err)
		}
		calls[id] = counted
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_stat_statements: %v", err)
	}
	return calls
}

func prioritiesReadQueryIDs(t *testing.T, database *store.Store, statements []prioritiesReadStatement) []int64 {
	t.Helper()
	ctx := context.Background()
	requirePgStatStatements(t, database)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("cannot read the database's time of the read: take a connection: %v", err)
	}
	defer connection.Release()
	ids := make([]int64, 0, len(statements))
	for _, statement := range statements {
		results, err := connection.Conn().PgConn().Exec(ctx, "explain (generic_plan, verbose, format json) "+statement.Sql).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
			t.Fatalf("cannot read the database's time of %s: explain it for its query id: %d results, %v", statement.name, len(results), err)
		}
		raw := results[0].Rows[0][0]
		var plans []struct {
			QueryID *int64 `json:"Query Identifier"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || plans[0].QueryID == nil {
			t.Fatalf("cannot read the database's time of %s: EXPLAIN (VERBOSE) names no query id for it (%v): %.300s", statement.name, err, raw)
		}
		ids = append(ids, *plans[0].QueryID)
	}
	return ids
}

func prioritiesReadStatementTimes(t *testing.T, database *store.Store, ids []int64) map[int64]prioritiesStatementTime {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select queryid, sum(calls)::bigint, sum(total_exec_time)::float8, sum(total_plan_time)::float8
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel and queryid = any($1::bigint[])
		group by queryid`, ids)
	if err != nil {
		t.Fatalf("cannot read the database's time of the read: read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	times := make(map[int64]prioritiesStatementTime, len(ids))
	for rows.Next() {
		var id int64
		var counted prioritiesStatementTime
		if err := rows.Scan(&id, &counted.calls, &counted.executing, &counted.planned); err != nil {
			t.Fatalf("cannot read the database's time of the read: read a row of pg_stat_statements: %v", err)
		}
		times[id] = counted
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("cannot read the database's time of the read: read pg_stat_statements: %v", err)
	}
	return times
}

func readMilliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func indentPlan(text string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n    ")
}
