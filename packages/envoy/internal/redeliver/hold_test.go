package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/redeliver"
)

type copyBehind struct {
	nats.KeyValue
	leader bus.KeyValue
	behind map[string]nats.KeyValueEntry
}

func (c *copyBehind) Get(key string) (nats.KeyValueEntry, error) {
	if entry, ok := c.behind[key]; ok {
		if entry == nil {
			return nil, nats.ErrKeyNotFound
		}
		return entry, nil
	}
	return c.KeyValue.Get(key)
}

func (c *copyBehind) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return c.leader.NewestFromLeader(ctx, key)
}

// A sweep that waits for the gate reads the gate and the hold from the bucket stream's leader
// before each request, not with a direct get, which a copy a write behind may answer on a bucket of
// several copies: a gate Dispatch closed, or a hold another sweep struck, must stop the request
// even where such a copy still answers the gate open or no hold. Here one copy answers the gate
// before Dispatch closed it, and then answers no hold where another sweep has struck one for an
// hour; in neither case does the sweep send GitHub anything. With the leader's gate open and no
// hold anywhere it lists, the control that shows the copy is read for the rest.
func TestAGatedSweepReadsTheGateAndTheHoldFromTheStreamsLeader(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-leader", http.StatusServiceUnavailable, time.Minute)
	open := h.clock.Now().Add(time.Hour)
	revision, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: open, Holder: "dispatch-test", Epoch: 7}, 0)
	if err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	opened, err := h.state.Get("gate")
	if err != nil {
		t.Fatalf("read the open gate: %v", err)
	}
	behind := &copyBehind{KeyValue: h.state.Legacy(), leader: h.state, behind: map[string]nats.KeyValueEntry{}}
	sweeper := func() *redeliver.Sweeper {
		s := h.sweeper()
		s.Gate = true
		s.Open = func(context.Context) (bus.KeyValue, error) {
			return bus.NewKeyValue(behind, h.state.WatchHandle(), h.state.Streams()), nil
		}
		return s
	}
	sweepSends := func(what string) int {
		t.Helper()
		listings := h.webhook.Listings()
		if _, err := sweeper().Sweep(t.Context()); err != nil {
			t.Fatalf("%s: sweep: %v", what, err)
		}
		return h.webhook.Listings() - listings + len(h.webhook.Requests())
	}
	if _, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Holder: "dispatch-test", Epoch: 7}, revision); err != nil {
		t.Fatalf("close the gate: %v", err)
	}
	behind.behind["gate"] = opened
	if sent := sweepSends("a copy answers the gate before its close"); sent != 0 {
		t.Fatalf("with the leader's gate closed and a copy still answering it open, the sweep sent GitHub %d requests; want none", sent)
	}
	reopened, err := h.state.Get("gate")
	if err != nil {
		t.Fatalf("read the closed gate: %v", err)
	}
	if _, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: open, Holder: "dispatch-test", Epoch: 7}, reopened.Revision()); err != nil {
		t.Fatalf("open the gate again: %v", err)
	}
	delete(behind.behind, "gate")
	if _, _, err := redeliver.CarryHold(t.Context(), h.state, "", redeliver.Hold{Until: h.clock.Now().Add(time.Hour), Strikes: 1, StruckAt: h.clock.Now()}); err != nil {
		t.Fatalf("strike the hold: %v", err)
	}
	behind.behind["hold"] = nil
	if sent := sweepSends("a copy answers no hold"); sent != 0 {
		t.Fatalf("with the leader's hold in force for an hour and a copy answering none, the sweep sent GitHub %d requests; want none", sent)
	}
	if err := h.state.Delete("hold"); err != nil {
		t.Fatalf("delete the hold: %v", err)
	}
	if sent := sweepSends("the leader's gate open and no hold"); sent == 0 {
		t.Fatal("with the gate open and no hold the sweep sent GitHub nothing: this row shows nothing of a read from the leader")
	}
}

type stalledWatchWrites struct {
	jetstream.KeyValue
	key   string
	stall time.Duration
	err   error
}

func (s *stalledWatchWrites) wait(ctx context.Context, key string) error {
	if key != s.key {
		return nil
	}
	select {
	case <-time.After(s.stall):
		return nil
	case <-ctx.Done():
		s.err = ctx.Err()
		return s.err
	}
}

