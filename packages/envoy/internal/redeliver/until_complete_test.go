package redeliver_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runUntilComplete(t *testing.T, sweeper *redeliver.Sweeper) (<-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- sweeper.RunUntilComplete(ctx, redeliver.Interval) }()
	return done, cancel
}

func TestContinuousSweepCanTakeOverAfterAScheduledPassHitsTheCap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first := h.fail("guid-first", http.StatusServiceUnavailable, 3*time.Minute)
	second := h.fail("guid-second", http.StatusServiceUnavailable, 2*time.Minute)
	third := h.fail("guid-third", http.StatusServiceUnavailable, time.Minute)
	scheduled := h.holding("listener")
	scheduled.MaxRequests, scheduled.Pace = 1, time.Second
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scheduledDone := make(chan struct{})
	go func() {
		defer close(scheduledDone)
		scheduled.Run(ctx, redeliver.Interval)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "scheduled sweep to exit", scheduledDone)
	}()
	start := h.clock.Now()
	h.clock.AwaitArmedAt(t, "scheduled sweep after the first POST", start.Add(time.Second))
	operatorDone, stopOperator := runUntilComplete(t, h.holding("operator"))
	defer stopOperator()
	h.clock.AwaitArmedAt(t, "operator waiting for the scheduled lease", start.Add(5*time.Second))
	h.clock.Advance(time.Second)
	secondPOST := start.Add(2 * time.Second)
	resume := h.clock.Now().Add(10 * time.Second)
	armed := h.clock.AwaitArmedWhere(t, "scheduled holder resting or pacing its second POST", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool {
			return at.Equal(secondPOST) || !at.Before(resume)
		})
	})
	if slices.ContainsFunc(armed, secondPOST.Equal) {
		t.Fatalf("scheduled sweeper sent POSTs %v before giving the waiting operator its lease", h.requests())
	}
	if !slices.ContainsFunc(armed, resume.Equal) {
		t.Fatalf("the scheduled sweeper armed %v, want a short lease handoff ending at %s", armed, resume)
	}
	h.clock.Advance(4 * time.Second)
	if err := testwait.Receive(t, "operator taking over after the capped pass", operatorDone); err != nil {
		t.Fatal(err)
	}
	h.requireAskedFor("one capped scheduled pass and the operator", first, second, third)
}

func TestContinuousSweepKeepsTheHookLeaseBetweenCappedPasses(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-first", http.StatusServiceUnavailable, 2*time.Minute)
	second := h.fail("guid-second", http.StatusServiceUnavailable, time.Minute)
	scheduled := h.holding("listener")
	operator := h.holding("operator")
	operator.MaxRequests = 1
	var once sync.Once
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == second.GUID {
			once.Do(func() {
				report, err := scheduled.Sweep(t.Context())
				if err != nil || !report.Standby || report.ListingRequests != 0 {
					t.Errorf("listener between operator passes: report %+v, error %v, want standby without a GitHub read", report, err)
				}
			})
		}
		return http.StatusOK
	})
	done, _ := runUntilComplete(t, operator)
	if err := testwait.Receive(t, "the operator to drain two capped passes without waiting", done); err != nil {
		t.Fatal(err)
	}
	if want, got := []int64{failed.ID, second.ID}, h.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	if report, err := scheduled.Sweep(t.Context()); err != nil || report.Standby {
		t.Fatalf("listener after operator exit: report %+v, error %v, want the lease available", report, err)
	}
}

func TestContinuousSweepWaitsForTheOtherHolderAndItsOwnLeaseLoss(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	first := h.due("guid-first", "push", http.StatusServiceUnavailable, 0, 3*time.Hour)
	second := h.due("guid-second", "push", http.StatusServiceUnavailable, 0, 2*time.Hour)
	setOther := func(until time.Time) {
		t.Helper()
		lease := fmt.Sprintf(`{"holder":"listener","until":%q}`, until.UTC().Format(time.RFC3339Nano))
		if _, err := h.state.Put("lease", []byte(lease)); err != nil {
			t.Errorf("set the other holder's lease: %v", err)
		}
	}
	start := h.clock.Now()
	setOther(start.Add(5 * time.Second))
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == first.GUID {
			setOther(h.clock.Now().Add(5 * time.Second))
		}
		return http.StatusOK
	})
	done, _ := runUntilComplete(t, h.holding("operator"))
	h.clock.AwaitArmedAt(t, "the first lease retry", start.Add(5*time.Second))
	if got := h.webhook.Listings(); got != 0 {
		t.Fatalf("listed %d times before taking the lease, want zero", got)
	}
	h.clock.Advance(5 * time.Second)
	h.clock.AwaitArmedAt(t, "the second lease retry", start.Add(10*time.Second))
	if got := h.requests(); !slices.Equal(got, []int64{first.ID}) {
		t.Fatalf("requests during lease loss %v, want only %d", got, first.ID)
	}
	h.clock.Advance(5 * time.Second)
	if err := testwait.Receive(t, "the operator to take the lease again and finish", done); err != nil {
		t.Fatal(err)
	}
	if got, want := h.requests(), []int64{first.ID, second.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests after reacquiring %v, want %v", got, want)
	}
}

func TestContinuousSweepWaitsOutAnOrphanedClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	failed := h.fail("guid-claimed", http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(false)
	sweeper := h.holding("operator")
	done, cancel := runUntilComplete(t, sweeper)
	testwait.Until(t, "the operator to report the leftover claim", func() (string, bool) {
		return h.logs.String(), h.logs.count("webhook redelivery makes one more pass, since a claim may still run") == 1
	})
	select {
	case err := <-done:
		t.Fatalf("operator returned %v while the old claim was active", err)
	default:
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("requests while the old claim was active %v, want none for %d", got, failed.ID)
	}
	cancel()
	if err := testwait.Receive(t, "the operator to honor cancellation", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled operator returned %v", err)
	}
	h.clock.Advance(redeliver.Interval)
	done, _ = runUntilComplete(t, h.holding("next-operator"))
	if err := testwait.Receive(t, "the next operator to recover the orphan after its deadline", done); err != nil {
		t.Fatal(err)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests after the claim deadline %v, want %v", got, want)
	}
}
