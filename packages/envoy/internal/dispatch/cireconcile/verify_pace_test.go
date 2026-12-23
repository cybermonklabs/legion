package cireconcile

import (
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// timedReads is a transport in front of the GitHub stand-in that notes the moment, on clock, at
// which each request to one of paths reaches it, in the order they reach it.
type timedReads struct {
	base  http.RoundTripper
	clock *clocktest.Fake
	paths map[string]bool

	mu   sync.Mutex
	took []time.Time
}

func (r *timedReads) RoundTrip(request *http.Request) (*http.Response, error) {
	if r.paths[githubtest.Path(request.URL.Path)] {
		r.mu.Lock()
		r.took = append(r.took, r.clock.Now())
		r.mu.Unlock()
	}
	return r.base.RoundTrip(request)
}

// arrivals is the moments the requests to paths have reached the transport so far.
func (r *timedReads) arrivals() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.took)
}

// The verify loop starts its REST requests for heads at most one each 200 ms (VerifyRequestPace),
// across every answer it runs at once, the read requests' answers beside them included: the
// answers running at once bound how many requests are in flight, not how many start, and at 281 ms
// a request, the fastest of six production check-run reads through Dispatch's proxy, eight of them
// could start some 1,700 a minute, past the 900 a minute GitHub's secondary rate limit allows.
// The App holds Commit statuses, so each head is read in three requests: its check runs, its check
// suites and its statuses. Eight heads wait, more than the seven verify answers the pass runs at
// once beside the place it keeps for the read requests (verifyAnswerConcurrency less one), so the
// answers running at once take the loop's starts in turn. A ninth waiting head has a suite GitHub
// still runs, so its answer is held, and the hold reads the head's own pull request by its number
// (retireObsolete) in a fourth request. Two more heads are held on a read request, which the loop
// answers one at a time in that kept place, beside the verify answers. The loop paces on the
// test's clock, which moves one VerifyPace at a time, only while a pace wait is armed and once
// every request a move has let go has reached GitHub, so each request reaches GitHub at the moment
// its start came: every two of the thirty-four did so 200 ms apart or more, every head waiting is
// answered or held, and every read request is answered. A pace each answer kept for its own
// requests alone would let the first requests of the answers start together, and so would a pace
// of zero; a status listing, a named-pull read or a read answer that took none of the loop's starts
// would send its request at the moment the request before it went.
func TestTheVerifyLoopStartsAtMostOneRequestEachVerifyPace(t *testing.T) {
	t.Parallel()
	const wantPace = 200 * time.Millisecond
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	pulls := make([]fakePull, 0, verifyAnswerConcurrency)
	for number := range int64(verifyAnswerConcurrency) {
		pulls = append(pulls, head(51+number))
	}
	running := head(71)
	reading := []fakePull{head(61), head(62)}
	h.listHeads(append(append(slices.Clone(pulls), running), reading...)...)
	paced := clocktest.New(time.Now())
	// The client's transport is its own, so no other test's server's Close reaches its
	// connections (http.DefaultTransport's idle connections).
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	reads := &timedReads{base: transport, clock: paced, paths: map[string]bool{}}
	timeHead := func(pull fakePull) {
		reads.paths[runsOf(pull)] = true
		reads.paths[suitesOf(pull)] = true
		reads.paths["/repos/"+gitHubRepository+"/commits/"+pull.sha+"/status"] = true
	}
	for i, pull := range pulls {
		run := runAt(pull, int64(300+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		timeHead(pull)
	}
	run := runAt(running, 500, "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
	suite := atHead(gitHubRepository, running.sha, checkSuite(902, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z"))
	suite["latest_check_runs_count"] = 1
	h.github.setCheckRuns(gitHubRepository, running.sha, run)
	h.github.setCheckSuites(gitHubRepository, running.sha, suite)
	h.github.setPull(gitHubRepository, running.number, "open", running.sha)
	h.post("check_run", webhookFor("check_run", run, running.number), "d-running")
	timeHead(running)
	namedPull := fmt.Sprintf("/repos/%s/pulls/%d", gitHubRepository, running.number)
	reads.paths[namedPull] = true
	for i, pull := range reading {
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, int64(400+i), "deploy", "completed", "success", "2026-11-22T00:05:00Z"))
		h.writeReadRequest(pull)
		timeHead(pull)
	}
	requests := make([]contracts.CIVerifyRequest, len(pulls))
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	if request := h.waitForRequestOf(running.sha, 0); request.ClaimID == "" {
		t.Fatalf("the verify request of #%d names no claim, so no hold of it reads its pull request: %+v", running.number, request)
	}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	// The first request takes the loop's first start, the clock's present, with no wait. Each
	// later one waits on the clock for its own start, one VerifyPace after the one before, so each
	// move of one VerifyPace lets exactly one go: the one whose start the move reached, its wait
	// armed before the move or after it.
	// A pace wait is a deadline within one VerifyPace of the clock's present: the pass's bound and
	// each answer's own deadline, armed on the same clock, lie many seconds past it.
	paceWaitArmed := func() bool {
		within := paced.Now().Add(VerifyRequestPace)
		return slices.ContainsFunc(paced.Armed(), func(at time.Time) bool { return !at.After(within) })
	}
	for let := 1; ; let++ {
		ended := testwait.Until(t, fmt.Sprintf("the %d requests let go at GitHub, then a pace wait or the pass's end", let), func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
			}
			return false, len(reads.arrivals()) >= let && paceWaitArmed()
		})
		if ended {
			break
		}
		paced.Advance(VerifyRequestPace)
	}

	arrivals := reads.arrivals()
	offsets := make([]time.Duration, len(arrivals))
	for i, at := range arrivals {
		offsets[i] = at.Sub(arrivals[0])
	}
	t.Logf("the verify pass's requests started at %v from its first, on the pace clock", offsets)
	if want := 3*(len(pulls)+1+len(reading)) + 1; len(arrivals) != want {
		t.Fatalf("the verify pass sent %d requests, want %d: the check runs, check suites and statuses of the %d heads waiting, the one held and the %d held on a read request, and one read of the held head's pull request",
			len(arrivals), want, len(pulls), len(reading))
	}
	if got := h.github.countPath(namedPull); got != 1 {
		t.Fatalf("the verify pass read the pull request of the held head %d times, want once", got)
	}
	for i := 1; i < len(offsets); i++ {
		if gap := offsets[i] - offsets[i-1]; gap < wantPace {
			t.Fatalf("requests %d and %d of the verify pass started %v apart, want at least %v", i, i+1, gap, wantPace)
		}
	}
	for i, pull := range pulls {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != requests[i].Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, requests[i].Revision)
		}
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the verify pass left read requests unanswered: %+v", listed)
	}
}