func (s *stalledWatchWrites) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := s.wait(ctx, key); err != nil {
		return 0, err
	}
	return s.KeyValue.Create(ctx, key, value, opts...)
}

func (s *stalledWatchWrites) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := s.wait(ctx, key); err != nil {
		return 0, err
	}
	return s.KeyValue.Update(ctx, key, value, revision)
}

func TestAStrikeThatCannotLandWithinItsBoundIsGivenUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-slow-strike", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	watch := &stalledWatchWrites{KeyValue: h.state.WatchHandle(), key: "hold", stall: 4 * time.Second}
	stalled := bus.NewKeyValue(h.state.Legacy(), watch, h.state.Streams())
	s := h.sweeper()
	s.Open = func(context.Context) (bus.KeyValue, error) { return stalled, nil }
	reported := false
	s.ReportHold = func(limitstate.Limit, int) { reported = true }
	if _, err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if h.webhook.Listings() != 1 {
		t.Fatalf("the sweep sent %d listings, want the one GitHub limited", h.webhook.Listings())
	}
	if !errors.Is(watch.err, context.DeadlineExceeded) {
		t.Fatalf("stalled strike returned %v, want its deadline", watch.err)
	}
	if entry, err := h.state.Get("hold"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read hold after its deadline: entry=%v err=%v, want key not found", entry, err)
	}
	if reported {
		t.Fatal("reported a hold that was not written")
	}
	if logged := h.logs.count("webhook redelivery rate limit not recorded; the next sweep may ask GitHub before it passes"); logged != 1 {
		t.Fatalf("the given-up strike was logged %d times, want once:\n%s", logged, h.logs.String())
	}
}

// fb15 item 4: a refusal whose strike cannot land in the bucket and whose forward Dispatch refuses
// is kept only in the sweep's memory, in no bucket a Dispatch process watches and no database row,
// so Dispatch's App calls do not hold for it. The running loop forwards it again every two seconds
// until Dispatch acknowledges it (Sweeper.Run), where the next pass, an interval later, was the
// first to forward it again. Here the bucket stalls every write of the hold past the strike's
// bound, Dispatch's hold service refuses the first forward and takes later ones, and the loop's
// interval is an hour. Once the loop waits for its next pass, two seconds on its clock must bring
// GitHub's ten-minute limit to Dispatch within 5 s, with no second listing. The loop arms the
// retry before the pass's timer, so the retry must be armed, two seconds on, when the test sees
// the pass's timer, before the clock moves. Fails with the control that drops the retry
// (controls/fb17/fb15-7-no-forward-retry.patch), under which no retry is armed and no forward
// comes before the next pass.
func TestTheLoopForwardsAnAppLimitItCouldNeitherStoreNorForwardWithinSeconds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-unstored-limit", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	watch := &stalledWatchWrites{KeyValue: h.state.WatchHandle(), key: "hold", stall: 4 * time.Second}
	stalled := bus.NewKeyValue(h.state.Legacy(), watch, h.state.Streams())
	s := h.sweeper()
	s.Open = func(context.Context) (bus.KeyValue, error) { return stalled, nil }
	var up atomic.Bool
	refused := make(chan struct{}, 1)
	forwarded := make(chan bus.DispatchRedeliveryRequest, 4)
	s.Dispatch = dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation != bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, nil
		}
		if !up.Load() {
			select {
			case refused <- struct{}{}:
			default:
			}
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		forwarded <- request
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	start := h.clock.Now()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	select {
	case <-refused:
	case <-time.After(30 * time.Second):
		t.Fatal("UNKNOWN: the loop's first pass sent Dispatch no forward within 30 s")
	}
	up.Store(true)
	armed := h.clock.AwaitArmedWhere(t, "the loop to wait for its next pass", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool { return at.Sub(start) > time.Minute })
	})
	if retry := h.clock.Now().Add(2 * time.Second); !slices.ContainsFunc(armed, retry.Equal) {
		t.Fatalf("the loop waits for its next pass with the timers %v armed, want its forward's retry at %s among them", armed, retry.Format(time.RFC3339Nano))
	}
	if entry, err := h.state.Get("hold"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: the bucket holds %v (%v) though every write of the hold stalls past the strike's bound", entry, err)
	}
	h.clock.Advance(2 * time.Second)
	select {
	case request := <-forwarded:
		if request.Primary || !request.Until.Equal(start.Add(10*time.Minute)) {
			t.Errorf("the loop forwarded %+v, want GitHub's ten-minute secondary limit", request)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("two seconds into the loop's wait, Dispatch got no forward of the limit the pass could neither store nor forward within 5 s; the next pass is an hour away")
	}
	if listings := h.webhook.Listings(); listings != 1 {
		t.Errorf("the loop sent %d listings, want the one GitHub limited", listings)
	}
}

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

