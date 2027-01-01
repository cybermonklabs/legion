//go:build testhooks

package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestGitHubAuthorityHooksAreAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/_test/authority?kind=generation&repository=acme/widgets"},
		{http.MethodPost, "/api/v1/github/_test/age"},
	} {
		response := apitest.DispatchRequest(t, handler, target.method, target.path, nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("disabled hook %s: %d", target.path, response.Code)
		}
	}
}

func TestGitHubSnippetHeadersOnBothVersionsKeepOriginalValidationTime(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "aged visibility", `update github_repository_visibility set validated_at = now() - interval '23 hours'`)
	response := rig.response(t, 1, "alice", apitest.SnippetCommit, "main.go")
	answer, _ = testserver.SnippetAnswer(t, response)
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get("X-Dispatch-Snippet-Repository-ID") != "3130" {
		t.Fatalf("headers: %v", response.Header())
	}
	var valid int64
	if _, err := fmt.Sscan(response.Header().Get("X-Dispatch-Snippet-Validity-Ms"), &valid); err != nil || valid <= 0 || valid > 3600000 {
		t.Fatalf("remaining validity: %d %v", valid, err)
	}
	if response.Header().Get("ETag") != "" {
		t.Fatal("snippet response permits conditional reuse")
	}
}

func TestGitHubSnippetBothVersionSchemasDeclareAuthorityHeaders(t *testing.T) {
	t.Parallel()
	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Headers map[string]any `json:"headers"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, core.ApiV2ForTest), &document); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v2/repositories/{owner}/{repo}/snippet"
	headers := document.Paths[path]["get"].Responses["200"].Headers
	for _, name := range []string{"Cache-Control", "X-Dispatch-Snippet-Repository-ID", "X-Dispatch-Snippet-Validity-Ms"} {
		if headers[name] == nil {
			t.Fatalf("%s schema does not declare %s", path, name)
		}
	}
}
