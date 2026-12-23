package cireconcile

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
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
// answers running at once reads GitHub first. Where the passes run on bound (admitTakeUps), at is
// the moment of bound each head was taken up at.
type takeUps struct {
	mu       sync.Mutex
	heads    []contracts.CIHead
	bound    *clocktest.Fake
	admitAt  time.Time
	admitted bool
	at       []time.Time
}

// admitNext has the next pass's first take-up move bound to admitAt, as the first pass's does
// (admitTakeUps).
func (u *takeUps) admitNext(admitAt time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.admitAt, u.admitted = admitAt, false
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

// since is every head taken up at moment of bound or after it (admitTakeUps).
func (u *takeUps) since(moment time.Time) []contracts.CIHead {
	u.mu.Lock()
	defer u.mu.Unlock()
	var late []contracts.CIHead
	for i, at := range u.at {
		if !at.Before(moment) {
			late = append(late, u.heads[i])
		}
	}
	return late
}

// takeUpWriter is the CI writer a verify pass binds, which notes in taken each head whose request
// the pass takes up.
type takeUpWriter struct {
	Writer
	taken *takeUps
}

func (w takeUpWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, bool, error) {
	w.taken.mu.Lock()
	if w.taken.bound != nil {
		if !w.taken.admitted {
			w.taken.bound.Set(w.taken.admitAt)
			w.taken.admitted = true
		}
		w.taken.at = append(w.taken.at, w.taken.bound.Now())
	}
	w.taken.heads = append(w.taken.heads, head)
	w.taken.mu.Unlock()
	return w.Writer.VerifyRequest(head)
}

// noteTakeUps has every writer the verify passes bind from now on note the heads they take up.
func (h *harness) noteTakeUps() *takeUps {
	return h.noteTakeUpsIn(&takeUps{})
}

// admitTakeUps is noteTakeUps on bound, which the first take-up moves to admitAt: the pass armed
// its own bound as it began, and each answer it takes up arms its own deadline, admitAt plus its
// budget, which ends after the pass's bound where admitAt is far enough past the pass's start.
func (h *harness) admitTakeUps(bound *clocktest.Fake, admitAt time.Time) *takeUps {
	return h.noteTakeUpsIn(&takeUps{bound: bound, admitAt: admitAt})
}

func (h *harness) noteTakeUpsIn(taken *takeUps) *takeUps {
	noteTakeUpsOf(h.reconciler, taken)
	return taken
}

// noteTakeUpsOf has every writer r's verify passes bind from now on note in taken the heads they
// take up.
func noteTakeUpsOf(r *Reconciler, taken *takeUps) {
	opened := r.Open
	r.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return takeUpWriter{Writer: writer, taken: taken}, nil
	}
}

// heldRuns is the reads of check runs the GitHub stand-in holds back (holdRuns).
type heldRuns struct {
	released chan struct{}
	once     sync.Once
	held     atomic.Int64
}

// release lets every read held back go, and holds none back from then on.
func (r *heldRuns) release() { r.once.Do(func() { close(r.released) }) }

// waiting is how many reads the stand-in holds back now.
func (r *heldRuns) waiting() int { return int(r.held.Load()) }

// holdRuns holds back each read of the check runs of pulls at the GitHub stand-in until release,
// or until the read's own request ends, and passes every other request to the hold made before it,
// if any. The test's cleanup releases them.
func (h *harness) holdRuns(pulls ...fakePull) *heldRuns {
	paths := make(map[string]bool, len(pulls))
	for _, pull := range pulls {
		paths[runsOf(pull)] = true
	}
	held := &heldRuns{released: make(chan struct{})}
	h.t.Cleanup(held.release)
	h.github.mu.Lock()
	defer h.github.mu.Unlock()
	before := h.github.beforeAnswer
	h.github.beforeAnswer = func(request *http.Request) {
		if !paths[request.URL.Path] {
			if before != nil {
				before(request)
			}
			return
		}
		held.held.Add(1)
		defer held.held.Add(-1)
		select {
		case <-held.released:
		case <-request.Context().Done():
		}
	}
	return held
}

