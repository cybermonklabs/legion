package cireconcile

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// ciHeadOf is the head of pull in the harness's repository as a verify request names it: the
// owner and name GitHub gives the repository.
func ciHeadOf(pull fakePull) contracts.CIHead {
	return contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(pull.number, 10), SHA: pull.sha}
}

// askVerify gives each head one finished check run on GitHub and writes a verify request of each
// in turn, as the listener's summary loop writes one (mustPutVerifyRequest), so their revisions
// are in the order of pulls. It waits until a listing holds every one of them, and answers their
// revisions in the same order.
func (h *harness) askVerify(kv nats.KeyValue, pulls ...fakePull) []uint64 {
	h.t.Helper()
	revisions := make([]uint64, len(pulls))
	for i, pull := range pulls {
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-12-01T00:05:00Z"))
		revisions[i] = h.mustPutVerifyRequest(kv, ciHeadOf(pull), 1)
	}
	for i, pull := range pulls {
		h.waitListed(ciHeadOf(pull), revisions[i])
	}
	return revisions
}

// takeUps is the heads the verify passes took requests of up, in the order they took them up: a
// pass looks each request it takes up again before it starts the request's answer
// (cistore.Writer.VerifyRequest), one after another on the pass's own goroutine, whichever of the
// answers running at once reads GitHub first.
type takeUps struct {
	mu    sync.Mutex
	heads []contracts.CIHead
}

// order is the numbers of the pull requests among pulls in the order a pass first took each one's
// request up.
func (u *takeUps) order(pulls ...fakePull) []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	var order []int64
	for _, head := range u.heads {
		for _, pull := range pulls {
			if head == ciHeadOf(pull) && !slices.Contains(order, pull.number) {
				order = append(order, pull.number)
			}
		}
	}
	return order
}

// takeUpWriter is the CI writer a verify pass binds, which notes in taken each head whose request
// the pass takes up.
type takeUpWriter struct {
	Writer
	taken *takeUps
}

func (w takeUpWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, bool, error) {
	w.taken.mu.Lock()
	w.taken.heads = append(w.taken.heads, head)
	w.taken.mu.Unlock()
	return w.Writer.VerifyRequest(head)
}

// noteTakeUps has every writer the verify passes bind from now on note the heads they take up.
func (h *harness) noteTakeUps() *takeUps {
	taken := &takeUps{}
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return takeUpWriter{Writer: writer, taken: taken}, nil
	}
	return taken
}

// A listener that restarts asks about every head of every record it holds, and most of them are
// heads no one waits on any more, so the verify loop takes up the requests of the current heads of
// open pull requests before the rest, oldest first within each group. The pass lists five
// requests, oldest first: a head its pull request moved past (the row is open at another commit),
// a head of a merged pull request, the current head of an open pull request, a head of a closed
// pull request, and a head Dispatch holds no row of, which counts as open. It takes the open head
// up first and the head with no row second, then the other three oldest first; and it reads each
// of the five whole, once, and answers it.
func TestVerifyAnswersOpenHeadsFirst(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	moved, merged, open, closed, unknown := head(61), head(62), head(63), head(64), head(65)
	h.seedHead(gitHubRepository, moved.number, head(66).sha, "open", longAgo)
	h.seedHead(gitHubRepository, merged.number, merged.sha, "merged", longAgo)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	h.seedHead(gitHubRepository, closed.number, closed.sha, "closed", longAgo)
	pulls := []fakePull{moved, merged, open, closed, unknown}
	revisions := h.askVerify(h.ciBucket(), pulls...)
	taken := h.noteTakeUps()
	before := h.github.count()

	h.verifyPass()

	// What the pass did is read here, on the test's own goroutine, and judged in the subtests.
	order := taken.order(pulls...)
	type answered struct {
		runs, suites int
		recorded     bool
		verifiedRev  uint64
		requestErr   error
	}
	answers := make([]answered, len(pulls))
	for i, pull := range pulls {
		answers[i].runs = len(h.github.sincePath(before, runsOf(pull)))
		answers[i].suites = len(h.github.sincePath(before, suitesOf(pull)))
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
			answers[i].recorded, answers[i].verifiedRev = true, state.VerifiedRev
		}
		_, answers[i].requestErr = h.ci.Get(verifyRequestKey(ciHeadOf(pull)))
	}

	t.Run("the open heads are taken up first, then the rest, oldest first within each", func(t *testing.T) {
		want := []int64{open.number, unknown.number, moved.number, merged.number, closed.number}
		if !slices.Equal(order, want) {
			t.Fatalf("the verify pass took up the heads of pull requests %v in that order, want %v: the open head #%d, the head with no row #%d, then the moved #%d, merged #%d and closed #%d",
				order, want, open.number, unknown.number, moved.number, merged.number, closed.number)
		}
	})
	t.Run("every head is read whole once and answered", func(t *testing.T) {
		for i, pull := range pulls {
			got := answers[i]
			if got.runs != 1 || got.suites != 1 {
				t.Errorf("the verify pass read the check runs of #%d %d times and its check suites %d times, want each once", pull.number, got.runs, got.suites)
			}
			if !got.recorded || got.verifiedRev != revisions[i] {
				t.Errorf("the record of #%d (held: %v) has VerifiedRev %d, want its request's revision %d", pull.number, got.recorded, got.verifiedRev, revisions[i])
			}
			if !errors.Is(got.requestErr, nats.ErrKeyNotFound) {
				t.Errorf("the bucket still holds the verify request of #%d (read: %v), want it answered and deleted", pull.number, got.requestErr)
			}
		}
	})
}

