package mergebot_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stalledClaimKeeps struct {
	stagingStepProbe
	stall *atomic.Bool
	tried *atomic.Int64
}

var errStalledKeep = errors.New("the keep of the staging claim stalled")

func (s stalledClaimKeeps) KeepStagingClaim(ctx context.Context, repo string, own time.Time, interval, margin time.Duration) (time.Time, bool, error) {
	if s.stall.Load() {
		return time.Time{}, false, errStalledKeep
	}
	at, held, err := s.stagingStepProbe.KeepStagingClaim(ctx, repo, own, interval, margin)
	s.tried.Add(1)
	return at, held, err
}

// TestAStagingStepWhoseClaimAnotherProcessTookLeavesThatClaim: step A keeps the staging lease while
// its keeps of the claim fail, so the claim comes due, and a process of a release before the lease
// takes it and steps the repository. A's next keep finds the claim holds that process's time, not
// its own: A's step ends, and it moves the claim neither on nor back. So a third process, C, does
// not step the repository while the other process still runs its step.
func TestAStagingStepWhoseClaimAnotherProcessTookLeavesThatClaim(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = 6 * time.Second
	aSteps, oldSteps, cSteps := newStagingSteps(false), newStagingSteps(false), newStagingSteps(true)
	a := newStagingProcess(t, r, "A", aSteps, claim, true)
	old := newStagingProcess(t, r, "old", oldSteps, claim, false)
	c := newStagingProcess(t, r, "C", cSteps, claim, true)
	var stall atomic.Bool
	var tried atomic.Int64
	stall.Store(true)
	a.bot.Stagings = stalledClaimKeeps{stagingStepProbe: a.bot.Stagings.(stagingStepProbe), stall: &stall, tried: &tried}
	ctx := t.Context()

	aDone := a.start(ctx)
	a.awaitEntered(t, aSteps, aDone)
	aClaim := stagingClaimAt(t, r)
	testwait.Eventually(t, "A's claim to come due while its keeps fail", stagingClaimDue(t, r, claim))
	oldDone := old.start(ctx)
	old.awaitEntered(t, oldSteps, oldDone)
	oldClaim := stagingClaimAt(t, r)
	if !oldClaim.After(aClaim) {
		t.Fatalf("control: the old process's claim %s is not after A's %s", oldClaim, aClaim)
	}
	stall.Store(false)
	before := tried.Load()
	ended := false
	testwait.Eventually(t, "a keep of A to run again, or A's step to end", func() bool {
		select {
		case <-aDone:
			ended = true
			return true
		default:
		}
		return tried.Load() >= before+2
	})
	close(aSteps.release)
	if !ended {
		testwait.Receive(t, "A's step to end", aDone)
	}
	if !ended {
		t.Errorf("A's step ran on after its keeps found the claim at the old process's time %s; A logged:\n%s", oldClaim, a.logs.String())
	}
	if at := stagingClaimAt(t, r); !at.Equal(oldClaim) {
		t.Errorf("A's step moved the old process's claim from %s to %s; A took the claim at %s", oldClaim, at, aClaim)
	}
	cDone := c.start(ctx)
	testwait.Receive(t, "C's step to end", cDone)
	select {
	case <-cSteps.entered:
		if cClaim := stagingClaimAt(t, r); cClaim.Sub(oldClaim) < claim {
			t.Errorf("C stepped the repository while the old process still ran its step: C took the claim at %s, %s after the old process took it, within the claim interval %s", cClaim, cClaim.Sub(oldClaim), claim)
		}
	default:
	}
	close(oldSteps.release)
	testwait.Receive(t, "the old process's step to end", oldDone)
}

// keepAnsweredAfterTheStep lets the first keep that moves the claim commit, and then holds its
// answer until the step's context ends, as a keep does whose answer is still on its way when the
// step ends. It answers the context's error where the context of the keep ended too.
type keepAnsweredAfterTheStep struct {
	stagingStepProbe
	once      sync.Once
	step      chan context.Context
	committed chan struct{}
	held      atomic.Bool
}

func (k *keepAnsweredAfterTheStep) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	k.once.Do(func() { k.step <- ctx })
	return k.stagingStepProbe.InFlightStaging(ctx, repo)
}

func (k *keepAnsweredAfterTheStep) KeepStagingClaim(ctx context.Context, repo string, own time.Time, interval, margin time.Duration) (time.Time, bool, error) {
	at, held, err := k.stagingStepProbe.KeepStagingClaim(ctx, repo, own, interval, margin)
	if err != nil || !held || at.Equal(own) || !k.held.CompareAndSwap(false, true) {
		return at, held, err
	}
	step := <-k.step
	close(k.committed)
	<-step.Done()
	if ctx.Err() != nil {
		return time.Time{}, false, ctx.Err()
	}
	return at, held, err
}

// TestAStagingStepReturnsAClaimThatAKeepMovedAsTheStepEnded: a keep of the claim commits, and the
// step ends before the keep's answer arrives. The end of the step waits for that answer and moves
// the claim back to the time the step took it, so the claim is due one claim interval after the
// step began, not later.
func TestAStagingStepReturnsAClaimThatAKeepMovedAsTheStepEnded(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = 800 * time.Millisecond
	steps := newStagingSteps(false)
	a := newStagingProcess(t, r, "A", steps, claim, true)
	keeps := &keepAnsweredAfterTheStep{stagingStepProbe: a.bot.Stagings.(stagingStepProbe), step: make(chan context.Context, 1), committed: make(chan struct{})}
	a.bot.Stagings = keeps

	aDone := a.start(t.Context())
	a.awaitEntered(t, steps, aDone)
	claimedAt := stagingClaimAt(t, r)
	testwait.Receive(t, "a keep of A to move the claim", keeps.committed)
	if moved := stagingClaimAt(t, r); !moved.After(claimedAt) {
		t.Fatalf("control: A's keep left the claim at %s, want it moved on from %s, when the step took it", moved, claimedAt)
	}
	close(steps.release)
	testwait.Receive(t, "A's step to end after the release", aDone)
	if at := stagingClaimAt(t, r); !at.Equal(claimedAt) {
		t.Fatalf("A's step left the claim at %s, want it moved back to %s, when the step took it; A logged:\n%s", at, claimedAt, a.logs.String())
	}
}