// startVerify runs one pass of the verify loop (Reconciler.Verify) on a goroutine of its own, and
// answers the channel that receives when the next pass is due once the pass returns.
func (h *harness) startVerify() <-chan time.Time {
	return h.startVerifyOf(h.reconciler)
}

// startVerifyOf is startVerify of r, a Reconciler of the harness's or a replica.
func (h *harness) startVerifyOf(r *Reconciler) <-chan time.Time {
	due := make(chan time.Time, 1)
	go func() { due <- r.Verify(h.ctx) }()
	return due
}

// heldAtItsBound reports whether bound holds the running pass's bound and one deadline for each
// answer GitHub holds back (holdRuns), and no other: no answer runs that is not held. Between two
// reads of the read place no read's deadline is armed, so the check can hold with a read request
// not yet taken up, which the pass then leaves to the next.
func heldAtItsBound(held *heldRuns, armed []time.Time) bool {
	waiting := held.waiting()
	return waiting > 0 && len(armed) == waiting+1
}

// endPassAtItsBound ends the running pass, whose bound is passEnd, once every answer it runs waits
// on GitHub (heldAtItsBound): it moves bound to the last deadline armed, so the pass's bound falls
// and then each answer's own deadline ends it. The pass took its answers up late enough
// (admitTakeUps, takeUps.admitNext) that their deadlines fall after its bound: one that fell first
// would free its place for one more take-up before the bound, whose deadline no move reaches.
func endPassAtItsBound(t *testing.T, bound *clocktest.Fake, held *heldRuns, passEnd time.Time) {
	t.Helper()
	armed := testwait.Until(t, "every answer of the verify pass held back at GitHub", func() ([]time.Time, bool) {
		return bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if !heldAtItsBound(held, armed) {
				return now, false
			}
			return armed[len(armed)-1], true
		})
	})
	if !armed[0].Equal(passEnd) || armedAt(armed, passEnd) != 1 {
		t.Fatalf("deadlines armed %v as the pass's answers waited on GitHub; want the pass's bound, %s, first and alone", armed, passEnd)
	}
}

