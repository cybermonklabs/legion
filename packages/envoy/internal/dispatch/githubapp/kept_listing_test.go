package githubapp

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	treeOne   = `{"sha":"tree-one","tree":[{"path":"a.md","mode":"100644","type":"blob","sha":"blob-one","size":1}],"truncated":false}`
	treeTwo   = `{"sha":"tree-two","tree":[{"path":"a.md","mode":"100644","type":"blob","sha":"blob-two","size":1}],"truncated":false}`
	truncated = `{"sha":"tree-cut","tree":[],"truncated":true}`
)

type listingGitHub struct {
	*githubtest.ETags
	listing atomic.Pointer[string]
}

func newListingGitHub(t *testing.T, tokens map[string]int64) (*Client, *listingGitHub) {
	t.Helper()
	github := &listingGitHub{}
	github.list(treeOne)
	github.ETags = &githubtest.ETags{Next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listing := *github.listing.Load()
		if listing == "" {
			w.WriteHeader(http.StatusNotFound)
			listing = `{"message":"Not Found"}`
		}
		_, _ = fmt.Fprint(w, listing)
	})}
	client := branchServer(t, github.ServeHTTP)
	for token, installation := range tokens {
		client.RegisterInstallationToken(token, installation, time.Now().Add(time.Hour))
	}
	return client, github
}

func (g *listingGitHub) list(listing string) { g.listing.Store(&listing) }

func TestRefExpectingAnswersTheHeadThatGitHubHolds(t *testing.T) {
	t.Parallel()
	const head = mainCommit
	other := strings.Repeat("ab", 20)
	for _, row := range []struct {
		name, head, expected string
		validator            string
		status               int
	}{
		{"the head is the expected commit", head, head, `"` + head + `"`, http.StatusNotModified},
		{"the head is another commit", other, head, `"` + head + `"`, http.StatusOK},
		{"no commit is expected", head, "", "", http.StatusOK},
		{"a SHA-256 commit is expected", sha256Commit, sha256Commit, `"` + sha256Commit + `"`, http.StatusNotModified},
		{"the branch is gone", "", head, `"` + head + `"`, http.StatusUnprocessableEntity},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github := &githubtest.ETags{Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if row.head == "" {
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
				_, _ = fmt.Fprint(w, row.head)
			})}
			client := branchServer(t, github.ServeHTTP)
			client.RegisterInstallationToken("ghs_first", 1, time.Now().Add(time.Hour))
			got, err := client.RefExpecting(t.Context(), "ghs_first", "acme", "widgets", "main", row.expected)
			if row.head == "" {
				if !errors.Is(err, ErrNoBranch) {
					t.Fatalf("RefExpecting of a branch that is gone = %q, %v; want ErrNoBranch", got, err)
				}
			} else if err != nil || got != row.head {
				t.Fatalf("RefExpecting = %q, %v; want the head %s", got, err, row.head)
			}
			asked := github.Take()
			if len(asked) != 1 || asked[0].IfNoneMatch != row.validator || asked[0].Status != row.status {
				t.Fatalf("GitHub was asked %+v, want one request with If-None-Match %s, answered %d", asked, row.validator, row.status)
			}
		})
	}
}

func TestAListingIsKeptForItsInstallationRepositoryAndDirectory(t *testing.T) {
	t.Parallel()
	client, github := newListingGitHub(t, map[string]int64{"ghs_first": 1, "ghs_renewed": 1, "ghs_other": 2})
	for _, step := range []struct {
		name, token, repo, commit, dir string
		listing                        string
		validated                      bool
		status                         int
		tree                           string
	}{
		{"the first listing", "ghs_first", "widgets", "c1", ".dispatch", treeOne, false, http.StatusOK, "tree-one"},
		{"another commit", "ghs_first", "widgets", "c2", ".dispatch", treeOne, true, http.StatusNotModified, "tree-one"},
		{"another repository with the same listing", "ghs_first", "gadgets", "c2", ".dispatch", treeOne, false, http.StatusOK, "tree-one"},
		{"another directory with the same listing", "ghs_first", "widgets", "c2", ".dispatch/architecture", treeOne, false, http.StatusOK, "tree-one"},
		{"another installation", "ghs_other", "widgets", "c2", ".dispatch", treeOne, false, http.StatusOK, "tree-one"},
		{"another token of the first installation", "ghs_renewed", "widgets", "c3", ".dispatch", treeOne, true, http.StatusNotModified, "tree-one"},
		{"a commit that changes the directory", "ghs_renewed", "widgets", "c4", ".dispatch", treeTwo, true, http.StatusOK, "tree-two"},
		{"the commit after it", "ghs_renewed", "widgets", "c5", ".dispatch", treeTwo, true, http.StatusNotModified, "tree-two"},
		{"a commit without the directory", "ghs_renewed", "widgets", "c6", ".dispatch", "", true, http.StatusNotFound, ""},
		{"a commit that brings it back", "ghs_renewed", "widgets", "c7", ".dispatch", treeTwo, true, http.StatusNotModified, "tree-two"},
	} {
		github.list(step.listing)
		listing, err := client.Dir(t.Context(), step.token, "acme", step.repo, step.commit, step.dir, notes.IsNote)
		if err != nil || listing.SHA != step.tree {
			t.Fatalf("%s: Dir = %+v, %v; want the tree %q", step.name, listing, err, step.tree)
		}
		asked := github.Take()
		if len(asked) != 1 || (asked[0].IfNoneMatch != "") != step.validated || asked[0].Status != step.status {
			t.Fatalf("%s: GitHub was asked %+v, want one request with a validator: %t, answered %d", step.name, asked, step.validated, step.status)
		}
	}
}

func TestATruncatedListingIsRefusedAtTheNextCommitToo(t *testing.T) {
	t.Parallel()
	client, github := newListingGitHub(t, map[string]int64{"ghs_first": 1})
	github.list(truncated)
	for _, commit := range []string{"c1", "c2"} {
		if listing, err := client.Dir(t.Context(), "ghs_first", "acme", "widgets", commit, ".dispatch", notes.IsNote); !errors.Is(err, ErrTreeTruncated) {
			t.Fatalf("Dir at %s = %+v, %v; want ErrTreeTruncated", commit, listing, err)
		}
	}
}

func TestAListingWhoseETagFollowsAnotherFormulaValidatesNoOtherCommit(t *testing.T) {
	t.Parallel()
	client, github := newListingGitHub(t, map[string]int64{"ghs_first": 1})
	github.FixETags("one for every listing")
	for _, at := range []struct{ commit, listing, tree string }{{"c1", treeOne, "tree-one"}, {"c2", treeTwo, "tree-two"}} {
		github.list(at.listing)
		if listing, err := client.Dir(t.Context(), "ghs_first", "acme", "widgets", at.commit, ".dispatch", notes.IsNote); err != nil || listing.SHA != at.tree {
			t.Fatalf("Dir at %s = %+v, %v; want %s", at.commit, listing, err, at.tree)
		}
	}
	asked := github.Take()
	if len(asked) != 2 || slices.ContainsFunc(asked, func(a githubtest.Answered) bool { return a.IfNoneMatch != "" || !a.Paid() }) {
		t.Fatalf("GitHub was asked %+v, want two requests with no validator, each answered in full", asked)
	}
}
