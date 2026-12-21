package redeliver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/redeliver"
)

// GitHub asks a client that keeps meeting a secondary rate limit to wait longer each time, so each
// limit the sweep meets within an hour of the one before doubles its hold (hold.struck): one
// minute, then two, four, eight, 16, 32 and 64, wherever GitHub's own wait is shorter. Here every
// listing meets a secondary limit that names no wait, for which GitHub asks a minute, and each
// sweep comes the moment the hold before it ends. A hold that did not double would let the sweep
// ask again every minute through a limit GitHub keeps answering.
func TestEachRateLimitInARunDoublesTheHoldUpToSixtyFourMinutes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	waits := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 64 * time.Minute}
	for strike, wait := range waits {
		struck := h.clock.Now()
		listings := h.webhook.Listings()
		report := h.sweep()
		if h.webhook.Listings() == listings {
			t.Fatalf("sweep %d, at the end of the hold before it, sent GitHub no listing request", strike+1)
		}
		held := h.hold()
		if want := struck.Add(wait); !held.Until.Equal(want) || held.Strikes != strike+1 || !held.StruckAt.Equal(struck) {
			t.Fatalf("limit %d held %+v, want strike %d at %s, until %s, %s on", strike+1, held,
				strike+1, struck.Format(time.RFC3339), want.Format(time.RFC3339), wait)
		}
		if !report.RateLimitedUntil.Equal(held.Until) {
			t.Fatalf("sweep %d reported a limit until %s, want the hold's %s", strike+1, report.RateLimitedUntil, held.Until)
		}
		h.clock.Advance(wait)
	}
}

// The doubling is for a request that keeps failing on one limit, so a limit an hour or more after
// the hold before it ended starts the run again at one minute (strikeReset). Here two limits a
// minute apart hold one and then two minutes, no sweep runs for an hour after that second hold
// ends, and the limit the next sweep meets holds one minute again, the first of a new run.
// Without the reset it would hold four.
func TestALimitAnHourAfterTheHoldBeforeItEndedStartsTheDoublingAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	h.sweep()
	h.clock.Advance(time.Minute)
	h.sweep()
	if held := h.hold(); held.Strikes != 2 {
		t.Fatalf("the second limit held %+v, want its second strike", held)
	}

	h.clock.Advance(time.Hour + 2*time.Minute + time.Second)
	struck := h.clock.Now()
	h.sweep()
	if held := h.hold(); !held.Until.Equal(struck.Add(time.Minute)) || held.Strikes != 1 || !held.StruckAt.Equal(struck) {
		t.Fatalf("the limit an hour after the last held %+v, want the first strike of a new run, at %s, a minute on", held, struck.Format(time.RFC3339))
	}
}

// The sweep sends GitHub nothing while a hold is in force, so the quiet that resets the doubling
// is counted from the hold's end and not from the strike that set it (strikeReset): the longest
// hold, 64 minutes, is longer than the hour, and counting from the strike would make every run
// end as its longest hold ran out and start the next limit at one minute again, while GitHub is
// still answering that it wants longer waits. Here seven limits take the run to a 64-minute hold,
// and the limit met the moment that hold ends is its eighth strike, holding 64 minutes more.
func TestALimitAtTheEndOfTheLongestHoldHoldsTheLongestAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 64 * time.Minute} {
		h.sweep()
		h.clock.Advance(wait)
	}
	struck := h.clock.Now()
	h.sweep()
	if held := h.hold(); !held.Until.Equal(struck.Add(64*time.Minute)) || held.Strikes != 8 {
		t.Fatalf("the limit met as the 64-minute hold ended held %+v, want its eighth strike, 64 minutes on from %s",
			held, struck.Format(time.RFC3339))
	}
}

// A sweep that finishes clear of the hold it read deletes it (clearHold), so the next limit the
// sweep meets starts the doubling again at one minute: once GitHub answers again, the run of limits
// is over. Here a limit holds a minute, the next sweep lists and finishes, and the limit after
// that holds one minute, not the two a second strike would.
func TestASweepThatFinishesClearOfTheHoldDeletesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	h.clock.Advance(time.Minute)
	if report := h.sweep(); !report.Complete {
		t.Fatalf("the sweep after the hold is not complete: %+v", report)
	}
	if held, kept := h.holdAt("hold"); kept {
		t.Fatalf("the sweep that finished clear of the hold left it in the bucket: %+v", held)
	}

	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	h.clock.Advance(time.Minute)
	struck := h.clock.Now()
	h.sweep()
	if held := h.hold(); !held.Until.Equal(struck.Add(time.Minute)) || held.Strikes != 1 {
		t.Fatalf("the limit after a sweep finished clear held %+v, want the first strike of a new run, a minute on", held)
	}
}