// answerHook is the CI writer a verify pass binds, with during run as the pass writes its answer to
// head's request (MarkVerified), before that write: a moment within the pass's answer to that
// request, after its GitHub read.
type answerHook struct {
	Writer
	head   contracts.CIHead
	during func()
}

func (w answerHook) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	if head == w.head {
		w.during()
	}
	return w.Writer.MarkVerified(ctx, head, revision, stream)
}

// gatedReads is a transport in front of the GitHub stand-in that holds each request to one of
// paths until gate closes, within the request's context, and passes every other request through.
type gatedReads struct {
	base  http.RoundTripper
	paths map[string]bool
	gate  <-chan struct{}
}

func (g *gatedReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.paths[githubtest.Path(r.URL.Path)] {
		select {
		case <-g.gate:
		case <-r.Context().Done():
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, r.Context().Err()
		}
	}
	return g.base.RoundTrip(r)
}

// A request of an open head written while the verify pass answers the requests of heads that are
// not open is taken up before the rest of those: before it takes up each request of that group,
// once an answer has read GitHub since the pass last listed, the pass lists the requests again,
// and takes up first the requests of open heads it has not taken up. The pass lists the requests
// of one merged pull request's head more than it answers at once, so the last waits for a place.
// GitHub holds the check-runs reads of every merged head but the first until the request of an
// open pull request's head is written, which happens while the pass answers the first, and a
// listing holds it before that answer is written. The pass takes the open head up before the last
// merged head, and answers it.
func TestAnOpenHeadAskedWhileTheVerifyPassAnswersTheOthersIsAnsweredBeforeTheRestOfThem(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	merged := make([]fakePull, verifyAnswerConcurrency+1)
	for i := range merged {
		merged[i] = head(int64(71 + i))
		h.seedHead(gitHubRepository, merged[i].number, merged[i].sha, "merged", longAgo)
	}
	first, last, open := merged[0], merged[len(merged)-1], head(89)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	kv := h.ciBucket()
	revisions := h.askVerify(kv, merged...)
	// The client's transport is its own, so no other test's server's Close reaches its
	// connections (http.DefaultTransport's idle connections).
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	gate := make(chan struct{})
	held := map[string]bool{}
	for _, pull := range merged[1:] {
		held[runsOf(pull)] = true
	}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: &gatedReads{base: transport, paths: held, gate: gate}}))
	taken := h.noteTakeUps()
	var asked []uint64
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return answerHook{Writer: writer, head: ciHeadOf(first), during: func() {
			asked = h.askVerify(kv, open)
			close(gate)
		}}, nil
	}

	h.verifyPass()

	if len(asked) != 1 {
		t.Fatal("the verify pass wrote no answer to the first merged head's request, so the open head was never asked for")
	}
	order := taken.order(append(slices.Clone(merged), open)...)
	if at, lastAt := slices.Index(order, open.number), slices.Index(order, last.number); at < 0 || lastAt < 0 || at > lastAt {
		t.Fatalf("the verify pass took up the heads of pull requests %v in that order, want the open head #%d, asked for during the pass, before the last merged head #%d",
			order, open.number, last.number)
	}
	var verified uint64
	if state := h.stateAt(gitHubRepository, open.number, open.sha); state != nil {
		verified = state.VerifiedRev
	}
	if verified != asked[0] {
		t.Fatalf("the open head's record has VerifiedRev %d, want its request's revision %d", verified, asked[0])
	}
	for i, pull := range merged {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != revisions[i] {
			t.Fatalf("the record of the merged #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, revisions[i])
		}
	}
}
