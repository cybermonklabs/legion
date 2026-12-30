package cireconcile

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func TestTheNamedPullReadSendsNoETag(t *testing.T) {
	t.Parallel()
	github := newFakeGitHub(t)
	github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	github.setPull(gitHubRepository, 7, "open", headSHA)
	client := github.client(nil, githubapp.WithConditionalReads(githubapp.NewConditionalReads()))
	token, err := client.RepositoryToken(t.Context(), gitHubOwner, gitHubName)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	for range 2 {
		if _, status, _, err := client.Read(t.Context(), token, namedPullPath); err != nil || status != http.StatusOK {
			t.Fatalf("warm the shared conditional cache: status %d, error %v", status, err)
		}
	}
	if requests := github.sincePath(0, namedPullPath); len(requests) != 2 || requests[1].ifNoneMatch == "" {
		t.Fatalf("control did not reuse the shared cache: %+v", requests)
	}
	before := github.count()
	r := &Reconciler{GitHub: client}
	pull := pullHead{token: token, scope: client.TokenScope(token), owner: gitHubOwner, repo: gitHubName, number: pullNumber, sha: headSHA}

	for i := range 2 {
		evidence, at, err := r.readNamedPull(t.Context(), pull, &counts{})
		if err != nil || at != nil {
			t.Fatalf("read %d of the pull request: stop %+v, error %v", i+1, at, err)
		}
		if evidence.status != http.StatusOK || evidence.state != "open" || evidence.sha != headSHA {
			t.Fatalf("read %d of the pull request answered %+v, want 200, open, at %s", i+1, evidence, headSHA)
		}
	}

	if github.etagOf(namedPullPath) == "" {
		t.Fatal("GitHub answered the pull request with no ETag, so no read of it could have been conditional")
	}
	reads := github.sincePath(before, namedPullPath)
	if len(reads) != 2 {
		t.Fatalf("GitHub received %d reads of %s, want 2", len(reads), namedPullPath)
	}
	for i, read := range reads {
		if read.ifNoneMatch != "" {
			t.Errorf("read %d of the pull request sent If-None-Match %s, want none, so GitHub answers 200", i+1, read.ifNoneMatch)
		}
	}
}
