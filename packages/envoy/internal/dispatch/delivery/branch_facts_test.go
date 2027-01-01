package delivery

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
)

func TestTheRepositoryReadKeepsItsForkAndItsName(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	fake := newFakeGitHub(t)
	answers := map[string]string{
		"acme/widgets": `{"id":7,"full_name":"acme/widgets","default_branch":"main","fork":true,"visibility":"private"}`,
		"acme/plain":   `{"full_name":"Acme/Plain","default_branch":"main","fork":false}`,
		"acme/old":     `{"id":9,"full_name":"acme/new","default_branch":"main","fork":false}`,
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
	// The read keeps the full name and GitHub id GitHub answered for the name: an old name of a
	// renamed repository answers with the new name and the repository's id.
	for _, row := range []struct {
		repo          string
		fork, renamed bool
		fullName      string
		id            int64
	}{
		{"acme/widgets", true, false, "acme/widgets", 7},
		{"acme/plain", false, false, "Acme/Plain", 0},
		{"acme/old", false, true, "acme/new", 9},
	} {
		if branch, read := branches.DefaultBranchOf(ctx, client, nil, row.repo, asked); branch != "main" || read != RepositoryReadable {
			t.Fatalf("DefaultBranchOf(%s) = %q, %v; want main, %v", row.repo, branch, read, RepositoryReadable)
		}
		want := RepositoryFacts{Fork: row.fork, Renamed: row.renamed, FullName: row.fullName, ID: row.id}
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
	if facts := branches.RepositoryFacts(nil, "acme/widgets"); facts != (RepositoryFacts{Fork: true, FullName: "acme/widgets", ID: 7}) {
		t.Fatalf("RepositoryFacts(acme/widgets) after a failed read = %+v; want the last answer's fork true, renamed false, name and id", facts)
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

// With no GitHub reader no read is made, and the answer says so: it is not RepositoryUnseen,
// which a reader GitHub refused gets. A reader that holds no App key (githubapp.ErrNoAppKey) is no
// reader either. The process cache keeps that answer for the close-check confirmation
// (CachedDefaultBranch), as it keeps every other.
func TestARepositoryReadWithNoReaderIsNoReaderAndNotUnseen(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/hidden", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	ctx := t.Context()
	branches := &Branches{}
	asked := time.Now()

	if branch, read := branches.DefaultBranchOf(ctx, nil, nil, "acme/widgets", asked); branch != "" || read != RepositoryNoReader {
		t.Fatalf("DefaultBranchOf with no reader = %q, %v; want no branch and %v", branch, read, RepositoryNoReader)
	}
	if _, read := branches.CachedDefaultBranch("acme/widgets"); read != RepositoryNoReader {
		t.Fatalf("the cached answer after a read with no reader = %v, want %v", read, RepositoryNoReader)
	}
	var carry BranchCarry
	if _, read := branches.ReadDefaultBranchOf(ctx, nil, &carry, "acme/plain", asked); read != RepositoryNoReader {
		t.Fatalf("ReadDefaultBranchOf with no reader = %v, want %v", read, RepositoryNoReader)
	}
	keyless, err := githubapp.NewRepositoryReader("", func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 0, time.Time{}, githubapp.ErrNoAppKey
	})
	if err != nil {
		t.Fatal(err)
	}
	if branch, read := branches.DefaultBranchOf(ctx, keyless, nil, "acme/keyless", asked); branch != "" || read != RepositoryNoReader {
		t.Fatalf("DefaultBranchOf with a reader that holds no App key = %q, %v; want no branch and %v", branch, read, RepositoryNoReader)
	}
	if _, read := branches.CachedDefaultBranch("acme/keyless"); read != RepositoryNoReader {
		t.Fatalf("the cached answer after a reader with no App key = %v, want %v", read, RepositoryNoReader)
	}
	if _, read := branches.DefaultBranchOf(ctx, client, nil, "acme/hidden", asked); read != RepositoryUnseen {
		t.Fatalf("DefaultBranchOf of a repository GitHub hides from the reader = %v, want %v", read, RepositoryUnseen)
	}
	if got := RepositoryNoReader.String(); got != "no reader" {
		t.Fatalf("RepositoryNoReader.String() = %q, want %q", got, "no reader")
	}
}
