package delivery

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestPullRequestOpenOrMergedReadsTheStateGitHubAnswers(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	answers := map[string]string{
		"1": `{"number":1,"state":"open","merged":false,"merged_at":null}`,
		"2": `{"number":2,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`,
		"3": `{"number":3,"state":"closed","merged_at":"2026-11-14T00:00:00Z"}`,
		"4": `{"number":4,"state":"closed","merged":false,"merged_at":null}`,
	}
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		answer, found := answers[r.PathValue("number")]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, answer)
	})
	client := fake.newTestClient()

	for _, row := range []struct {
		name   string
		number int
		want   bool
	}{
		{"an open pull request", 1, true},
		{"a pull request merged, as the single read says it", 2, true},
		{"a pull request merged, as only merged_at says it", 3, true},
		{"a pull request closed without a merge", 4, false},
	} {
		got, err := PullRequestOpenOrMerged(t.Context(), client, "acme/widgets", row.number)
		if err != nil || got != row.want {
			t.Errorf("%s: PullRequestOpenOrMerged = %v, %v, want %v and no error", row.name, got, err, row.want)
		}
	}
	if got, err := PullRequestOpenOrMerged(t.Context(), client, "acme/widgets", 5); !errors.Is(err, ErrPullRequestNotFound) {
		t.Errorf("a pull request GitHub answers 404 for: PullRequestOpenOrMerged = %v, %v, want ErrPullRequestNotFound", got, err)
	}
}

func TestAStoredNameGitHubDoesNotAllowMakesNoGitHubRequest(t *testing.T) {
	t.Parallel()
	const sha = "6767676767676767676767676767676767676767"
	ctx := t.Context()
	var requests atomic.Int32
	client := newAppClient(t, githubtest.Spec{
		Record: func(*http.Request) { requests.Add(1) },
		Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) },
	})

	refused := func(read, name string, err error) {
		t.Helper()
		if !errors.Is(err, refs.ErrNotGitHubRepo) || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
			t.Errorf("%s of %q: error %v, want refs.ErrNotGitHubRepo naming it", read, name, err)
		}
	}
	for _, name := range []string{"acme/..", "acme/", "acme/...git", "acme/.git", "acme/."} {
		_, err := RepositoryHoldsCommit(ctx, client, name, sha)
		refused("RepositoryHoldsCommit", name, err)
		_, err = PullRequestOpenOrMerged(ctx, client, name, 7)
		refused("PullRequestOpenOrMerged", name, err)
		_, err = readRepository(ctx, client, name)
		refused("readRepository", name, err)
		_, err = askGitHubCommitOnBranch(ctx, client, name, "main", sha)
		refused("askGitHubCommitOnBranch", name, err)
	}

	if sent := requests.Load(); sent != 0 {
		t.Fatalf("the stored names sent GitHub %d requests, want none", sent)
	}
}
