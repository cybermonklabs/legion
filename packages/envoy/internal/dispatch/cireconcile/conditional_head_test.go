package cireconcile

import (
	"reflect"
	"strings"
	"testing"
)

// The CI reconcile and the verify loop still read each head an event or the listener names, but
// the second read of a head GitHub has not changed since is conditional: each of its requests
// sends the ETag of that page's last answer, and GitHub answers it 304, which costs none of the
// installation's limit. The read answers what the first read answered.
func TestTheSecondReadOfAnUnchangedHeadIsANotModified(t *testing.T) {
	t.Parallel()
	github := newFakeGitHub(t)
	github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	github.setCheckRuns(gitHubRepository, headSHA, checkRun(81, "go-checks", "completed", "success", 15368, "2026-03-01T00:00:00Z"))
	github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", 15368, "2026-03-01T00:00:00Z"))
	client := github.client(nil)
	token, err := client.RepositoryToken(t.Context(), gitHubOwner, gitHubName)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	r := &Reconciler{GitHub: client}
	head := pullHead{token: token, scope: client.TokenScope(token), owner: gitHubOwner, repo: gitHubName, number: pullNumber, sha: headSHA}

	var answers [2]headAnswer
	var ok, notModified [2]int
	for i := range answers {
		from := len(github.received())
		answers[i], err = r.readWhole(t.Context(), head, &counts{})
		if err != nil {
			t.Fatalf("read %d of the head: %v", i+1, err)
		}
		for _, request := range github.received()[from:] {
			if !strings.Contains(request.url, "/commits/"+headSHA+"/") {
				continue
			}
			if request.ifNoneMatch != "" && request.ifNoneMatch == github.etagOf(request.url) {
				notModified[i]++
			} else {
				ok[i]++
			}
		}
	}
	t.Logf("GitHub's answers to two reads of an unchanged head: first read %d 200, %d 304; second read %d 200, %d 304",
		ok[0], notModified[0], ok[1], notModified[1])
	if ok[0] != 2 || notModified[0] != 0 {
		t.Fatalf("the first read was answered %d times 200 and %d times 304, want its check runs and check suites 200", ok[0], notModified[0])
	}
	if ok[1] != 0 || notModified[1] != 2 {
		t.Fatalf("the second read of the unchanged head was answered %d times 200 and %d times 304, want its check runs and check suites 304", ok[1], notModified[1])
	}
	if !reflect.DeepEqual(answers[0], answers[1]) {
		t.Fatalf("the second read answered %+v, want what the first answered %+v", answers[1], answers[0])
	}
}
