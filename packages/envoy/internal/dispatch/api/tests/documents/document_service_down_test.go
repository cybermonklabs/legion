//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// An edit with no operation, the name of a version, and the accept and the reject of a suggestion each
// read the document before they write. While the document service cannot load it, each says so at both
// addresses, and not that the server itself failed.
func TestAWriteThatFirstReadsItsDocumentNamesADocumentServiceThatIsDown(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Before.\n")
	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Say after.", "anchor": map[string]any{"artifact": document.ID, "quote": "Before."},
		"suggestion": map[string]string{"replace_with": "After."},
	}, "alice").ID
	down := testserver.ReadingServer(t, database, apitest.FailingLoadStore{VersionedStore: docs.NewPgVersioned(database)}, nil)
	ask := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, down, method, path, body, "alice")
		}
	}
	nothing, name := map[string]any{"ops": []any{}}, map[string]string{"summary": "A name"}
	rows := []answerRow{
		{name: "an edit with no operation at v1", send: ask(http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", nothing)},
		{name: "an edit with no operation at v2", send: ask(http.MethodPost, "/api/v2/artifacts/"+document.ID+"/edits", nothing)},
		{name: "the name of a version at v1", send: ask(http.MethodPost, "/api/v1/artifacts/"+document.ID+"/versions", name)},
		{name: "the name of a version at v2", send: ask(http.MethodPost, "/api/v2/artifacts/"+document.ID+"/versions", name)},
		{name: "the accept of a suggestion at v1", send: ask(http.MethodPost, "/api/v1/comments/"+suggestion+"/accept", nil)},
		{name: "the accept of a suggestion at v2", send: ask(http.MethodPut, "/api/v2/comments/"+suggestion+"/state", map[string]string{"state": "accepted"})},
		{name: "the reject of a suggestion at v1", send: ask(http.MethodPost, "/api/v1/comments/"+suggestion+"/reject", nil)},
		{name: "the reject of a suggestion at v2", send: ask(http.MethodPut, "/api/v2/comments/"+suggestion+"/state", map[string]string{"state": "rejected"})},
	}
	for index := range rows {
		rows[index].status, rows[index].code, rows[index].words = http.StatusServiceUnavailable, "DOC_SERVICE_UNAVAILABLE", docs.ErrServiceUnavailable.Error()
	}
	requireAnswers(t, rows)
}
