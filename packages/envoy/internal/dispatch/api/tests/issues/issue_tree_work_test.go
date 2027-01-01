//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type treeReadWorkKey struct{}

type treeReadWork struct {
	statements atomic.Int64
	rows       atomic.Int64
}

type treeReadTrace struct{}

func (treeReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (treeReadTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	countTreeRead(ctx, data.CommandTag)
}

func (treeReadTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (treeReadTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	countTreeRead(ctx, data.CommandTag)
}

func (treeReadTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func countTreeRead(ctx context.Context, tag pgconn.CommandTag) {
	if work, ok := ctx.Value(treeReadWorkKey{}).(*treeReadWork); ok {
		work.statements.Add(1)
		work.rows.Add(tag.RowsAffected())
	}
}

func TestTreeWorkDoesNotGrowWithTheIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: treeReadTrace{}})
	apitest.CreateTestProject(t, handler, "TRWK")

	const measuredBranchSize = 52
	// The Global Constraints census in the issue-page load-time plan records
	// 705 comments on the production fixture. The measured branch stays fixed.
	const productionCommentCount = 705
	seed := func(comments int) (string, string) {
		issue := apitest.CreateAtCutIssue(t, handler, "TRWK", "Branch read workload", nil)
		if _, err := database.Pool.Exec(context.Background(), `
			insert into comments (issue_key, author, body)
			select $1, '{"id":"alice","kind":"user"}'::jsonb, 'Other comment ' || n || '.'
			from generate_series(1,$2::int) n`, issue, comments-measuredBranchSize-1); err != nil {
			t.Fatal(err)
		}
		branch := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The measured branch."}, "alice")
		for i := range measuredBranchSize {
			apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": fmt.Sprintf("Branch reply %d.", i), "reply_to": branch.ID}, "alice")
		}
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from comments where issue_key=$1`, issue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != comments {
			t.Fatalf("fixture has %d comments, want %d", count, comments)
		}
		return issue, branch.ID
	}
	measure := func(issue, branch string) (int64, int64) {
		t.Helper()
		work := &treeReadWork{}
		counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), treeReadWorkKey{}, work)))
		})
		path := "/api/v2/issues/" + issue + "/tree?branch=" + url.QueryEscape(branch)
		answer, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, counted, path)
		var immediate int
		for _, node := range answer.Nodes {
			if node.Parent != nil && node.Parent.ID == branch {
				immediate++
			}
		}
		if immediate != 50 || answer.Cursor == nil {
			t.Fatalf("%s returned %d first-page children and cursor %v; want 50 and a cursor", issue, immediate, answer.Cursor)
		}
		statements, rows := work.statements.Load(), work.rows.Load()
		if statements == 0 || rows < 50 {
			t.Fatalf("the tracer did not observe a serving branch read: statements=%d rows=%d", statements, rows)
		}
		return statements, rows
	}
	small, branch := seed(productionCommentCount)
	large, other := seed(3 * productionCommentCount)
	baseStatements, baseRows := measure(small, branch)
	largeStatements, largeRows := measure(large, other)
	t.Logf("work with %d comments: %d statements, %d rows; with %d comments: %d statements, %d rows",
		productionCommentCount, baseStatements, baseRows, 3*productionCommentCount, largeStatements, largeRows)
	if largeStatements != baseStatements || largeRows != baseRows {
		t.Error("paging one branch must not read more rows or run more statements when unrelated branches grow")
	}
}
