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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ciHeadOf(pull fakePull) contracts.CIHead {
	return contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(pull.number, 10), SHA: pull.sha}
}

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

type takeUps struct {
	mu       sync.Mutex
	heads    []contracts.CIHead
	bound    *clocktest.Fake
	admitAt  time.Time
	admitted bool
	at       []time.Time
}

func (u *takeUps) admitNext(admitAt time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.admitAt, u.admitted = admitAt, false
}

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

type takeUpWriter struct {
	Writer
	taken *takeUps
}

func (w takeUpWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error) {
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

func (h *harness) noteTakeUps() *takeUps {
	return h.noteTakeUpsIn(&takeUps{})
}

func (h *harness) admitTakeUps(bound *clocktest.Fake, admitAt time.Time) *takeUps {
	return h.noteTakeUpsIn(&takeUps{bound: bound, admitAt: admitAt})
}

func (h *harness) noteTakeUpsIn(taken *takeUps) *takeUps {
	noteTakeUpsOf(h.reconciler, taken)
	return taken
}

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

type heldRuns struct {
	released chan struct{}
	once     sync.Once
	held     atomic.Int64
}

func (r *heldRuns) release() { r.once.Do(func() { close(r.released) }) }

func (r *heldRuns) waiting() int { return int(r.held.Load()) }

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

func (h *harness) startVerify() <-chan time.Time {
	return h.startVerifyOf(h.reconciler)
}

func (h *harness) startVerifyOf(r *Reconciler) <-chan time.Time {
	due := make(chan time.Time, 1)
	go func() { due <- r.Verify(h.ctx) }()
	return due
}

func heldAtItsBound(held *heldRuns, armed []time.Time) bool {
	waiting := held.waiting()
	return waiting > 0 && len(armed) == waiting+1
}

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

func armedAt(armed []time.Time, moment time.Time) int {
	n := 0
	for _, at := range armed {
		if at.Equal(moment) {
			n++
		}
	}
	return n
}

func TestVerifyAnswersTheOldestRequestFirstWhereverItsHeadStands(t *testing.T) {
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

	t.Run("the heads are taken up in the order of their requests' writes, open or not", func(t *testing.T) {
		if !slices.Equal(order, []int64{moved.number, merged.number, open.number, closed.number, unknown.number}) {
			t.Fatalf("the verify pass took up the heads of pull requests %v in that order, want the order their requests were written in: the moved #%d, merged #%d, open #%d, closed #%d and the head with no row #%d",
				order, moved.number, merged.number, open.number, closed.number, unknown.number)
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

type writtenAgain struct {
	Writer
	before  bool
	once    *sync.Once
	rewrite func()
}

func (w writtenAgain) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest) ([]cistore.VerifyPlace, error) {
	if w.before {
		w.once.Do(w.rewrite)
	}
	places, err := w.Writer.VerifyPlaces(ctx, requests)
	w.once.Do(w.rewrite)
	return places, err
}

func TestARequestWrittenAgainAfterTheListingIsAnsweredAtItsOwnWrite(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		before  bool
		limited bool
	}{
		{"written again once the pass has placed it", false, false},
		{"written again before the pass places it", true, false},
		{"written again once the pass has placed it, after a failure that limited its predecessor", false, true},
		{"written again before the pass places it, after a failure that limited its predecessor", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			pulls := make([]fakePull, verifyAnswerConcurrency+1)
			for i := range pulls {
				pulls[i] = head(int64(1201 + i))
				h.seedHead(gitHubRepository, pulls[i].number, pulls[i].sha, "open", longAgo)
			}
			again, older := pulls[verifyAnswerConcurrency-1], pulls[verifyAnswerConcurrency]
			revisions := h.askVerify(h.ciBucket(), pulls...)
			if c.limited {
				failedAt := h.reconciler.clock()
				request := h.waitListed(ciHeadOf(again), revisions[verifyAnswerConcurrency-1])
				h.reconciler.rememberFailure(request, verifyFailure{
					failures: 1, retryAt: failedAt, at: failedAt, placeHeld: verifyRequestTimeout,
				})
			}
			held := h.holdRuns(pulls...)
			var rewritten uint64
			once := &sync.Once{}
			opened := h.reconciler.Open
			h.reconciler.Open = func() (Writer, error) {
				writer, err := opened()
				if err != nil {
					return nil, err
				}
				return writtenAgain{Writer: writer, before: c.before, once: once, rewrite: func() {
					rewritten = h.mustPutVerifyRequest(h.ciBucket(), ciHeadOf(again), 2)
					h.waitListed(ciHeadOf(again), rewritten)
				}}, nil
			}

			pass := h.startVerify()
			testwait.Until(t, "every place of the pass held at GitHub", func() (int, bool) {
				return held.waiting(), held.waiting() == verifyAnswerConcurrency
			})
			readAgain, readOlder := h.github.countPath(runsOf(again)), h.github.countPath(runsOf(older))
			held.release()
			testwait.Receive(t, "the verify pass", pass)

			if readAgain != 0 || readOlder != 1 {
				t.Fatalf("with %d places held by heads asked before both, the last place read #%d, written again after the listing, %d times and #%d, written before that, %d times; want the older request first",
					verifyAnswerConcurrency-1, again.number, readAgain, older.number, readOlder)
			}
			for _, answered := range []struct {
				pull     fakePull
				revision uint64
			}{{again, rewritten}, {older, revisions[verifyAnswerConcurrency]}} {
				if state := h.stateAt(gitHubRepository, answered.pull.number, answered.pull.sha); state == nil || state.VerifiedRev != answered.revision {
					t.Errorf("the record of #%d is %+v, want VerifiedRev at its request's %d", answered.pull.number, state, answered.revision)
				}
			}
		})
	}
}

type afterReadListing struct {
	Writer
	after func()
}

func (w afterReadListing) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	reads, err := w.Writer.ReadRequests(ctx)
	if err == nil {
		w.after()
	}
	return reads, err
}

func TestVerifyReacquiringTheLeasePlacesAnotherHoldersAnswerAfterOlderReads(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	paced := &simClock{Fake: clocktest.New(time.Now()), running: map[*simBudget]bool{}, waiting: -1}
	h.reconciler.Open = h.openWriter(paced.Now)
	other := h.replica()
	other.Open = h.openWriter(paced.Now)
	leases, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	calls := &fakeGitHubLatency{
		base: inProcess{handler: http.HandlerFunc(h.github.serve)}, clock: paced.Fake,
		paths: map[string]bool{}, latency: 20 * time.Second,
	}
	for i, r := range []*Reconciler{h.reconciler, other} {
		lease, err := leases.For("CI verify placement process " + strconv.Itoa(i))
		if err != nil {
			t.Fatalf("reserve process %d's lease caller: %v", i, err)
		}
		r.VerifyLeases = lease
		r.passClock, r.now, r.VerifyPace = paced, paced.Now, VerifyRequestPace
		r.GitHub = h.github.clientAt("https://github.test", r.Limits, githubapp.WithHTTPClient(&http.Client{Transport: calls}))
		r.hooks = &passHooks{answersWait: paced.answersWait, takenUp: paced.takenUp}
	}
	older := make([]fakePull, verifyAnswerConcurrency)
	for i := range older {
		older[i] = head(int64(2001 + i))
		h.seedHead(gitHubRepository, older[i].number, older[i].sha, "open", longAgo)
		calls.time(runsOf(older[i]))
	}
	h.askVerify(h.ciBucket(), older...)
	held := head(2101)
	h.seedHead(gitHubRepository, held.number, held.sha, "open", longAgo)
	revision := h.askVerify(h.ciBucket(), held)[0]
	request := h.waitListed(ciHeadOf(held), revision)
	h.putRecordAt(gitHubOwner, gitHubName, held, cistore.State{})
	suite := atHead(gitHubRepository, held.sha, checkSuite(2101, "in_progress", "", otherApp, "2026-12-01T00:05:01Z"))
	suite["latest_check_runs_count"] = 1
	h.github.setCheckSuites(gitHubRepository, held.sha, suite)
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open process A's writer: %v", err)
	}
	places, err := writer.VerifyPlaces(h.ctx, []contracts.CIVerifyRequest{request})
	if err != nil || len(places) != 1 || !places[0].Held.IsZero() {
		t.Fatalf("process A's first placement = %+v, %v; want the request with no held answer", places, err)
	}
	cachedAt := paced.Now()
	var admit sync.Once
	h.reconciler.hooks.takenUp = func(head contracts.CIHead, read bool) {
		admit.Do(func() { paced.Advance(12 * time.Second) })
		paced.takenUp(head, read)
	}

	paced.run(t, func() { h.reconciler.Verify(h.ctx) }, nil)

	if got := h.github.countPath(runsOf(held)); got != 0 {
		t.Fatalf("process A started H %d times before its first admission window ended; want none", got)
	}
	for _, pull := range older {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev == 0 {
			t.Fatalf("the older work did not finish after consuming A's admission window: #%d has %+v", pull.number, state)
		}
	}
	if _, local := h.reconciler.heldVerifyFailure(request); local {
		t.Fatal("process A remembers a retry delay for H, which it never started")
	}
	reads := []fakePull{head(2201), head(2202), head(2203), head(2204), head(2205), head(2206), head(2207), head(2208)}
	var readWrites []time.Time
	var listed sync.Once
	opened := other.Open
	other.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return afterReadListing{Writer: writer, after: func() {
			listed.Do(func() {
				if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || !held {
					t.Fatalf("process B's read listing holds the lease = %v, %v; want true", held, err)
				}
				h.askRead(reads...)
				for _, pull := range reads {
					entry, err := h.ci.Get(readRequestKey(ciHeadOf(pull)))
					if err != nil {
						t.Fatalf("read the competing request of #%d: %v", pull.number, err)
					}
					readWrites = append(readWrites, entry.Created())
				}
			})
		}}, nil
	}

	paced.run(t, func() { other.Verify(h.ctx) }, nil)

	state := h.stateAt(gitHubRepository, held.number, held.sha)
	if state == nil || state.VerifyHeldRev != request.Revision || state.VerifyHeldStream != request.Stream || state.VerifyHeldAt == 0 || state.VerifiedRev != 0 {
		t.Fatalf("process B left H's record %+v; want its actual held stamp for request %+v, and no answer", state, request)
	}
	if len(readWrites) != len(reads) {
		t.Fatalf("process B's listing wrote %d competing reads, want %d", len(readWrites), len(reads))
	}
	lastHeld := time.UnixMilli(state.VerifyHeldAt)
	for i, written := range readWrites {
		if !places[0].Written.Before(written) || !written.Before(lastHeld) {
			t.Fatalf("H write %s, read #%d write %s, B hold %s; want Hwrite < readswrite < Bheld", places[0].Written, reads[i].number, written, lastHeld)
		}
		if got := h.github.countPath(runsOf(reads[i])); got != 0 {
			t.Fatalf("process B read competing head #%d %d times, though its request was written after B's listing", reads[i].number, got)
		}
	}
	if age := paced.Now().Sub(cachedAt); age >= time.Minute {
		t.Fatalf("process A's cached absence is already %s old; want its return inside one minute", age)
	}
	if _, local := h.reconciler.heldVerifyFailure(request); local {
		t.Fatal("process B's held answer changed process A's local retry eligibility")
	}
	if failed, local := other.heldVerifyFailure(request); !local || !paced.Now().Before(failed.retryAt) {
		t.Fatalf("process B's local retry = %+v, remembered %v; want a held-answer delay that process A does not share", failed, local)
	}
	var started []string
	h.reconciler.hooks.takenUp = func(head contracts.CIHead, read bool) {
		started = append(started, head.Number)
		if read != (head != ciHeadOf(held)) {
			t.Errorf("head %+v starts as read=%v, want only H to start as a verify request", head, read)
		}
		paced.takenUp(head, read)
	}

	paced.run(t, func() { h.reconciler.Verify(h.ctx) }, nil)

	want := []string{"2201", "2202", "2203", "2204", "2205", "2206", "2207", "2208", "2101"}
	if !slices.Equal(started, want) {
		t.Fatalf("process A reacquired the lease and started %v, want %v: the reads precede B's last held answer, not H's original write", started, want)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Fatalf("process A left competing reads unanswered: %+v", left)
	}
}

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
	held.release()
	testwait.Receive(t, "the verify pass whose bound fell", pass)

	if late := taken.since(passEnd); len(late) != 0 {
		t.Errorf("the verify pass took up %v after its bound fell; want nothing taken up after it", late)
	}
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || held {
		t.Fatalf("verify lease held after the deadline = %t, %v; want false", held, err)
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
	testwait.Until(t, "the first GitHub request of every answer the pass took up", func() (int, bool) {
		started := held.waiting() + h.github.countPath(runsOf(stalled))
		return started, started == verifyAnswerConcurrency
	})
	armed := bound.AwaitArmed(t, "the pass's bound and the deadline of each answer it runs", verifyAnswerConcurrency+1)
	if got := armedAt(armed, budgetEnd); got != verifyAnswerConcurrency {
		t.Fatalf("deadlines armed %v; want each of the %d answers taken up at %s, whose first GitHub request started then, to end 25 s later, at %s", armed, verifyAnswerConcurrency, admitAt, budgetEnd)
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
	bound.Set(budgetEnd)
	testwait.Receive(t, "the verify pass whose bound fell", pass)
	if late := taken.since(passEnd); len(late) != 0 {
		t.Errorf("the verify pass took up %v after its bound fell; want nothing taken up after it", late)
	}

	reads := h.github.countPath(runsOf(stalled))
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

func TestVerifyWokenLoopStartsQueuedWorkAsSoonAsTimedOutAnswersJoin(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := make([]fakePull, verifyAnswerConcurrency+1)
	for i := range pulls {
		pulls[i] = head(int64(71000 + i))
		h.seedHead(gitHubRepository, pulls[i].number, pulls[i].sha, "open", longAgo)
	}
	answered, stalled, left := pulls[:verifyAnswerConcurrency-1], pulls[verifyAnswerConcurrency-1], pulls[verifyAnswerConcurrency]
	revisions := h.askVerify(h.ciBucket(), pulls...)
	bound := clocktest.New(harnessStart)
	passEnd, admitAt := bound.Now().Add(30*time.Second), bound.Now().Add(6*time.Second)
	budgetEnd := admitAt.Add(25 * time.Second)
	h.reconciler.passClock = bound
	h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
	taken := h.admitTakeUps(bound, admitAt)
	held := h.holdRuns(answered...)
	h.github.stall(runsOf(stalled))
	run := dutytest.RunWoken(t, dutytest.Loop{
		Name: "the CI verify loop",
		Build: func(context.Context) duty.WokenLoop {
			return duty.WokenLoop{MinGap: VerifyInterval, Clock: bound, Pass: h.reconciler.Verify}
		},
		Register: t.Cleanup,
	})
	if boot := run.Next(t, "the verify loop's boot wait"); boot.Passes != 0 {
		t.Fatalf("the boot wait follows %d verify passes, want none", boot.Passes)
	}
	run.Release(t)
	testwait.Until(t, "all eight first-pass answers waiting at GitHub", func() (int, bool) {
		started := held.waiting() + h.github.countPath(runsOf(stalled))
		return started, started == verifyAnswerConcurrency
	})
	bound.AwaitArmed(t, "the admission bound and every answer's own deadline", verifyAnswerConcurrency+1)
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || !held {
		t.Fatalf("verify lease held while answers run = %t, %v; want true", held, err)
	}
	bound.Set(passEnd)
	held.release()
	bound.AwaitArmedWhere(t, "only the stalled answer's own budget remaining", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].Equal(budgetEnd)
	})
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || !held {
		t.Fatalf("verify lease held before the last answer joins = %t, %v; want true", held, err)
	}
	if reads := h.github.countPath(runsOf(left)); reads != 0 {
		t.Fatalf("the queued head was read %d times before the timed-out pass joined its last answer, want none", reads)
	}
	bound.Set(budgetEnd)
	wait := run.Next(t, "the schedule after the timed-out verify pass joins its answers")
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || held {
		t.Fatalf("verify lease held after all timed-out answers join = %t, %v; want false", held, err)
	}
	if late := taken.since(passEnd); len(late) != 0 {
		t.Fatalf("the timed-out pass took up %v after its admission bound", late)
	}
	if !wait.OK || wait.Passes != 1 || wait.At.After(bound.Now()) {
		t.Fatalf("queued head #%d waits until %s after one timed-out pass joined and released its lease at %s (due: %t, passes: %d); want the next attempt already due",
			left.number, wait.At, bound.Now(), wait.OK, wait.Passes)
	}
	next := run.Next(t, "the next verify pass answering the queued head without advancing the clock")
	if next.Passes != 2 || !bound.Now().Equal(budgetEnd) {
		t.Fatalf("queued work progressed after %d passes at %s, want two passes at the first pass's join time %s", next.Passes, bound.Now(), budgetEnd)
	}
	if state := h.stateAt(gitHubRepository, left.number, left.sha); state == nil || state.VerifiedRev != revisions[len(revisions)-1] {
		t.Fatalf("the immediately following pass did not answer queued head #%d at revision %d: %+v", left.number, revisions[len(revisions)-1], state)
	}
	if held, err := duty.LeaseHeld(h.ctx, h.pool, VerifyLease); err != nil || held {
		t.Fatalf("verify lease held after the queued head's answer = %t, %v; want false", held, err)
	}
}