// armedAt is how many of the deadlines armed fall at moment.
func armedAt(armed []time.Time, moment time.Time) int {
	n := 0
	for _, at := range armed {
		if at.Equal(moment) {
			n++
		}
	}
	return n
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

// A verify pass takes no request up once its 30-second bound has fallen, though its queue grew
// while it ran, and leaves what it did not take up to the pass after it. The pass lists one request
// of a merged pull request's head more than it answers at once and takes them up 6 s after it
// began (admitTakeUps), so the answers it runs have budgets that outlast its bound. GitHub holds
// the check runs of each of those answers while the open head of another pull request is asked
// for, and until the bound falls; then the answers end, and the pass takes up neither the last
// merged head nor the open one. It releases its lease and is due again one VerifyInterval after it
// returns, and the next pass answers both.
func TestVerifyPassLeavesReplenishedRequestsForItsSuccessor(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	merged := make([]fakePull, verifyAnswerConcurrency+1)
	for i := range merged {
		merged[i] = head(int64(81 + i))
		h.seedHead(gitHubRepository, merged[i].number, merged[i].sha, "merged", longAgo)
	}
	last, open := merged[len(merged)-1], head(int64(81+len(merged)))
	h.seedHead(gitHubRepository, open.number, open.sha, "open", longAgo)
	kv := h.ciBucket()
	revisions := h.askVerify(kv, merged...)
	bound := clocktest.New(time.Now())
	passEnd := bound.Now().Add(30 * time.Second)
	h.reconciler.passClock = bound
	h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
	taken := h.admitTakeUps(bound, bound.Now().Add(6*time.Second))
	held := h.holdRuns(merged[:verifyAnswerConcurrency]...)

	pass := h.startVerify()
	bound.AwaitArmed(t, "the pass's bound and the deadline of each answer it runs", verifyAnswerConcurrency+1)
	asked := h.askVerify(kv, open)[0]
	bound.Set(passEnd)
	timedOutAt := time.Now()
	held.release()
	due := testwait.Receive(t, "the verify pass whose bound fell", pass)
	returnedAt := time.Now()

	if late := taken.since(passEnd); len(late) != 0 {
		t.Errorf("the verify pass took up %v after its bound fell; want nothing taken up after it", late)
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
	h.verifyPass()
	for _, left := range []struct {
		pull     fakePull
		revision uint64
	}{{last, revisions[len(revisions)-1]}, {open, asked}} {
		state := h.stateAt(gitHubRepository, left.pull.number, left.pull.sha)
		if state == nil || state.VerifiedRev != left.revision {
			t.Errorf("the next pass did not answer #%d, which the bound left queued, at its revision %d: %+v", left.pull.number, left.revision, state)
		}
	}
}

// A head whose GitHub read stalls past its answer's own 25-second deadline keeps no other head
// unanswered, and backs off. Eight such heads, the oldest, fill every place a verify pass answers
// at once, and a healthy head waits behind them. Their own deadlines end their answers before the
// pass's bound, so the healthy head is answered by the end of the next pass at the latest; that
// pass reads none of the stalled heads again, and their requests stay queued.
func TestVerifyDeadlineOnFirstRequestLetsNextPassAnswerOtherHeads(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	slow := make([]fakePull, verifyAnswerConcurrency)
	for i := range slow {
		slow[i] = head(int64(85 + i))
	}
	healthy := head(int64(85 + len(slow)))
	pulls := append(slices.Clone(slow), healthy)
	for _, pull := range pulls {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
	revisions := h.askVerify(h.ciBucket(), pulls...)
	h.bound = clocktest.New(time.Now())
	h.reconciler.passClock = h.bound
	for _, pull := range slow {
		h.github.stall(runsOf(pull))
	}
	var mu sync.Mutex
	stalls := 0
	var requestBudget time.Duration
	h.github.atStall(func() {
		mu.Lock()
		defer mu.Unlock()
		stalls++
		if stalls%len(slow) != 0 {
			return
		}
		// Every place holds a stalled read: move to the earliest deadline armed, which ends them.
		h.bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			if requestBudget == 0 {
				requestBudget = armed[0].Sub(now)
			}
			return armed[0], true
		})
	})
	slowReads := func() int {
		n := 0
		for _, pull := range slow {
			n += h.github.countPath(runsOf(pull))
		}
		return n
	}

	h.verifyPass()
	mu.Lock()
	budget := requestBudget
	mu.Unlock()
	if budget != 25*time.Second {
		t.Fatalf("the stalled requests had %s, want a separate 25-second budget each", budget)
	}
	before := slowReads()
	h.verifyPass()
	if state := h.stateAt(gitHubRepository, healthy.number, healthy.sha); state == nil || state.VerifiedRev != revisions[len(slow)] {
		t.Errorf("the healthy head was not answered at revision %d by the end of the next pass: %+v", revisions[len(slow)], state)
	}
	if got := slowReads() - before; got != 0 {
		t.Errorf("the next pass read the stalled heads %d times; want none before their retry is due", got)
	}
	for i, pull := range slow {
		h.waitListed(ciHeadOf(pull), revisions[i])
	}
}

// The answers a verify pass runs when its 30-second bound falls each end within their own
// 25-second budget, and the pass takes nothing up after the bound. The pass lists one request more
// than it answers at once and takes them up 6 s after it began (admitTakeUps), so the eight
// answers it runs have budgets that end 1 s after its bound. GitHub holds the check runs of seven
// of them until the bound falls, and never answers the eighth: the seven are answered after the
// bound, and the eighth runs on until its own deadline ends it, and its head backs off. The pass
// releases its lease and is due again one VerifyInterval after it returns, and the next pass
// answers the ninth head and does not read the stalled one.
func TestVerifyAnswersInFlightAtThePassBoundEndWithinTheirOwnBudgets(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := make([]fakePull, verifyAnswerConcurrency+1)
	for i := range pulls {
		pulls[i] = head(int64(61 + i))
		h.seedHead(gitHubRepository, pulls[i].number, pulls[i].sha, "open", longAgo)
	}
	answered, stalled, left := pulls[:verifyAnswerConcurrency-1], pulls[verifyAnswerConcurrency-1], pulls[verifyAnswerConcurrency]
	revisions := h.askVerify(h.ciBucket(), pulls...)
	bound := clocktest.New(time.Now())
	passEnd, admitAt := bound.Now().Add(30*time.Second), bound.Now().Add(6*time.Second)
	budgetEnd := admitAt.Add(25 * time.Second)
	h.reconciler.passClock = bound
	h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
	taken := h.admitTakeUps(bound, admitAt)
	held := h.holdRuns(answered...)
	h.github.stall(runsOf(stalled))

	pass := h.startVerify()
	armed := bound.AwaitArmed(t, "the pass's bound and the deadline of each answer it runs", verifyAnswerConcurrency+1)
	if got := armedAt(armed, budgetEnd); got != verifyAnswerConcurrency {
		t.Fatalf("deadlines armed %v; want each of the %d answers taken up at %s to end 25 s later, at %s", armed, verifyAnswerConcurrency, admitAt, budgetEnd)
	}
	bound.Set(passEnd)
	held.release()
	bound.AwaitArmedWhere(t, "the end of the answers GitHub answered after the pass's bound", func(armed []time.Time) bool {
		return armedAt(armed, budgetEnd) <= 1
	})
	for i, pull := range answered {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != revisions[i] {
			t.Errorf("the answer to #%d, taken up before the pass's bound, did not finish at revision %d within its own budget: %+v", pull.number, revisions[i], state)
		}
	}
	select {
	case <-pass:
		t.Fatal("the verify pass returned before the stalled answer's own deadline")
	default:
	}
	stalledAt := time.Now()
	bound.Set(budgetEnd)
	due := testwait.Receive(t, "the verify pass whose bound fell", pass)
	returnedAt := time.Now()
	if late := taken.since(passEnd); len(late) != 0 {
		t.Errorf("the verify pass took up %v after its bound fell; want nothing taken up after it", late)
	}
	if due.Before(stalledAt.Add(5*time.Second)) || due.After(returnedAt.Add(5*time.Second)) {
		t.Errorf("next pass due at %s; want one five-second poll interval after the pass released its lease, between %s and %s", due, stalledAt, returnedAt)
	}

	reads := h.github.countPath(runsOf(stalled))
	// A stalled head the next pass read again would hold it: end that read at its own deadline.
	h.github.atStall(func() {
		bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[0], true
		})
	})
	h.verifyPass()
	if got := h.github.countPath(runsOf(stalled)) - reads; got != 0 {
		t.Errorf("the next pass read the stalled head #%d %d times; want none before its retry is due", stalled.number, got)
	}
	if state := h.stateAt(gitHubRepository, left.number, left.sha); state == nil || state.VerifiedRev != revisions[verifyAnswerConcurrency] {
		t.Errorf("the next pass did not answer #%d, which the bound left queued, at its revision %d: %+v", left.number, revisions[verifyAnswerConcurrency], state)
	}
	h.waitListed(ciHeadOf(stalled), revisions[verifyAnswerConcurrency-1])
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

