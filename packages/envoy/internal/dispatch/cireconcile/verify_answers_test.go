package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type answerWrite struct {
	head     contracts.CIHead
	revision uint64
}

type answerLog struct {
	mu     sync.Mutex
	marked []answerWrite
	done   []answerWrite
}

func (l *answerLog) add(writes *[]answerWrite, head contracts.CIHead, revision uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*writes = append(*writes, answerWrite{head: head, revision: revision})
}

func (l *answerLog) of(head contracts.CIHead) (marked, done []uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, write := range l.marked {
		if write.head == head {
			marked = append(marked, write.revision)
		}
	}
	for _, write := range l.done {
		if write.head == head {
			done = append(done, write.revision)
		}
	}
	return marked, done
}

type listingWriter struct {
	Writer
	between func(inner Writer)
	once    *sync.Once
	log     *answerLog
}

func (w *listingWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	requests, err := w.Writer.VerifyRequests(ctx)
	if err == nil {
		w.once.Do(func() { w.between(w.Writer) })
	}
	return requests, err
}

func (w *listingWriter) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	w.log.add(&w.log.marked, head, revision)
	return w.Writer.MarkVerified(ctx, head, revision, stream)
}

func (w *listingWriter) DoneVerifying(ctx context.Context, request contracts.CIVerifyRequest) error {
	w.log.add(&w.log.done, request.Head, request.Revision)
	return w.Writer.DoneVerifying(ctx, request)
}

func (h *harness) betweenListingAndAnswers(between func(inner Writer)) *answerLog {
	h.t.Helper()
	log := &answerLog{}
	once := &sync.Once{}
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return &listingWriter{Writer: writer, between: between, once: once, log: log}, nil
	}
	return log
}

func (h *harness) watchHolds(writer Writer, what string, holds func([]contracts.CIVerifyRequest) bool) {
	h.t.Helper()
	testwait.Until(h.t, what, func() ([]contracts.CIVerifyRequest, bool) {
		requests, err := writer.VerifyRequests(h.ctx)
		return requests, err == nil && holds(requests)
	})
}

func TestAVerifyAnswerCoversTheNewestRequestOfItsHead(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	asked := h.waitForRequest(0)
	kv := h.ciBucket()
	var rewritten uint64
	answers := h.betweenListingAndAnswers(func(inner Writer) {
		rewritten = h.mustPutVerifyRequest(kv, asked.Head, asked.Episode)
		h.watchHolds(inner, fmt.Sprintf("the watch's copy of the request written again at revision %d", rewritten), func(requests []contracts.CIVerifyRequest) bool {
			return listed{Requests: requests}.holds(asked.Head, rewritten)
		})
	})
	before := h.github.count()

	h.verifyPass()

	if rewritten == 0 {
		t.Fatal("the verify pass listed no request, so the listener wrote none again before its answer")
	}
	if reads := h.github.sincePath(before, checkRunsPath); len(reads) != 1 {
		t.Fatalf("the verify pass read the head's check runs %d times, want once", len(reads))
	}
	marked, done := answers.of(asked.Head)
	if !slices.Equal(marked, []uint64{rewritten}) {
		t.Fatalf("the verify pass stamped the head at revisions %v, want the request written again at %d (it listed %d)", marked, rewritten, asked.Revision)
	}
	if !slices.Equal(done, []uint64{rewritten}) {
		t.Fatalf("the verify pass deleted the head's request at revisions %v, want the request written again at %d (it listed %d)", done, rewritten, asked.Revision)
	}
	if state, _, _ := h.record(); state.VerifiedRev != rewritten {
		t.Fatalf("the record's VerifiedRev is %d, want the request written again at %d (the pass listed %d)", state.VerifiedRev, rewritten, asked.Revision)
	}
	if entry, err := kv.Get(verifyRequestKey(asked.Head)); !errors.Is(err, nats.ErrKeyNotFound) {
		var revision uint64
		if entry != nil {
			revision = entry.Revision()
		}
		t.Fatalf("the bucket still holds the head's request after its answer, at revision %d (error %v)", revision, err)
	}
}

