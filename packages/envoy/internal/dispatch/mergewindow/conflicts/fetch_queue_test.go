package conflicts_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fetchCalls(t testing.TB, h http.Handler) int64 {
	t.Helper()
	st, ok := conflicts.Stats(h, mergewindowtest.Repo)
	if !ok {
		t.Fatalf("Stats has no %s", mergewindowtest.Repo)
	}
	return st.Git["fetch"].Calls
}

func warmedWorker(t *testing.T, o *mergewindowtest.Origin, work, originURL string) (h http.Handler, client *conflicts.Client, base, protected string) {
	t.Helper()
	base = o.SHA("main")
	protected = o.Commit(t, work, base, "add protected", map[string]string{"protected.txt": "protected\n"})
	warm := o.Commit(t, work, base, "add warm", map[string]string{"warm.txt": "warm\n"})
	h = conflicts.NewHandler(t.TempDir(), originURL, 2)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client = conflicts.NewClient(server.URL, server.Client())
	askAnswered(t, client, base, protected, warm)
	return h, client, base, protected
}

func askAnswered(t testing.TB, client *conflicts.Client, base, protected, head string) {
	t.Helper()
	if err := ask(t.Context(), client, base, protected, head); err != nil {
		t.Fatal(err)
	}
}

func ask(ctx context.Context, client *conflicts.Client, base, protected, head string) error {
	res, err := client.Conflicts(ctx, conflicts.Request{Repo: mergewindowtest.Repo, Base: base,
		Questions: []conflicts.Question{{Head: head, Protected: protected}}})
	if err != nil {
		return fmt.Errorf("the question about %s: %w", head, err)
	}
	if a := res.Answers[0]; a.Verdict == conflicts.VerdictError {
		return fmt.Errorf("the question about %s: %+v, want an answer", head, a)
	}
	return nil
}

// TestOneFetchTakesTheCommitsOfTheRequestsWaitingOnIt: a worker that holds none of a base's commits
// is sent a pass's requests at once, and the fetch lock serializes them. The request that takes the
// lock fetches the commits the requests waiting behind it lack with its own, so each of those finds
// its commits already there and fetches nothing: a cold worker runs a few fetches over a pass
// rather than one for each of its requests.
func TestOneFetchTakesTheCommitsOfTheRequestsWaitingOnIt(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	h, client, base, protected := warmedWorker(t, o, work, o.URL())
	heads := []string{
		o.Commit(t, work, base, "add first", map[string]string{"first.txt": "first\n"}),
		o.Commit(t, work, base, "add second", map[string]string{"second.txt": "second\n"}),
	}

	release := conflicts.HoldFetch(t, h, mergewindowtest.Repo)
	before := fetchCalls(t, h)
	answered := make(chan error, len(heads))
	for _, head := range heads {
		go func() { answered <- ask(t.Context(), client, base, protected, head) }()
	}
	testwait.Eventually(t, "both requests waiting on the fetch lock with their heads", func() bool {
		wanted := conflicts.CommitsWanted(t, h, mergewindowtest.Repo)
		return slices.Contains(wanted, heads[0]) && slices.Contains(wanted, heads[1])
	})
	release()
	for range heads {
		if err := testwait.Receive(t, "a request's answer", answered); err != nil {
			t.Fatal(err)
		}
	}
	if n := fetchCalls(t, h) - before; n != 1 {
		t.Fatalf("the two requests ran %d fetches, want 1: the request that takes the fetch lock fetches the head of the request waiting on it", n)
	}
}

// TestACommitTheRemoteLacksFailsOnlyTheRequestThatAsked: the request that holds the fetch lock adds
// the commits of the requests waiting on it to its fetch, and a commit the remote lacks fails that
// fetch. The holder then fetches its own commits alone and answers them: another request's bad
// commit is not its error. The request that asked about the commit the remote lacks takes that
// error itself.
func TestACommitTheRemoteLacksFailsOnlyTheRequestThatAsked(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	h, client, base, protected := warmedWorker(t, o, work, o.URL())
	holding := o.Commit(t, work, base, "add holding", map[string]string{"holding.txt": "holding\n"})
	absent := strings.Repeat("c", 40)

	if err := ask(t.Context(), client, base, protected, absent); err == nil {
		t.Fatalf("the question about %s, which the remote lacks, was answered, want its own error", absent)
	}
	conflicts.WantCommits(t, h, mergewindowtest.Repo, absent)
	before := fetchCalls(t, h)
	askAnswered(t, client, base, protected, holding)
	if n := fetchCalls(t, h) - before; n != 2 {
		t.Fatalf("the request that held the fetch lock ran %d fetches, want 2: the fetch of both commits, which the one the remote lacks failed, and the fetch of its own alone", n)
	}
}

// TestACancelledFetchLeavesTheWaitingRequestItsOwnCommit: the request that holds the fetch lock
// fetches the commits of the requests waiting on it, and its own caller gives up while the remote
// holds that fetch. It records none of those commits, so the request that waited fetches its own
// and is answered: a commit a cancelled fetch left behind never reads as one the clone holds.
func TestACancelledFetchLeavesTheWaitingRequestItsOwnCommit(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	origin := o.ServeStalling(t)
	h, client, base, protected := warmedWorker(t, o, work, origin.URL)
	waiting := o.Commit(t, work, base, "add waiting", map[string]string{"waiting.txt": "waiting\n"})
	holding := o.Commit(t, work, base, "add holding", map[string]string{"holding.txt": "holding\n"})

	conflicts.WantCommits(t, h, mergewindowtest.Repo, waiting)
	stalled := origin.HoldOnce(holding)
	ctx, cancel := context.WithCancel(t.Context())
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- ask(ctx, client, base, protected, holding) }()
	testwait.Receive(t, "the origin holding the fetch of both commits", stalled)
	cancel()
	if err := testwait.Receive(t, "the cancelled request's end", gaveUp); err == nil {
		t.Fatal("the request whose caller gave up while the origin held its fetch was answered, want its caller's error")
	}
	conflicts.HoldFetch(t, h, mergewindowtest.Repo)()

	before := fetchCalls(t, h)
	askAnswered(t, client, base, protected, waiting)
	if n := fetchCalls(t, h) - before; n != 1 {
		t.Fatalf("the request whose commit the cancelled fetch named ran %d fetches, want 1: that fetch brought it no commit", n)
	}
}