// The doubling is for a request that keeps failing on one limit, so a limit more than an hour after
// the strike before it starts the run again at one minute (strikeReset), as main's ledger counted
// the hour from struck_at (ratelimit.StrikeReset). Here two limits a minute apart hold one and then
// two minutes. In "an hour and a second", the next sweep comes an hour and a second after the
// second strike, and the limit it meets holds one minute again, the first of a new run; without
// the reset it would hold four. In "exactly an hour", the next sweep comes an hour after the second
// strike, which main's ledger still counted in the run (struck_at < now() - StrikeReset is false
// there), and the limit it meets is the run's third strike, four minutes.
func TestALimitAnHourAfterTheStrikeBeforeItStartsTheDoublingAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		after   time.Duration
		strikes int
		wait    time.Duration
	}{
		{name: "an hour and a second", after: time.Hour + time.Second, strikes: 1, wait: time.Minute},
		{name: "exactly an hour", after: time.Hour, strikes: 3, wait: 4 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
			h.sweep()
			h.clock.Advance(time.Minute)
			h.sweep()
			second := h.hold()
			if second.Strikes != 2 {
				t.Fatalf("the second limit held %+v, want its second strike", second)
			}
			h.clock.Advance(second.StruckAt.Add(row.after).Sub(h.clock.Now()))
			struck := h.clock.Now()
			h.sweep()
			if held := h.hold(); !held.Until.Equal(struck.Add(row.wait)) || held.Strikes != row.strikes || !held.StruckAt.Equal(struck) {
				t.Fatalf("the limit %s after the last strike held %+v, want strike %d at %s, %s on",
					row.after, held, row.strikes, struck.Format(time.RFC3339), row.wait)
			}
		})
	}
}

// The quiet that resets the doubling is counted from the last strike, not from the end of its
// hold (strikeReset), as main's ledger counted it from struck_at (ratelimit.StrikeReset): the
// longest hold, 64 minutes, is longer than the hour, so the first limit met as it ends starts a new
// run, as main's eighth strike did. Here seven limits take the run to a 64-minute hold; the limit
// met the moment that hold ends holds one minute, the first strike of a new run, and the limit met
// as that hold ends holds two, the second. Fails with the control that counts the hour from the
// hold's end (controls/fd1/fd1-h3-reset-from-until.patch), under which the eighth limit holds 64
// minutes more.
func TestALimitAtTheEndOfTheLongestHoldStartsANewRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 64 * time.Minute} {
		h.sweep()
		h.clock.Advance(wait)
	}
	for i, wait := range []time.Duration{time.Minute, 2 * time.Minute} {
		struck := h.clock.Now()
		h.sweep()
		if held := h.hold(); !held.Until.Equal(struck.Add(wait)) || held.Strikes != i+1 || !held.StruckAt.Equal(struck) {
			t.Fatalf("limit %d, met as the hold before it ended, held %+v, want strike %d of a new run at %s, %s on",
				8+i, held, i+1, struck.Format(time.RFC3339), wait)
		}
		h.clock.Advance(wait)
	}
}

// heldByTheClient answers the listing or the redelivery request with the hold of a limit the
// sweep's client met before (a githubapp.RateLimitError that is Held), for which the client sends
// GitHub nothing; every other call goes to GitHub.
type heldByTheClient struct {
	redeliver.GitHub
	listing, redelivery bool
	wait                time.Duration
}

func (g heldByTheClient) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	if g.listing {
		return githubapp.DeliveryPage{}, &githubapp.RateLimitError{Wait: g.wait, Scope: githubapp.AppScope, Held: true}
	}
	return g.GitHub.DeliveryPage(ctx, link)
}

func (g heldByTheClient) Redeliver(ctx context.Context, deliveryID int64) error {
	if g.redelivery {
		return &githubapp.RateLimitError{Wait: g.wait, Scope: githubapp.AppScope, Held: true}
	}
	return g.GitHub.Redeliver(ctx, deliveryID)
}

