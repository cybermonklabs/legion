package delivery

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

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
		repo    string
		answer  githubapp.RepositoryAnswer
		renamed bool
	}{
		{"acme/widgets", githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: "acme/widgets", Fork: true}, false},
		{"acme/plain", githubapp.RepositoryAnswer{DefaultBranch: "main", FullName: "Acme/Plain"}, false},
		{"acme/old", githubapp.RepositoryAnswer{DefaultBranch: "main", FullName: "acme/new"}, true},
	} {
		if got, err := readRepository(ctx, client, row.repo); got != row.answer || err != nil {
			t.Errorf("readRepository(%s) = %+v, %v; want %+v", row.repo, got, err, row.answer)
		}
		if branch, read := branches.DefaultBranchOf(ctx, client, nil, row.repo, asked); branch != "main" || read != RepositoryReadable {
			t.Fatalf("DefaultBranchOf(%s) = %q, %v; want main, %v", row.repo, branch, read, RepositoryReadable)
		}
		want := RepositoryFacts{Fork: row.answer.Fork, Renamed: row.renamed}
		if facts := branches.RepositoryFacts(nil, row.repo); facts != want {
			t.Fatalf("RepositoryFacts(%s) = %+v; want %+v", row.repo, facts, want)
		}
	}
	if facts := branches.RepositoryFacts(nil, "acme/other"); facts != (RepositoryFacts{}) {
		t.Fatalf("RepositoryFacts of a repository never read = %+v; want all false", facts)
	}

	failing.Store(true)
	if _, read := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", asked.Add(BranchCommitStaleAfter)); read != RepositoryReadFailed {
		t.Fatalf("DefaultBranchOf(acme/widgets) while GitHub answers 503 = %v, want %v", read, RepositoryReadFailed)
	}
	if facts := branches.RepositoryFacts(nil, "acme/widgets"); facts != (RepositoryFacts{Fork: true}) {
		t.Fatalf("RepositoryFacts(acme/widgets) after a failed read = %+v; want the last answer's fork true, renamed false", facts)
	}

	failing.Store(false)
	token, err := client.RepositoryToken(ctx, "acme", "widgets")
	if err != nil {
		t.Fatal(err)
	}
	// A report confirms a launch's repository by this ID, so the read keeps it; an answer without
	// one reads as ID 0, which the report treats as unknown.
	for repo, want := range map[string]githubapp.RepositoryAnswer{
		"widgets": {ID: 7, DefaultBranch: "main", FullName: "acme/widgets", Fork: true},
		"plain":   {DefaultBranch: "main", FullName: "Acme/Plain"},
	} {
		if repository, err := client.Repository(ctx, token, "acme", repo); err != nil || repository != want {
			t.Fatalf("Repository(acme/%s) = %+v, %v; want %+v", repo, repository, err, want)
		}
	}
}
