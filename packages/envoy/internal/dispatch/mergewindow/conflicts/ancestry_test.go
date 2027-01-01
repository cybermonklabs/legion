package conflicts_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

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
// history: merge-base exits 128, not 1, so the worker answers that it is missing, not that the
// commit's history lacks the ancestor, and it fetches nothing. The controls run on a copy of the
// store: the walk exits 128 there, and a fetch of the missing commit shows in the check that the
// worker's store still lacks it.
func TestAncestryWithAMissingObjectInTheWalkAnswersMissingAndFetchesNothing(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	g := newAncestryGraph(t, o)
	brokenStore := func(gitDir string) string {
		t.Helper()
		store := filepath.Join(gitDir, "o", "r")
		if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
			t.Fatal(err)
		}
		o.Git(t, gitDir, "init", "--quiet", "--bare", store)
		for _, sha := range []string{g.later, g.beside} {
			copyCommitObject(t, o, store, sha)
		}
		return store
	}
	holdsMerge := func(store string) bool {
		has := exec.CommandContext(t.Context(), "git", "-C", store, "--no-lazy-fetch", "cat-file", "-e", "--", g.merge+"^{commit}")
		has.Env = o.Environment()
		return has.Run() == nil
	}

	control := brokenStore(t.TempDir())
	walk := exec.CommandContext(t.Context(), "git", "-C", control, "merge-base", "--is-ancestor", "--", g.beside, g.later)
	walk.Env = o.Environment()
	if out, err := walk.CombinedOutput(); err == nil || conflicts.ExitedOne(err) {
		t.Fatalf("a walk past the missing merge exited %v, want a failure other than exit 1:\n%s", err, out)
	}
	if holdsMerge(control) {
		t.Fatal("the control store holds the merge before any fetch, so the check cannot show one")
	}
	o.Git(t, control, "fetch", "--quiet", o.URL()+"/o/r.git", g.merge)
	if !holdsMerge(control) {
		t.Fatal("a fetch of the merge did not show in the check, so the check cannot show the worker's fetch")
	}

	gitDir := t.TempDir()
	store := brokenStore(gitDir)
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	if got := askAncestry(t, client, "o/r", g.beside, g.later); got != conflicts.AncestryMissing {
		t.Fatalf("a walk past a missing commit answered %q, want %q", got, conflicts.AncestryMissing)
	}
	if holdsMerge(store) {
		t.Fatal("the worker fetched the missing merge into its store, want no fetch")
	}
}

// A shallow store cannot say where a history ends, so the worker answers missing for it, where a
// whole store answers the same pair.
func TestAncestryFromAShallowStoreAnswersMissing(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	g := newAncestryGraph(t, o)
	gitDir := t.TempDir()
	url := o.URL() + "/o/r.git"
	store := func(name string, depth ...string) string {
		t.Helper()
		dir := filepath.Join(gitDir, "o", name)
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		o.Git(t, gitDir, "init", "--quiet", "--bare", dir)
		o.Git(t, dir, append(append([]string{"fetch", "--quiet"}, depth...), url, g.later)...)
		return dir
	}
	store("whole")
	if got := o.Git(t, store("shallow", "--depth", "1"), "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("the depth-1 fetch left a store that is shallow %q, want true", got)
	}
	server := httptest.NewServer(conflicts.NewHandler(gitDir, url, 1))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	if got := askAncestry(t, client, "o/whole", g.merge, g.later); got != conflicts.AncestryHolds {
		t.Fatalf("the whole store answered %q, want %q", got, conflicts.AncestryHolds)
	}
	if got := askAncestry(t, client, "o/shallow", g.later, g.later); got != conflicts.AncestryMissing {
		t.Errorf("the shallow store answered %q for its tip holding itself, want %q", got, conflicts.AncestryMissing)
	}
}

// A worker with no free slot, or whose store is being written, answers busy at once and reads
// nothing, so its caller asks GitHub without waiting. Once the slot is free and the write ends, the
// same pair is answered from the store.
func TestAncestryAnswersBusyAtOnceWithNoFreeSlotOrWhileItsStoreIsWritten(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	g := newAncestryGraph(t, o)
	gitDir := t.TempDir()
	url := o.URL() + "/o/r.git"
	dir := filepath.Join(gitDir, "o", "r")
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	o.Git(t, gitDir, "init", "--quiet", "--bare", dir)
	o.Git(t, dir, "fetch", "--quiet", url, g.later)
	h := conflicts.NewHandler(gitDir, url, 1)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	if got := askAncestry(t, client, "o/r", g.merge, g.later); got != conflicts.AncestryHolds {
		t.Fatalf("with a free slot the worker answered %q, want %q", got, conflicts.AncestryHolds)
	}
	for _, tc := range []struct {
		name string
		hold func() func()
	}{
		{"no slot is free", func() func() { return conflicts.HoldSlots(t, h) }},
		{"the store is being written", func() func() { return conflicts.HoldStoreWrite(t, h, "o/r") }},
	} {
		release := tc.hold()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		asked := time.Now()
		got, err := client.Ancestry(ctx, conflicts.AncestryRequest{Repo: "o/r", Ancestor: g.merge, Commit: g.later})
		waited := time.Since(asked)
		cancel()
		release()
		if err != nil || got != conflicts.AncestryBusy || waited >= time.Second {
			t.Errorf("%s: the worker answered %q, %v after %s, want %q at once", tc.name, got, err, waited, conflicts.AncestryBusy)
		}
		if got := askAncestry(t, client, "o/r", g.merge, g.later); got != conflicts.AncestryHolds {
			t.Errorf("%s: once released the worker answered %q, want %q", tc.name, got, conflicts.AncestryHolds)
		}
	}
}

// TestAncestryAsksNothingForARequestTheWorkerRefuses sends no call for a request with no exact
// repository, or with ids that are not two full commit ids of one format, and answers missing, so
// that request ends no caller's budget for the worker. The control: a valid request reaches the
// worker, which here refuses it.
func TestAncestryAsksNothingForARequestTheWorkerRefuses(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "refused", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, req := range []conflicts.AncestryRequest{
		{Repo: "o", Ancestor: sha1, Commit: sha1},
		{Repo: "o/r", Ancestor: "abc123", Commit: sha1},
		{Repo: "o/r", Ancestor: sha1, Commit: "HEAD"},
		{Repo: "o/r", Ancestor: sha256, Commit: sha1},
	} {
		if got, err := client.Ancestry(t.Context(), req); err != nil || got != conflicts.AncestryMissing {
			t.Errorf("Ancestry(%+v) = %q, %v, want %q with no error", req, got, err, conflicts.AncestryMissing)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("the requests the worker refuses reached it %d times, want none", got)
	}
	if _, err := client.Ancestry(t.Context(), conflicts.AncestryRequest{Repo: "o/r", Ancestor: sha1, Commit: sha1}); err == nil || calls.Load() != 1 {
		t.Errorf("a valid request answered error %v after %d calls, want the worker's refusal after one call", err, calls.Load())
	}
}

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