// A hold the sweep's client met sent GitHub nothing, so it is no strike: main's sweep stopped at
// it with the client's wait and wrote no backoff (its stoppedAtLimit's Held case), and undid the
// claim of a held redelivery request. Here the client holds the sweep's listing, or its request for
// the one due delivery, for three minutes. The sweep must stop short with that wait, write no
// strike into the bucket's hold, and send GitHub no redelivery request; a held request's delivery
// must be left unclaimed, and the request it owed the hold must be gone. Fails with the controls
// that strike a held listing (controls/fd1/fd1-m5-listing-strikes.patch) or a held request
// (controls/fd1/fd1-m5-request-strikes.patch): the hold then holds a strike.
func TestAHoldTheClientMetStrikesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		listing, redelivery bool
	}{
		{name: "the listing", listing: true},
		{name: "the redelivery request", redelivery: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			failed := h.fail("guid-held-by-the-client", http.StatusServiceUnavailable, time.Minute)
			now := h.clock.Now()
			const wait = 3 * time.Minute
			report := h.sweepWith(heldByTheClient{GitHub: h.client, listing: row.listing, redelivery: row.redelivery, wait: wait})
			if held, found := h.holdAt("hold"); found && (held.Strikes != 0 || held.Until.After(now)) {
				t.Fatalf("the client's hold of %s left the sweep's hold %+v, want no strike", row.name, held)
			}
			if report.Complete || !report.RateLimitedUntil.Equal(now.Add(wait)) {
				t.Fatalf("the sweep reported complete=%t and a limit until %s, want it stopped short until %s",
					report.Complete, report.RateLimitedUntil, now.Add(wait))
			}
			if got := len(h.requests()); got != 0 {
				t.Fatalf("GitHub got %d redelivery requests, want none", got)
			}
			if !row.redelivery {
				return
			}
			if claimed := h.record("", failed.GUID)["in_flight"]; claimed != nil {
				t.Fatalf("the record of the held request's delivery holds in_flight %v, want its claim undone", claimed)
			}
			entry, err := h.state.Get("hold")
			if err != nil {
				t.Fatalf("UNKNOWN: read the sweep's hold: %v", err)
			}
			var stored map[string]any
			if err := json.Unmarshal(entry.Value(), &stored); err != nil {
				t.Fatalf("UNKNOWN: decode the sweep's hold %q: %v", entry.Value(), err)
			}
			if owed := stored["owed"]; owed != nil {
				t.Fatalf("the sweep's hold owes %v after the held request, want no request owed", owed)
			}
		})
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
		kept, wrote, err := redeliver.CarryHold(t.Context(), h.state, "", step.from)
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

