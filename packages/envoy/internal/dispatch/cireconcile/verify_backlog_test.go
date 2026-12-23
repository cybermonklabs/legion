package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// verifyAnswerBound is the longest a verify request may wait from its write to its answer:
	// the requested-heads load test's bound, loadtest's crAnswerBound (loadtest/ci_requested.go).
	verifyAnswerBound = 10 * time.Minute

	// backlogHeads is a chosen stress input: loadgen's -held-heads-reference-max 719, a sample of
	// the CI reconcile's heads_held (loadtest/README.md). heads_held counts no verify requests a
	// listener held at once, so 719 is no measured verify-queue maximum.
	backlogHeads = 719

	// gitHubLatency is loadgen's -github-latency 688ms, how long its fake GitHub waits before it
	// answers each check-runs, check-suites and status read.
	gitHubLatency = 688 * time.Millisecond
)

// fakeGitHubLatency is a transport in front of the GitHub stand-in. It holds each request to one
// of paths for gitHubLatency on clock, from the moment the request reaches it, within the
// request's context, and then forwards it; every other request passes straight through. It keeps
// how many requests it sent the stand-in, and the most it had in flight at once, each from the
// moment the request reached it to the stand-in's answer.
type fakeGitHubLatency struct {
	base  http.RoundTripper
	clock *clocktest.Fake
	paths map[string]bool

	mu       sync.Mutex
	sent     int
	inFlight int
	most     int
}

func (r *fakeGitHubLatency) RoundTrip(request *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sent++
	r.inFlight++
	r.most = max(r.most, r.inFlight)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()
	if r.paths[githubtest.Path(request.URL.Path)] {
		if err := r.clock.Sleep(request.Context(), gitHubLatency); err != nil {
			return nil, err
		}
	}
	return r.base.RoundTrip(request)
}

// requests is how many requests the transport sent the stand-in, and the most it had in flight at
// once.
func (r *fakeGitHubLatency) requests() (sent, most int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent, r.most
}

// backlogPass is what the writer of one verify pass saw, on the pace clock: its first listing of
// the verify requests, every head any of its listings named, the heads whose answer is running,
// the most that ran at once, the moment each head's answer was stamped (MarkVerified), and the
// heads whose answer ended. An answer runs from its lookup of the head's request (VerifyRequest),
// which the pass makes as it takes the request up, after it asked whether it goes on, to the
// delete of that request (DoneVerifying), the last thing the answer does; every answer in this
// test succeeds, so each makes both calls, and the most counted is no more than the answers that
// ran at once. bound is the moment the pass's own bound falls (verifyPassTimeout): the pass arms it
// as it begins, and nothing moves the clock before an answer of the pass runs. The test asserts
// none of these counts: the driver reads how many answers of the pass run, and the test logs the
// rest.
type backlogPass struct {
	clock         *clocktest.Fake
	bound         time.Time
	mu            sync.Mutex
	listings      int
	first         []contracts.CIVerifyRequest
	listed        map[contracts.CIHead]bool
	answering     map[contracts.CIHead]bool
	mostAnswering int
	marks         map[contracts.CIHead]time.Time
	ended         map[contracts.CIHead]bool
}

func newBacklogPass(clock *clocktest.Fake) *backlogPass {
	return &backlogPass{
		clock:     clock,
		bound:     clock.Now().Add(verifyPassTimeout),
		listed:    make(map[contracts.CIHead]bool),
		answering: make(map[contracts.CIHead]bool),
		marks:     make(map[contracts.CIHead]time.Time),
		ended:     make(map[contracts.CIHead]bool),
	}
}

// timers is how many timers the pass has armed on the pace clock when each answer it runs waits
// on it: the pass's bound until it falls, and for each answer its own deadline
// (verifyRequestTimeout) and the one wait it is in. It is false while no answer runs.
func (p *backlogPass) timers() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	running := len(p.answering)
	if running == 0 {
		return 0, false
	}
	timers := 2 * running
	if p.clock.Now().Before(p.bound) {
		timers++
	}
	return timers, true
}

// backlogWriter is the writer one verify pass binds, which keeps what the pass did in pass.
type backlogWriter struct {
	Writer
	pass *backlogPass
}

