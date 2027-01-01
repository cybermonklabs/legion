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
	if got := ci.answered("stalled", 503, end, start); got.expired || !got.warn {
		t.Fatalf("first 503 after the outage: %+v, want another try and a warning", got)
	}
}

func TestFailureClockDoesNotChargeAnIsolatedRecovery(t *testing.T) {
	for _, tc := range []struct {
		name         string
		priorGap     time.Duration
		outage       time.Duration
		recoveryPair bool
	}{
		{"one recovery after thirteen hours", 0, 13 * time.Hour, false},
		{"long outage after sparse peers", 4 * time.Hour, 13 * time.Hour, false},
		{"shorter outage after sparse peers", 4 * time.Hour, 3 * time.Hour, false},
		{"paired recovery after thirteen hours", 0, 13 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := newRetryState(4, 0)
			origin := time.Unix(100_000, 0)
			now := origin
			state.answered("healthy-before-outage", http.StatusNoContent, now, now)
			start := origin.Add(tc.priorGap)
			if tc.priorGap > 0 {
				for now.Before(start) {
					got := state.answered("stalled", http.StatusServiceUnavailable, now, origin.Add(-4*24*time.Hour))
					now = now.Add(got.pause)
				}
				state.answered("last-healthy-peer", http.StatusNoContent, start, start)
				state.forget("stalled")
			}
			received := start.Add(-4 * 24 * time.Hour)
			recovery := start.Add(tc.outage)
			warnings := 0
			for now := start.Add(time.Minute); now.Before(recovery); {
				got := state.answered("stalled", http.StatusServiceUnavailable, now, received)
				if got.expired || got.pause <= 0 {
					t.Fatalf("while the lane was down: %+v, want another try", got)
				}
				if got.warn {
					warnings++
					if now.Before(start.Add(time.Minute + time.Hour)) {
						t.Fatalf("warned at %s before the first failure was an hour old", now)
					}
				}
				now = now.Add(got.pause)
			}
			state.answered("first-passing-peer", http.StatusNoContent, recovery, recovery)
			if tc.recoveryPair {
				peer := recovery.Add(time.Second)
				state.answered("second-passing-peer", http.StatusNoContent, peer, peer)
			}
			if got := state.answered("stalled", http.StatusServiceUnavailable, recovery.Add(time.Minute), received); got.warn || got.expired || got.pause <= 0 {
				t.Fatalf("first retry after an isolated recovery: %+v, want another try without a warning", got)
			}
			if warnings != 1 {
				t.Fatalf("warned %d times during a continuous outage, want one", warnings)
			}
		})
	}
}

func TestFailureClockCountsRecurringFourHourPeers(t *testing.T) {
	for _, peerCount := range []int{1, 2} {
		t.Run(map[int]string{1: "single", 2: "pair"}[peerCount], func(t *testing.T) {
			state := newRetryState(4, 0)
			start := time.Unix(100_000, 0)
			var warned, expired bool
			for retryAt, peerAt := time.Minute, time.Duration(0); retryAt <= 60*time.Hour; {
				if peerAt <= retryAt {
					for peer := range peerCount {
						now := start.Add(peerAt + time.Duration(peer)*time.Second)
						state.answered(string(rune('a'+peer)), http.StatusNoContent, now, now)
					}
					peerAt += 4 * time.Hour
					continue
				}
				got := state.answered("stalled", http.StatusServiceUnavailable, start.Add(retryAt), start)
				warned = warned || got.warn
				if got.expired {
					expired = true
					break
				}
				retryAt += got.pause
			}
			if !warned || !expired {
				t.Fatalf("recurring successful peers: warned=%t, expired=%t, want both within 60 hours", warned, expired)
			}
		})
	}
}

func TestRetryClockCountsGrowingSparsePeerGaps(t *testing.T) {
	state := newRetryState(4, 0)
	start := time.Unix(100_000, 0)
	retryAt, peerAt, gap := time.Minute, time.Duration(0), 2*time.Hour
	var warned bool
	var peers int
	for min(retryAt, peerAt) < 14*24*time.Hour {
		if peerAt <= retryAt {
			peer := start.Add(peerAt)
			state.answered("peer-"+peerAt.String(), http.StatusNoContent, peer, peer)
			peers++
			peerAt += gap
			gap += 15 * time.Minute
			continue
		}
		got := state.answered("stalled", http.StatusServiceUnavailable, start.Add(retryAt), start)
		warned = warned || got.warn
		if got.expired {
			if !warned {
				t.Fatal("delivery set aside without warning")
			}
			return
		}
		retryAt += got.pause
	}
	t.Fatalf("still retrying before SQS retention expired: warned=%t, passing peers=%d", warned, peers)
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

func TestSuppressedOutageWarningReportsDeliveryAfterRecovery(t *testing.T) {
	state := newRetryState(4, 0)
	start := time.Unix(1_000_000, 0)
	enqueued := start.Add(-4 * 24 * time.Hour)
	state.answered("first", http.StatusServiceUnavailable, start, enqueued)
	state.answered("second", http.StatusServiceUnavailable, start, enqueued)

	hour := start.Add(time.Hour)
	if got := state.answered("first", http.StatusServiceUnavailable, hour, enqueued); !got.warn || got.expired {
		t.Fatalf("first failure after an hour: %+v, want the lane outage warning", got)
	}
	if got := state.answered("second", http.StatusServiceUnavailable, hour, enqueued); got.warn || got.expired {
		t.Fatalf("second failure during the outage: %+v, want no duplicate warning", got)
	}

	recovery := start.Add(2 * time.Hour)
	state.answered("healthy", http.StatusOK, recovery, recovery)
	if got := state.answered("first", http.StatusServiceUnavailable, recovery, enqueued); got.warn || got.expired {
		t.Fatalf("already warned before recovery: %+v, want another try without a warning", got)
	}
	if got := state.answered("second", http.StatusServiceUnavailable, recovery, enqueued); !got.warn || got.expired {
		t.Fatalf("warning suppressed before recovery: %+v, want another try and its first warning", got)
	}
	if got := state.answered("second", http.StatusServiceUnavailable, recovery.Add(time.Minute), enqueued); got.warn || !got.expired {
		t.Fatalf("still failing after the recovery retry: %+v, want set-aside without another warning", got)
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
		if elapsed < time.Hour {
			state.answered("retry", 503, now, received)
		}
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

func TestYoungDeliveryHonorsAShorterFailureLimit(t *testing.T) {
	state := newRetryState(4, 30*time.Minute)
	start := time.Unix(1_000_000, 0)
	received := start
	state.answered("healthy", 204, start, start)
	state.answered("bad", 503, start, received)
	before := start.Add(30*time.Minute - time.Nanosecond)
	state.answered("healthy", 204, before, before)
	if got := state.answered("bad", 503, before, received); got.expired {
		t.Fatal("young delivery expired before the 30-minute limit")
	}
	at := start.Add(30 * time.Minute)
	state.answered("healthy", 204, at, at)
	if got := state.answered("bad", 503, at, received); !got.expired {
		t.Fatal("young delivery did not expire at the 30-minute limit")
	}
}