// A backlog of verify requests that ends every verify pass at its 30-second bound still has each
// read request answered within a few passes. Every pass lists more verify requests than it answers
// at once, takes them up 6 s after it began (takeUps.admitNext), and GitHub holds back the check
// runs of each until their own deadlines, 1 s after the bound, so each pass ends at its bound and
// its verify answers back off. The first pass lists two read requests of open heads whose reads
// GitHub answers at once; within three passes both are answered and deleted.
func TestReadRequestsAreAnsweredWhileEveryVerifyPassEndsAtItsBound(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	const passes = 3
	backlog := make([]fakePull, passes*verifyAnswerConcurrency+1)
	for i := range backlog {
		backlog[i] = head(int64(101 + i))
		h.seedHead(gitHubRepository, backlog[i].number, backlog[i].sha, "open", longAgo)
	}
	h.askRead(head(201), head(202))
	h.askVerify(h.ciBucket(), backlog...)
	bound := clocktest.New(time.Now())
	h.reconciler.passClock = bound
	held := h.holdRuns(backlog...)
	taken := h.admitTakeUps(bound, time.Time{})

	for range passes {
		passEnd := bound.Now().Add(30 * time.Second)
		taken.admitNext(bound.Now().Add(6 * time.Second))
		pass := h.startVerify()
		endPassAtItsBound(t, bound, held, passEnd)
		testwait.Receive(t, "the verify pass whose bound fell", pass)
	}
	if lines := h.lines("ci verify reached its pass deadline; unfinished requests stay queued"); len(lines) != passes {
		t.Fatalf("%d of the %d verify passes reached their bound; want every one", len(lines), passes)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Fatalf("after %d verify passes that each reached their bound, the bucket still holds the read requests %+v", passes, left)
	}
}

