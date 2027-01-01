//go:build testhooks

package duty_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Idle is called each time the loop is about to wait with nothing owed and nothing due, and not
// while a pass's due time is armed: here the boot pass asks to run again 10 s on, so the loop is
// first idle after that pass, and again after the pass a later wake earns.
func TestAWokenLoopReportsIdleOnlyWithNothingOwedOrDue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes, idles passClock
		wake := make(chan struct{}, 1)
		booted := time.Now()
		first := true
		cancel, done := runLoop(duty.WokenLoop{
			Wake:   wake,
			MinGap: 5 * time.Second,
			Pass: func(context.Context) time.Time {
				passes.record()
				if first {
					first = false
					return booted.Add(10 * time.Second)
				}
				return time.Time{}
			},
			Hooks: duty.WokenHooks{Idle: idles.record},
		}, noLease(t))
		synctest.Sleep(time.Minute)
		signal(wake)
		testwait.Idle(t, time.Minute, "MinGap's 5 s gap after the woken pass at a minute, the one timer the loop could arm with nothing owed or due: a pass or an idle report that timer brought would come inside the minute")
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 10*time.Second, time.Minute)
		var reported []time.Duration
		for _, at := range idles.times() {
			reported = append(reported, at.Sub(booted))
		}
		if want := []time.Duration{10 * time.Second, time.Minute}; !slices.Equal(reported, want) {
			t.Fatalf("idle reported at %v after boot, want %v", reported, want)
		}
	})
}

// A wake already in the channel when the loop starts (a pglisten.Hub signals its wake after its
// LISTEN, so one usually is) earns a pass after the boot pass: the boot pass takes no wake, so it
// never serves one in place of the pass the wake is owed. The loop then rests, with no timer.
func TestAWakeWaitingAtBootEarnsAPassAfterTheBootPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var passes passClock
		wake := make(chan struct{}, 1)
		signal(wake)
		var rests []int
		booted := time.Now()
		cancel, done := runLoop(duty.WokenLoop{
			Wake: wake,
			Pass: func(context.Context) time.Time { passes.record(); return time.Time{} },
			Hooks: duty.WokenHooks{Waiting: func(_ time.Time, ok bool) {
				if !ok {
					rests = append(rests, len(passes.times()))
				}
			}},
		}, noLease(t))
		time.Sleep(time.Hour)
		stop(t, "WokenLoop", cancel, done)
		wantPassesAt(t, &passes, booted, 0, 0)
		if want := []int{2}; !slices.Equal(rests, want) {
			t.Fatalf("the loop reported a rest after %v passes, want once, after the boot pass and the wake's", rests)
		}
	})
}
