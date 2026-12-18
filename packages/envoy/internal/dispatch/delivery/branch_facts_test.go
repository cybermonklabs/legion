package delivery

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The read of a repository's default branch keeps what the same answer says of the repository:
// whether it is a fork, and whether GitHub names it otherwise than the name read, compared
// without case as GitHub compares names. A read that fails keeps the facts of the last read that
// named the branch, as it keeps the branch, and a repository never read has no facts. The REST
// repository read answers every field the struct holds from the one answer.
func TestTheRepositoryReadKeepsItsForkAndItsName(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	fake := newFakeGitHub(t)
	answers := map[string]string{
		"acme/widgets": `{"id":7,"full_name":"acme/widgets","default_branch":"main","fork":true,"visibility":"private"}`,
		"acme/plain":   `{"full_name":"Acme/Plain","default_branch":"main","fork":false}`,
		"acme/old":     `{"full_name":"acme/new","default_branch":"main","fork":false}`,
	}
	for repo, answer := range answers {
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			if failing.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"message":"Service Unavailable"}`)
				return
			}
			fmt.Fprint(w, answer)
		})
	}
	client := fake.newTestClient()
	ctx := t.Context()
	branches := &Branches{}
	asked := time.Now()
	for _, row := range []struct {
		repo                string
		fork, renamed, read bool
	}{
		{"acme/widgets", true, false, true},
		{"acme/plain", false, false, true},
		{"acme/old", false, true, true},
	} {
		if branch, read := branches.DefaultBranchOf(ctx, client, row.repo, asked); branch != "main" || read != RepositoryReadable {
			t.Fatalf("DefaultBranchOf(%s) = %q, %v; want main, %v", row.repo, branch, read, RepositoryReadable)
		}
		if fork, renamed, read := branches.RepositoryFacts(nil, row.repo); fork != row.fork || renamed != row.renamed || read != row.read {
			t.Fatalf("RepositoryFacts(%s) = fork %v, renamed %v, read %v; want %v, %v, %v",
				row.repo, fork, renamed, read, row.fork, row.renamed, row.read)
		}
	}
	if fork, renamed, read := branches.RepositoryFacts(nil, "acme/other"); fork || renamed || read {
		t.Fatalf("RepositoryFacts of a repository never read = %v, %v, %v; want all false", fork, renamed, read)
	}

	failing.Store(true)
	if _, read := branches.DefaultBranchOf(ctx, client, "acme/widgets", asked.Add(BranchCommitStaleAfter)); read != RepositoryReadFailed {
		t.Fatalf("DefaultBranchOf(acme/widgets) while GitHub answers 503 = %v, want %v", read, RepositoryReadFailed)
	}
	if fork, renamed, read := branches.RepositoryFacts(nil, "acme/widgets"); !fork || renamed || !read {
		t.Fatalf("RepositoryFacts(acme/widgets) after a failed read = %v, %v, %v; want the last answer's true, false, true",
			fork, renamed, read)
	}

	failing.Store(false)
	token, err := client.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	want := githubapp.Repository{ID: 7, Visibility: "PRIVATE", DefaultBranch: "main", FullName: "acme/widgets", Fork: true}
	if repository, err := client.Repository(ctx, token, "acme", "widgets"); err != nil || repository != want {
		t.Fatalf("Repository(acme/widgets) = %+v, %v; want %+v", repository, err, want)
	}
}
