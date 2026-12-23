package cireconcile

import (
	"context"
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
// across every answer it runs at once and the read requests' answers after them: the answers
// running at once bound how many requests are in flight, not how many start, and at 281 ms a
// request, the fastest of six production check-run reads through Dispatch's proxy, eight of them
// could start some 1,700 a minute, past the 900 a minute GitHub's secondary rate limit allows.
// The App holds Commit statuses, so each head is read in three requests: its check runs, its check
// suites and its statuses. Eight heads wait, as many as the loop answers at once
// (verifyAnswerConcurrency), so the eight answers run at once and take the loop's starts in turn.
// A ninth waiting head has a suite GitHub still runs, so its answer is held, and the hold reads
// the head's own pull request by its number (retireObsolete) in a fourth request. Two more heads
// are held on a read request, which the loop answers once the verify requests are answered. The
// loop paces on the test's clock, which moves one VerifyPace at a time, only while a pace wait is
// armed and once every request a move has let go has reached GitHub, so each request reaches
// GitHub at the moment its start came: every two of the thirty-four did so 200 ms apart or more,
// every head waiting is answered or held, and every read request is answered. A pace each answer
// kept for its own requests alone would let the eight first requests start together, and so would
// a pace of zero; a status listing, a named-pull read or a read answer that took none of the
// loop's starts would send its request at the moment the request before it went.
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
	for let := 1; ; let++ {
		ended := testwait.Until(t, fmt.Sprintf("the %d requests let go at GitHub, then a pace wait or the pass's end", let), func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
			}
			return false, len(reads.arrivals()) >= let && len(paced.Armed()) > 0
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

// heldLimitRead is the shared rate limits a client obeys, which hold the client's first read of
// scope's limit until the test lets it go (letGo): a read of the ledger that takes longer than the
// reads beside it, which the test ends when it chooses.
type heldLimitRead struct {
	githubapp.Limits
	scope   string
	release chan struct{}
	once    sync.Once

	mu      sync.Mutex
	read    bool
	holding bool
}

func (l *heldLimitRead) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	if scope == l.scope {
		l.mu.Lock()
		first := !l.read
		l.read = true
		if first {
			l.holding = true
		}
		l.mu.Unlock()
		if first {
			<-l.release
		}
	}
	return l.Limits.Wait(ctx, scope)
}

// held reports whether the first read is held now.
func (l *heldLimitRead) held() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holding
}

// letGo ends the hold of the first read, or of the one to come.
func (l *heldLimitRead) letGo() {
	l.once.Do(func() {
		l.mu.Lock()
		l.holding = false
		l.mu.Unlock()
		close(l.release)
	})
}

// The verify loop's starts are the moments its requests reach GitHub, not the moments they ask
// the client to send them: the client reads the shared rate limits before each request, a
// statement whose time varies, and sends the request after it. Two heads wait, each read in two
// requests, and the client's first read of the installation's limit is held until the loop's
// clock has moved one VerifyPace, while the other head's reads go on. Each of the four requests
// reaches GitHub 200 ms or more after the one before it, and both heads are answered. A start
// taken before the client's read is kept by the held request through its read, and that request
// reaches GitHub at the same moment as the one whose start came after it.
func TestTheVerifyLoopsRequestsReachGitHubAVerifyPaceApartThoughTheClientsLimitReadsTakeUnequalTimes(t *testing.T) {
	t.Parallel()
	const wantPace = 200 * time.Millisecond
	h := newVerifyHarness(t, verdictAppID)
	pulls := []fakePull{head(81), head(82)}
	h.listHeads(pulls...)
	paced := clocktest.New(time.Now())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	reads := &timedReads{base: transport, clock: paced, paths: map[string]bool{}}
	for i, pull := range pulls {
		run := runAt(pull, int64(800+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		reads.paths[runsOf(pull)] = true
		reads.paths[suitesOf(pull)] = true
	}
	requests := make([]contracts.CIVerifyRequest, len(pulls))
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	limits := &heldLimitRead{Limits: h.reconciler.Limits, scope: githubapp.InstallationScope(h.github.installationID()), release: make(chan struct{})}
	h.reconciler.GitHub = h.github.client(limits, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	t.Cleanup(limits.letGo)
	// unfinished is how many heads GitHub has not been sent both requests of.
	unfinished := func() int {
		left := 0
		for _, pull := range pulls {
			if h.github.countPath(runsOf(pull)) == 0 || h.github.countPath(suitesOf(pull)) == 0 {
				left++
			}
		}
		return left
	}
	// The pass is still once each head it has not finished is held in the client's read or waits
	// on the loop's clock. While it is still, the clock moves one VerifyPace, and the held read is
	// let go at the first stillness after the first move.
	moved := false
	for {
		ended := testwait.Until(t, "the verify pass still, every head it has not finished held or waiting on its clock, or its end", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
			}
			waiting := len(paced.Armed())
			if limits.held() {
				waiting++
			}
			left := unfinished()
			return false, left > 0 && waiting == left
		})
		if ended {
			break
		}
		if moved && limits.held() {
			limits.letGo()
			continue
		}
		paced.Advance(VerifyRequestPace)
		moved = true
	}

	arrivals := reads.arrivals()
	offsets := make([]time.Duration, len(arrivals))
	for i, at := range arrivals {
		offsets[i] = at.Sub(arrivals[0])
	}
	t.Logf("the verify pass's requests reached GitHub at %v from its first, on the pace clock", offsets)
	if want := 2 * len(pulls); len(arrivals) != want {
		t.Fatalf("the verify pass sent %d requests, want %d: the check runs and check suites of the %d heads", len(arrivals), want, len(pulls))
	}
	for i := 1; i < len(offsets); i++ {
		if gap := offsets[i] - offsets[i-1]; gap < wantPace {
			t.Fatalf("requests %d and %d of the verify pass reached GitHub %v apart, want at least %v", i, i+1, gap, wantPace)
		}
	}
	for i, pull := range pulls {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != requests[i].Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, requests[i].Revision)
		}
	}
}

