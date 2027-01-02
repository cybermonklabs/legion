//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheNewerContentHookWritesAnElementThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: false})
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "newer.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	hook := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/newer-content", nil, "alice")
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document+"?include=text", nil, "alice")
	if hook.Code != http.StatusNotFound || text.Code != http.StatusOK {
		t.Fatalf("without the test hooks: the hook answered %d %s and the read of the text %d %s, want 404 and the document unchanged", hook.Code, hook.Body.String(), text.Code, text.Body.String())
	}
}
