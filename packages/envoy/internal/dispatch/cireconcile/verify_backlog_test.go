package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	verifyAnswerBound = 10 * time.Minute

	backlogHeads = 719

	gitHubLatency = 688 * time.Millisecond
)

type fakeGitHubLatency struct {
	base    http.RoundTripper
	clock   *clocktest.Fake
	paths   map[string]bool
	latency time.Duration
	slow    map[string]time.Duration

	mu       sync.Mutex
	sent     int
	inFlight int
	most     int
}

func (r *fakeGitHubLatency) RoundTrip(request *http.Request) (*http.Response, error) {
	path := githubtest.Path(request.URL.Path)
	r.mu.Lock()
	r.sent++
	r.inFlight++
	r.most = max(r.most, r.inFlight)
	timed, latency := r.paths[path], cmp.Or(r.slow[path], r.latency, gitHubLatency)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inFlight--
		r.mu.Unlock()
	}()
	if timed {
		if err := r.clock.Sleep(request.Context(), latency); err != nil {
			return nil, err
		}
	}
	return r.base.RoundTrip(request)
}

func (r *fakeGitHubLatency) time(paths ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, path := range paths {
		r.paths[path] = true
	}
}

func (r *fakeGitHubLatency) requests() (sent, most int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent, r.most
}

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

func (p *backlogPass) settled(armed int) (want int, settled, ended bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	running := len(p.answering)
	if running == 0 {
		return 0, false, armed == 0
	}
	want = 2 * running
	open := p.clock.Now().Before(p.bound)
	if open {
		want++
	}
	full := running == verifyAnswerConcurrency || running+len(p.ended) == len(p.listed) || !open
	return want, full && armed == want, false
}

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

func (w *backlogWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error) {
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

func (w *backlogWriter) DoneVerifying(ctx context.Context, request contracts.CIVerifyRequest) error {
	err := w.Writer.DoneVerifying(ctx, request)
	w.pass.mu.Lock()
	delete(w.pass.answering, request.Head)
	w.pass.ended[request.Head] = true
	w.pass.mu.Unlock()
	return err
}

func driveBacklogPass(t *testing.T, paced *clocktest.Fake, pass *backlogPass, returned <-chan struct{}) {
	t.Helper()
	bounded := testwait.Until(t, "the verify pass's bound armed on the pace clock, or the pass's return", func() (bool, bool) {
		select {
		case <-returned:
			return false, true
		default:
		}
		return true, slices.ContainsFunc(paced.Armed(), pass.bound.Equal)
	})
	for bounded {
		var want int
		var ended bool
		paced.AwaitArmedWhere(t, "every answer of the verify pass waiting on the pace clock with no place left it can fill, or every answer ended", func(armed []time.Time) bool {
			var settled bool
			want, settled, ended = pass.settled(len(armed))
			return settled || ended
		})
		if ended {
			break
		}
		paced.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || len(armed) != want {
				return now, false
			}
			return armed[0], true
		})
	}
	testwait.Receive(t, "the end of the backlog's verify pass", returned)
}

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

