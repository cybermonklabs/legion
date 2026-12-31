//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZUse(t *testing.T) {
	handler, _, _ := testserver.PreconditionTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "USED", "Use", "Lead.").Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", unquotedRemovalSpec).Artifact.ID
	say := func(what string, response *httptest.ResponseRecorder) {
		t.Logf("USE %s\n  -> %d ETag=%q %.1500s", what, response.Code, response.Header().Get("ETag"), response.Body.String())
	}
	edits := "/api/v2/artifacts/" + document + "/edits"
	ops := []map[string]any{{"op": "delete", "block": "n1"}, {"op": "insert", "after": "end", "markdown": "A last line."}}
	say("a delete and an insert at the end, no token", apitest.DispatchRequest(t, handler, http.MethodPost, edits, map[string]any{"ops": ops}, "alice"))
	say("a delete alone, no token", apitest.DispatchRequest(t, handler, http.MethodPost, edits, map[string]any{"ops": ops[:1]}, "alice"))
	say("wrong input: a delete of a block that does not exist, no token", apitest.DispatchRequest(t, handler, http.MethodPost, edits,
		map[string]any{"ops": []map[string]any{{"op": "delete", "block": "nowhere"}}}, "alice"))
	say("the batch with the document's token", apitest.DispatchRequest(t, handler, http.MethodPost, edits, map[string]any{
		"ops": ops, "precondition": map[string]any{"document": apitest.ReadDocumentPrecondition(t, handler, document).Token}}, "alice"))
	list := "/api/v1/issues/" + issue + "/comments?as_of=2026-12-31T00:00:00Z"
	say("wrong input: comments of an issue at a time before it", apitest.DispatchRequest(t, handler, http.MethodGet, list, nil, "alice"))
	say("wrong input: files of an agent at a past time with no slug", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/agents/ses_a1b2c3d4e5f6/artifacts?as_of=2026-12-31T00:00:00Z", nil, "alice"))
	say("the reference of codes", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/approval-requests",
		map[string]any{}, "alice"))
}
