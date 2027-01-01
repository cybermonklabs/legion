//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func probeIssuePlanning(t *testing.T, database *store.Store, ordinary http.Handler, target string, cut asof.Cut) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatal(err)
	}
	read := func(handler http.Handler) (string, []string, time.Duration) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
		req.Header.Set(texttrees.Header, "1")
		trace := new(apitest.RequestTrace)
		start := time.Now()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req.WithContext(context.WithValue(issues.WithIssueReadPlanningBaselineProbe(req.Context()), apitest.RequestTraceKey{}, trace)))
		elapsed := time.Since(start)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var sql []string
		for _, statement := range trace.Read() {
			sql = append(sql, statement.Sql)
		}
		return response.Body.String(), sql, elapsed
	}
	want, _, _ := read(ordinary)
	type trial struct {
		name, join, from string
		handler          http.Handler
	}
	trials := []trial{
		{name: "default", join: "8", from: "8"},
		{name: "join-1", join: "1", from: "8"},
		{name: "join-and-from-1", join: "1", from: "1"},
	}
	var wantSQL []string
	var originalArgs *storetest.StatementArgsRecorder
	for i, arm := range trials {
		args := new(storetest.StatementArgsRecorder)
		traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = probeArgsTracer{RequestTracer: apitest.RequestTracer{}, args: args}
			config.ConnConfig.RuntimeParams["pg_stat_statements.track_planning"] = "on"
			config.ConnConfig.RuntimeParams["join_collapse_limit"] = arm.join
			config.ConnConfig.RuntimeParams["from_collapse_limit"] = arm.from
		})
		var join, from string
		if err := traced.Pool.QueryRow(ctx, `select current_setting('join_collapse_limit'), current_setting('from_collapse_limit')`).Scan(&join, &from); err != nil || join != arm.join || from != arm.from {
			t.Fatalf("%s settings: got join=%q and from=%q, err=%v", arm.name, join, from, err)
		}
		if i == 0 {
			const control = `select 7 from (values (314159, 'issue_planner_control')) as control(n, tag) where n > $1 and length(tag) > 3`
			id := issueProbeQueryID(t, database, control)
			before := issueProbeStats(t, database)[id]
			var result int
			if err := traced.Pool.QueryRow(ctx, control, pgx.QueryExecModeExec, int32(250001)).Scan(&result); err != nil || result != 7 {
				t.Fatalf("planner control returned %d, error %v", result, err)
			}
			after := issueProbeStats(t, database)[id]
			if !after.oneCallSince(before) {
				t.Fatalf("planner control query %d failed: before=%+v after=%+v", id, before, after)
			}
			t.Logf("planner control counted one plan and one execution for query %d", id)
		}
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Store: traced, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
		})
		trials[i].handler = handler
		got, sql, _ := read(handler)
		if got != want || len(sql) == 0 {
			t.Fatalf("%s warm-up: body differs or SQL trace empty", arm.name)
		}
		if i == 0 {
			wantSQL = sql
			originalArgs = args
		} else if !slices.Equal(sql, wantSQL) {
			t.Fatalf("%s warm-up: SQL differs across the same issue read (%d vs %d statements)", arm.name, len(sql), len(wantSQL))
		}
	}
	tracked := []struct {
		name, marker string
		id           int64
		sql          string
	}{
		{name: "issue row", marker: "left join projects repo_default"},
		{name: "visible asks", marker: "where a.issue_key = $1 and a.state = $2"},
		{name: "child issues", marker: "where c.key = r.root and c.parent_key = $1"},
	}
	for i, statement := range tracked {
		var matches []string
		for _, sql := range wantSQL {
			if strings.Contains(strings.Join(strings.Fields(sql), " "), statement.marker) {
				matches = append(matches, sql)
			}
		}
		if len(matches) != 1 {
			t.Fatalf("%s: got %d matches for %q among %d traced statements", statement.name, len(matches), statement.marker, len(wantSQL))
		}
		tracked[i].id = issueProbeQueryID(t, database, matches[0])
		tracked[i].sql = matches[0]
	}
	for repeat := range 3 {
		for i := range trials {
			arm := trials[(i+repeat)%len(trials)]
			before := issueProbeStats(t, database)
			got, sql, elapsed := read(arm.handler)
			after := issueProbeStats(t, database)
			if got != want || !slices.Equal(sql, wantSQL) {
				t.Fatalf("%s repeat %d: body or SQL differs from the reference", arm.name, repeat+1)
			}
			t.Logf("planner %s repeat %d: %s wall, %d matching body bytes, %d matching SQL positions", arm.name, repeat+1, elapsed, len(got), len(sql))
			for _, statement := range tracked {
				a, b := after[statement.id], before[statement.id]
				if !a.oneCallSince(b) {
					t.Fatalf("%s repeat %d: %s query %d expected one plan and execution: before=%+v after=%+v", arm.name, repeat+1, statement.name, statement.id, b, a)
				}
				t.Logf("planner %s repeat %d: %s query %d plan_ms=%.3f exec_ms=%.3f blocks=%d", arm.name, repeat+1, statement.name, statement.id, a.plan-b.plan, a.exec-b.exec, a.blocks-b.blocks)
			}
		}
	}
	for _, statement := range tracked {
		var args []any
		found := false
		for _, call := range originalArgs.Matching(statement.sql) {
			if call.SQL == statement.sql {
				args = call.Args
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("did not capture the arguments of %s", statement.name)
		}
		probeIssuePrepared(t, database, cut, statement.name, statement.sql, args)
	}
}