func TestAVerifyRequestWrittenDuringALongPassIsAnsweredWithinTheBound(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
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
	for i := range backlogHeads {
		writeRequest(i)
	}
	for i := range backlogHeads {
		requests[i] = h.waitForBacklogRequest(pulls[i])
	}
	t.Logf("seeding the %d backlog heads advanced simulated listener time by %v", backlogHeads, h.ciClock.Now().Sub(harnessStart))

	paced := clocktest.New(time.Now())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	gitHub := &fakeGitHubLatency{base: transport, clock: paced, paths: paths}
	reads := &timedReads{base: gitHub, clock: paced, paths: paths}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	if _, _, err := h.reconciler.GitHub.RepositoryTokenWithStatuses(h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("mint the installation token the answers share: %v", err)
	}
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace
	open := h.reconciler.Open
	answered := make(map[contracts.CIHead]time.Time, len(pulls))
	var writtenAt time.Time
	var firstLength time.Duration
	var firstReads, firstListed, firstBacklog, answeredIn, mostAnswering int
	for number := 1; ; number++ {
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
		var next time.Time
		go func() {
			defer close(returned)
			next = h.reconciler.Verify(h.ctx)
		}()
		t.Cleanup(func() { testwait.Receive(t, "the end of the backlog's verify pass", returned) })
		if number == 1 {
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
		if floor := started.Add(VerifyInterval); next.Before(floor) {
			next = floor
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

type verifyPreparationCall struct {
	kind     string
	ctx      context.Context
	release  chan struct{}
	returned chan struct{}
}

type gatedVerifyPreparation struct {
	Writer
	calls     chan *verifyPreparationCall
	cancelled chan string
}

func (w *gatedVerifyPreparation) gate(ctx context.Context, kind string) *verifyPreparationCall {
	call := &verifyPreparationCall{kind: kind, ctx: ctx, release: make(chan struct{}), returned: make(chan struct{})}
	w.calls <- call
	select {
	case <-call.release:
	case <-ctx.Done():
		if w.cancelled != nil {
			w.cancelled <- kind
			<-call.release
		}
	}
	return call
}

func (w *gatedVerifyPreparation) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	call := w.gate(ctx, "reads")
	defer close(call.returned)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.Writer.ReadRequests(ctx)
}

func (w *gatedVerifyPreparation) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest) ([]cistore.VerifyPlace, error) {
	call := w.gate(ctx, "places")
	defer close(call.returned)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.Writer.VerifyPlaces(ctx, requests)
}

func holdVerifyPreparation(t *testing.T, h *harness, control *gatedVerifyPreparation, returned <-chan struct{}) map[string]*verifyPreparationCall {
	t.Helper()
	first := testwait.Receive(t, "the first leased preparation call", control.calls)
	second, overlapped := testwait.Within(control.calls, time.Second)
	if !overlapped {
		close(first.release)
		for {
			select {
			case call := <-control.calls:
				close(call.release)
			case <-returned:
				t.Fatal("the read listing and placement refresh did not overlap under the verify lease")
				return nil
			case <-h.giveUp.Done():
				t.Fatal("the serial preparation control did not return after releasing its calls")
				return nil
			}
		}
	}
	if first.kind == second.kind {
		t.Fatalf("preparation entered %q twice, want one read listing and one placement refresh", first.kind)
	}
	return map[string]*verifyPreparationCall{first.kind: first, second.kind: second}
}

func TestVerifyPreparationKeepsTheOtherBatchWhenOneFails(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"reads", "places"} {
		t.Run(failed, func(t *testing.T) {
			t.Parallel()
			s := newVerifySim(t, 1)
			h := s.h
			verify, read := head(45001), head(45002)
			h.listHeads(verify, read)
			revision := h.askVerify(h.ciBucket(), verify)[0]
			h.askRead(read)
			h.reconciler.VerifyPace = 0
			h.reconciler.passClock = nil
			unavailable := errors.New("the preparation batch is unavailable")
			if failed == "reads" {
				s.readListingFailure = unavailable
			} else {
				s.placementFailure = unavailable
			}
			writer, err := h.reconciler.Open()
			if err != nil {
				t.Fatalf("open the preparation writer: %v", err)
			}
			control := &gatedVerifyPreparation{Writer: writer, calls: make(chan *verifyPreparationCall, 2)}
			h.reconciler.Open = func() (Writer, error) { return control, nil }
			passed := make(chan struct{})
			go func() {
				defer close(passed)
				h.reconciler.Verify(h.ctx)
			}()
			calls := holdVerifyPreparation(t, h, control, passed)
			close(calls[failed].release)
			testwait.Receive(t, "the failed preparation call", calls[failed].returned)
			other := "reads"
			if failed == other {
				other = "places"
			}
			if err := calls[other].ctx.Err(); err != nil {
				t.Errorf("the %s failure cancelled %s preparation: %v", failed, other, err)
			}
			if reads := h.github.countPath(runsOf(verify)) + h.github.countPath(runsOf(read)); reads != 0 {
				t.Errorf("admission sent %d head GETs before both preparation calls joined", reads)
			}
			close(calls[other].release)
			testwait.Receive(t, "the pass after both preparation calls returned", passed)
			if failed == "places" && s.placementReads.Load() != 1 {
				t.Errorf("the failed placement batch made %d record reads, want its first failed read", s.placementReads.Load())
			}
			if state := h.stateAt(gitHubRepository, verify.number, verify.sha); state == nil || state.VerifiedRev != revision {
				t.Errorf("the %s failure discarded the verify placement or its fallback: %+v, want revision %d", failed, state, revision)
			}
			wantReads := 1
			if failed == "reads" {
				wantReads = 0
			}
			if got := h.github.countPath(runsOf(read)); got != wantReads {
				t.Errorf("the %s failure caused %d whole reads of #%d, want %d", failed, got, read.number, wantReads)
			}
			h.reconciler.Open = func() (Writer, error) { return writer, nil }
			s.readListingFailure = nil
			remaining := h.readRequests()
			if failed == "reads" && (len(remaining) != 1 || remaining[0].Head != ciHeadOf(read)) || failed == "places" && len(remaining) != 0 {
				t.Errorf("after %s preparation failed, the queued reads are %+v", failed, remaining)
			}
		})
	}
}

func TestCancelledVerifyPreparationJoinsBothCallsBeforeReleasingTheLease(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	verify, read := head(46001), head(46002)
	h.listHeads(verify, read)
	h.askVerify(h.ciBucket(), verify)
	h.askRead(read)
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open the preparation writer: %v", err)
	}
	control := &gatedVerifyPreparation{
		Writer: writer, calls: make(chan *verifyPreparationCall, 2), cancelled: make(chan string, 2),
	}
	h.reconciler.Open = func() (Writer, error) { return control, nil }
	leases, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	holder, err := leases.For("cancelled verify preparation")
	if err != nil {
		t.Fatalf("reserve the preparation lease caller: %v", err)
	}
	probe, err := leases.For("cancelled verify preparation probe")
	if err != nil {
		t.Fatalf("reserve the probe lease caller: %v", err)
	}
	h.reconciler.VerifyLeases = holder
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(ctx)
	}()
	calls := holdVerifyPreparation(t, h, control, passed)
	cancel()
	seen := map[string]bool{}
	for range 2 {
		seen[testwait.Receive(t, "both preparation calls seeing cancellation", control.cancelled)] = true
	}
	if !seen["reads"] || !seen["places"] {
		t.Errorf("cancellation reached preparation calls %v, want reads and places", seen)
	}
	close(calls["reads"].release)
	testwait.Receive(t, "the cancelled read listing to return", calls["reads"].returned)
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || !held {
		t.Errorf("the lease while the cancelled placement call has not joined is held=%v, error=%v; want held", held, err)
	}
	if reads := h.github.countPath(runsOf(verify)) + h.github.countPath(runsOf(read)); reads != 0 {
		t.Errorf("cancelled preparation sent %d head GETs before joining", reads)
	}
	select {
	case <-passed:
		t.Error("the cancelled verify pass returned before the placement call joined")
	default:
	}
	close(calls["places"].release)
	testwait.Receive(t, "the cancelled verify pass to join preparation", passed)
	if ran := duty.Exclusive(h.ctx, nil, probe, VerifyLease, time.Time{}, 0, func(context.Context) {}); !ran {
		t.Error("the probe could not acquire the lease after both cancelled preparation calls joined")
	}
	if reads := h.github.countPath(runsOf(verify)) + h.github.countPath(runsOf(read)); reads != 0 {
		t.Errorf("cancelled preparation sent %d head GETs, want no admission", reads)
	}
}
