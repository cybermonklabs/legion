package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// limitedClient uses the same signed App client and shared ledger as delivery's other integration
// tests. The optional handler answers only the requests whose backlog the test controls; every
// other request goes through the repair fixture. Both workflows use its one installation.
func (h *repairRig) limitedClient(handle func(http.ResponseWriter, *http.Request) bool) *ratelimit.Store {
	h.t.Helper()
	limits := ratelimit.New(h.pool)
	h.github.client = newAppClient(h.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if handle != nil && handle(w, r) {
			return
		}
		h.github.serve(w, r)
	}}, githubapp.WithLimits(limits))
	h.useClient(h.github.client)
	return limits
}

// repairDeadlineClock moves through each requested pause.
// At the independently expected minute it observes the repair context before doing anything else.
// If that context is still live, it cancels only the test's pass so the missing production bound
// produces an assertion failure, not a wait for the test binary's timeout. A correctly bounded
// repair has already ended its own context and needs no cancellation from this checkpoint.
type repairDeadlineClock struct {
	*clocktest.Fake
	cutoff  time.Time
	stop    context.CancelFunc
	reached bool
	atBound error
}

func (c *repairDeadlineClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	if !c.reached && !c.Now().Before(c.cutoff) {
		c.reached, c.atBound = true, ctx.Err()
		if c.atBound == nil {
			c.stop()
		}
	}
	return ctx.Err()
}

func (h *repairRig) passAtRepairBound() *repairDeadlineClock {
	h.t.Helper()
	const expectedShare = 5
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	paced := &repairDeadlineClock{Fake: h.waits, cutoff: h.waits.Now().Add(ReconcileInterval / expectedShare), stop: cancel}
	h.reconciler.clock = clocktest.WithNow(paced, h.moments.Now)
	// The zero deadline is production's: the repair arms its own bound on paced, which moves only
	// through the pass's own pauses, in place of the rig's unbounded repair (useClient).
	h.reconciler.ciResultsDeadline = clock.Deadline{}
	h.lastSent = h.github.count()
	h.reconciler.runOnce(ctx)
	h.attempts = h.recorder.take()
	return paced
}

