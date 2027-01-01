//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func probeIssuePlanning(t *testing.T, database *store.Store, ordinary http.Handler, target string) {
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
		handler.ServeHTTP(response, req.WithContext(context.WithValue(req.Context(), apitest.RequestTraceKey{}, trace)))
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
	for i, arm := range trials {
		traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = apitest.RequestTracer{}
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
		} else if !slices.Equal(sql, wantSQL) {
			t.Fatalf("%s warm-up: SQL differs across the same issue read (%d vs %d statements)", arm.name, len(sql), len(wantSQL))
		}
	}
	tracked := []struct {
		name, marker string
		id           int64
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