type failedWokenVerifyListing struct {
	Writer
	err error
}

func (w failedWokenVerifyListing) VerifyRequests(context.Context) ([]contracts.CIVerifyRequest, error) {
	return nil, w.err
}

func TestVerifyWokenLoopKeepsItsCadenceWithoutWork(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"empty listing", "writer unavailable", "listing failed", "lease held elsewhere"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			bound := clocktest.New(harnessStart)
			h.reconciler.passClock = bound
			h.reconciler.VerifyLeases = storetest.Leases(t, h.pool)
			if outcome == "lease held elsewhere" {
				theirs := storetest.Leases(t, h.pool)
				holderCtx := testwait.Context(t)
				took, release, returned := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
				go func() {
					returned <- duty.Exclusive(holderCtx, nil, theirs, VerifyLease, time.Time{}, 0, func(context.Context) {
						close(took)
						<-release
					})
				}()
				t.Cleanup(func() {
					close(release)
					if !testwait.Receive(t, "the other holder's verify pass", returned) {
						t.Error("the other holder did not run under the verify lease")
					}
				})
				testwait.Receive(t, "the other holder taking the verify lease", took)
			}
			listings := h.countReadListings()
			opened := h.reconciler.Open
			var opens atomic.Int64
			unavailable := errors.New("the CI request store is unavailable")
			h.reconciler.Open = func() (Writer, error) {
				opens.Add(1)
				if outcome == "writer unavailable" {
					return nil, unavailable
				}
				writer, err := opened()
				if err == nil && outcome == "listing failed" {
					writer = failedWokenVerifyListing{Writer: writer, err: unavailable}
				}
				return writer, err
			}
			wake := make(chan struct{}, 1)
			var stop func()
			run := dutytest.RunWoken(t, dutytest.Loop{
				Name: "the CI verify loop",
				Build: func(context.Context) duty.WokenLoop {
					return duty.WokenLoop{MinGap: VerifyInterval, Clock: bound, Wake: wake, Pass: h.reconciler.Verify}
				},
				Register: func(end func()) {
					stop = end
					t.Cleanup(end)
				},
			})
			run.Next(t, "the verify loop's boot wait")
			wait := run.Next(t, "the ordinary retry after a verify pass with no work")
			want := harnessStart.Add(5 * time.Second)
			if !wait.OK || wait.Passes != 1 || !wait.At.Equal(want) || opens.Load() != 1 {
				t.Fatalf("after %s: wait %+v, writer opens %d; want one pass and one open followed by a retry at %s", outcome, wait, opens.Load(), want)
			}
			bound.Advance(time.Second)
			wake <- struct{}{}
			wait = run.Next(t, "the wake waiting out the verify loop's minimum gap")
			if !wait.OK || wait.Passes != 1 || !wait.At.Equal(want) || opens.Load() != 1 {
				t.Fatalf("a wake one second after %s produced wait %+v and %d opens; want no second pass before %s", outcome, wait, opens.Load(), want)
			}
			bound.Set(want)
			wait = run.Next(t, "the next ordinary verify retry")
			want = harnessStart.Add(10 * time.Second)
			if !wait.OK || wait.Passes != 2 || !wait.At.Equal(want) || opens.Load() != 2 {
				t.Fatalf("after the retry of %s: wait %+v, writer opens %d; want two passes and two opens followed by a retry at %s", outcome, wait, opens.Load(), want)
			}
			wantListings := int64(0)
			if outcome == "empty listing" {
				wantListings = 2
			}
			if got := listings.Load(); got != wantListings {
				t.Fatalf("%s reached %d leased read listings, want %d", outcome, got, wantListings)
			}
			stop()
			wake <- struct{}{}
			bound.Advance(time.Hour)
			if got := opens.Load(); got != 2 {
				t.Fatalf("the cancelled verify loop reopened the writer %d times, want its two completed passes only", got)
			}
			if armed := bound.Armed(); len(armed) != 0 {
				t.Fatalf("the cancelled verify loop left timers armed at %v", armed)
			}
		})
	}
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
		return &proofWriter{Writer: w, deleteRequest: func(ctx context.Context, request contracts.CIVerifyRequest) error {
			if request.Revision == first {
				if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != first {
					t.Fatalf("the delete began before the answer was written at revision %d: %+v", first, state)
				}
				newer = h.mustPutVerifyRequest(kv, request.Head, 1)
				h.waitListed(request.Head, newer)
				armed := deadline.Armed()
				if len(armed) != 2 {
					t.Fatalf("the request and pass deadlines were not both armed: %v", armed)
				}
				deadline.Set(armed[0])
			}
			return w.DoneVerifying(ctx, request)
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

type heldAtTheClient struct {
	base     http.RoundTripper
	paths    map[string]bool
	released chan struct{}
	once     sync.Once
	held     atomic.Int64
}

func (c *heldAtTheClient) RoundTrip(request *http.Request) (*http.Response, error) {
	if c.paths[githubtest.Path(request.URL.Path)] {
		c.held.Add(1)
		<-c.released
		c.held.Add(-1)
	}
	return c.base.RoundTrip(request)
}

func (c *heldAtTheClient) release() { c.once.Do(func() { close(c.released) }) }

func (h *harness) passLeavingARead() fakePull {
	h.t.Helper()
	reads := make([]fakePull, verifyAnswerConcurrency+1)
	for i := range reads {
		reads[i] = head(int64(210 + i))
	}
	h.askRead(reads...)
	bound := clocktest.New(time.Now())
	passEnd := bound.Now().Add(30 * time.Second)
	h.reconciler.passClock = bound
	transport := http.DefaultTransport.(*http.Transport).Clone()
	h.t.Cleanup(transport.CloseIdleConnections)
	held := &heldAtTheClient{base: transport, paths: map[string]bool{}, released: make(chan struct{})}
	for _, pull := range reads[:verifyAnswerConcurrency] {
		held.paths[runsOf(pull)] = true
	}
	h.t.Cleanup(held.release)
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithHTTPClient(&http.Client{Transport: held}))

	pass := h.startVerify()
	testwait.Until(h.t, "a read request's read held back at the client in every place, past its own budget", func() (int64, bool) {
		return held.held.Load(), held.held.Load() == verifyAnswerConcurrency
	})
	bound.Set(passEnd)
	held.release()
	testwait.Receive(h.t, "the verify pass whose bound fell", pass)
	left := reads[verifyAnswerConcurrency]
	if got := h.github.countPath(runsOf(left)); got != 0 {
		h.t.Fatalf("the pass read the last read request's head %d times after its bound fell; want none", got)
	}
	return left
}

func TestAReadRequestTheBoundLeftIsAnsweredByTheNextPass(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	left := h.passLeavingARead()

	h.verifyPass()
	if held := h.readRequests(); slices.ContainsFunc(held, func(request contracts.CIReadRequest) bool { return request.Head == ciHeadOf(left) }) {
		t.Errorf("after the next pass the bucket still holds the read request the bound left: %+v", held)
	}
}

type readListings struct {
	Writer
	listings *atomic.Int64
}

func (w readListings) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	w.listings.Add(1)
	return w.Writer.ReadRequests(ctx)
}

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