func requireRecordedDeployRun(t *testing.T, h *repairRig, id int64, want int) {
	t.Helper()
	var count int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from delivery_runs where repo = $1 and run_id = $2 and kind = 'deploy'`, deliveryRepo, id).Scan(&count); err != nil {
		t.Fatalf("read deploy run %d: %v", id, err)
	}
	if count != want {
		t.Fatalf("the pass recorded %d rows of deploy run %d, want %d", count, id, want)
	}
}

// pastTheRepairBound is how long GitHub holds a read open in the tests of a row the repair's
// bound cuts: longer than the bound's minute.
const pastTheRepairBound = time.Minute + time.Second

// holdPastTheRepairBound has GitHub answer each request for path, while hold reports true, only
// once the pass's clock has moved past the repair's bound, as a read slower than that bound would,
// and then answer it 502. Every other request goes through the repair fixture.
func (h *repairRig) holdPastTheRepairBound(path string, hold *atomic.Bool) {
	h.t.Helper()
	h.limitedClient(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path || !hold.Load() {
			return false
		}
		h.waits.Advance(pastTheRepairBound)
		http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
		return true
	})
}

// dueAt is when the owed row the query names by $1 and $2 is due, the rig's repository its
// repository.
func (h *repairRig) dueAt(query string, key any) time.Time {
	h.t.Helper()
	var due time.Time
	if err := h.pool.QueryRow(h.ctx, query, deliveryRepo, key).Scan(&due); err != nil {
		h.t.Fatalf("read when the owed row %v is due: %v", key, err)
	}
	return due
}

// An owed read longer than the repair's bound is cut there and owed again after the backoff of a
// failed read, so the next pass begins at the row after it: one read GitHub holds past the bound
// cannot keep every other owed row from being read. Run 8001 is owed first, and GitHub holds each
// read of it past the bound; run 8002 is owed a second later. The first pass's bound cuts 8001's
// read: 8001 counts one read and is due 10 minutes later, and 8002 is not asked for. The pass after
// it, bounded too and inside 8001's backoff, asks nothing of 8001 and records 8002. Once the backoff
// has passed and GitHub answers 8001 at once, a pass records it. A cut row left as it was fails at
// the second pass, which spends its bound on 8001 again.
func TestAnOwedReadTheBoundCutWaitsItsBackoffAndTheNextPassReadsTheRowAfterIt(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	var hold atomic.Bool
	hold.Store(true)
	h.holdPastTheRepairBound(repairRunRead(8001), &hold)
	h.github.add(8001, "completed")
	h.github.add(8002, "completed")
	h.oweRun(8001, 1)
	h.advance(time.Second)
	h.oweRun(8002, 1)
	cutAt := h.moments.Now()
	const dueOfRun = `select next_read_at from ci_results_runs_owed where repository = $1 and run_id = $2 and attempt = 1`

	h.passAtRepairBound()
	if asked := h.github.countPath(h.lastSent, repairRunRead(8001)); asked != 1 {
		t.Errorf("the first pass asked for run 8001 %d times, want once, cut at the bound", asked)
	}
	if asked := h.github.countPath(h.lastSent, repairRunRead(8002)); asked != 0 {
		t.Errorf("the first pass asked for run 8002 %d times, want none: its bound ended the repair at run 8001", asked)
	}
	if owed, due := h.owedRuns(), h.dueAt(dueOfRun, 8001); !slices.Equal(owed, []string{"8001 1 1", "8002 1 0"}) || !due.Equal(cutAt.Add(repairFirstBackoff)) {
		t.Errorf("after the bound cut run 8001's read the owed runs are %q, run 8001 due at %s; want run 8001 read once and due at %s, a failed read's backoff on, and run 8002 as it was",
			owed, due, cutAt.Add(repairFirstBackoff))
	}

	h.advance(ReconcileInterval)
	h.passAtRepairBound()
	if asked := h.github.countPath(h.lastSent, repairRunRead(8001)); asked != 0 {
		t.Errorf("the pass inside run 8001's backoff asked for it %d times, want none", asked)
	}
	if stored, found := h.readOf(8002); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the pass after the one whose bound cut run 8001's read recorded %+v (%t) of run 8002, want its read recorded", stored, found)
	}

	hold.Store(false)
	h.useClient(h.github.client)
	h.advance(repairFirstBackoff - ReconcileInterval)
	h.pass()
	h.requireRecorded(8001, 8002)
	if owed := h.owedRuns(); len(owed) != 0 {
		t.Fatalf("after the pass past run 8001's backoff the owed runs are %q, want none", owed)
	}
}

// An owed listing the repair's bound cuts is owed again after the backoff of a failed listing, and
// keeps how far it got, so the next pass begins at the listing after it. The listing of
// ci-results.yaml holds fifteen older runs, which it reads and records, and then run 8003, whose
// read GitHub holds past the bound; the listing of ci-results-push.yaml is owed a second later. The
// first pass's bound cuts the first listing at 8003: it counts one read, keeps the end of the
// windows before 8003's as how far it got, and is due 10 minutes later, and the second listing is
// not asked for. The pass after it, bounded too and inside the first listing's backoff, lists the
// second, which holds no run, and deletes it. Once the backoff has passed and GitHub answers 8003 at
// once, a pass lists the first from where it got, records 8003 and deletes it. A cut listing left
// due fails at the second pass, which spends its bound on 8003 again.
func TestAnOwedListingTheBoundCutWaitsItsBackoffAndTheNextPassListsTheRowAfterIt(t *testing.T) {
	t.Parallel()
	h := newRepairRig(t)
	var hold atomic.Bool
	hold.Store(true)
	h.holdPastTheRepairBound(repairRunRead(8003), &hold)
	start := h.moments.Now()
	h.github.addAt(8003, "completed", start.Add(-2*time.Hour))
	older := func(k int64) time.Time { return start.Add(-23*time.Hour + time.Duration(k)*5*time.Minute) }
	for k := int64(1); k <= 15; k++ {
		h.github.addAt(9000+k, "completed", older(k))
	}
	window := h.oweListing(contracts.CIResultsPath, start)
	h.advance(time.Second)
	push := h.oweListing(contracts.CIResultsPushPath, start)
	cutAt := h.moments.Now()
	pushListing := repairListing(contracts.CIResultsPushPath)
	const dueOfListing = `select next_read_at from ci_results_listings_owed where repository = $1 and workflow_path = $2`
	row := func(path string, w repairWindow, reads int) string {
		return fmt.Sprintf("%s %s %s %d", path, w.since.Format(time.RFC3339), w.until.Format(time.RFC3339), reads)
	}

	h.passAtRepairBound()
	if asked := h.github.countPath(h.lastSent, pushListing); asked != 0 {
		t.Errorf("the first pass asked for the listing of %s %d times, want none: its bound ended the repair in the listing before it", contracts.CIResultsPushPath, asked)
	}
	owed := h.owedListings()
	slices.Sort(owed)
	if want := []string{row(contracts.CIResultsPushPath, push, 0), row(contracts.CIResultsPath, window, 1)}; !slices.Equal(owed, want) {
		t.Errorf("after the bound cut the listing of %s the owed listings are %q, want %q", contracts.CIResultsPath, owed, want)
	}
	if due := h.dueAt(dueOfListing, contracts.CIResultsPath); !due.Equal(cutAt.Add(repairFirstBackoff)) {
		t.Errorf("the listing the bound cut is due at %s, want %s, a failed listing's backoff on", due, cutAt.Add(repairFirstBackoff))
	}
	through, listed := h.listedThrough(contracts.CIResultsPath)
	if !listed || through.Before(older(15)) || !through.Before(start.Add(-2*time.Hour)) {
		t.Errorf("the listing the bound cut got through %s (%t), want from run 9015's creation, %s, to before run 8003's, %s",
			through, listed, older(15), start.Add(-2*time.Hour))
	}

	h.advance(ReconcileInterval)
	h.passAtRepairBound()
	if asked := h.github.countPath(h.lastSent, repairListing(contracts.CIResultsPath)); asked != 0 {
		t.Errorf("the pass inside the cut listing's backoff asked for it %d times, want none", asked)
	}
	if asked := h.github.countPath(h.lastSent, pushListing); asked != 1 {
		t.Fatalf("the pass after the one whose bound cut the listing of %s asked for the listing of %s %d times, want once",
			contracts.CIResultsPath, contracts.CIResultsPushPath, asked)
	}
	if owed, want := h.owedListings(), []string{row(contracts.CIResultsPath, window, 1)}; !slices.Equal(owed, want) {
		t.Fatalf("after the pass that listed %s the owed listings are %q, want %q", contracts.CIResultsPushPath, owed, want)
	}

	hold.Store(false)
	h.useClient(h.github.client)
	asked := len(h.github.windows(0))
	h.advance(repairFirstBackoff - ReconcileInterval)
	h.pass()
	again := h.github.windows(asked)
	if len(again) == 0 || !again[0].since.Equal(through) {
		t.Fatalf("the pass after the cut listing's backoff asked for %v, want windows from where it got, %s", again, through)
	}
	h.requireRecorded(8003)
	if owed := h.owedListings(); len(owed) != 0 {
		t.Fatalf("after the pass past the cut listing's backoff the owed listings are %q, want none", owed)
	}
}
