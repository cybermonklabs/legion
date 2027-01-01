package conflicts_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// ancestryGraph is a merge, a later commit whose history holds it, a commit beside it, a commit
// with no common history, and a commit on the merge that the worker's store does not hold until a
// fetch of the merge window's own brings it.
type ancestryGraph struct {
	main, merge, later, beside, unrelated, absent string
}

func newAncestryGraph(t *testing.T, o *mergewindowtest.Origin) ancestryGraph {
	t.Helper()
	work := o.Clone(t)
	g := ancestryGraph{main: o.SHA("main")}
	g.merge = o.Commit(t, work, g.main, "the merge", map[string]string{"merge.txt": "merge\n"})
	g.later = o.Commit(t, work, g.merge, "a later commit holds the merge", map[string]string{"later.txt": "later\n"})
	g.beside = o.Commit(t, work, g.main, "a commit beside the merge", map[string]string{"beside.txt": "beside\n"})
	g.unrelated = o.Git(t, work, "commit-tree", o.Git(t, work, "rev-parse", g.main+"^{tree}"), "-m", "no common history")
	o.Push(t, work, g.unrelated)
	g.absent = o.Commit(t, work, g.merge, "a commit the store has not fetched", map[string]string{"absent.txt": "absent\n"})
	return g
}

// fetchByTheWindow has the worker fetch commits as the merge window's forward-merge questions make
// it fetch them, and fails the test unless the origin took a request for it, so a count of zero
// origin requests later stands for no fetch and not for an origin that counts nothing.
func fetchByTheWindow(t *testing.T, client *conflicts.Client, served *mergewindowtest.StallingOrigin, base string, commits ...string) {
	t.Helper()
	before := served.Taken()
	pairs := make([]conflicts.ForwardMergePair, len(commits))
	for i, commit := range commits {
		pairs[i] = conflicts.ForwardMergePair{From: base, To: commit}
	}
	if _, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs}); err != nil {
		t.Fatalf("the merge window's own fetch: %v", err)
	}
	if served.Taken() == before {
		t.Fatal("the merge window's own fetch took no request of the origin, so the origin's count cannot show a fetch")
	}
}

func askAncestry(t *testing.T, client *conflicts.Client, repo, ancestor, commit string) conflicts.AncestryStatus {
	t.Helper()
	status, err := client.Ancestry(t.Context(), conflicts.AncestryRequest{Repo: repo, Ancestor: ancestor, Commit: commit})
	if err != nil {
		t.Fatalf("Ancestry(%s, %s): %v", ancestor, commit, err)
	}
	return status
}

func TestAncestryAnswersFromTheStoreAloneAndNeverFetches(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	g := newAncestryGraph(t, o)
	served := o.ServeStalling(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), served.URL, 1))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())

	if got := askAncestry(t, client, "o/r", g.merge, g.later); got != conflicts.AncestryMissing {
		t.Fatalf("with no store of o/r the worker answered %q, want %q", got, conflicts.AncestryMissing)
	}
	if got := served.Taken(); got != 0 {
		t.Fatalf("an ancestry question with no store took %d origin requests, want none", got)
	}

	fetchByTheWindow(t, client, served, g.main, g.later, g.beside, g.unrelated)
	fetched := served.Taken()
	for _, tc := range []struct {
		name, ancestor, commit string
		want                   conflicts.AncestryStatus
	}{
		{"identical", g.merge, g.merge, conflicts.AncestryHolds},
		{"the commit descends from the merge", g.merge, g.later, conflicts.AncestryHolds},
		{"the merge descends from the commit", g.later, g.merge, conflicts.AncestryDoesNotHold},
		{"the commit is beside the merge", g.merge, g.beside, conflicts.AncestryDoesNotHold},
		{"unrelated histories", g.merge, g.unrelated, conflicts.AncestryDoesNotHold},
		{"unrelated histories the other way", g.unrelated, g.later, conflicts.AncestryDoesNotHold},
		{"the store lacks the commit", g.merge, g.absent, conflicts.AncestryMissing},
		{"the store lacks the merge", g.absent, g.merge, conflicts.AncestryMissing},
		{"another repository has no store", g.merge, g.later, conflicts.AncestryMissing},
	} {
		repo := "o/r"
		if tc.name == "another repository has no store" {
			repo = "o/other"
		}
		if got := askAncestry(t, client, repo, tc.ancestor, tc.commit); got != tc.want {
			t.Errorf("%s: the worker answered %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := served.Taken() - fetched; got != 0 {
		t.Fatalf("the ancestry questions took %d origin requests, want none: a missing commit waits for the merge window's own fetch", got)
	}

	fetchByTheWindow(t, client, served, g.main, g.absent)
	fetched = served.Taken()
	if got := askAncestry(t, client, "o/r", g.merge, g.absent); got != conflicts.AncestryHolds {
		t.Fatalf("after the merge window's own fetch brought the commit, the worker answered %q, want %q", got, conflicts.AncestryHolds)
	}
	if got := served.Taken() - fetched; got != 0 {
		t.Fatalf("the answer after the merge window's fetch took %d origin requests, want none", got)
	}
}

// A store that holds both commits but not every commit between them fails git's walk of the
// history. The worker answers that it is missing and fetches nothing, though the store is a
// partial clone whose unguarded read would fetch the missing commit from its promisor remote.
func TestAncestryWithAMissingObjectInTheWalkAnswersMissingAndFetchesNothing(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	g := newAncestryGraph(t, o)
	var contacted atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(remote.Close)
	gitDir := t.TempDir()
	store := filepath.Join(gitDir, "o", "r")
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	o.Git(t, gitDir, "init", "--quiet", "--bare", store)
	o.Git(t, store, "config", "remote.origin.url", remote.URL+"/o/r.git")
	o.Git(t, store, "config", "remote.origin.promisor", "true")
	o.Git(t, store, "config", "remote.origin.partialclonefilter", "blob:none")
	for _, sha := range []string{g.later, g.beside} {
		copyCommitObject(t, o, store, sha)
	}
	unguarded := exec.CommandContext(t.Context(), "git", "-C", store, "merge-base", "--is-ancestor", "--", g.beside, g.later)
	unguarded.Env = o.Environment()
	if out, err := unguarded.CombinedOutput(); contacted.Swap(0) == 0 || err == nil || conflicts.ExitedOne(err) {
		t.Fatalf("an unguarded walk past the missing merge must ask the promisor and fail: %v\n%s", err, out)
	}

	server := httptest.NewServer(conflicts.NewHandler(gitDir, remote.URL, 1))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	if got := askAncestry(t, client, "o/r", g.beside, g.later); got != conflicts.AncestryMissing {
		t.Fatalf("a walk past a missing commit answered %q, want %q", got, conflicts.AncestryMissing)
	}
	if n := contacted.Load(); n != 0 {
		t.Fatalf("the worker contacted the remote %d times, want none", n)
	}
}

// copyCommitObject writes commit sha's object alone, from the origin's repository, into store.
func copyCommitObject(t *testing.T, o *mergewindowtest.Origin, store, sha string) {
	t.Helper()
	body := o.Git(t, o.Repository(), "cat-file", "commit", sha)
	write := exec.CommandContext(t.Context(), "git", "-C", store, "hash-object", "-t", "commit", "-w", "--stdin")
	write.Env = o.Environment()
	write.Stdin = bytes.NewReader([]byte(body + "\n"))
	out, err := write.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != sha {
		t.Fatalf("write commit %s into the store: %v\n%s", sha, err, out)
	}
}