func TestReadRequestsAreAnsweredWhileTwoProcessesTakeTheLeaseInTurns(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	hung := s.faulty(301, 48, false, hangs, true)
	s.tested = nil
	bySHA := make(map[string]bool, len(hung))
	for _, f := range hung {
		bySHA[f.request.head.SHA] = true
	}
	s.sends.fault = func(path string, _ time.Time) simFault {
		if bySHA[commitOf(path)] {
			return hangs
		}
		return noFault
	}
	reads := s.quietHeads(401, 2)
	s.untilAnswered(reads, nil)
	wait, _ := s.waitOf(reads[1], s.clock.Now())
	t.Logf("the read requests written after %d heads whose reads hang were answered within %v of their write, in %d passes of two processes taking the lease in turn", len(hung), wait, s.turn)
}

type slowReadListing struct {
	Writer
	clock *clocktest.Fake
}

func (w slowReadListing) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	reads, err := w.Writer.ReadRequests(ctx)
	w.clock.Advance(verifyPassTimeout)
	return reads, err
}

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

func (h *harness) hangPastItsBudget(hung fakePull) {
	h.t.Helper()
	bound := clocktest.New(time.Now())
	h.reconciler.passClock = bound
	held := h.holdRuns(hung)
	pass := h.startVerify()
	testwait.Until(h.t, "the hung head's read held at GitHub", func() (int, bool) {
		return held.waiting(), held.waiting() == 1
	})
	armed := bound.AwaitArmedWhere(h.t, "the pass's bound and the hung read's budget, every other answer ended", func(armed []time.Time) bool {
		return len(armed) == 2
	})
	bound.Set(armed[0])
	testwait.Receive(h.t, "the pass whose hung read ran out of its budget", pass)
	held.release()
}