type issueProbeCounters struct {
	calls, plans, blocks int64
	plan, exec           float64
}

func (c issueProbeCounters) oneCallSince(before issueProbeCounters) bool {
	return c.calls-before.calls == 1 && c.plans-before.plans == 1 && c.plan > before.plan && c.exec > before.exec
}

func issueProbeStats(t *testing.T, database *store.Store) map[int64]issueProbeCounters {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select queryid, sum(calls)::bigint, sum(plans)::bigint,
		       sum(total_plan_time), sum(total_exec_time), sum(shared_blks_hit + shared_blks_read)::bigint
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel
		group by queryid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[int64]issueProbeCounters{}
	for rows.Next() {
		var id int64
		var c issueProbeCounters
		if err := rows.Scan(&id, &c.calls, &c.plans, &c.plan, &c.exec, &c.blocks); err != nil {
			t.Fatal(err)
		}
		counts[id] = c
	}
	if err := rows.Err(); err != nil || len(counts) == 0 {
		t.Fatalf("read planner stats: got %d rows, err=%v", len(counts), err)
	}
	return counts
}

func issueProbeQueryID(t *testing.T, database *store.Store, sql string) int64 {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(t.Context(), "explain (generic_plan, verbose, format json) "+sql).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("read the statement's statistics ID: EXPLAIN returned %d results, error %v", len(results), err)
	}
	var explain []struct {
		ID int64 `json:"Query Identifier"`
	}
	if err := json.Unmarshal(results[0].Rows[0][0], &explain); err != nil || len(explain) != 1 || explain[0].ID == 0 {
		t.Fatalf("expected one nonzero query ID from EXPLAIN, got %v (%v)", explain, err)
	}
	return explain[0].ID
}

type probeArgsTracer struct {
	apitest.RequestTracer
	args *storetest.StatementArgsRecorder
}

func (t probeArgsTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.RequestTraceKey{}) != nil {
		t.args.TraceQueryStart(ctx, conn, data)
	}
	return t.RequestTracer.TraceQueryStart(ctx, conn, data)
}