// A sweep that waits for the gate (Sweeper.Gate) sends GitHub nothing, neither a listing nor a
// redelivery, unless the gate Dispatch writes stays open for more than githubapp.RequestTimeout and
// five seconds more: so every request it sends ends before the gate does. Here a delivery is due,
// and the gated sweep sends nothing with no gate in the bucket, with a gate Dispatch closed (until
// zero), and with a gate that ends exactly that bound after now, and logs each time that the gate
// is closed; with the gate a nanosecond longer it lists and asks for the delivery. A sweep that
// does not wait for the gate, as every sweep before the gate, lists with no gate at all.
func TestAGatedSweepSendsNothingUnlessTheGateOutlastsItsRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-gated", http.StatusServiceUnavailable, time.Minute)
	gated := func() *redeliver.Sweeper {
		s := h.sweeper()
		s.Gate = true
		return s
	}
	bound := githubapp.RequestTimeout + 5*time.Second
	var revision uint64
	gate := func(until time.Time) {
		t.Helper()
		written, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: until, Holder: "dispatch-test", Epoch: 7}, revision)
		if err != nil {
			t.Fatalf("write the gate until %s: %v", until, err)
		}
		revision = written
	}
	closed := 0
	for _, step := range []struct {
		name  string
		write func()
	}{
		{"no gate in the bucket", func() {}},
		{"a gate Dispatch closed", func() { gate(time.Time{}) }},
		{"a gate that ends exactly the bound after now", func() { gate(h.clock.Now().Add(bound)) }},
	} {
		step.write()
		listings := h.webhook.Listings()
		report, err := gated().Sweep(t.Context())
		if err != nil {
			t.Fatalf("%s: sweep: %v", step.name, err)
		}
		if h.webhook.Listings() != listings || len(h.webhook.Requests()) != 0 {
			t.Fatalf("%s: the gated sweep sent %d listings and the redelivery requests %v; want none",
				step.name, h.webhook.Listings()-listings, h.webhook.Requests())
		}
		if report.Complete || !report.RateLimitedUntil.IsZero() {
			t.Fatalf("%s: the gated sweep reported complete %v, rate-limited until %s; want an unfinished sweep naming no limit",
				step.name, report.Complete, report.RateLimitedUntil)
		}
		closed++
		if logged := h.logs.count("webhook redelivery gate closed: no Dispatch of the release that moved the sweep here holds the lease of the sweep Dispatch ran before, so this sweep sends GitHub nothing"); logged != closed {
			t.Fatalf("%s: the closed gate was logged %d times over %d closed sweeps:\n%s", step.name, logged, closed, h.logs.String())
		}
	}
	gate(h.clock.Now().Add(bound + time.Nanosecond))
	listings := h.webhook.Listings()
	if _, err := gated().Sweep(t.Context()); err != nil {
		t.Fatalf("the gated sweep with the gate open: %v", err)
	}
	if h.webhook.Listings() == listings {
		t.Fatal("the gated sweep sent no listing with the gate open past the bound")
	}
	if got := h.webhook.Requests(); len(got) != 1 || got[0] != failed.ID {
		t.Fatalf("the gated sweep asked for %v with the gate open, want delivery %d once", got, failed.ID)
	}
	if err := h.state.Delete("gate"); err != nil {
		t.Fatalf("delete the gate: %v", err)
	}
	listings = h.webhook.Listings()
	h.sweep()
	if h.webhook.Listings() == listings {
		t.Fatal("a sweep that does not wait for the gate sent no listing with no gate in the bucket")
	}
}

// Dispatch writes the gate by compare-and-set (redeliver.WriteGate), so a writer that read the
// gate before another wrote it cannot write over that write: a Dispatch that lost the lease while
// it renewed the gate cannot open one its successor closed. Here the gate is created at revision
// zero, a write at the revision read takes, and a second write at that same stale revision fails
// with a conflict, leaving the first. ReadGate answers what the bucket holds, and a named hook's
// gate is its own key, <hook>.gate.
func TestTheGateIsWrittenOnlyOverTheRevisionItsWriterRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	until := h.clock.Now().Add(time.Minute)
	created, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: until, Holder: "first", Epoch: 1}, 0)
	if err != nil {
		t.Fatalf("create the gate: %v", err)
	}
	renewed, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: until.Add(time.Minute), Holder: "first", Epoch: 1}, created)
	if err != nil {
		t.Fatalf("write the gate at the revision read: %v", err)
	}
	if _, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Holder: "stale", Epoch: 1}, created); !bus.IsCASConflict(err) {
		t.Fatalf("a write at the stale revision %d answered %v, want a compare-and-set conflict", created, err)
	}
	gate, revision, err := redeliver.ReadGate(h.state, "")
	if err != nil {
		t.Fatalf("read the gate: %v", err)
	}
	if revision != renewed || gate.Holder != "first" || !gate.Until.Equal(until.Add(time.Minute)) || gate.Epoch != 1 {
		t.Fatalf("the gate reads %+v at revision %d, want the renewal's at %d", gate, revision, renewed)
	}
	if _, err := redeliver.WriteGate(h.state, "other-app", redeliver.GateState{Until: until, Holder: "hooked", Epoch: 2}, 0); err != nil {
		t.Fatalf("create other-app's gate: %v", err)
	}
	if _, err := h.state.Get("other-app.gate"); err != nil {
		t.Fatalf("other-app's gate is not under other-app.gate: %v", err)
	}
	if gate, _, err := redeliver.ReadGate(h.state, ""); err != nil || gate.Holder != "first" {
		t.Fatalf("the App hook's gate reads %+v, %v after other-app's was written, want the App hook's own", gate, err)
	}
}

type answerMarked struct {
	redeliver.GitHub
	answered *atomic.Bool
}

func (a answerMarked) Redeliver(ctx context.Context, deliveryID int64) error {
	err := a.GitHub.Redeliver(ctx, deliveryID)
	a.answered.Store(true)
	return err
}

type undoWatch struct {
	nats.KeyValue
	record   string
	answered *atomic.Bool
	holdIn   func() bool
	mu       sync.Mutex
	seen     bool
	held     bool
}