func (h *harness) takeUpOrder() *[]contracts.CIHead {
	order := &[]contracts.CIHead{}
	h.reconciler.hooks = &passHooks{takenUp: func(head contracts.CIHead, _ bool) { *order = append(*order, head) }}
	return order
}

func TestAReadRequestWrittenAfterItsHeadsLimitedReadIsNotLimited(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(harnessStart)
	hung, older := head(711), head(712)
	h.askRead(hung)
	h.hangPastItsBudget(hung)
	if err := h.ciBucket().Delete(readRequestKey(ciHeadOf(hung))); err != nil {
		t.Fatalf("delete the hung head's read request, as the other process's answer does: %v", err)
	}
	h.askRead(older)
	h.writeReadRequest(hung)
	advance(verifyRetry)
	order := h.takeUpOrder()

	h.verifyPass()

	if want := []contracts.CIHead{ciHeadOf(older), ciHeadOf(hung)}; !slices.Equal(*order, want) {
		t.Fatalf("the pass took up %v; want %v: the read request of #%d written after its head's earlier request failed limited is a request of its own, never tried, and waits behind the older #%d",
			*order, want, hung.number, older.number)
	}
}

func TestAReplacedReadsFailureDoesNotApplyBeforeTheNextListing(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(harnessStart)
	hung, older := head(731), head(732)
	h.askRead(hung)
	h.hangPastItsBudget(hung)
	if err := h.ciBucket().Delete(readRequestKey(ciHeadOf(hung))); err != nil {
		t.Fatal(err)
	}
	h.askRead(older)
	h.writeReadRequest(hung)
	reads := testwait.Until(t, "both replacement requests in the watch", func() ([]contracts.CIReadRequest, bool) {
		reads := h.readRequests()
		return reads, len(reads) == 2
	})
	advance(verifyRetry)
	queue := h.reconciler.queueRequests(h.ctx, nil, nil, reads)
	heads := &headAnswers{running: map[contracts.CIHead]bool{}}
	at := heads.next(&queue, h.reconciler.clock(), true)
	if at < 0 || queue.waiting[at].head != ciHeadOf(older) {
		t.Fatalf("the next request is at %d in %+v; want the older #%d before the untried replacement of #%d",
			at, queue.waiting, older.number, hung.number)
	}
}

