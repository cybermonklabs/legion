//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestEachPageOfALongListOfDocumentsReadsItsOwnRows follows the list of each owner of 3,000 files, and that of
// the 3,000 files that the project holds itself beside those of its issue, to its end, 200 rows to a page, and
// counts the rows that Postgres reads of the table for the rows of each page. Each page finds them by the index
// of its order and reads no more than its own, the one that shows that another page follows and, where the index holds no id, one batch
// of the sort that puts rows of one time in order. Where three pages or fewer are left, Postgres can find it
// cheaper to read the rest whole, so those pages are only followed.
func TestEachPageOfALongListOfDocumentsReadsItsOwnRows(t *testing.T) {
	t.Parallel()
	const rows, limit, batch = 3000, 200, 64
	database := storetest.Open(t)
	plans := &apitest.ReportedPlans{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Store: apitest.ExplainedSessions(t, database, plans.Notice)})
	apitest.CreateTestProject(t, handler, "LONG")
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LONG", "title": "Holds many files"}, "alice")).Key
	seed := func(what, sql string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, database, what, sql, args...)
	}
	const file = `insert into artifacts (project_key, issue_key, session_id, slug, name, kind, created_by, created_at) select `
	const made = `, 'file-' || n, 'file-' || n, 'file', '{"kind":"user","id":"alice"}'::jsonb, timestamptz '2026-12-01' + n * interval '1 second' from generate_series(1, $2::int) n`
	seed("the files of an issue", file+`'LONG', $1::text, null`+made, issue, rows)
	seed("the files of the project itself", file+`$1::text, null, null`+made, "LONG", rows)
	seed("the files of a conversation", file+`null, null, $1::text`+made, artifactsSession, rows)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze artifacts"); err != nil {
		t.Fatalf("vacuum artifacts: %v", err)
	}

	for _, list := range []struct {
		target, index string
		rows          int
		batch         float64
	}{
		{"/api/v2/artifacts?project=LONG", "artifacts_project_created_order", 2 * rows, 0},
		{"/api/v2/artifacts?project=LONG&issue=none", "artifacts_project_own_created_order", rows, 0},
		{"/api/v2/artifacts?issue=" + issue, "artifacts_issue_created_order", rows, 0},
		{"/api/v2/artifacts?agent=" + artifactsSession, "artifacts_session_id", rows, batch},
		{"/api/v2/artifacts?project=LONG&sort=-created_at", "artifacts_project_created_order", 2 * rows, 0},
		{"/api/v2/artifacts?agent=" + artifactsSession + "&sort=-created_at", "artifacts_session_id", rows, batch},
	} {
		ordered := rowsOfAPage
		if strings.Contains(list.target, "sort=-created_at") {
			ordered = strings.ReplaceAll(rowsOfAPage, " asc", " desc")
		}
		next, pages, read := apitest.WithQuery(list.target, fmt.Sprintf("limit=%d", limit)), 0, 0
		for next != "" && pages < 40 {
			left := list.rows - read
			plans.TakeStatements(t)
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, next, nil, "alice")
			apitest.RequireTaken(t, "the page "+next, answer, http.StatusOK)
			page := apitest.DecodeBody[documentPage](t, answer)
			pages, read = pages+1, read+len(page.Items)
			listed := 0
			for _, statement := range plans.TakeStatements(t) {
				if !strings.Contains(statement.Text, ordered) {
					continue
				}
				listed++
				for _, node := range explaintest.Nodes(t, statement.Plan) {
					scanned := (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
					if node.Relation == "artifacts" && left > 3*limit && (node.Index != list.index || scanned > limit+1+list.batch) {
						t.Errorf("GET %s, page %d: a %s reads %v rows, want %s and at most %v", list.target, pages, node, scanned, list.index, limit+1+list.batch)
					}
				}
			}
			if listed != 1 {
				t.Errorf("GET %s, page %d: %d statements hold %q, want one", list.target, pages, listed, ordered)
			}
			next = ""
			if page.Next != nil {
				next = *page.Next
			}
		}
		if next != "" || read < list.rows {
			t.Errorf("GET %s: %d pages hold %d rows, want the whole list of at least %d", list.target, pages, read, list.rows)
		}
	}
}