// passLeavingARead runs a verify pass over three read requests that ends at its bound with the
// third not taken up, and answers the third. GitHub holds back the first's check runs until the
// pass clock has moved 6 s, so the second is taken up then and its own deadline falls after the
// pass's 30 s bound, and holds back the second's until that bound has fallen.
func (h *harness) passLeavingARead() fakePull {
	h.t.Helper()
	reads := []fakePull{head(210), head(211), head(212)}
	h.askRead(reads...)
	bound := clocktest.New(time.Now())
	passEnd := bound.Now().Add(30 * time.Second)
	h.reconciler.passClock = bound
	first, second := h.holdRuns(reads[0]), h.holdRuns(reads[1])

	pass := h.startVerify()
	testwait.Until(h.t, "the first read request's read held back at GitHub", func() (struct{}, bool) {
		return struct{}{}, first.waiting() == 1
	})
	bound.Set(bound.Now().Add(6 * time.Second))
	first.release()
	testwait.Until(h.t, "the second read request's read held back at GitHub", func() (struct{}, bool) {
		return struct{}{}, second.waiting() == 1
	})
	bound.Set(passEnd)
	second.release()
	testwait.Receive(h.t, "the verify pass whose bound fell", pass)
	left := reads[2]
	if got := h.github.countPath(runsOf(left)); got != 0 {
		h.t.Fatalf("the pass read the third read request's head %d times after its bound fell; want none", got)
	}
	return left
}

// A read request a verify pass listed and did not take up before its bound is answered by the next
// pass, though the next listing of the read requests would otherwise be a minute away
// (passLeavingARead).
func TestAReadRequestTheBoundLeftIsAnsweredByTheNextPass(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	left := h.passLeavingARead()

	h.verifyPass()
	if held := h.readRequests(); slices.ContainsFunc(held, func(request contracts.CIReadRequest) bool { return request.Head == ciHeadOf(left) }) {
		t.Errorf("after the next pass the bucket still holds the read request the bound left: %+v", held)
	}
}

// Only a verify pass that answers every read request it listed counts its listing for a minute
// (ReadRequestInterval): one whose bound leaves some untaken counts none, so its next pass lists
// the read requests again. After a pass's bound leaves a read request (passLeavingARead), one
// written next is answered by the next pass beside it; that pass answers all it listed, so one
// written after it waits for the listing a minute on.
func TestOnlyAPassThatAnswersEveryListedReadRequestCountsItsListing(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	left := h.passLeavingARead()
	next, later := head(213), head(214)
	h.askRead(next)

	h.verifyPass()
	for _, pull := range []fakePull{left, next} {
		if got := h.github.countPath(runsOf(pull)); got != 1 {
			t.Errorf("the pass after one its bound cut short read #%d %d times; want once", pull.number, got)
		}
	}
	h.askRead(later)
	h.verifyPass()
	if got := h.github.countPath(runsOf(later)); got != 0 {
		t.Errorf("a pass inside the minute after a listing whose read requests were all answered read #%d %d times; want none", later.number, got)
	}
	advance(ReadRequestInterval)
	h.verifyPass()
	if got := h.github.countPath(runsOf(later)); got != 1 {
		t.Errorf("the pass a minute on read #%d %d times; want once", later.number, got)
	}
}