func (w *backlogWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	requests, err := w.Writer.VerifyRequests(ctx)
	if err == nil {
		w.pass.mu.Lock()
		if w.pass.listings == 0 {
			w.pass.first = slices.Clone(requests)
		}
		w.pass.listings++
		for _, request := range requests {
			w.pass.listed[request.Head] = true
		}
		w.pass.mu.Unlock()
	}
	return requests, err
}

func (w *backlogWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, bool, error) {
	w.pass.mu.Lock()
	w.pass.answering[head] = true
	w.pass.mostAnswering = max(w.pass.mostAnswering, len(w.pass.answering))
	w.pass.mu.Unlock()
	return w.Writer.VerifyRequest(head)
}

func (w *backlogWriter) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	changed, err := w.Writer.MarkVerified(ctx, head, revision, stream)
	if err == nil {
		w.pass.mu.Lock()
		if _, marked := w.pass.marks[head]; !marked {
			w.pass.marks[head] = w.pass.clock.Now()
		}
		w.pass.mu.Unlock()
	}
	return changed, err
}

func (w *backlogWriter) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	err := w.Writer.DoneVerifying(ctx, head, revision)
	w.pass.mu.Lock()
	delete(w.pass.answering, head)
	w.pass.ended[head] = true
	w.pass.mu.Unlock()
	return err
}

// driveBacklogPass moves the pace clock until the pass returns. It moves only when every answer
// of the pass that runs waits on that clock, each on one timer beside its own deadline: the pace
// wait of its next request, or the latency of the request GitHub holds (backlogPass.timers). It
// then moves to the earliest timer armed. SetWhen counts them again under the fake's lock before it
// moves, so a timer armed after the wait still stops the move, and no moment is passed over. A pass
// with no answer running waits for its return, or for its next answer, and moves nothing.
func driveBacklogPass(t *testing.T, paced *clocktest.Fake, pass *backlogPass, returned <-chan struct{}) {
	t.Helper()
	for {
		ended := testwait.Until(t, "the verify pass's return, or every answer it runs waiting on the pace clock", func() (bool, bool) {
			select {
			case <-returned:
				return true, true
			default:
			}
			want, running := pass.timers()
			return false, running && len(paced.Armed()) == want
		})
		if ended {
			return
		}
		want, _ := pass.timers()
		paced.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || len(armed) != want {
				return now, false
			}
			return armed[0], true
		})
	}
}

// waitForBacklogRequest drives the listener only until its request is durable, then waits for the
// process's watch to deliver that revision without moving listener time. Watch lag is not another
// debounce: driving through it can age older observations past the harness's one-hour TTL.
func (h *harness) waitForBacklogRequest(pull fakePull) contracts.CIVerifyRequest {
	h.t.Helper()
	head := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: fmt.Sprint(pull.number), SHA: pull.sha}
	revision := drivenUntil(h, "the listener's durable verify request", func() (uint64, bool) {
		entry, err := h.ci.GetFromLeader(h.giveUp, verifyRequestKey(head))
		if errors.Is(err, nats.ErrKeyNotFound) {
			return 0, false
		}
		if err != nil {
			h.t.Fatalf("read the listener's verify request: %v", err)
		}
		return entry.Revision(), true
	})
	return h.waitListed(head, revision)
}