func probeIssuePrepared(t *testing.T, database *store.Store, cut asof.Cut, name, sql string, args []any) {
	t.Helper()
	ctx := t.Context()
	if len(args) > 0 {
		if _, isMode := args[0].(pgx.QueryExecMode); isMode {
			args = args[1:]
		}
	}
	cutExpr := `current_setting('dispatch.prepared_cut')::timestamptz`
	constant := cut.Literal()
	cutSQL := strings.ReplaceAll(sql, constant, cutExpr)
	if cutSQL == sql {
		t.Fatalf("%s did not embed the cut %s", name, constant)
	}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["pg_stat_statements.track_planning"] = "on"
	})
	conn, err := traced.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	type arm struct {
		name, sql, join, from string
		mode                  pgx.QueryExecMode
	}
	arms := []arm{
		{name: "literal", sql: sql, join: "8", from: "8", mode: pgx.QueryExecModeCacheDescribe},
		{name: "join-1", sql: sql, join: "1", from: "8", mode: pgx.QueryExecModeCacheDescribe},
		{name: "join-and-from-1", sql: sql, join: "1", from: "1", mode: pgx.QueryExecModeCacheDescribe},
		{name: "stable-cut-generic", sql: cutSQL, join: "8", from: "8", mode: pgx.QueryExecModeCacheStatement},
	}
	var want []byte
	for _, arm := range arms {
		func() {
			tx, err := conn.Conn().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			planMode := "auto"
			if arm.mode == pgx.QueryExecModeCacheStatement {
				planMode = "force_generic_plan"
			}
			if _, err := tx.Exec(ctx, `
				select set_config('join_collapse_limit', $1, true), set_config('from_collapse_limit', $2, true),
				       set_config('plan_cache_mode', $3, true), set_config('dispatch.prepared_cut', $4, true)
			`, arm.join, arm.from, planMode, cut.String()); err != nil {
				t.Fatal(err)
			}
			runSQL := arm.sql
			explainSQL := "explain (analyze, buffers, verbose, format json) " + arm.sql
			explainArgs := append([]any{pgx.QueryExecModeCacheDescribe}, args...)
			if arm.mode == pgx.QueryExecModeCacheStatement {
				const preparedName = "issue_read_probe_generic"
				description, err := conn.Conn().Prepare(ctx, preparedName, arm.sql)
				if err != nil {
					t.Fatalf("prepare %s: %v", name, err)
				}
				if len(description.ParamOIDs) != len(args) {
					t.Fatalf("prepare %s: %d parameter types for %d arguments", name, len(description.ParamOIDs), len(args))
				}
				runSQL = preparedName
				parameters := make([]string, len(args))
				explainArgs = []any{pgx.QueryExecModeSimpleProtocol}
				for i, arg := range args {
					parameters[i] = fmt.Sprintf("$%d", i+1)
					text, err := conn.Conn().TypeMap().Encode(description.ParamOIDs[i], pgtype.TextFormatCode, arg, nil)
					if err != nil {
						t.Fatalf("encode %s argument %d: %v", name, i+1, err)
					}
					var value any
					if text != nil {
						value = string(text)
					}
					explainArgs = append(explainArgs, value)
				}
				explainSQL = "explain (analyze, buffers, verbose, format json) execute " +
					pgx.Identifier{preparedName}.Sanitize() + "(" + strings.Join(parameters, ", ") + ")"
			}
			var explained []byte
			genericUses := int64(0)
			for repeat := range 4 {
				start := time.Now()
				if err := tx.QueryRow(ctx, explainSQL, explainArgs...).Scan(&explained); err != nil {
					t.Fatalf("explain %s %s: %v", name, arm.name, err)
				}
				elapsed := time.Since(start)
				timing := issueProbeExplainTiming(t, explained)
				useDelta := int64(0)
				if arm.mode == pgx.QueryExecModeCacheStatement {
					used := issueProbeGenericUses(t, tx, runSQL)
					useDelta = used - genericUses
					if useDelta != 1 {
						t.Fatalf("%s repeat %d: explained query used %d generic plans, want one", name, repeat+1, useDelta)
					}
					genericUses = used
				}
				t.Logf("plan replay %s %s repeat %d: %s wall plan_ms=%.3f exec_ms=%.3f blocks=%d generic_uses=%d",
					name, arm.name, repeat+1, elapsed, *timing.Planning, *timing.Execution, timing.Plan.SharedHits+timing.Plan.SharedReads, useDelta)
			}
			data := issueProbeQuery(t, tx, runSQL, arm.mode, args)
			if want == nil {
				want = data
			} else if string(data) != string(want) {
				t.Fatalf("%s %s: returned rows differ from the literal query", name, arm.name)
			}
			file := fmt.Sprintf("%s-issue-plan-%s-%s.json", t.Name(), strings.ReplaceAll(name, " ", "-"), arm.name)
			out := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), file)
			if err := os.WriteFile(out, explained, 0o600); err != nil {
				t.Fatal(err)
			}
			if arm.mode == pgx.QueryExecModeCacheStatement {
				early := asof.CutAt(time.Time{})
				if _, err := tx.Exec(ctx, store.LocalSettingSQL, "dispatch.prepared_cut", early.String()); err != nil {
					t.Fatal(err)
				}
				constantEarly := strings.ReplaceAll(sql, constant, early.Literal())
				wantEarly := issueProbeQuery(t, tx, constantEarly, pgx.QueryExecModeCacheDescribe, args)
				before := issueProbeGenericUses(t, tx, runSQL)
				gotEarly := issueProbeQuery(t, tx, runSQL, arm.mode, args)
				after := issueProbeGenericUses(t, tx, runSQL)
				if string(gotEarly) != string(wantEarly) || after-before != 1 {
					t.Fatalf("%s: the prepared statement did not answer the earlier cut with its generic plan", name)
				}
				if (name == "issue row" || t.Name() == "TestIssueReadPlannerWithPopulatedHistoryProbe") && string(wantEarly) == string(want) {
					t.Fatalf("earlier cut returned the same rows for %s", name)
				}
				t.Logf("plan replay %s reused the plan at a different cut; row-set differs=%t", name, string(wantEarly) != string(want))
			}
		}()
	}
}

