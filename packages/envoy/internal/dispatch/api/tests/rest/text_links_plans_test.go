//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	linkPlanTasks = 40
	linkPlanOther = 10_000
)

type requestStatements struct {
	mu   sync.Mutex
	sent []explaintest.Statement
}

func (r *requestStatements) keep(ctx context.Context, sql string, args []any) {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return
	}
	bound := slices.DeleteFunc(slices.Clone(args), func(arg any) bool {
		_, option := arg.(pgx.QueryExecMode)
		return option
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, explaintest.Statement{SQL: sql, Args: bound})
}

func (r *requestStatements) take() []explaintest.Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func (r *requestStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.keep(ctx, data.SQL, data.Args)
	return ctx
}

func (r *requestStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *requestStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.keep(ctx, queued.SQL, queued.Arguments)
	}
	return ctx
}

func (r *requestStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *requestStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type requestTransactions struct {
	database *store.Store
	viewer   store.Viewer
}

func (r requestTransactions) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `set local role dispatch_app`); err == nil {
		err = store.SetViewer(ctx, tx, r.viewer)
	}
	if err != nil {
		tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

var tablesOfLinksBefore = regexp.MustCompile(`\b(?:from|join)\s+(?:public\.)?(refs|block_refs|comment_block_refs|ask_block_refs|message_block_refs|graph_edges)\b`)

// TestEachReadOfLinksReadsTheLinksOfItsNodeAlone reads each route that answers links of texts, as the role
// of a request. It reads text_links by an index, which a target compared in another collation than the
// index's would not, and none of the tables that held the links before.
func TestEachReadOfLinksReadsTheLinksOfItsNodeAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	statements := &requestStatements{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: statements})
	apitest.CreateReferenceAPIProject(t, handler, "COV")
	issue := apitest.CreateSpecIssue(t, handler, "COV", apitest.TwoRequirements).Key
	requirement := "dispatch://" + issue + "/spec#b-r1"
	text := apitest.PlanTaskServing("t1", requirement) + "\n:::decision{#d1 shaped=\"" + requirement + "\"}\nOne region.\n:::\n\n"
	for n := range linkPlanTasks - 1 {
		text += fmt.Sprintf(":::plan_task{#t%d serves=\"%s\" needs=\"dispatch://%s/artifact/plan-md#b-t%d\"}\nDo it.\n:::\n\n", n+2, requirement, issue, n+1)
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "plan.md", text)
	if _, err := database.Pool.Exec(ctx, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
		select 'artifact', id, 'p' || n % 100, 'mentions', 'issue', 'COV-' || 1000 + n, now(), 1 from artifacts, generate_series(1, $1::int) n`, linkPlanOther); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatal(err)
	}
	requests := requestTransactions{database: database, viewer: store.Viewer{Person: "alice", Sees: []string{"COV"}, Open: true}}
	for _, path := range []string{
		"/api/v2/issues/" + issue + "/tree?view=plan",
		"/api/v1/issues/" + issue + "/coverage",
		"/api/v1/issues/" + issue + "/decisions",
	} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice")
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		apitest.WantStatus(t, path, answer, http.StatusOK)
		total := 0.0
		for _, statement := range statements.take() {
			if before := tablesOfLinksBefore.FindStringSubmatch(statement.SQL); before != nil {
				t.Errorf("%s reads %s:\n%s", path, before[1], statement.SQL)
			}
			if !strings.Contains(statement.SQL, "text_links") {
				continue
			}
			for _, mode := range explaintest.PlanCacheModes {
				rows := 0.0
				for _, scan := range explaintest.ScanReads(t, explaintest.ExplainBuffered(t, ctx, requests, statement, mode, "json")) {
					if scan.Relation == "text_links" {
						rows += scan.RowsRead
					}
				}
				if total += rows; rows > 3*linkPlanTasks {
					t.Errorf("%s reads %.0f rows of text_links under %s, want at most %d:\n%s", path, rows, mode, 3*linkPlanTasks, statement.SQL)
				}
			}
		}
		if total == 0 {
			t.Errorf("%s reads no row of text_links", path)
		}
	}
}