// A verify request the listener writes while a long verify pass answers the requests it listed
// is answered within ten minutes of its write, at its own revision, and every older request is
// answered too. The 719 older requests are a chosen stress input, not a measured queue. Each head
// is read in three requests (check runs, check suites and commit statuses), and the stand-in
// answers each 688 ms after it reaches it, the same for every read. No CI read request waits, so
// the test says nothing of uneven latency, or of the read requests a pass answers beside its
// verify requests. The new request waits behind the older ones: the listing is oldest first. The
// next pass starts VerifyInterval after a pass started, at once after a pass longer than that, and
// VerifyInterval after the return of a pass that reached its 30-second bound. The test calls Verify
// directly rather than through duty.WokenLoop, so the loop's own gap is not exercised, and every
// span it judges or logs is simulated time on the pace clock. It judges the wait at this input
// alone; an implementation that answers the new request sooner passes too.
func TestAVerifyRequestWrittenDuringALongPassIsAnsweredWithinTheBound(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	// The backlog's heads, and X, the head whose request is written during the first pass, last.
	pulls := make([]fakePull, backlogHeads+1)
	paths := make(map[string]bool, 3*len(pulls))
	for i := range pulls {
		pulls[i] = head(int64(10000 + i))
		paths[runsOf(pulls[i])] = true
		paths[suitesOf(pulls[i])] = true
		paths["/repos/"+gitHubRepository+"/commits/"+pulls[i].sha+"/status"] = true
	}
	x := backlogHeads
	h.listHeads(pulls...)
	requests := make([]contracts.CIVerifyRequest, len(pulls))
	writeRequest := func(i int) {
		pull := pulls[i]
		run := runAt(pull, int64(20000+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("backlog-%d", i))
	}
	// Write the backlog before driving the summary loop: one debounce per head would consume
	// almost the harness's one-hour TTL before Verify even starts.
	for i := range backlogHeads {
		writeRequest(i)
	}
	for i := range backlogHeads {
		requests[i] = h.waitForBacklogRequest(pulls[i])
	}
	t.Logf("seeding the %d backlog heads advanced simulated listener time by %v", backlogHeads, h.ciClock.Now().Sub(harnessStart))

	paced := clocktest.New(time.Now())
	// The client's transport is its own, so no other test's server's Close reaches its
	// connections (http.DefaultTransport's idle connections).
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	gitHub := &fakeGitHubLatency{base: transport, clock: paced, paths: paths}
	// timedReads notes each head read's arrival before gitHub holds it.
	reads := &timedReads{base: gitHub, clock: paced, paths: paths}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace
	open := h.reconciler.Open
	answered := make(map[contracts.CIHead]time.Time, len(pulls))
	var writtenAt time.Time
	var firstLength time.Duration
	var firstReads, firstListed, firstBacklog, answeredIn, mostAnswering int
	for number := 1; ; number++ {
		// Only the writer the pass binds first is wrapped: the harness's own listings during
		// the pass (waitForBacklogRequest) go through a writer of their own.
		pass := newBacklogPass(paced)
		var once sync.Once
		h.reconciler.Open = func() (Writer, error) {
			writer, err := open()
			if err != nil {
				return nil, err
			}
			once.Do(func() { writer = &backlogWriter{Writer: writer, pass: pass} })
			return writer, nil
		}
		started := paced.Now()
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			h.reconciler.Verify(h.ctx)
		}()
		t.Cleanup(func() { testwait.Receive(t, "the end of the backlog's verify pass", returned) })
		if number == 1 {
			// The clock does not move until X's request is written, so the first head read,
			// which reached GitHub, is still held there, and the pass is still answering.
			testwait.Until(t, "the first head read of the first verify pass", func() (int, bool) {
				select {
				case <-returned:
					t.Fatal("the first verify pass returned before it sent a head read")
				default:
				}
				arrivals := len(reads.arrivals())
				return arrivals, arrivals > 0
			})
			pass.mu.Lock()
			listings, first := pass.listings, listed{Requests: pass.first}
			pass.mu.Unlock()
			if listings == 0 {
				t.Fatal("the first verify pass sent a head read before it listed the verify requests")
			}
			writeRequest(x)
			requests[x] = h.waitForBacklogRequest(pulls[x])
			writtenAt = paced.Now()
			if first.holdsHead(requests[x].Head) {
				t.Fatal("the first verify pass's listing holds X, so X's request was written before the listing")
			}
			firstListed = len(first.Requests)
			for _, request := range requests[:backlogHeads] {
				if first.holds(request.Head, request.Revision) {
					firstBacklog++
				}
			}
		}
		driveBacklogPass(t, paced, pass, returned)
		if number == 1 {
			firstLength = paced.Now().Sub(started)
			firstReads = len(reads.arrivals())
		}
		mostAnswering = max(mostAnswering, pass.mostAnswering)
		before := len(answered)
		for head, at := range pass.marks {
			if _, held := answered[head]; !held {
				answered[head] = at
			}
		}
		if _, held := answered[requests[x].Head]; held && answeredIn == 0 {
			answeredIn = number
		}
		if len(answered) == len(requests) {
			break
		}
		if len(answered) == before {
			for i, request := range requests {
				if _, held := answered[request.Head]; held {
					continue
				}
				state := h.stateAt(gitHubRepository, pulls[i].number, pulls[i].sha)
				failed := h.reconciler.verifyFailed[verifyHeadKey(request.Head)]
				t.Fatalf("verify pass %d answered no head; %d of %d heads are answered; first unanswered head %+v at request %d; record: %+v; backoff: %+v at simulated listener time %v; logs:\n%s",
					number, len(answered), len(requests), request.Head, request.Revision, state, failed, h.ciClock.Now(), h.logs.String())
			}
		}
		// The loop's next pass is due VerifyInterval after this one started (duty.WokenLoop's
		// MinGap), at once after a pass longer than that, and VerifyInterval after this one
		// returned where it reached its bound (Verify).
		next := started.Add(VerifyInterval)
		if !paced.Now().Before(pass.bound) {
			next = paced.Now().Add(VerifyInterval)
		}
		if paced.Now().Before(next) {
			paced.Set(next)
		}
	}

	for i, pull := range pulls {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != requests[i].Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, requests[i].Revision)
		}
	}
	wait := answered[requests[x].Head].Sub(writtenAt)
	sent, mostInFlight := gitHub.requests()
	t.Logf("verifyAnswerConcurrency %d, on the pace clock: the first verify pass lasted %v and listed %d requests, %d of the %d backlog heads; "+
		"X's request waited %v from its write to its answer, in pass %d; the passes sent GitHub %d requests, %d of them head reads, %d in the first pass; "+
		"at most %d head answers ran at once, and at most %d requests to GitHub were in flight at once",
		verifyAnswerConcurrency, firstLength, firstListed, firstBacklog, backlogHeads,
		wait, answeredIn, sent, len(reads.arrivals()), firstReads,
		mostAnswering, mostInFlight)
	if wait > verifyAnswerBound {
		t.Fatalf("X's request waited %v on the pace clock from its write to its answer, past %v: the first verify pass lasted %v over %d backlog heads at a VerifyPace of %v",
			wait, verifyAnswerBound, firstLength, backlogHeads, VerifyRequestPace)
	}
}

