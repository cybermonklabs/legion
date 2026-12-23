package cireconcile

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// readOrder is the numbers of the pull requests among pulls in the order GitHub was first asked for
// each one's check runs since from, a count read before the pass: the order the verify loop read
// their heads in, since it reads one head whole before it begins the next.
func (h *harness) readOrder(from int, pulls ...fakePull) []int64 {
	var order []int64
	for _, request := range h.github.received()[from:] {
		path, _, _ := strings.Cut(request.url, "?")
		for _, pull := range pulls {
			if path == runsOf(pull) && !slices.Contains(order, pull.number) {
				order = append(order, pull.number)
			}
		}
	}
	return order
}

// A listener that restarts asks about every head of every record it holds, and most of them are
// heads no one waits on any more, so the verify loop answers the requests of the current heads of
// open pull requests before the rest, oldest first within each group. The pass lists five
// requests, oldest first: a head its pull request moved past (the row is open at another commit),
// a head of a merged pull request, the current head of an open pull request, a head of a closed
// pull request, and a head Dispatch holds no row of, which counts as open. It reads the open head
// first and the head with no row second, then the other three oldest first; and it reads each of
// the five whole, once, and answers it.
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
	before := h.github.count()

	h.verifyPass()

	// What the pass did is read here, on the test's own goroutine, and judged in the subtests.
	order := h.readOrder(before, pulls...)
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

	t.Run("the open heads are read first, then the rest, oldest first within each", func(t *testing.T) {
		want := []int64{open.number, unknown.number, moved.number, merged.number, closed.number}
		if !slices.Equal(order, want) {
			t.Fatalf("the verify pass read the heads of pull requests %v in that order, want %v: the open head #%d, the head with no row #%d, then the moved #%d, merged #%d and closed #%d",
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

// A request of an open head written while the verify pass answers the requests of heads that are
// not open is answered before the rest of those: before each GitHub read of that group the pass
// lists the requests again, and answers first the requests of open heads it has not taken up. The
// pass lists the requests of two merged pull requests' heads; the request of an open pull request's
// head is written while the pass answers the first of them, and a listing holds it before that
// answer is written. The pass reads the first merged head, then the open one, then the second.
func TestAnOpenHeadAskedWhileTheVerifyPassAnswersTheOthersIsAnsweredBeforeTheRestOfThem(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	first, second, open := head(71), head(72), head(73)
	h.seedHead(gitHubRepository, first.number, first.sha, "merged", longAgo)
	h.seedHead(gitHubRepository, second.number, second.sha, "merged", longAgo)
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	kv := h.ciBucket()
	h.askVerify(kv, first, second)
	var asked []uint64
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return answerHook{Writer: writer, head: ciHeadOf(first), during: func() { asked = h.askVerify(kv, open) }}, nil
	}
	before := h.github.count()

	h.verifyPass()

	if len(asked) != 1 {
		t.Fatal("the verify pass wrote no answer to the first merged head's request, so the open head was never asked for")
	}
	want := []int64{first.number, open.number, second.number}
	if got := h.readOrder(before, first, second, open); !slices.Equal(got, want) {
		t.Fatalf("the verify pass read the heads of pull requests %v in that order, want %v: the open head #%d, asked for during the pass, before the second merged head #%d",
			got, want, open.number, second.number)
	}
	var verified uint64
	if state := h.stateAt(gitHubRepository, open.number, open.sha); state != nil {
		verified = state.VerifiedRev
	}
	if verified != asked[0] {
		t.Fatalf("the open head's record has VerifiedRev %d, want its request's revision %d", verified, asked[0])
	}
}

func TestVerifyPassLeavesReplenishedRequestsForItsSuccessor(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	first, second, open, later := head(81), head(82), head(83), head(84)
	for _, pull := range []fakePull{first, second} {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "merged", longAgo)
	}
	for _, pull := range []fakePull{open, later} {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
	kv := h.ciBucket()
	initial := h.askVerify(kv, first, second)
	deadline := clocktest.New(time.Now())
	wantDeadline := deadline.Now().Add(30 * time.Second)
	h.reconciler.passClock = deadline
	h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
	opened := h.reconciler.Open
	var newOpen, newer uint64
	var timedOutAt time.Time
	h.reconciler.Open = func() (Writer, error) {
		w, err := opened()
		if err != nil {
			return nil, err
		}
		w = answerHook{Writer: w, head: ciHeadOf(first), during: func() {
			newOpen = h.askVerify(kv, open)[0]
			deadline.Advance(12 * time.Second)
		}}
		return answerHook{Writer: w, head: ciHeadOf(open), during: func() {
			newer = h.askVerify(kv, later)[0]
			if armed := deadline.Armed(); len(armed) == 2 && armed[0].Equal(wantDeadline) {
				deadline.Set(wantDeadline)
				timedOutAt = time.Now()
			}
		}}, nil
	}
	pulls := []fakePull{first, second, open, later}
	before := h.github.count()
	due := h.reconciler.Verify(h.ctx)
	returnedAt := time.Now()
	next := h.github.count()
	if got := h.readOrder(before, pulls...); !slices.Equal(got, []int64{first.number, open.number}) {
		t.Fatalf("first pass read %v; want first old head, then the newly queued open head, then stop", got)
	}
	if timedOutAt.IsZero() {
		t.Fatal("the verify pass did not arm its 30-second deadline")
	}
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || held {
		t.Fatalf("verify lease held after the deadline = %t, %v; want false", held, err)
	}
	if due.Before(timedOutAt.Add(5*time.Second)) || due.After(returnedAt.Add(5*time.Second)) {
		t.Fatalf("next pass due at %s; want one five-second poll interval after releasing the timed-out pass", due)
	}
	lines := h.lines("ci verify reached its pass deadline; unfinished requests stay queued")
	if len(lines) != 1 || lines[0]["elapsed"] != float64(30*time.Second) {
		t.Fatalf("timed-out pass log = %v; want one line measuring 30 seconds on the fake clock", lines)
	}
	if state := h.stateAt(gitHubRepository, open.number, open.sha); state == nil || state.VerifiedRev != newOpen {
		t.Fatalf("the open request in progress did not finish at its original revision %d: %+v", newOpen, state)
	}
	remaining := []struct {
		pull fakePull
		rev  uint64
	}{{later, newer}, {second, initial[1]}}
	for _, request := range remaining {
		h.waitListed(ciHeadOf(request.pull), request.rev)
	}
	h.reconciler.Open = opened
	h.verifyPass()
	if got := h.readOrder(next, pulls...); !slices.Equal(got, []int64{later.number, second.number}) {
		t.Fatalf("next pass read %v; want the pending open head before the remaining old head", got)
	}
	for _, request := range remaining {
		state := h.stateAt(gitHubRepository, request.pull.number, request.pull.sha)
		if state == nil || state.VerifiedRev != request.rev {
			t.Errorf("head #%d not answered at its queued revision %d: %+v", request.pull.number, request.rev, state)
		}
	}
}

// A stalled reply for the oldest open head must not make every pass cut short
// before reaching the healthy head behind it.
func TestVerifyDeadlineOnFirstRequestLetsNextPassAnswerOtherHeads(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	slow, healthy := head(85), head(86)
	for _, pull := range []fakePull{slow, healthy} {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
	revisions := h.askVerify(h.ciBucket(), slow, healthy)
	h.bound = clocktest.New(time.Now())
	h.reconciler.passClock = h.bound
	h.github.stall(runsOf(slow))
	var requestBudget time.Duration
	h.github.atStall(func() {
		armed := h.bound.Armed()
		if len(armed) == 0 {
			t.Error("the blocked read had no deadline")
			return
		}
		requestBudget = armed[0].Sub(h.bound.Now())
		h.bound.Set(armed[0])
	})

	before := h.github.count()
	h.verifyPass()
	if got := h.readOrder(before, slow, healthy); !slices.Equal(got, []int64{slow.number, healthy.number}) {
		t.Fatalf("first pass read %v; want the timed-out head followed by the healthy one", got)
	}
	if requestBudget != 25*time.Second {
		t.Fatalf("the blocked request had %s, want a separate 25-second budget", requestBudget)
	}
	before = h.github.count()
	h.verifyPass()
	if got := h.readOrder(before, slow); len(got) != 0 {
		t.Fatalf("next pass read timed-out head %v before its retry was due", got)
	}
	state := h.stateAt(gitHubRepository, healthy.number, healthy.sha)
	if state == nil || state.VerifiedRev != revisions[1] {
		t.Fatalf("the healthy head was not answered at revision %d: %+v", revisions[1], state)
	}
	h.waitListed(ciHeadOf(slow), revisions[0])
}

func TestVerifyDeadlineDuringDeleteDoesNotDelayANewerRequest(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pull := head(87)
	h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	kv := h.ciBucket()
	first := h.askVerify(kv, pull)[0]
	deadline := clocktest.New(time.Now())
	h.reconciler.passClock = deadline
	opened := h.reconciler.Open
	var newer uint64
	h.reconciler.Open = func() (Writer, error) {
		w, err := opened()
		if err != nil {
			return nil, err
		}
		return &proofWriter{Writer: w, deleteRequest: func(ctx context.Context, head contracts.CIHead, revision uint64) error {
			if revision == first {
				if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != first {
					t.Fatalf("the delete began before the answer was written at revision %d: %+v", first, state)
				}
				newer = h.mustPutVerifyRequest(kv, head, 1)
				h.waitListed(head, newer)
				armed := deadline.Armed()
				if len(armed) != 2 {
					t.Fatalf("the request and pass deadlines were not both armed: %v", armed)
				}
				deadline.Set(armed[0])
			}
			return w.DoneVerifying(ctx, head, revision)
		}}, nil
	}

	h.verifyPass()
	if newer <= first {
		t.Fatalf("the delete did not run with a newer request queued: first=%d, newer=%d", first, newer)
	}
	h.verifyPass()
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != newer {
		t.Fatalf("a deadline after the first answer delayed the newer revision %d: %+v", newer, state)
	}
}