func (u *undoWatch) note(key string) {
	if key != u.record || !u.answered.Load() {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.seen {
		u.seen, u.held = true, u.holdIn()
	}
}

func (u *undoWatch) Create(key string, value []byte) (uint64, error) {
	u.note(key)
	return u.KeyValue.Create(key, value)
}

func (u *undoWatch) Update(key string, value []byte, last uint64) (uint64, error) {
	u.note(key)
	return u.KeyValue.Update(key, value, last)
}

// A redelivery request GitHub answers with a rate limit strikes the hold before the sweep undoes
// the request's claim: the undo is a write of its own, which can be slow, and a hand-back waits
// only for a strike to land within its bound of the answer (GateState.LastStrikeBy). Here GitHub
// limits the request for ten minutes, and at the claim's undo the hold is already in the bucket;
// the sweep strikes it once, not again as it stops.
func TestARedeliveryGitHubLimitsStrikesTheHoldBeforeTheClaimIsUndone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-undone", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	var answered atomic.Bool
	watch := &undoWatch{KeyValue: h.state.Legacy(), record: "guid.guid-undone", answered: &answered, holdIn: func() bool {
		_, err := h.state.Get("hold")
		return err == nil
	}}
	s := h.sweeper()
	s.GitHub = answerMarked{GitHub: s.GitHub, answered: &answered}
	s.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(watch, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := s.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := h.webhook.Requests(); len(got) != 1 || report.RateLimitedUntil.IsZero() {
		t.Fatalf("the sweep sent the redelivery requests %v and reported a limit until %s, want the one GitHub limited", got, report.RateLimitedUntil)
	}
	watch.mu.Lock()
	seen, held := watch.seen, watch.held
	watch.mu.Unlock()
	if !seen {
		t.Fatal("no write of the delivery's record after GitHub's answer: this row shows nothing of the undo")
	}
	if !held {
		t.Fatal("the sweep undid the claim before it struck the hold: a slow undo lets a hand-back read no strike")
	}
	entry, err := h.state.Get("hold")
	if err != nil {
		t.Fatalf("read the hold: %v", err)
	}
	var struck struct {
		Strikes int                  `json:"strikes"`
		Owed    map[string]time.Time `json:"owed"`
	}
	if err := json.Unmarshal(entry.Value(), &struck); err != nil || struck.Strikes != 1 || len(struck.Owed) != 0 {
		t.Fatalf("the hold reads %s (%v), want one strike for the one limit and nothing owed: the strike pays the request", entry.Value(), err)
	}
}

func owedOf(t *testing.T, h *harness) map[string]time.Time {
	t.Helper()
	entry, err := h.state.Get("hold")
	if err != nil {
		return nil
	}
	var stored struct {
		Owed map[string]time.Time `json:"owed"`
	}
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode the hold %s: %v", entry.Value(), err)
	}
	return stored.Owed
}

// A redelivery request answered without a limit owes nothing once answered: the sweep pays it
// right after the answer, so no hand-back settles a strike for it. Here GitHub accepts the request.
func TestARedeliveryAnsweredWithoutALimitLeavesNothingOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-paid", http.StatusServiceUnavailable, time.Minute)
	h.sweep()
	if got := h.webhook.Requests(); len(got) != 1 || got[0] != failed.ID {
		t.Fatalf("the sweep asked for %v, want delivery %d once", got, failed.ID)
	}
	if owed := owedOf(t, h); len(owed) != 0 {
		t.Fatalf("after GitHub accepted the request the hold owes %v, want nothing", owed)
	}
}