// readListings is the CI writer of a verify pass, which counts its listings of the read requests.
type readListings struct {
	Writer
	listings *atomic.Int64
}

func (w readListings) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	w.listings.Add(1)
	return w.Writer.ReadRequests(ctx)
}

// countReadListings has every writer the verify passes bind from now on count its listings of the
// read requests, and answers the count.
func (h *harness) countReadListings() *atomic.Int64 {
	listings := &atomic.Int64{}
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return readListings{Writer: writer, listings: listings}, nil
	}
	return listings
}

// A read request a verify pass's bound left (passLeavingARead), which the other process answers
// and deletes while it holds the lease, is not read again. The first process's passes that lose
// the lease list nothing, so a lease that keeps going to the other process costs no walk of the
// read keys; once the lease comes back, its pass lists the read requests, finds that one gone, and
// reads nothing of its head.
func TestAReadRequestTheOtherProcessAnsweredIsNotReadAgain(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	ours, err := callers.For("CI verify test pass")
	if err != nil {
		t.Fatalf("reserve the pass's caller of the lease pool: %v", err)
	}
	theirs, err := callers.For("CI verify test other process")
	if err != nil {
		t.Fatalf("reserve the other process's caller of the lease pool: %v", err)
	}
	h.reconciler.VerifyLeases = ours
	left := h.passLeavingARead()
	listings := h.countReadListings()

	took, release, ran := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
	go func() {
		ran <- duty.Exclusive(h.ctx, nil, theirs, VerifyLease, time.Time{}, 0, func(context.Context) {
			close(took)
			<-release
		})
	}()
	testwait.Receive(t, "the other process's take of the ci-verify lease", took)
	if err := h.ciBucket().Delete(readRequestKey(ciHeadOf(left))); err != nil {
		t.Fatalf("delete the read request the bound left, as the other process's answer does: %v", err)
	}
	h.verifyPass()
	h.verifyPass()
	close(release)
	if !testwait.Receive(t, "the other process's pass", ran) {
		t.Fatal("the other process did not take the ci-verify lease")
	}
	if got := listings.Load(); got != 0 {
		t.Errorf("the two passes that lost the lease listed the read requests %d times; want none", got)
	}
	h.verifyPass()
	if got := listings.Load(); got != 1 {
		t.Errorf("the pass that took the lease back listed the read requests %d times; want once", got)
	}
	if got := h.github.countPath(runsOf(left)); got != 0 {
		t.Errorf("the passes after the other process answered the read request read its head from GitHub %d times; want none", got)
	}
}

