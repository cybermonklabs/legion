package reader

import (
	"net/http"
	"testing"
	"time"
)

func TestPauseStartsAtTenSecondsAndCapsAtTenMinutes(t *testing.T) {
	state := newRetryState(4, 0)
	now := time.Unix(10_000, 0)
	for i, want := range []time.Duration{10, 20, 40, 80, 160, 320, 600, 600} {
		got := state.answered("event", http.StatusServiceUnavailable, now, now)
		if got.pause != want*time.Second || got.expired || got.warn {
			t.Fatalf("try %d: got %+v, want only a pause of %s", i+1, got, want*time.Second)
		}
		now = now.Add(got.pause)
	}
}

func TestFailureClockExcludesAnOutageAndOtherLanePasses(t *testing.T) {
	ci, other := newRetryState(4, 0), newRetryState(4, 0)
	start := time.Unix(100_000, 0)
	ci.answered("stalled", http.StatusServiceUnavailable, start, start)
	ci.answered("healthy-before-outage", http.StatusOK, start, start)
	for minute := 5; minute <= 13*60; minute += 5 {
		now := start.Add(time.Duration(minute) * time.Minute)
		other.answered("push", http.StatusOK, now, now)
	}
	end := start.Add(13 * time.Hour)
	ci.answered("just-recovered", http.StatusOK, end, end)
	if got := ci.answered("stalled", 503, end, start); got.expired || got.warn {
		t.Fatalf("first 503 after the outage: %+v, want another try with no warning", got)
	}
}

func TestFailedDeliveryThresholdsAndSingleWarning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		age       time.Duration
		threshold time.Duration
	}{
		{"normal delivery", 0, 12 * time.Hour},
		{"exactly three days at threshold", 72*time.Hour - 12*time.Hour, 12 * time.Hour},
		{"delivery older than three days", 96 * time.Hour, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := newRetryState(4, 0)
			start := time.Unix(1_000_000, 0)
			received := start.Add(-tc.age)
			state.answered("healthy", 204, start.Add(-time.Minute), start)
			state.answered("bad", 503, start, received)
			for elapsed := time.Minute; elapsed <= tc.threshold; elapsed += time.Minute {
				now := start.Add(elapsed)
				state.answered("healthy", 204, now, now)
				got := state.answered("bad", 503, now, received)
				if got.warn != (elapsed == time.Hour) || got.expired != (elapsed == tc.threshold) {
					t.Fatalf("after %s: %+v, want warn at one hour and set aside at %s", elapsed, got, tc.threshold)
				}
			}
		})
	}
}

func TestRestartAndResendGetNewTimeToPass(t *testing.T) {
	state := newRetryState(2, 0)
	start := time.Unix(1_000_000, 0)
	received := start.Add(-4 * 24 * time.Hour)
	state.answered("retry", 503, start, received)
	state.answered("healthy", 204, start, start)
	for elapsed := 5 * time.Minute; elapsed <= time.Hour; elapsed += 5 * time.Minute {
		now := start.Add(elapsed)
		state.answered("healthy", 204, now, now)
	}
	if got := state.answered("retry", 503, start.Add(time.Hour), received); !got.expired {
		t.Fatalf("old delivery never reached the lowered threshold: %+v", got)
	}
	state.forget("retry")
	for _, instance := range []*retryState{state, newRetryState(2, 0)} {
		if got := instance.answered("retry", 503, start.Add(6*time.Hour), received); got.expired || got.warn || got.pause != 10*time.Second {
			t.Fatalf("first failure on resend or restart: %+v, want a new 10s pause", got)
		}
	}
}

func TestTakeLimitFallsForBusyMajorityAndRecoversOnPass(t *testing.T) {
	state := newRetryState(4, 0)
	now := time.Unix(20_000, 0)
	for i, status := range []int{503, 200, 503, 503} {
		state.answered(string(rune('a'+i)), status, now, now)
	}
	if got := state.limit(); got != 1 {
		t.Fatalf("busy majority: limit %d, want 1", got)
	}
	state.answered("bad-request", 422, now, now)
	if got := state.limit(); got != 1 {
		t.Fatalf("permanent refusal while busy: limit %d, want 1", got)
	}
	state.answered("passes", 200, now, now)
	if got := state.limit(); got != 4 {
		t.Fatalf("first success: limit %d, want 4", got)
	}
}

func TestFailureIsSetAsideAfterThreeDaysWithSixHourlyRestarts(t *testing.T) {
	received := time.Unix(1_000_000, 0)
	for uptime := time.Duration(0); uptime <= 72*time.Hour; uptime += 6 * time.Hour {
		state := newRetryState(4, 0)
		next := received.Add(uptime)
		state.answered("healthy", 204, next, next)
		state.answered("retry", 503, next, received)
		for elapsed := 5 * time.Minute; elapsed < 6*time.Hour; elapsed += 5 * time.Minute {
			now := next.Add(elapsed)
			state.answered("healthy", 204, now, now)
			decision := state.answered("retry", 503, now, received)
			if decision.expired {
				if uptime+elapsed != 73*time.Hour {
					t.Fatalf("set aside after %s, want 73h", uptime+elapsed)
				}
				return
			}
		}
	}
	t.Fatal("six-hour restarts prevented set-aside for a delivery that kept failing while others passed")
}

func TestOldDeliveryHonorsAShorterFailureLimit(t *testing.T) {
	state := newRetryState(4, 30*time.Minute)
	start := time.Unix(1_000_000, 0)
	received := start.Add(-4 * 24 * time.Hour)
	state.answered("healthy", 204, start, start)
	state.answered("bad", 503, start, received)
	before := start.Add(30*time.Minute - time.Nanosecond)
	state.answered("healthy", 204, before, before)
	if got := state.answered("bad", 503, before, received); got.expired {
		t.Fatal("old delivery expired before the 30-minute limit")
	}
	at := start.Add(30 * time.Minute)
	state.answered("healthy", 204, at, at)
	if got := state.answered("bad", 503, at, received); !got.expired {
		t.Fatal("old delivery did not expire at the 30-minute limit")
	}
}
