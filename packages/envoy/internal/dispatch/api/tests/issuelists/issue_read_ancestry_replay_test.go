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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestIssueReadSharedHistoricalAncestryReplay(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: ancestryQueryTracer{}})
	ctx := t.Context()
	apitest.CreateReferenceAPIProject(t, handler, "WALK")
	apitest.CreateReferenceAPIProject(t, handler, "SIDE")
	const defaultRepo, ownRepo, otherRepo = "acme/walk-default", "acme/walk-root", "acme/side-root"
	testserver.SetDefaultRepository(t, handler, "WALK", defaultRepo)
	root := apitest.CreateIssue(t, handler, map[string]any{"project": "WALK", "title": "Root of the historical walk", "repo": ownRepo, "priority": 2, "force": true}, "alice").Key
	foreign := apitest.CreateIssue(t, handler, map[string]any{"project": "SIDE", "title": "Root across the project boundary", "repo": otherRepo, "priority": 1, "force": true}, "alice").Key
	child := func(parent, title string) string {
		t.Helper()
		return apitest.CreateIssue(t, handler, map[string]any{"project": "WALK", "title": title, "parent": parent, "force": true}, "alice").Key
	}
	const depth = 8
	previous, deep := "", root
	for i := range depth {
		previous, deep = deep, child(deep, fmt.Sprintf("Historical chain member %d", i))
	}
	moved := child(root, "Issue that changes parents across a project boundary")
	belowMoved := child(moved, "Issue below the parent that moves")
	var actualDepth int
	if err := database.Pool.QueryRow(ctx, `with recursive parents as (
		select key, parent_key, 0 as depth from issues where key = $1
		union all
		select i.key, i.parent_key, p.depth + 1 from issues i join parents p on i.key = p.parent_key where p.depth <= $2
	) select max(depth) from parents`, deep, depth).Scan(&actualDepth); err != nil || actualDepth != depth {
		t.Fatalf("deep issue %s: ancestry depth=%d want %d, error=%v", deep, actualDepth, depth, err)
	}
	nowCut := func() asof.Cut {
		t.Helper()
		var now time.Time
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return asof.CutAt(now)
	}
	early := nowCut()
	patch := func(key string, body map[string]any) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	patch(moved, map[string]any{"parent": foreign})
	middle := nowCut()
	for i := range 32 {
		patch(root, map[string]any{"title": fmt.Sprintf("Historical root revision %d", i)})
		patch(deep, map[string]any{"title": fmt.Sprintf("Historical leaf revision %d", i)})
	}
	for i := range 16 {
		apitest.CreateThreadComment(t, handler, deep, map[string]any{"body": fmt.Sprintf("Historical comment %d.", i)}, "alice")
	}
	for i := range 12 {
		child(deep, fmt.Sprintf("Historical leaf child %d", i))
		apitest.CreateIssueAsk(t, handler, deep, fmt.Sprintf("Historical open question %d?", i))
	}
	late := nowCut()
	if !early.Time().Before(middle.Time()) || !middle.Time().Before(late.Time()) {
		t.Fatalf("fixture clock did not advance: %s, %s, %s", early, middle, late)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze issues, events, issue_links, artifacts, asks, comments`); err != nil {
		t.Fatal(err)
	}

	read := func(key string, cut asof.Cut, shared bool) (string, ancestryStatement) {
		t.Helper()
		var traces []ancestryStatement
		req := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+key, cut), nil, "alice")
		req.Header.Set(texttrees.Header, "1")
		readCtx := context.WithValue(req.Context(), ancestryTraceKey{}, &traces)
		if shared {
			readCtx = issues.WithSharedHistoricalAncestryProbe(readCtx)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, req.WithContext(readCtx))
		if answer.Code != http.StatusOK || len(traces) != 1 {
			t.Fatalf("GET %s at %s shared=%t returned %d, captured %d issue-row statements: %s", key, cut, shared, answer.Code, len(traces), answer.Body.String())
		}
		return answer.Body.String(), traces[0]
	}
	for cutIndex, cut := range []asof.Cut{early, middle, late} {
		movedParent, movedRepo, movedPriority := foreign, defaultRepo, 1
		if cutIndex == 0 {
			movedParent, movedRepo, movedPriority = root, ownRepo, 2
		}
		deepTitle := fmt.Sprintf("Historical chain member %d", depth-1)
		if cutIndex == 2 {
			deepTitle = "Historical leaf revision 31"
		}
		for _, fixture := range []struct {
			name, key, parent, repo, title string
			priority                       int
		}{
			{"deep", deep, previous, ownRepo, deepTitle, 2},
			{"reparented", moved, movedParent, movedRepo, "Issue that changes parents across a project boundary", movedPriority},
			{"below-reparented", belowMoved, moved, movedRepo, "Issue below the parent that moves", movedPriority},
		} {
			stock, oldSQL := read(fixture.key, cut, false)
			shared, newSQL := read(fixture.key, cut, true)
			if stock != shared {
				t.Fatalf("%s at cut %d changed response bytes: stock=%s\nshared=%s", fixture.name, cutIndex, stock, shared)
			}
			var issue struct {
				Parent           string `json:"parent"`
				ResolvedRepo     string `json:"resolved_repo"`
				ResolvedPriority int    `json:"resolved_priority"`
				Title            string `json:"title"`
			}
			if err := json.Unmarshal([]byte(stock), &issue); err != nil {
				t.Fatal(err)
			}
			if issue.Parent != fixture.parent || issue.ResolvedRepo != fixture.repo || issue.ResolvedPriority != fixture.priority || issue.Title != fixture.title {
				t.Fatalf("%s cut %d: want parent %s, repo %s, priority %d, title %q, got %s", fixture.name, cutIndex, fixture.parent, fixture.repo, fixture.priority, fixture.title, stock)
			}
			const marker = "issue_read_chain as ("
			if oldSQL.sql == newSQL.sql || strings.Contains(oldSQL.sql, marker) || !strings.Contains(newSQL.sql, marker) ||
				!strings.Contains(oldSQL.sql, cut.Literal()) || !strings.Contains(newSQL.sql, cut.Literal()) || !reflect.DeepEqual(oldSQL.args, newSQL.args) {
				t.Fatalf("%s cut %d: expected the same cut and arguments on one stock and one shared issue-row statement", fixture.name, cutIndex)
			}
			compareAncestryPlans(t, database, fixture.name, cutIndex, oldSQL, newSQL)
		}
	}
	t.Logf("historical ancestry compared nine routed body pairs at three cuts; deep chain depth=%d; reparented %s from %s to %s; issue below the move %s", actualDepth, moved, root, foreign, belowMoved)
}

type ancestryTraceKey struct{}

type ancestryStatement struct {
	sql  string
	args []any
}

type ancestryQueryTracer struct{ apitest.RequestTracer }

func keepAncestryStatement(ctx context.Context, sql string, args []any) {
	found, held := ctx.Value(ancestryTraceKey{}).(*[]ancestryStatement)
	if !held || !strings.Contains(sql, "left join projects repo_default") || !strings.Contains(sql, "select i.key, i.project_key, i.number, i.title") {
		return
	}
	if len(args) != 0 {
		if _, mode := args[0].(pgx.QueryExecMode); mode {
			args = args[1:]
		}
	}
	*found = append(*found, ancestryStatement{sql: sql, args: slices.Clone(args)})
}

func (trace ancestryQueryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	keepAncestryStatement(ctx, data.SQL, data.Args)
	return trace.RequestTracer.TraceQueryStart(ctx, conn, data)
}

func (trace ancestryQueryTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	keepAncestryStatement(ctx, data.SQL, data.Args)
	trace.RequestTracer.TraceBatchQuery(ctx, conn, data)
}

type ancestryPlan struct {
	Plan struct {
		Hits  int     `json:"Shared Hit Blocks"`
		Reads int     `json:"Shared Read Blocks"`
		Rows  float64 `json:"Actual Rows"`
	} `json:"Plan"`
	Planning  float64 `json:"Planning Time"`
	Execution float64 `json:"Execution Time"`
}

func compareAncestryPlans(t *testing.T, database *store.Store, name string, cut int, stock, shared ancestryStatement) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	run := func(label string, statement ancestryStatement) ancestryPlan {
		t.Helper()
		const prefix = "explain (analyze, buffers, verbose, format json) "
		var raw []byte
		if err := tx.QueryRow(ctx, prefix+statement.sql, append([]any{pgx.QueryExecModeCacheDescribe}, statement.args...)...).Scan(&raw); err != nil {
			t.Fatalf("%s cut %d %s explain: %v", name, cut, label, err)
		}
		file := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), fmt.Sprintf("ancestry-%s-cut-%d-%s.json", name, cut, label))
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		var plans []ancestryPlan
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || plans[0].Plan.Rows != 1 || plans[0].Planning <= 0 || plans[0].Execution <= 0 {
			t.Fatalf("%s cut %d %s incomplete executed plan: %v %v", name, cut, label, err, plans)
		}
		return plans[0]
	}
	var a, b ancestryPlan
	if cut%2 == 0 {
		a, b = run("stock", stock), run("shared", shared)
	} else {
		b, a = run("shared", shared), run("stock", stock)
	}
	oldBlocks, newBlocks := a.Plan.Hits+a.Plan.Reads, b.Plan.Hits+b.Plan.Reads
	if oldBlocks <= 0 || newBlocks <= 0 {
		t.Fatalf("%s cut %d: issue row used no shared buffers in one arm: %d/%d", name, cut, oldBlocks, newBlocks)
	}
	t.Logf("historical ancestry %s cut=%d blocks=%d/%d planning_ms=%.3f/%.3f execution_ms=%.3f/%.3f", name, cut, oldBlocks, newBlocks, a.Planning, b.Planning, a.Execution, b.Execution)
	if newBlocks > oldBlocks {
		t.Errorf("%s cut %d: shared walk touched %d execution buffers; stock touched %d", name, cut, newBlocks, oldBlocks)
	}
}
