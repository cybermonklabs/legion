//go:build testhooks

package search_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestMeaningVectorDocumentRemovalRefusesCommentsAndQuestions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "ask"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "CHLD", "A document with a child", "A specification")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Child notes")
			if kind == "comment" {
				apitest.SeedExec(t, database, "add a document comment", `insert into comments (artifact_id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}', 'Comment')`, document.ID)
			} else {
				apitest.SeedExec(t, database, "add a document question", `insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"user","id":"alice"}', 'Question?')`, document.ID)
			}
			response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "ARTIFACT_NOT_UNTOUCHED") {
				t.Fatalf("removal with %s: %d %s", kind, response.Code, response.Body.String())
			}
		})
	}
}