type issueProbePlanTiming struct {
	Planning  *float64 `json:"Planning Time"`
	Execution *float64 `json:"Execution Time"`
	Plan      struct {
		Loops       int64 `json:"Actual Loops"`
		SharedHits  int64 `json:"Shared Hit Blocks"`
		SharedReads int64 `json:"Shared Read Blocks"`
	} `json:"Plan"`
}

func issueProbeExplainTiming(t *testing.T, explained []byte) issueProbePlanTiming {
	t.Helper()
	var plans []issueProbePlanTiming
	if err := json.Unmarshal(explained, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("expected one JSON plan, got %d plans, error %v", len(plans), err)
	}
	result := plans[0]
	if result.Planning == nil || result.Execution == nil || *result.Execution <= 0 || result.Plan.Loops == 0 {
		t.Fatalf("EXPLAIN produced no measured execution: %s", explained)
	}
	return result
}

func issueProbeGenericUses(t *testing.T, tx pgx.Tx, name string) int64 {
	t.Helper()
	var generic, custom int64
	if err := tx.QueryRow(t.Context(), `
		select generic_plans, custom_plans from pg_prepared_statements where name = $1
	`, name).Scan(&generic, &custom); err != nil || custom != 0 {
		t.Fatalf("prepared statement %s: %d generic and %d custom uses, error %v", name, generic, custom, err)
	}
	return generic
}

func issueProbeQuery(t *testing.T, tx pgx.Tx, sql string, mode pgx.QueryExecMode, args []any) []byte {
	t.Helper()
	rows, err := tx.Query(t.Context(), sql, append([]any{mode}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestIssueReadPlannerWithPopulatedHistoryProbe(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "PLAN")
	parent := apitest.CreateIssue(t, handler, map[string]any{"project": "PLAN", "title": "Planner probe parent"}, "alice").Key
	add := func(start, n int) {
		t.Helper()
		for i := start; i < start+n; i++ {
			title := fmt.Sprintf("Planner probe child %d", i)
			apitest.CreateIssue(t, handler, map[string]any{"project": "PLAN", "parent": parent, "title": title}, "alice")
			apitest.CreateIssueAsk(t, handler, parent, fmt.Sprintf("Question for child %d?", i))
		}
	}
	const before, after = 24, 4
	add(0, before)
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	add(before, after)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze issues, issue_links, asks, events`); err != nil {
		t.Fatal(err)
	}
	cut := asof.CutAt(now)
	target := "/api/v1/issues/" + parent
	past := testserver.WithAsOf(t, target, cut)
	count := func(url string, want int) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, url, nil, "alice")
		var got struct {
			OpenAsks []json.RawMessage `json:"open_asks"`
			Children []json.RawMessage `json:"children"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusOK || len(got.OpenAsks) != want || len(got.Children) != want {
			t.Fatalf("GET %s: status=%d asks=%d children=%d want=%d each, err=%v", url, response.Code, len(got.OpenAsks), len(got.Children), want, err)
		}
		t.Logf("populated history GET %s: %d open asks and %d children", url, len(got.OpenAsks), len(got.Children))
	}
	count(target, before+after)
	count(past, before)
	var later time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&later); err != nil {
		t.Fatal(err)
	}
	probeActualPreparedIssueReads(t, handler, target, cut, asof.CutAt(later))
	probeIssuePlanning(t, database, handler, past, cut)
}