// Two Dispatch processes take the ci-verify lease in turns under a backlog of verify requests
// that ends each pass at its 30-second bound, and each falls due to list the read requests while
// the other holds the lease. Each read request is still answered within a few passes. A first
// turn, before the read requests are written, stamps the first process's listing, so its pass in
// the next turn lists nothing, and the minute moves on while that pass holds the lease: the read
// requests then fall due on a tick of the other process that loses the lease. A listing made
// before the lease is taken would be made on that tick and dropped, yet count for the minute, so
// the read requests would starve; a listing made under the lease is made only by a pass that wins
// it.
func TestReadRequestsAreAnsweredWhileTwoProcessesTakeTheLeaseInTurns(t *testing.T) {
	t.Parallel()
	const rounds = 3
	h := newVerifyHarness(t, verdictAppID)
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	a, b := h.reconciler, h.replica()
	bound := clocktest.New(time.Now())
	listener := clocktest.New(h.ciClock.Now())
	taken := &takeUps{bound: bound}
	for i, r := range []*Reconciler{a, b} {
		leases, err := callers.For("CI verify test process " + strconv.Itoa(i))
		if err != nil {
			t.Fatalf("reserve process %d's caller of the lease pool: %v", i, err)
		}
		r.VerifyLeases, r.passClock, r.now = leases, bound, listener.Now
		noteTakeUpsOf(r, taken)
	}
	// Each pass takes up verifyAnswerConcurrency heads its process has not tried, since a head whose
	// answer ran out of time waits out its backoff (verifyRetry) there. The first process runs a
	// pass in the first turn and in each round, so the backlog holds more heads than those take up.
	backlog := make([]fakePull, (rounds+1)*verifyAnswerConcurrency+1)
	for i := range backlog {
		backlog[i] = head(int64(301 + i))
		h.seedHead(gitHubRepository, backlog[i].number, backlog[i].sha, "open", longAgo)
	}
	h.askVerify(h.ciBucket(), backlog...)
	held := h.holdRuns(backlog...)
	// turn runs winner's pass to its bound and a tick of loser's while winner holds the lease; due
	// first moves the listener's clock a minute on, so both processes' read listings fall due.
	turn := func(winner, loser *Reconciler, due bool) {
		passEnd := bound.Now().Add(30 * time.Second)
		taken.admitNext(bound.Now().Add(6 * time.Second))
		pass := h.startVerifyOf(winner)
		testwait.Until(t, "every answer of the winner's pass held back at GitHub", func() (struct{}, bool) {
			return struct{}{}, heldAtItsBound(held, bound.Armed())
		})
		if due {
			listener.Advance(ReadRequestInterval)
		}
		loser.Verify(h.ctx)
		endPassAtItsBound(t, bound, held, passEnd)
		testwait.Receive(t, "the winner's verify pass", pass)
	}
	turn(a, b, false)
	h.askRead(head(401), head(402))
	for round := range rounds {
		turn(a, b, round == 0)
		turn(b, a, false)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Fatalf("after %d turns of each process the bucket still holds the read requests %+v", rounds, left)
	}
}

// A limit on the App's budget that stops a verify pass before it takes its read requests up counts
// the listing for the minute, as a pass that answered them does: the next pass, which would meet
// the limit again, does not walk the read keys again.
func TestAPassALimitStoppedCountsItsReadListing(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.askRead(head(501))
	if _, err := h.reconciler.Limits.Record(h.ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record a limit on the App's budget: %v", err)
	}
	listings := h.countReadListings()

	h.verifyPass()
	h.verifyPass()
	if got := listings.Load(); got != 1 {
		t.Errorf("two passes inside the minute under a limit on the App's budget listed the read requests %d times; want once", got)
	}
	if got := h.github.countPath(runsOf(head(501))); got != 0 {
		t.Errorf("the passes read the requested head %d times under the limit; want none", got)
	}
}

// slowReadListing is the CI writer of a verify pass whose listing of the read requests takes a
// pass's whole bound on the pass clock.
type slowReadListing struct {
	Writer
	clock *clocktest.Fake
}

func (w slowReadListing) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	reads, err := w.Writer.ReadRequests(ctx)
	w.clock.Advance(verifyPassTimeout)
	return reads, err
}

// A verify pass's bound starts once its listing of the read requests has returned: the listing has
// a bound of its own (RecordWait), so a slow listing leaves the answers the pass's whole bound, and
// the pass answers the read request it listed.
func TestASlowReadListingLeavesThePassItsWholeBound(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	bound := clocktest.New(time.Now())
	h.reconciler.passClock = bound
	h.askRead(head(601))
	opened := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return slowReadListing{Writer: writer, clock: bound}, nil
	}

	h.verifyPass()
	if got := h.github.countPath(runsOf(head(601))); got != 1 {
		t.Errorf("the pass whose listing took %s read the requested head %d times; want once", verifyPassTimeout, got)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Errorf("after the pass the bucket still holds the read requests %+v", left)
	}
}