func TestALimitedRequestStillWaitingAfterAnHourStaysLimited(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name string
		ask  func(h *harness, pulls ...fakePull)
	}{
		{"a read request", func(h *harness, pulls ...fakePull) { h.askRead(pulls...) }},
		{"a verify request", func(h *harness, pulls ...fakePull) {
			for _, pull := range pulls {
				h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
			}
			h.askVerify(h.ciBucket(), pulls...)
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			advance := h.clockAt(harnessStart)
			older, hung := head(721), head(722)
			kind.ask(h, older, hung)
			h.github.failNext(runsOf(older))
			h.hangPastItsBudget(hung)
			advance(verifyForget + verifyRetry)
			order := h.takeUpOrder()

			h.verifyPass()

			if want := []contracts.CIHead{ciHeadOf(hung), ciHeadOf(older)}; !slices.Equal(*order, want) {
				t.Fatalf("the pass took up %v; want %v: #%d, whose read hung past its budget, still waits untried %v later and is limited, ahead of the older #%d, whose read failed at once",
					*order, want, hung.number, verifyForget+verifyRetry, older.number)
			}
		})
	}
}

func (h *harness) recreateReadAtRevision(pull fakePull, revision uint64, older ...fakePull) contracts.CIReadRequest {
	h.t.Helper()
	h.recreateProofBucket()
	if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
		h.t.Fatalf("move the listener to the recreated bucket: %v", err)
	}
	h.reconciler.Open = h.openWriter(h.ciClock.Now)
	h.askRead(older...)
	for next := h.ciStreamInfo().State.LastSeq + 1; next < revision; next++ {
		if _, err := h.ci.Put("pad."+strconv.FormatUint(next, 10), []byte("{}")); err != nil {
			h.t.Fatalf("pad the recreated bucket before revision %d: %v", revision, err)
		}
	}
	h.writeReadRequest(pull)
	reads := h.readRequests()
	for _, request := range reads {
		if request.Head == ciHeadOf(pull) {
			if request.Revision != revision {
				h.t.Fatalf("the recreated read revision = %d, want %d", request.Revision, revision)
			}
			return request
		}
	}
	h.t.Fatalf("the fresh listing holds no recreated read of #%d: %+v", pull.number, reads)
	return contracts.CIReadRequest{}
}

