//go:build testhooks

package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestTheReadClaimHookEndsEachClaimOnce(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	if _, won, err := dispatchgithub.Claim(t.Context(), rig.database.Pool, apitest.SnippetRepository, "file"); err != nil || !won {
		t.Fatalf("claim a read: %t %v", won, err)
	}
	for _, want := range []int{http.StatusNoContent, http.StatusNotFound} {
		response := apitest.DispatchRequest(t, rig.handlers[0], http.MethodPost, "/api/v1/github/_test/age", map[string]string{"kind": "read_claim"}, "alice")
		if response.Code != want {
			t.Errorf("the hook that ends the claims answers %d %s, want %d", response.Code, response.Body, want)
		}
	}
}

func TestGitHubSnippetHeadersOnBothVersionsKeepOriginalValidationTime(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "aged visibility", `update github_repository_generations set visibility_checked_at = now() - interval '23 hours' where visibility is not null`)
	ofRepository := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)
	for _, target := range []string{
		strings.Replace(ofRepository, "v2", "v1", 1), ofRepository, apitest.SnippetsTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12),
	} {
		response := apitest.DispatchRequest(t, rig.handlers[1], http.MethodGet, target, nil, "alice")
		answer, _ := testserver.SnippetAnswer(t, response)
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
		if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get("X-Dispatch-Snippet-Repository-ID") != "3130" {
			t.Fatalf("%s headers: %v", target, response.Header())
		}
		var valid int64
		if _, err := fmt.Sscan(response.Header().Get("X-Dispatch-Snippet-Validity-Ms"), &valid); err != nil || valid <= 0 || valid > 3600000 {
			t.Fatalf("%s remaining validity: %d %v", target, valid, err)
		}
		if response.Header().Get("ETag") != "" {
			t.Fatal("snippet response permits conditional reuse")
		}
	}
}

func TestGitHubSnippetBothVersionSchemasDeclareAuthorityHeaders(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		var document struct {
			Paths map[string]map[string]struct {
				Responses map[string]struct {
					Headers map[string]any `json:"headers"`
				} `json:"responses"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(testserver.RenderOpenAPI(t, version), &document); err != nil {
			t.Fatal(err)
		}
		paths := []string{fmt.Sprintf("/api/v%d/repositories/{owner}/{repo}/snippet", version)}
		if version == core.ApiV2ForTest {
			paths = append(paths, "/api/v2/snippets")
		}
		for _, path := range paths {
			headers := document.Paths[path]["get"].Responses["200"].Headers
			for _, name := range []string{"Cache-Control", "X-Dispatch-Snippet-Repository-ID", "X-Dispatch-Snippet-Validity-Ms"} {
				if headers[name] == nil {
					t.Fatalf("%s schema does not declare %s", path, name)
				}
			}
		}
	})
}

// TestEnsurePublicKeepsTheFirstDecision seeds a repository that has a generation alone and one that
// has no row, each two times.
func TestEnsurePublicKeepsTheFirstDecision(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const generationAlone, unknown = "acme/generation-alone", "acme/unknown"
	githubtest.SeedGeneration(t, pool, generationAlone, 31)
	for _, repository := range []string{generationAlone, unknown} {
		stored := func() dispatchgithub.RepositoryAuthority {
			t.Helper()
			authority, err := dispatchgithub.Authority(t.Context(), pool, repository, dispatchgithub.Reader{})
			if err != nil || authority.Decision == nil {
				t.Fatalf("the decision on %s: %+v %v", repository, authority.Decision, err)
			}
			return authority
		}
		githubtest.EnsurePublic(t, pool, repository, 3130, 0)
		first := stored()
		if verdict, _ := dispatchgithub.Judge(first.State); verdict != dispatchgithub.Serve || first.RepositoryID != 3130 {
			t.Errorf("%s is judged %v with the id %d, want it served with 3130", repository, verdict, first.RepositoryID)
		}
		githubtest.EnsurePublic(t, pool, repository, 4141, 0)
		if second := stored(); *second.Decision != *first.Decision || second.RepositoryID != first.RepositoryID {
			t.Errorf("a second seed of %s stores %+v of %d, want the first, %+v of %d", repository, *second.Decision, second.RepositoryID, *first.Decision, first.RepositoryID)
		}
	}
}