func probeActualPreparedIssueReads(t *testing.T, handler http.Handler, target string, early, late asof.Cut) {
	t.Helper()
	read := func(cut asof.Cut, literal bool) (string, issues.IssueReadPreparedProbe) {
		t.Helper()
		var sample issues.IssueReadPreparedProbe
		req := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		req.Header.Set(texttrees.Header, "1")
		ctx := issues.WithIssueReadPreparedProbe(req.Context(), &sample)
		if literal {
			ctx = issues.WithIssueReadPlanningBaselineProbe(ctx)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req.WithContext(ctx))
		if response.Code != http.StatusOK || sample.PID == 0 || sample.Mode != "auto" {
			t.Fatalf("route at %s literal=%t: status=%d backend=%d plan_cache_mode=%s body=%s",
				cut, literal, response.Code, sample.PID, sample.Mode, response.Body.String())
		}
		return response.Body.String(), sample
	}
	cuts := []asof.Cut{early, late}
	want := make([]string, len(cuts))
	for i, cut := range cuts {
		body, stock := read(cut, true)
		if stock.Cut != "" {
			t.Fatalf("literal transaction inherited a pooled prepared cut: %q at backend %d", stock.Cut, stock.PID)
		}
		want[i] = body
	}
	if want[0] == want[1] {
		t.Fatal("the different cuts produce the same literal response")
	}
	type planOnBackend struct {
		pid  int32
		name string
	}
	type reading struct {
		cut  asof.Cut
		uses issues.IssueReadPreparedUse
	}
	last := map[planOnBackend]reading{}
	reused := map[string]bool{}
	markers := map[string]string{
		"child issues": "where c.key = r.root and c.parent_key = $1",
	}
	for iteration := range 16 {
		i := iteration % len(cuts)
		cut := cuts[i]
		got, sample := read(cut, false)
		if got != want[i] || sample.Cut != cut.String() || len(sample.Plans) != len(markers) {
			t.Fatalf("prepared route at %s: bytes match=%t cut setting=%q prepared statements=%d, want %d",
				cut, got == want[i], sample.Cut, len(sample.Plans), len(markers))
		}
		for statement, marker := range markers {
			var matching []issues.IssueReadPreparedUse
			for _, plan := range sample.Plans {
				if strings.Contains(strings.Join(strings.Fields(plan.SQL), " "), marker) {
					matching = append(matching, plan)
				}
			}
			if len(matching) != 1 {
				t.Fatalf("backend %d has %d matches for %s at %s", sample.PID, len(matching), statement, cut)
			}
			plan := matching[0]
			key := planOnBackend{sample.PID, plan.Name}
			if previous, ok := last[key]; ok && cut != previous.cut && plan.Generic == previous.uses.Generic+1 && plan.Custom == previous.uses.Custom {
				reused[statement] = true
			}
			last[key] = reading{cut, plan}
			t.Logf("routed auto plan %s backend=%d name=%s cut=%s generic=%d custom=%d", statement, key.pid, key.name, cut, plan.Generic, plan.Custom)
		}
	}
	for statement := range markers {
		if !reused[statement] {
			t.Errorf("%s did not reuse a generic plan on the same backend across different cuts in normal mode", statement)
		}
	}
	if len(reused) == len(markers) {
		t.Log("routed auto plan reused the child generic plan across cuts with different byte-identical literal answers")
	}
}