func TestARecreatedBucketsReadAtTheSameRevisionIsReadBeforeDeletion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		wait   time.Duration
	}{
		{"permanent failure after an hour without a listing", http.StatusNotFound, verifyForget + verifyRetry},
		{"retry still due in the future", http.StatusBadGateway, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			advance := h.clockAt(harnessStart)
			pull := head(741)
			h.askRead(pull)
			old := h.readRequests()[0]
			h.github.answerStatus(runsOf(pull), row.status)
			h.verifyPass()
			if got := h.github.countPath(runsOf(pull)); got != 1 {
				t.Fatalf("the original read attempts = %d, want 1", got)
			}
			advance(row.wait)
			fresh := h.recreateReadAtRevision(pull, old.Revision)
			if fresh.Created.Equal(old.Created) {
				t.Fatalf("the recreated read kept the earlier write time: old %+v, fresh %+v", old, fresh)
			}
			h.github.answerStatus(runsOf(pull), 0)
			before := h.github.countPath(runsOf(pull))

			h.verifyPass()

			if got := h.github.countPath(runsOf(pull)) - before; got != 1 {
				t.Fatalf("the fresh read at repeated revision %d read GitHub %d times; want 1, never an unread delete or inherited backoff", fresh.Revision, got)
			}
			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("the answered fresh read remains queued: %+v", left)
			}
			if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
				t.Fatalf("the fresh read did not record GitHub's answer: %+v", state)
			}
		})
	}
}

