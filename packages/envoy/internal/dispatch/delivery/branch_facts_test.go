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
		repo          string
		fork, renamed bool
	}{
		{"acme/widgets", true, false},
		{"acme/plain", false, false},
		{"acme/old", false, true},
	} {
		if branch, read, _ := branches.DefaultBranchOf(ctx, client, nil, row.repo, asked); branch != "main" || read != RepositoryReadable {
			t.Fatalf("DefaultBranchOf(%s) = %q, %v; want main, %v", row.repo, branch, read, RepositoryReadable)
		}
		if facts := branches.RepositoryFacts(nil, row.repo); facts != (RepositoryFacts{Fork: row.fork, Renamed: row.renamed}) {
			t.Fatalf("RepositoryFacts(%s) = %+v; want fork %v, renamed %v", row.repo, facts, row.fork, row.renamed)
		}
	}
	if facts := branches.RepositoryFacts(nil, "acme/other"); facts != (RepositoryFacts{}) {
		t.Fatalf("RepositoryFacts of a repository never read = %+v; want all false", facts)
	}

	failing.Store(true)
	if _, read, _ := branches.DefaultBranchOf(ctx, client, nil, "acme/widgets", asked.Add(BranchCommitStaleAfter)); read != RepositoryReadFailed {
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

func TestAFailedReadUnderAnotherSpellingLeavesTheRetainedBranchToItsSpelling(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	var reads atomic.Int64
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		if failing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"message":"Service Unavailable"}`)
			return
		}
		fmt.Fprint(w, `{"full_name":"Acme/Tools","default_branch":"main"}`)
	})
	client := fake.newTestClient()
	ctx := t.Context()
	branches := &Branches{}
	asked := time.Now()
	if branch, read, _ := branches.DefaultBranchOf(ctx, client, nil, "Acme/Tools", asked); branch != "main" || read != RepositoryReadable {
		t.Fatalf("the writer's read of Acme/Tools = %q, %v; want main, %v", branch, read, RepositoryReadable)
	}
	failing.Store(true)
	later := asked.Add(BranchCommitStaleAfter)
	if _, read, _ := branches.DefaultBranchOf(ctx, client, nil, "acme/tools", later); read != RepositoryReadFailed {
		t.Fatalf("the writer's read of acme/tools while GitHub answers 503 = %v, want %v", read, RepositoryReadFailed)
	}
	for _, row := range []struct {
		spelling, want string
	}{
		{"acme/tools", ""},
		{"Acme/Tools", "main"},
	} {
		before := reads.Load()
		var carry BranchCarry
		if branch, read, _ := branches.ReadDefaultBranchOf(ctx, client, &carry, row.spelling, later); branch != row.want || read != RepositoryReadFailed {
			t.Errorf("a read-only read of %s = %q, %v; want %q, %v", row.spelling, branch, read, row.want, RepositoryReadFailed)
		}
		if got := reads.Load() - before; got != 1 {
			t.Errorf("the read-only read of %s asked GitHub %d times, want once", row.spelling, got)
		}
	}
}
