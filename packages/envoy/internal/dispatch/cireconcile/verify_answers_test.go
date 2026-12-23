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

// answerWrite is one write of an answer a verify pass made: the head, and the revision it stamped
// (MarkVerified) or deleted the request at (DoneVerifying).
type answerWrite struct {
	head     contracts.CIHead
	revision uint64
}

// answerLog is every answer the writers of a harness's verify passes wrote, oldest first. Up to
// eight answers write at once, so it is held under mu.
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

// of is the revisions the passes stamped head at, and those they deleted its request at.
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

// listingWriter is the CI record writer a verify pass binds, which runs between once, on the
// pass's own goroutine, after the first listing of the verify requests made through it or through
// any writer bound beside it has answered, and before the pass answers any request; and which
// keeps each answer written through it in log.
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

func (w *listingWriter) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	w.log.add(&w.log.done, head, revision)
	return w.Writer.DoneVerifying(ctx, head, revision)
}

// betweenListingAndAnswers makes the next verify pass run between once its listing of the verify
// requests has answered and before it answers any of them (listingWriter), with the writer the
// pass bound, unwrapped, so between lists through it without running itself again. It answers
// the log of every answer the passes from then on write. A listing the test makes itself after
// this goes through the wrapping as well, so the test makes none before the pass.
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

// watchHolds lists the verify requests through writer until the process's watch of them answers
// a listing of which holds is true: the watch follows the bucket a moment behind its writes.
func (h *harness) watchHolds(writer Writer, what string, holds func([]contracts.CIVerifyRequest) bool) {
	h.t.Helper()
	testwait.Until(h.t, what, func() ([]contracts.CIVerifyRequest, bool) {
		requests, err := writer.VerifyRequests(h.ctx)
		return requests, err == nil && holds(requests)
	})
}

// The listener writes a head's verify request again after the verify pass listed it, as it does
// when no answer came within two minutes, and the pass's watch holds the newer write before the
// pass answers. The pass reads the head once and answers the newer request: the record's
// VerifiedRev is its revision, which the listener's own wait is at, and the request is deleted.
// Answered at the revision it listed, the stamp is below the newer request and the delete at the
// older revision misses, so the head is listed and read again.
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

// A head's verify request is deleted after the verify pass listed it -- answered by the other
// Dispatch process, or withdrawn by the listener -- and the pass's watch holds the delete before
// the pass answers. The pass reads nothing of that head from GitHub and writes it no answer. The
// control is a second head whose request stays, which the same pass reads and answers.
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

// The listener writes a head's verify request again while the verify pass's answer to it waits
// for the loop's next start, after the pass took the request up and before the head's first
// request to GitHub: the loop's next start is one VerifyPace off, as it is when another answer's
// request has just taken the start before it. The pass reads the head once and answers the newer
// request: the record's VerifiedRev is its revision, and the request is deleted. An answer that
// looked the request up only as the pass took it up answers the revision it looked up, below the
// newer request, which stays and costs the head another read.
func TestAVerifyAnswerCoversARequestWrittenWhileItWaitsForItsStart(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.post("check_run", webhookBody("check_run", run), "d1")
	asked := h.waitForRequest(0)
	kv := h.ciBucket()
	watched, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("bind a writer: %v", err)
	}
	answers := h.betweenListingAndAnswers(func(Writer) {})
	paced := clocktest.New(time.Now())
	h.reconciler.passClock = paced
	h.reconciler.VerifyPace = VerifyRequestPace
	h.reconciler.verifyStartAt = paced.Now().Add(VerifyRequestPace)
	before := h.github.count()

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	paced.AwaitArmed(t, "the head's first request waiting for the verify loop's next start", 1)
	rewritten := h.mustPutVerifyRequest(kv, asked.Head, asked.Episode)
	h.watchHolds(watched, fmt.Sprintf("the watch's copy of the request written again at revision %d", rewritten), func(requests []contracts.CIVerifyRequest) bool {
		return listed{Requests: requests}.holds(asked.Head, rewritten)
	})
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

	if reads := h.github.sincePath(before, checkRunsPath); len(reads) != 1 {
		t.Fatalf("the verify pass read the head's check runs %d times, want once", len(reads))
	}
	marked, done := answers.of(asked.Head)
	if !slices.Equal(marked, []uint64{rewritten}) {
		t.Fatalf("the verify pass stamped the head at revisions %v, want the request written again at %d during the wait (it listed %d)", marked, rewritten, asked.Revision)
	}
	if !slices.Equal(done, []uint64{rewritten}) {
		t.Fatalf("the verify pass deleted the head's request at revisions %v, want the request written again at %d during the wait (it listed %d)", done, rewritten, asked.Revision)
	}
	if state, _, _ := h.record(); state.VerifiedRev != rewritten {
		t.Fatalf("the record's VerifiedRev is %d, want the request written again at %d during the wait (the pass listed %d)", state.VerifiedRev, rewritten, asked.Revision)
	}
	if entry, err := kv.Get(verifyRequestKey(asked.Head)); !errors.Is(err, nats.ErrKeyNotFound) {
		var revision uint64
		if entry != nil {
			revision = entry.Revision()
		}
		t.Fatalf("the bucket still holds the head's request after its answer, at revision %d (error %v)", revision, err)
	}
}

// heldReads is a transport in front of the GitHub stand-in that holds each check-runs read of the
// heads it names until at of them are held at once, then lets them all go, and every later one
// through at once. It keeps the most of those reads it ever had in flight at once, from the
// request to GitHub's answer.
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

// mostInFlight is the most check-runs reads the transport has had in flight at once.
func (h *heldReads) mostInFlight() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.most
}

// Nine heads wait, and the verify pass answers eight of them at once: GitHub holds each head's
// check-runs read until eight are held together, then answers them all, and the ninth is read
// once one of the eight is done. Every head is answered, and no more than eight of those reads
// were ever in flight at once.
func TestAVerifyPassAnswersEightHeadsAtOnce(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := make([]fakePull, 0, 9)
	for number := range int64(9) {
		pulls = append(pulls, head(41+number))
	}
	h.listHeads(pulls...)
	// The client's transport is its own, so no other test's server's Close reaches its
	// connections (http.DefaultTransport's idle connections).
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
	// A pass that never holds eight reads at once ends with the test's context, before the
	// harness's cleanups close what it writes through.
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