func TestIssueReadPreparedPlansNearCreationAndNow(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "WIDE")
	key := apitest.CreateIssue(t, handler, map[string]any{"project": "WIDE", "title": "Historical plan in a populated issue"}, "alice").Key
	target := "/api/v1/issues/" + key
	addChildAndAsk := func(i int) string {
		t.Helper()
		child := apitest.CreateIssue(t, handler, map[string]any{"project": "WIDE", "parent": key, "title": fmt.Sprintf("Wide fixture child %d", i)}, "alice")
		apitest.CreateIssueAsk(t, handler, key, fmt.Sprintf("Wide fixture open ask %d?", i))
		return child.Key
	}
	addComment := func(i int) {
		t.Helper()
		apitest.CreateThreadComment(t, handler, key, map[string]any{"body": fmt.Sprintf("Wide fixture comment %d.", i)}, "alice")
	}
	getCut := func() asof.Cut {
		t.Helper()
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return asof.CutAt(now)
	}
	earlyChild := addChildAndAsk(0)
	addComment(0)
	nearCreation := getCut()
	const edits, comments, children = 64, 96, 20
	updateTitle := func(key string, revision int) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"title": fmt.Sprintf("Wide fixture %s revision %d", key, revision)}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("write %s revision %d: status=%d body=%s", key, revision, response.Code, response.Body.String())
		}
	}
	for i := 1; i <= edits; i++ {
		updateTitle(key, i)
		updateTitle(earlyChild, i)
	}
	for i := 1; i < comments; i++ {
		addComment(i)
	}
	for i := 1; i < children; i++ {
		addChildAndAsk(i)
	}
	current := getCut()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze issues, issue_links, asks, comments, events`); err != nil {
		t.Fatal(err)
	}
	for i, cut := range []asof.Cut{nearCreation, current} {
		var eventCount, commentCount, childEvents int
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from events where issue_key = $1 and created_at <= $2),
			(select count(*) from comments where issue_key = $1 and created_at <= $2),
			(select count(*) from events where issue_key = $3 and created_at <= $2 and type in ('issue.created','issue.updated','issue.closed'))`,
			key, cut.Time(), earlyChild).Scan(&eventCount, &commentCount, &childEvents); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (eventCount == 0 || eventCount >= edits || commentCount != 1) || i == 1 && (eventCount < edits+comments || commentCount != comments) {
			t.Fatalf("cut %d fixture has events=%d comments=%d", i, eventCount, commentCount)
		}
		t.Logf("wide fixture cut %d at %s: %d events, %d comments", i, cut, eventCount, commentCount)
		wantChildEvents := []int{1, edits + 1}[i]
		if childEvents != wantChildEvents {
			t.Fatalf("cut %d: edited child %s had %d state events, want %d", i, earlyChild, childEvents, wantChildEvents)
		}
		t.Logf("wide edited child cut %d: %d state events", i, childEvents)
	}

	read := func(handler http.Handler, cut asof.Cut, stock bool, trace *apitest.RequestTrace) (string, time.Duration) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		req.Header.Set(texttrees.Header, "1")
		ctx := req.Context()
		if stock {
			ctx = issues.WithIssueReadPlanningBaselineProbe(ctx)
		}
		if trace != nil {
			ctx = context.WithValue(ctx, apitest.RequestTraceKey{}, trace)
		}
		response := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(response, req.WithContext(ctx))
		elapsed := time.Since(start)
		if response.Code != http.StatusOK {
			t.Fatalf("GET at %s literal=%t: status=%d body=%s", cut, stock, response.Code, response.Body.String())
		}
		return response.Body.String(), elapsed
	}
	backend := func(db *store.Store) (int, int) {
		t.Helper()
		var pid, plans int
		if err := db.Pool.QueryRow(t.Context(), `select pg_backend_pid(), count(*) from pg_prepared_statements where strpos(statement, $1) > 0`, preparedProbeExpr).Scan(&pid, &plans); err != nil || pid == 0 {
			t.Fatalf("read prepared counts: backend=%d plans=%d error=%v", pid, plans, err)
		}
		return pid, plans
	}
	fresh := func(tracer pgx.QueryTracer) (*store.Store, http.Handler) {
		t.Helper()
		db := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			if tracer != nil {
				config.ConnConfig.Tracer = tracer
			}
		})
		server, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Store: db, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
		})
		return db, server
	}
	var coldBody string
	var coldBackends []int
	for i, stock := range []bool{true, false, false, true, true, false} {
		db, server := fresh(nil)
		pid, plans := backend(db)
		if plans != 0 || slices.Contains(coldBackends, pid) {
			t.Fatalf("cold arm %d already had a cut plan or reused backend %d", i+1, pid)
		}
		coldBackends = append(coldBackends, pid)
		body, elapsed := read(server, current, stock, nil)
		if i == 0 {
			coldBody = body
		} else if body != coldBody {
			t.Fatalf("cold arm %d changed the issue response", i+1)
		}
		wantPlans := 1
		if stock {
			wantPlans = 0
		}
		if after, plans := backend(db); after != pid || plans != wantPlans {
			t.Fatalf("cold arm %d: backend %d→%d, %d prepared statements, want %d", i+1, pid, after, plans, wantPlans)
		}
		t.Logf("cold route arm %d: literal=%t backend=%d elapsed=%s bytes=%d", i+1, stock, pid, elapsed, len(body))
	}

	args := new(storetest.StatementArgsRecorder)
	db, server := fresh(probeArgsTracer{args: args})
	cuts := []asof.Cut{nearCreation, current}
	want := make([]string, len(cuts))
	for i, cut := range cuts {
		want[i], _ = read(server, cut, true, nil)
		var body struct {
			CommentCount int               `json:"comment_count"`
			OpenAsks     []json.RawMessage `json:"open_asks"`
			Children     []json.RawMessage `json:"children"`
		}
		wantComments, wantChildren := []int{1, comments}[i], []int{1, children}[i]
		if err := json.Unmarshal([]byte(want[i]), &body); err != nil || body.CommentCount != wantComments ||
			len(body.Children) != wantChildren || len(body.OpenAsks) != wantChildren {
			t.Fatalf("literal cut %d answered %d comments, %d children, %d asks, decode error %v",
				i, body.CommentCount, len(body.Children), len(body.OpenAsks), err)
		}
	}
	if want[0] == want[1] || want[1] != coldBody {
		t.Fatal("the warm fixture must answer two different cuts and match the cold current-cut answer")
	}
	pid, plans := backend(db)
	if plans != 0 {
		t.Fatalf("literal warmups left %d prepared cut statements", plans)
	}
	for i := range 14 {
		index := i % len(cuts)
		body, _ := read(server, cuts[index], false, new(apitest.RequestTrace))
		if body != want[index] {
			t.Fatalf("warm route request %d changed the issue response", i+1)
		}
	}
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if int(conn.Conn().PgConn().PID()) != pid {
		t.Fatalf("replay backend %d differs from the routed backend %d", conn.Conn().PgConn().PID(), pid)
	}
	inspectWidePreparedIssuePlans(t, conn.Conn(), args, cuts)
}

