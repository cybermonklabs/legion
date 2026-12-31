//go:build testhooks

package cireconcile

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