// laggingBacklogListing presents one listing made before a request's delivery, then the watch's
// current copy. A watch that follows its bucket may still be behind its latest writes.
type laggingBacklogListing struct {
	Writer
	lagged bool
}

func (w *laggingBacklogListing) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	if !w.lagged {
		w.lagged = true
		return nil, nil
	}
	return w.Writer.VerifyRequests(ctx)
}

// A request already durable but not yet delivered by the process's watch must not move listener
// time. Another webhook arms a real summary-loop tick, so using the clock-driving wait for that
// stale listing would run the tick deterministically, not just when the machine is slow.
func TestTheBacklogWaitDoesNotAgeRequestsWhileTheVerifyWatchCatchesUp(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := []fakePull{head(11000), head(11001)}
	h.listHeads(pulls...)
	write := func(i int) {
		pull := pulls[i]
		run := runAt(pull, int64(21000+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("watch-lag-%d", i))
	}
	write(0)
	first := h.waitForBacklogRequest(pulls[0])
	write(1)
	before := h.ciClock.Now()
	h.ciClock.AwaitArmedAt(t, "the summary-loop tick for the other webhook", before.Add(listenerTick))
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	lagging := &laggingBacklogListing{Writer: writer}
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) { return lagging, nil }
	got := h.waitForBacklogRequest(pulls[0])
	h.reconciler.Open = open
	if got != first {
		t.Fatalf("the request after watch lag is %+v, want its original %+v", got, first)
	}
	if after := h.ciClock.Now(); !after.Equal(before) {
		t.Fatalf("waiting for watch delivery aged listener time by %v", after.Sub(before))
	}
	t.Log("one stale verify listing with a summary-loop tick armed advanced listener time by 0s")
	second := h.waitForBacklogRequest(pulls[1])
	h.verifyPass()
	for i, request := range []contracts.CIVerifyRequest{first, second} {
		if state := h.stateAt(gitHubRepository, pulls[i].number, pulls[i].sha); state == nil || state.VerifiedRev != request.Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its original request's %d", pulls[i].number, state, request.Revision)
		}
	}
}
