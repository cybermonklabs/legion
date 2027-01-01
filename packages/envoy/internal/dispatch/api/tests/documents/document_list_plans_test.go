//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestEachPageOfALongListOfDocumentsReadsItsOwnRows follows each list of documents, versions and
// definitions of 3,000 rows to its end, 200 rows to a page, and counts the rows that Postgres reads of the
// list's table for the rows of each page. Each page finds them by the index of its order and reads no more
// than its own, the one that shows that another page follows and, where the index holds no id, one batch
// of the sort that puts rows of one time in order.
func TestEachPageOfALongListOfDocumentsReadsItsOwnRows(t *testing.T) {
	t.Parallel()
	const rows, limit, batch = 3000, 200, 64
	database := storetest.Open(t)
	plans := &apitest.ReportedPlans{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: apitest.ExplainedSessions(t, database, plans.Notice)})
	apitest.CreateTestProject(t, handler, "LONG")
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LONG", "title": "Holds many files"}, "alice")).Key
	document := uuid.NewString()
	seed := func(what, sql string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, database, what, sql, args...)
	}
	const file = `insert into artifacts (project_key, issue_key, session_id, slug, name, kind, created_by, created_at) select `
	const made = `, 'file-' || n, 'file-' || n, 'file', '{"kind":"user","id":"alice"}'::jsonb, timestamptz '2026-12-01' + n * interval '1 second' from generate_series(1, $2::int) n`
	seed("the files of an issue", file+`'LONG', $1::text, null`+made, issue, rows)
	seed("the files of a conversation", file+`null, null, $1::text`+made, artifactsSession, rows)
	seed("a file", `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'LONG', 'long', 'long', 'file', '{"kind":"user","id":"alice"}')`, document)
	seedVersions(t, database, document, 1, rows)
	seed("the definitions of a person", `
		insert into definitions (id, person, artifact_id, words, created_at)
		select gen_random_uuid(), 'alice', $1, '{gate}', timestamptz '2026-12-01' + n * interval '1 second' from generate_series(1, $2::int) n`, document, rows)
	for _, table := range []string{"artifacts", "artifact_versions", "definitions"} {
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze "+table); err != nil {
			t.Fatalf("vacuum %s: %v", table, err)
		}
	}

	for _, list := range []struct {
		target, table, index, order string
		batch                       float64
	}{
		{"/api/v2/artifacts?project=LONG", "artifacts", "artifacts_project_created_order", "order by (created_at) asc", 0},
		{"/api/v2/artifacts?issue=" + issue, "artifacts", "artifacts_issue_created_order", "order by (created_at) asc", 0},
		{"/api/v2/artifacts?agent=" + artifactsSession, "artifacts", "artifacts_session_id", "order by (created_at) asc", batch},
		{"/api/v2/projects/LONG/artifacts", "artifacts", "artifacts_project_created_order", "order by (created_at) asc", 0},
		{"/api/v2/issues/" + issue + "/artifacts", "artifacts", "artifacts_issue_created_order", "order by (created_at) asc", 0},
		{"/api/v2/agents/" + artifactsSession + "/artifacts?sort=-created_at", "artifacts", "artifacts_session_id", "order by (created_at) desc", batch},
		{"/api/v2/artifacts/" + document + "/versions", "artifact_versions", "artifact_versions_artifact_id_number_key", "order by (v.number) asc", 0},
		{"/api/v2/artifacts/" + document + "/versions?sort=-number", "artifact_versions", "artifact_versions_artifact_id_number_key", "order by (v.number) desc", 0},
		{"/api/v2/definitions", "definitions", "definitions_person", "order by (created_at) desc", batch},
	} {
		next, pages, read := apitest.WithQuery(list.target, fmt.Sprintf("limit=%d", limit)), 0, 0
		for next != "" && pages < 20 {
			plans.TakeStatements(t)
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, next, nil, "alice")
			apitest.RequireTaken(t, "the page "+next, answer, http.StatusOK)
			page := apitest.DecodeBody[documentPage](t, answer)
			pages, read = pages+1, read+len(page.Items)
			listed := 0
			for _, statement := range plans.TakeStatements(t) {
				if !strings.Contains(statement.Text, list.order) {
					continue
				}
				listed++
				for _, node := range explaintest.Nodes(t, statement.Plan) {
					scanned := (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
					if node.Relation == list.table && (node.Index != list.index || scanned > limit+2+list.batch) {
						t.Errorf("GET %s, page %d: a %s reads %v rows of %s, want %s and at most %v", list.target, pages, node, scanned, list.table, list.index, limit+2+list.batch)
					}
				}
			}
			if listed != 1 {
				t.Errorf("GET %s, page %d: %d statements hold %q, want one", list.target, pages, listed, list.order)
			}
			next = ""
			if page.Next != nil {
				next = *page.Next
			}
		}
		if next != "" || read < rows {
			t.Errorf("GET %s: %d pages hold %d rows, want the whole list of at least %d", list.target, pages, read, rows)
		}
	}
}