// A sweep settles a request the hold owes whose claim is void, its sweep having ended or died
// without recording the answer, which may have been a limit: the hold holds a minute past that
// claim, the shortest hold a strike sets, and counts no strike, since the answer may have been none.
// Here the hold owes a request claimed two minutes ago; after the next sweep the hold ends a minute
// after that claim, a minute ago, with no strike, owes nothing, and the sweep asked GitHub as usual.
func TestASweepSettlesARequestOwedPastItsClaimAsAStrike(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-void", http.StatusServiceUnavailable, time.Minute)
	claimed := h.clock.Now().Add(-2 * time.Minute).UTC()
	owing, err := json.Marshal(map[string]any{"until": time.Time{}, "strikes": 0, "struck_at": time.Time{}, "owed": map[string]time.Time{"guid-died": claimed}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Create("hold", owing); err != nil {
		t.Fatalf("write a hold owing a void claim: %v", err)
	}
	h.sweep()
	entry, err := h.state.Get("hold")
	if err != nil {
		t.Fatalf("read the hold after the sweep: %v", err)
	}
	var settled struct {
		Until    time.Time            `json:"until"`
		Strikes  int                  `json:"strikes"`
		StruckAt time.Time            `json:"struck_at"`
		Owed     map[string]time.Time `json:"owed"`
	}
	if err := json.Unmarshal(entry.Value(), &settled); err != nil {
		t.Fatalf("decode the hold %s: %v", entry.Value(), err)
	}
	if settled.Strikes != 0 || !settled.Until.Equal(claimed.Add(time.Minute)) || len(settled.Owed) != 0 {
		t.Fatalf("after the sweep the hold reads %s, want a hold until a minute after the void claim %s, no strike, and nothing owed",
			entry.Value(), claimed.Format(time.RFC3339Nano))
	}
}

// steppedAfterRefusal runs then after GitHub refuses a listing read with a rate limit: after the
// sweep's client read the refusal's wait, and before the sweep strikes.
type steppedAfterRefusal struct {
	redeliver.GitHub
	then func()
}

func (g steppedAfterRefusal) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, link)
	if _, limited := githubapp.AsRateLimit(err); limited {
		g.then()
	}
	return page, err
}

// fb20 Medium 3: main's Dispatch recorded the wait GitHub gave in seconds, 60 s, at the refusal.
// Here GitHub refuses the sweep's listing with a Retry-After of 60 s, and the sweep's wall clock
// steps 30 s forward after its client read that wait and before the sweep strikes. The forward
// must carry the whole 60 s, and the bucket must owe the limit under an end and a start 60 s
// apart, which is the wait a carry holds Dispatch for (appLimitWait): a step of the clock between
// the two readings shortens neither. Fails with the control that takes the start from the strike's
// reading of the clock (controls/wait/fb20-m3-strike-start.patch): both hold Dispatch for 30 s, so
// an App call at second 40 goes out where main held it.
func TestAClockStepBetweenTheRefusalAndTheStrikeShortensNoForwardedOrCarriedWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	s := h.sweeper()
	s.GitHub = steppedAfterRefusal{GitHub: h.client, then: func() { h.clock.Advance(30 * time.Second) }}
	forwarded := make(chan bus.DispatchRedeliveryRequest, 1)
	s.Dispatch = dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation != bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, nil
		}
		select {
		case forwarded <- request:
		default:
		}
		// Dispatch records nothing, so the bucket keeps owing the limit for a carry.
		return bus.DispatchRedeliveryAnswer{}, errors.New("hold storage unavailable")
	})
	if report, err := s.Sweep(t.Context()); err != nil || report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 1 {
		t.Fatalf("UNKNOWN: the sweep returned %+v, %v after %d GETs, want one rate-limited GET", report, err, h.webhook.Listings())
	}
	select {
	case request := <-forwarded:
		if request.Wait < time.Minute {
			t.Errorf("the forward holds Dispatch for %s, want the 60 s GitHub gave: the clock's step shortened it", request.Wait)
		}
	default:
		t.Fatal("UNKNOWN: the sweep forwarded no App hold to Dispatch")
	}
	entry, err := h.state.Get("hold")
	if err != nil {
		t.Fatalf("UNKNOWN: read the hold: %v", err)
	}
	var owed struct {
		Dispatch   map[string]time.Time `json:"dispatch"`
		DispatchAt map[string]time.Time `json:"dispatch_at"`
	}
	if err := json.Unmarshal(entry.Value(), &owed); err != nil {
		t.Fatalf("UNKNOWN: decode the hold %s: %v", entry.Value(), err)
	}
	if len(owed.Dispatch) != 1 {
		t.Fatalf("UNKNOWN: the hold %s owes Dispatch %d limits, want the one limit", entry.Value(), len(owed.Dispatch))
	}
	for cause, until := range owed.Dispatch {
		if wait := until.Sub(owed.DispatchAt[cause]); wait < time.Minute {
			t.Errorf("the bucket owes the %s limit for %s (%s), want the 60 s GitHub gave, which a carry holds Dispatch for",
				cause, wait, entry.Value())
		}
	}
}