func TestARecreatedBucketsReadAtTheSameRevisionIsNotLimited(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	advance := h.clockAt(harnessStart)
	older, hung := head(751), head(752)
	h.askRead(older, hung)
	old := h.readRequests()[1]
	h.hangPastItsBudget(hung)
	advance(verifyRetry)
	fresh := h.recreateReadAtRevision(hung, old.Revision, older)
	if fresh.Created.Equal(old.Created) {
		t.Fatalf("the recreated read kept the earlier write time: old %+v, fresh %+v", old, fresh)
	}
	reads := h.readRequests()
	queue := h.reconciler.queueRequests(h.ctx, nil, nil, reads)
	heads := &headAnswers{running: map[contracts.CIHead]bool{}}
	if at := heads.next(&queue, h.reconciler.clock(), false); at < 0 || queue.waiting[at].head != ciHeadOf(older) {
		t.Fatalf("the fresh reads cannot start outside limited admission: next %d in %+v", at, queue.waiting)
	}
	order := h.takeUpOrder()

	h.verifyPass()

	if want := []contracts.CIHead{ciHeadOf(older), ciHeadOf(hung)}; !slices.Equal(*order, want) {
		t.Fatalf("the recreated read inherited limited priority: got %v, want %v", *order, want)
	}
	if got := h.github.countPath(runsOf(hung)); got != 2 {
		t.Fatalf("the hung head's original and fresh read attempts = %d, want 2", got)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Fatalf("the answered fresh reads remain queued: %+v", left)
	}
}

func TestAReadGiveUpKeepsAReplacementCreatedWhileGitHubAnswers(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pull := head(761)
	h.askRead(pull)
	old := h.readRequests()[0]
	h.github.answerStatus(runsOf(pull), http.StatusNotFound)
	var fresh contracts.CIReadRequest

	h.duringProofRead(runsOf(pull), h.verifyPass, func() {
		fresh = h.recreateReadAtRevision(pull, old.Revision)
		if fresh.Head != old.Head || fresh.Revision != old.Revision || fresh.Created.Equal(old.Created) {
			t.Fatalf("the replacement did not preserve only the old request's head and numeric revision: old %+v, fresh %+v", old, fresh)
		}
	})

	if got := h.github.countPath(runsOf(pull)); got != 1 {
		t.Fatalf("the original request's refused whole reads = %d, want 1", got)
	}
	if got := len(h.lines(readGaveUp)); got != 1 {
		t.Fatalf("the original request's permanent give-ups = %d, want 1", got)
	}
	entry, err := h.ci.Get(readRequestKey(fresh.Head))
	if err != nil {
		t.Fatalf("giving up the old read deleted the replacement's unread request at revision %d: %v", fresh.Revision, err)
	}
	if entry.Revision() != fresh.Revision || !entry.Created().Equal(fresh.Created) {
		t.Fatalf("the replacement request changed during old cleanup: revision %d created %s, want %+v", entry.Revision(), entry.Created(), fresh)
	}
	if left := h.readRequests(); len(left) != 1 || left[0].Head != fresh.Head || left[0].Revision != fresh.Revision || !left[0].Created.Equal(fresh.Created) {
		t.Fatalf("the replacement request is not queued for its own whole read: %+v, want %+v", left, fresh)
	}
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state != nil {
		t.Fatalf("the refused original read wrote a replacement record: %+v", state)
	}
	h.github.answerStatus(runsOf(pull), 0)

	h.verifyPass()

	if got := h.github.countPath(runsOf(pull)); got != 2 {
		t.Fatalf("the original refusal and replacement's own whole reads = %d, want 2", got)
	}
	if left := h.readRequests(); len(left) != 0 {
		t.Fatalf("the replacement's answered request remains queued: %+v", left)
	}
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
		t.Fatalf("the replacement's own whole read recorded no successful answer: %+v", state)
	}
}

func TestARecreatedRecordsVerifyClaimDoesNotInheritFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"permanent", "retry", "limited"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			advance := h.clockAt(h.ciClock.Now())
			old := h.waitForRequest(0)
			before, _, _ := h.record()
			h.github.setCheckSuites(gitHubRepository, headSHA)
			switch kind {
			case "permanent":
				h.github.answerStatus(checkRunsPath, http.StatusNotFound)
				h.verifyPass()
				advance(verifyForget + verifyRetry)
			case "retry":
				h.github.answerStatus(checkRunsPath, http.StatusBadGateway)
				h.verifyPass()
			case "limited":
				h.hangPastItsBudget(fakePull{number: 7, sha: headSHA})
				advance(verifyRetry)
			}
			if err := h.ci.Delete(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA)); err != nil {
				t.Fatalf("delete the earlier record: %v", err)
			}
			before.Claim = nil
			h.putProofRecord(before)
			fresh := h.waitForRequest(old.Revision)
			if fresh.Episode != old.Episode || fresh.Stream != old.Stream || fresh.ClaimID == old.ClaimID || fresh.ClaimID == "" {
				t.Fatalf("the recreated record did not repeat its generation with a fresh claim: old %+v, fresh %+v", old, fresh)
			}
			waiting := h.reconciler.waitingVerify(fresh, h.ciClock.Now())
			queue := answerQueue{waiting: []waitingRequest{waiting}}
			heads := &headAnswers{running: map[contracts.CIHead]bool{}}
			if at := heads.next(&queue, h.reconciler.clock(), false); at != 0 {
				t.Errorf("the fresh claim inherited due or limited admission: next %d in %+v", at, queue.waiting)
			}
			h.github.answerStatus(checkRunsPath, 0)
			reads := h.github.countPath(checkRunsPath)

			h.verifyPass()

			if got := h.github.countPath(checkRunsPath) - reads; got != 1 {
				t.Fatalf("the fresh claim at repeated generation %d read GitHub %d times; want 1", fresh.Episode, got)
			}
			if state, _, _ := h.record(); state.VerifiedRev != fresh.Revision || state.VerifiedStream != fresh.Stream {
				t.Fatalf("the fresh claim received no answer: %+v", state)
			}
			if h.listing().holds(fresh.Head, fresh.Revision) {
				t.Fatal("the answered fresh claim remains queued")
			}
		})
	}
}