// Two sweeps can write the hold at once, each from GitHub's answer to its own request, and the
// later Until stands whichever writes first: a sweep whose write meets another's reads the hold
// again and writes the later of the two. Here a sweep holds for ten minutes, and another sweep's
// one-minute hold lands between its read and its write; the bucket keeps the ten minutes. A sweep
// that dropped its write at the conflict would leave one minute, and the next sweep would ask
// GitHub nine minutes too soon.
func TestAHoldWrittenOverAnotherKeepsTheLaterUntil(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	longer := now.Add(10 * time.Minute)
	err := h.sweeper().HoldUntilRacing(t.Context(), longer, func() {
		shorter, err := json.Marshal(storedHold{Until: now.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.state.Put("hold", shorter); err != nil {
			t.Fatalf("write the other sweep's hold: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("hold until %s: %v", longer.Format(time.RFC3339), err)
	}
	if held := h.hold(); !held.Until.Equal(longer) {
		t.Fatalf("the bucket holds until %s, want %s: the later of the two holds", held.Until.Format(time.RFC3339), longer.Format(time.RFC3339))
	}
}

// Dispatch carries a hold from its ledger into the bucket (redeliver.CarryHold, cmd/dispatch's
// holdCarry), and a carry never shortens the hold the sweep keeps, takes the strikes of whichever
// strike is later, and writes nothing it does not change. Here the bucket holds a sweep's second
// strike, ten minutes on: a carry of a shorter hold from an older strike changes nothing; a longer
// one from that older strike moves until alone; the same carry again writes nothing; and a carry
// of a shorter hold from a later strike takes that strike's count and time and keeps the until.
// A named hook's hold is its own: the App hook's is not carried into it.
func TestACarriedHoldShortensNothingAndKeepsTheLaterStrike(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	at := h.clock.Now()
	sweep := storedHold{Until: at.Add(10 * time.Minute), Strikes: 2, StruckAt: at}
	value, err := json.Marshal(sweep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put("hold", value); err != nil {
		t.Fatalf("write the sweep's hold: %v", err)
	}
	older := at.Add(-30 * time.Minute)
	longer, newer := sweep, sweep
	longer.Until = at.Add(20 * time.Minute)
	newer.Until, newer.Strikes, newer.StruckAt = longer.Until, 4, at.Add(time.Minute)
	for _, step := range []struct {
		name  string
		from  redeliver.Hold
		wrote bool
		want  storedHold
	}{
		{"a shorter hold from an older strike", redeliver.Hold{Until: at.Add(time.Minute), Strikes: 5, StruckAt: older}, false, sweep},
		{"a longer hold from an older strike", redeliver.Hold{Until: longer.Until, Strikes: 5, StruckAt: older}, true, longer},
		{"the same again", redeliver.Hold{Until: longer.Until, Strikes: 5, StruckAt: older}, false, longer},
		{"a shorter hold from a later strike", redeliver.Hold{Until: at.Add(5 * time.Minute), Strikes: 4, StruckAt: newer.StruckAt}, true, newer},
	} {
		kept, wrote, err := redeliver.CarryHold(h.state, "", step.from)
		if err != nil {
			t.Fatalf("%s: carry %+v: %v", step.name, step.from, err)
		}
		held := h.hold()
		if wrote != step.wrote || !held.Until.Equal(step.want.Until) || held.Strikes != step.want.Strikes || !held.StruckAt.Equal(step.want.StruckAt) {
			t.Fatalf("%s: the carry of %+v wrote %v and left %+v; want written %v and %+v", step.name, step.from, wrote, held, step.wrote, step.want)
		}
		if !kept.Until.Equal(held.Until) || kept.Strikes != held.Strikes || !kept.StruckAt.Equal(held.StruckAt) {
			t.Fatalf("%s: the carry answered %+v, and the bucket holds %+v", step.name, kept, held)
		}
	}
	if hooked, kept := h.holdAt("other-app.hold"); kept {
		t.Fatalf("hook other-app keeps the hold %+v, want none: the App hook's is its own", hooked)
	}
}
