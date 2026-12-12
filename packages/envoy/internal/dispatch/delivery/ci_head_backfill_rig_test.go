package delivery

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciBackfillStart is the moment each backfill test's loop starts at on its fake clock, and so the
// moment of its first pass.
var ciBackfillStart = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

// ciNumberedHeads is the n heads of repo whose commits are numbered first on (commitNumbered).
func ciNumberedHeads(repo string, first, n int) []CIHead {
	heads := make([]CIHead, n)
	for i := range heads {
		heads[i] = CIHeadOf(refs.Renames{}, repo, commitNumbered(first+i))
	}
	return heads
}

// enrollCIHeads enrolls heads at enrolledAt, as a results read that found the copy holds no
// revision of them does (RecordCIParity).
func enrollCIHeads(t *testing.T, ctx context.Context, pool *store.Pool, enrolledAt time.Time, heads ...CIHead) {
	t.Helper()
	if _, err := RecordCIParity(ctx, pool, nil, heads, enrolledAt); err != nil {
		t.Fatalf("enroll %d heads: %v", len(heads), err)
	}
}

// ciHeadAsks is the ask a test hands its backfill loop (CIHeadAsk). It keeps each head it is
// handed, in order, and then answers what answer does, or that it asked where answer is nil.
type ciHeadAsks struct {
	mu     sync.Mutex
	heads  []CIHead
	answer CIHeadAsk
}

func (a *ciHeadAsks) ask(ctx context.Context, head CIHead, now time.Time) error {
	a.mu.Lock()
	a.heads = append(a.heads, head)
	a.mu.Unlock()
	if a.answer == nil {
		return nil
	}
	return a.answer(ctx, head, now)
}

func (a *ciHeadAsks) handed() []CIHead {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.heads)
}

// ciBackfillRun is one process's backfill loop over a test's database: its Run on a lease
// reservation of its own (storetest.Leases) and on a fake clock of its own, which stands at the
// run's start as Run begins, so the first pass is at that moment and each later pass comes when
// the test moves the fake past the loop's next tick. It keeps its log, one JSON object a line, and
// the heads its ask was handed, of which seen were handed in the passes passAt has returned.
type ciBackfillRun struct {
	clock *clocktest.Fake
	asks  *ciHeadAsks
	logs  *logtest.Buffer
	seen  int
}

// ciBackfillBesideLease is the lease of the pass a test's loop runs the backfill beside, and
// ciBackfillBesideInterval its period: the registry prune's minute (processes.PruneInterval), the
// pass the server runs the backfill beside.
const (
	ciBackfillBesideLease    = "ci-head-backfill-test-beside"
	ciBackfillBesideInterval = time.Minute
)

// startCIBackfill starts the backfill loop of pool, of no rename pairs, asking through asks, at
// start on a fake clock, beside a pass that does nothing, and stops it when the test ends.
func startCIBackfill(t *testing.T, pool *store.Pool, start time.Time, asks *ciHeadAsks) *ciBackfillRun {
	t.Helper()
	return startCIBackfillWith(t, pool, start, asks, CIHeadBudget{}, func(context.Context) {})
}

// startCIBackfillWith is startCIBackfill whose backfill holds back the heads of each installation
// budget says is low on budget (CIHeadBackfill.HoldBackBy), and whose loop runs it beside beside,
// the pass it runs every ciBackfillBesideInterval under ciBackfillBesideLease, on its goroutine
// and lease connection.
func startCIBackfillWith(t *testing.T, pool *store.Pool, start time.Time, asks *ciHeadAsks, budget CIHeadBudget, beside func(context.Context)) *ciBackfillRun {
	t.Helper()
	run := &ciBackfillRun{clock: clocktest.New(start), asks: asks, logs: &logtest.Buffer{}}
	backfill := NewCIHeadBackfill(pool, unrenamed(), asks.ask, run.clock, slog.New(slog.NewJSONHandler(run.logs, nil))).
		HoldBackBy(budget)
	leases := storetest.Leases(t, pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		backfill.Run(ctx, leases, LeasedPass{Lease: ciBackfillBesideLease, Interval: ciBackfillBesideInterval, Pass: beside})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the backfill's Run to return once its context ended", done)
	})
	return run
}

// ciBackfillPass is what one pass did: the heads its ask was handed, in order, and its line
// ci_head_backfill_pass, decoded.
type ciBackfillPass struct {
	handed []CIHead
	line   map[string]any
}

// ciBackfillPassLine is line decoded (decodedLine), and whether it is the line a pass logs.
func ciBackfillPassLine(line string) (map[string]any, bool) {
	decoded, ok := decodedLine(line)
	return decoded, ok && decoded["msg"] == ciHeadBackfillPassLine
}

func isCIBackfillPassLine(line string) bool {
	_, ok := ciBackfillPassLine(line)
	return ok
}

// isCIBackfillSkipLine is whether line is the line duty.Exclusive logs of a tick of the backfill's
// lease that ran no pass.
func isCIBackfillSkipLine(line string) bool {
	decoded, ok := decodedLine(line)
	return ok && decoded["msg"] == "dispatch duty: leased pass skipped" && decoded["lease"] == ciHeadBackfillLease
}

// passAt moves the run's fake to at, where it does not stand there already, and waits for the one
// pass that brings, at at: its line, which the pass logs last, so every ask it made has returned.
// at is at least the loop's period after the pass before it, so the fake passes the loop's next
// tick.
func (run *ciBackfillRun) passAt(t *testing.T, at time.Time) ciBackfillPass {
	t.Helper()
	if !run.clock.Now().Equal(at) {
		run.clock.Set(at)
	}
	logged := testwait.Next(t, "the backfill's pass at "+at.Format(time.RFC3339), run.logs.Stream(), isCIBackfillPassLine)
	line, _ := ciBackfillPassLine(logged)
	handed := run.asks.handed()
	pass := ciBackfillPass{handed: handed[run.seen:], line: line}
	run.seen = len(handed)
	return pass
}

// ciBackfillFields are the fields of the line a pass logs, in the order it logs them.
var ciBackfillFields = [...]string{"enrolled", "held", "held_back", "asked", "waiting", "deleted", "mismatches_deleted"}

// wantCIBackfillLine fails the test for each field of want whose count the pass's line does not
// hold, naming the field.
func wantCIBackfillLine(t *testing.T, pass ciBackfillPass, want map[string]int) {
	t.Helper()
	for _, field := range ciBackfillFields {
		count, ok := want[field]
		if !ok {
			continue
		}
		if got := pass.line[field]; got != float64(count) {
			t.Errorf("the pass's line holds %s %v, want %d: %v", field, got, count, pass.line)
		}
	}
}
