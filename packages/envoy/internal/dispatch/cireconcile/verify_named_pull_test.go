package cireconcile

import (
	"net/http"
	"testing"
)

// The verify loop's read of a request's own pull request is the evidence that may stop an
// episode, so it is made of GitHub each time, outside the client's conditional reads: GitHub
// answers that pull request with an ETag, and the second read of it still sends none and is
// answered 200, as the first was.
func TestTheNamedPullReadSendsNoETag(t *testing.T) {
	t.Parallel()
	github := newFakeGitHub(t)
	github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	github.setPull(gitHubRepository, 7, "open", headSHA)
	client := github.client(nil)
	token, err := client.RepositoryToken(t.Context(), gitHubOwner, gitHubName)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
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
	reads := github.sincePath(0, namedPullPath)
	if len(reads) != 2 {
		t.Fatalf("GitHub received %d reads of %s, want 2", len(reads), namedPullPath)
	}
	for i, read := range reads {
		if read.ifNoneMatch != "" {
			t.Errorf("read %d of the pull request sent If-None-Match %s, want none, so GitHub answers 200", i+1, read.ifNoneMatch)
		}
	}
}