func TestAVerifyPassDoesNotReadAHeadWhoseRequestIsGone(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	gone, kept := head(31), head(32)
	h.listHeads(gone, kept)
	requests := map[int64]contracts.CIVerifyRequest{}
	for i, pull := range []fakePull{gone, kept} {
		run := runAt(pull, int64(100+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		requests[pull.number] = h.waitForRequestOf(pull.sha, 0)
	}
	goneHead, keptHead := requests[gone.number].Head, requests[kept.number].Head
	kv := h.ciBucket()
	answers := h.betweenListingAndAnswers(func(inner Writer) {
		if err := kv.Delete(verifyRequestKey(goneHead)); err != nil {
			t.Fatalf("delete the request of #%d: %v", gone.number, err)
		}
		h.watchHolds(inner, fmt.Sprintf("the watch's copy without the deleted request of #%d", gone.number), func(watched []contracts.CIVerifyRequest) bool {
			return !slices.ContainsFunc(watched, func(request contracts.CIVerifyRequest) bool { return request.Head == goneHead })
		})
	})
	before := h.github.count()

	h.verifyPass()

	if reads := h.github.sincePath(before, runsOf(gone)); len(reads) != 0 {
		t.Fatalf("the verify pass read the check runs of #%d, whose request was gone before its answer, %d times", gone.number, len(reads))
	}
	if marked, done := answers.of(goneHead); len(marked) != 0 || len(done) != 0 {
		t.Fatalf("the verify pass answered #%d, whose request was gone: stamped at %v, deleted at %v", gone.number, marked, done)
	}
	if state := h.stateAt(gitHubRepository, gone.number, gone.sha); state == nil || state.VerifiedRev != 0 {
		t.Fatalf("the record of #%d is %+v, want one with no VerifiedRev", gone.number, state)
	}
	if reads := h.github.sincePath(before, runsOf(kept)); len(reads) != 1 {
		t.Fatalf("the verify pass read the check runs of #%d, whose request stayed, %d times, want once", kept.number, len(reads))
	}
	if marked, _ := answers.of(keptHead); !slices.Equal(marked, []uint64{requests[kept.number].Revision}) {
		t.Fatalf("the verify pass stamped #%d, whose request stayed, at %v, want its request's %d", kept.number, marked, requests[kept.number].Revision)
	}
}

type heldReads struct {
	base    http.RoundTripper
	paths   map[string]bool
	at      int
	release chan struct{}

	mu       sync.Mutex
	released bool
	inFlight int
	most     int
}

func (h *heldReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if !h.paths[githubtest.Path(r.URL.Path)] {
		return h.base.RoundTrip(r)
	}
	h.mu.Lock()
	h.inFlight++
	h.most = max(h.most, h.inFlight)
	if h.inFlight == h.at && !h.released {
		h.released = true
		close(h.release)
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.inFlight--
		h.mu.Unlock()
	}()
	select {
	case <-h.release:
	case <-r.Context().Done():
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, r.Context().Err()
	}
	return h.base.RoundTrip(r)
}

func (h *heldReads) mostInFlight() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.most
}

func TestAVerifyPassAnswersEightHeadsAtOnce(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := make([]fakePull, 0, 9)
	for number := range int64(9) {
		pulls = append(pulls, head(41+number))
	}
	h.listHeads(pulls...)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	held := &heldReads{base: transport, paths: map[string]bool{}, at: 8, release: make(chan struct{})}
	for i, pull := range pulls {
		run := runAt(pull, int64(200+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		held.paths[runsOf(pull)] = true
	}
	requests := make([]contracts.CIVerifyRequest, len(pulls))
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: held}))

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	testwait.Eventually(t, "eight check-runs reads of the waiting heads held at once", func() bool { return held.mostInFlight() >= 8 })
	testwait.Receive(t, "the end of the verify pass that answers the nine heads", passed)

	if most := held.mostInFlight(); most != 8 {
		t.Fatalf("the verify pass had %d check-runs reads in flight at once, want at most 8", most)
	}
	listing := h.listing()
	if listing.Err != nil {
		t.Fatalf("list the verify requests after the pass: %v", listing.Err)
	}
	for i, pull := range pulls {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != requests[i].Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, requests[i].Revision)
		}
		if listing.holds(requests[i].Head, requests[i].Revision) {
			t.Fatalf("the answered request of #%d at revision %d is still listed", pull.number, requests[i].Revision)
		}
	}
}