func inspectWidePreparedIssuePlans(t *testing.T, conn *pgx.Conn, captured *storetest.StatementArgsRecorder, cuts []asof.Cut) {
	t.Helper()
	ctx := t.Context()
	rows, err := conn.Query(ctx, `select name, statement from pg_prepared_statements where strpos(statement, $1) > 0`, preparedProbeExpr)
	if err != nil {
		t.Fatal(err)
	}
	type plan struct{ name, sql string }
	plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p plan, err error) {
		err = row.Scan(&p.name, &p.sql)
		return p, err
	})
	if err != nil || len(plans) != 1 {
		t.Fatalf("routed prepared statements: %d, error %v", len(plans), err)
	}
	markers := []struct{ name, match string }{
		{"child issues", "where c.key = r.root and c.parent_key = $1"},
	}
	for _, stmt := range markers {
		index := slices.IndexFunc(plans, func(p plan) bool {
			return strings.Contains(strings.Join(strings.Fields(p.sql), " "), stmt.match)
		})
		if index < 0 {
			t.Fatalf("routed plan %s is missing", stmt.name)
		}
		p := plans[index]
		var args []any
		for _, call := range captured.Matching(p.sql) {
			if call.SQL == p.sql {
				args = call.Args
				break
			}
		}
		if len(args) > 0 {
			if _, mode := args[0].(pgx.QueryExecMode); mode {
				args = args[1:]
			}
		}
		if len(args) == 0 {
			t.Fatalf("captured no arguments for %s", stmt.name)
		}
		// Describe this text in an unnamed statement to encode EXECUTE's SQL parameters.
		description, err := conn.Prepare(ctx, "", p.sql)
		if err != nil || len(description.ParamOIDs) != len(args) {
			t.Fatalf("describe %s with %d captured arguments: %v", stmt.name, len(args), err)
		}
		parameters := make([]string, len(args))
		explainArgs := []any{pgx.QueryExecModeSimpleProtocol}
		for i, arg := range args {
			parameters[i] = fmt.Sprintf("$%d", i+1)
			text, err := conn.TypeMap().Encode(description.ParamOIDs[i], pgtype.TextFormatCode, arg, nil)
			if err != nil {
				t.Fatalf("encode %s argument %d: %v", stmt.name, i+1, err)
			}
			var value any
			if text != nil {
				value = string(text)
			}
			explainArgs = append(explainArgs, value)
		}
		const explain = "explain (analyze, buffers, verbose, format json) "
		preparedSQL := explain + "execute " + pgx.Identifier{p.name}.Sanitize() + "(" + strings.Join(parameters, ", ") + ")"
		for i, cut := range cuts {
			func() {
				tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if _, err := tx.Exec(ctx, store.LocalSettingSQL, "dispatch.prepared_cut", cut.String()); err != nil {
					t.Fatal(err)
				}
				uses := func() (int, int) {
					var generic, custom int
					var mode string
					if err := tx.QueryRow(ctx, `select generic_plans, custom_plans, current_setting('plan_cache_mode') from pg_prepared_statements where name = $1`, p.name).Scan(&generic, &custom, &mode); err != nil || mode != "auto" {
						t.Fatalf("routed plan %s: mode=%q generic=%d custom=%d error=%v", stmt.name, mode, generic, custom, err)
					}
					return generic, custom
				}
				literal := strings.ReplaceAll(p.sql, preparedProbeExpr, cut.Literal())
				before, custom := uses()
				if before == 0 {
					t.Fatalf("cold or custom-only plan %s at cut %d", stmt.name, i)
				}
				var literalJSON, preparedJSON []byte
				if err := tx.QueryRow(ctx, explain+literal, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(&literalJSON); err != nil {
					t.Fatalf("explain literal %s at cut %d: %v", stmt.name, i, err)
				}
				if err := tx.QueryRow(ctx, preparedSQL, explainArgs...).Scan(&preparedJSON); err != nil {
					t.Fatalf("explain kept %s at cut %d: %v", stmt.name, i, err)
				}
				after, customAfter := uses()
				if after != before+1 || customAfter != custom {
					t.Fatalf("explain %s at cut %d did not reuse its plan: generic %d→%d custom %d→%d", stmt.name, i, before, after, custom, customAfter)
				}
				base, kept := issueProbeExplainTiming(t, literalJSON), issueProbeExplainTiming(t, preparedJSON)
				baseBlocks, keptBlocks := base.Plan.SharedHits+base.Plan.SharedReads, kept.Plan.SharedHits+kept.Plan.SharedReads
				for arm, data := range map[string][]byte{"literal": literalJSON, "prepared": preparedJSON} {
					file := fmt.Sprintf("wide-cut-%d-%s-%s.json", i, strings.ReplaceAll(stmt.name, " ", "-"), arm)
					if err := os.WriteFile(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), file), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				t.Logf("wide kept plan %s cut=%d backend=%d name=%s generic=%d→%d custom=%d blocks=%d/%d planning_ms=%.3f/%.3f execution_ms=%.3f/%.3f",
					stmt.name, i, conn.PgConn().PID(), p.name, before, after, custom, baseBlocks, keptBlocks, *base.Planning, *kept.Planning, *base.Execution, *kept.Execution)
				if keptBlocks > baseBlocks {
					t.Errorf("kept %s at cut %d touches %d buffers, literal touches %d", stmt.name, i, keptBlocks, baseBlocks)
				}
			}()
		}
	}
}