// redirectFirst is a transport in front of the GitHub stand-in that answers the first request to
// path with a 307 to the same URL, and hands every other request to base.
type redirectFirst struct {
	base http.RoundTripper
	path string

	mu         sync.Mutex
	redirected bool
}

func (r *redirectFirst) RoundTrip(request *http.Request) (*http.Response, error) {
	r.mu.Lock()
	first := !r.redirected && githubtest.Path(request.URL.Path) == r.path
	r.redirected = r.redirected || first
	r.mu.Unlock()
	if !first {
		return r.base.RoundTrip(request)
	}
	header := http.Header{}
	header.Set("Location", request.URL.String())
	return &http.Response{
		Status: "307 Temporary Redirect", StatusCode: http.StatusTemporaryRedirect,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: http.NoBody, Request: request,
	}, nil
}

// A request GitHub answers with a redirect is sent again to the place the redirect names, and
// GitHub budgets that second request as it budgets the first, so it takes a start of the verify
// loop's own. One head waits, and GitHub answers the first request for its check runs with a 307
// to the same URL, as it answers a read of a repository under a name it moved from. The three
// requests -- the check runs, the check runs again where the redirect sent them, and the check
// suites -- reach GitHub 200 ms or more apart, and the head is answered. A start taken only as the
// client is asked for the check runs sends the redirect's second request at the moment of the
// first.
func TestARedirectsSecondRequestWaitsForTheVerifyLoopsNextStart(t *testing.T) {
	t.Parallel()
	const wantPace = 200 * time.Millisecond
	h := newVerifyHarness(t, verdictAppID)
	pull := head(91)
	h.listHeads(pull)
	run := runAt(pull, 900, "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, pull.sha, run)
	h.post("check_run", webhookFor("check_run", run, pull.number), "d0")
	request := h.waitForRequestOf(pull.sha, 0)
	paced := clocktest.New(time.Now())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	reads := &timedReads{base: &redirectFirst{base: transport, path: runsOf(pull)}, clock: paced, paths: map[string]bool{runsOf(pull): true, suitesOf(pull): true}}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	// The head's requests go one after another, so a wait armed on the loop's clock is the one
	// request in flight.
	for {
		ended := testwait.Until(t, "a wait for the verify loop's next start, or the end of the verify pass", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
			}
			return false, len(paced.Armed()) > 0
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
	t.Logf("the verify pass's requests reached GitHub at %v from its first, on the pace clock", offsets)
	if len(arrivals) != 3 {
		t.Fatalf("the verify pass sent %d requests, want 3: the check runs, the check runs again where the redirect sent them, and the check suites", len(arrivals))
	}
	for i := 1; i < len(offsets); i++ {
		if gap := offsets[i] - offsets[i-1]; gap < wantPace {
			t.Fatalf("requests %d and %d of the verify pass reached GitHub %v apart, want at least %v", i, i+1, gap, wantPace)
		}
	}
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != request.Revision {
		t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, request.Revision)
	}
}