func TestARecreatedStreamsVerifyClaimDoesNotInheritFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"permanent", "retry", "limited"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			advance := h.clockAt(h.ciClock.Now())
			old := h.waitForRequest(0)
			before, _, _ := h.record()
			asked, err := h.ci.Get(verifyRequestKey(old.Head))
			if err != nil {
				t.Fatalf("read the listener's request: %v", err)
			}
			h.github.setCheckSuites(gitHubRepository, headSHA)
			switch kind {
			case "permanent":
				h.github.answerStatus(checkRunsPath, http.StatusNotFound)
				h.verifyPass()
				advance(verifyForget + verifyRetry)
			case "retry":
				h.github.answerStatus(checkRunsPath, http.StatusBadGateway)
				h.verifyPass()
			case "limited":
				h.hangPastItsBudget(fakePull{number: 7, sha: headSHA})
				advance(verifyRetry)
			}
			h.recreateProofBucket()
			if err := h.listener.Rewatch(h.ctx, h.bus.Conn); err != nil {
				t.Fatalf("move the listener to the recreated bucket: %v", err)
			}
			h.reconciler.Open = h.openWriter(h.ciClock.Now)
			h.putProofRecord(before)
			for next := h.ciStreamInfo().State.LastSeq + 1; next < old.Revision; next++ {
				if _, err := h.ci.Put("pad."+strconv.FormatUint(next, 10), []byte("{}")); err != nil {
					t.Fatalf("pad the recreated stream before revision %d: %v", old.Revision, err)
				}
			}
			revision, err := h.ci.Put(verifyRequestKey(old.Head), asked.Value())
			if err != nil {
				t.Fatalf("restore the surviving claim's request on the new stream: %v", err)
			}
			fresh := h.waitListed(old.Head, revision)
			if fresh.Revision != old.Revision || fresh.Episode != old.Episode || fresh.ClaimID != old.ClaimID || fresh.Stream == old.Stream {
				t.Fatalf("the fresh stream did not repeat the earlier request identity: old %+v, fresh %+v", old, fresh)
			}
			waiting := h.reconciler.waitingVerify(fresh, h.ciClock.Now())
			queue := answerQueue{waiting: []waitingRequest{waiting}}
			heads := &headAnswers{running: map[contracts.CIHead]bool{}}
			if at := heads.next(&queue, h.reconciler.clock(), false); at != 0 {
				t.Errorf("the new stream inherited due or limited admission: next %d in %+v", at, queue.waiting)
			}
			h.github.answerStatus(checkRunsPath, 0)
			reads := h.github.countPath(checkRunsPath)

			h.verifyPass()

			if got := h.github.countPath(checkRunsPath) - reads; got != 1 {
				t.Fatalf("the new stream's claim read GitHub %d times; want 1", got)
			}
			if state, _, _ := h.record(); state.VerifiedRev != fresh.Revision || state.VerifiedStream != fresh.Stream {
				t.Fatalf("the new stream's claim received no answer: %+v", state)
			}
			if h.listing().holds(fresh.Head, fresh.Revision) {
				t.Fatal("the new stream's answered claim remains queued")
			}
		})
	}
}

func TestALegacyRewriteOfTheSameVerifyClaimKeepsItsFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"permanent", "retry", "limited"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h, _, _ := runningSuiteHarness(t)
			advance := h.clockAt(h.ciClock.Now())
			old := h.waitForRequest(0)
			asked, err := h.ci.Get(verifyRequestKey(old.Head))
			if err != nil {
				t.Fatalf("read the listener's request: %v", err)
			}
			h.github.setCheckSuites(gitHubRepository, headSHA)
			if kind == "limited" {
				h.hangPastItsBudget(fakePull{number: 7, sha: headSHA})
				advance(verifyRetry)
			} else {
				status := http.StatusBadGateway
				if kind == "permanent" {
					status = http.StatusNotFound
				}
				h.github.answerStatus(checkRunsPath, status)
				h.verifyPass()
			}
			revision, err := h.ci.Put(verifyRequestKey(old.Head), asked.Value())
			if err != nil {
				t.Fatalf("rewrite the same claim's request: %v", err)
			}
			fresh := h.waitListed(old.Head, revision)
			if fresh.Revision == old.Revision || fresh.ClaimID != old.ClaimID || fresh.Episode != old.Episode || fresh.Stream != old.Stream {
				t.Fatalf("the rewrite did not retain the surviving claim: old %+v, fresh %+v", old, fresh)
			}
			reads := h.github.countPath(checkRunsPath)
			if kind == "limited" {
				queue := answerQueue{waiting: []waitingRequest{h.reconciler.waitingVerify(fresh, h.ciClock.Now())}}
				heads := &headAnswers{running: map[contracts.CIHead]bool{}}
				if at := heads.next(&queue, h.reconciler.clock(), false); at != -1 {
					t.Fatalf("the rewritten surviving claim escaped limited admission: next %d in %+v", at, queue.waiting)
				}
			} else {
				h.github.answerStatus(checkRunsPath, 0)
				h.verifyPass()
				if got := h.github.countPath(checkRunsPath) - reads; got != 0 {
					t.Fatalf("the rewritten surviving claim bypassed its %s failure with %d GitHub reads", kind, got)
				}
				if held := h.listing().holds(fresh.Head, fresh.Revision); held != (kind == "retry") {
					t.Fatalf("the rewritten %s request held = %v", kind, held)
				}
			}
		})
	}
}
