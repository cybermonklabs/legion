package redeliver_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	leaseTakenLine = "webhook redelivery lease taken: this sweeper sweeps the hook, and every other sweeper of it waits"
	leaseHeldLine  = "webhook redelivery lease held by another sweeper: this sweeper sends GitHub nothing until that lease lapses"
	leaseLostLine  = "webhook redelivery lease lost: another sweeper took it, so this sweeper sends GitHub nothing until that lease lapses"
	leaseFreedLine = "webhook redelivery lease released: this sweeper stops, and another sweeper of the hook takes the lease at its next sweep"
)

func (h *harness) holding(holder string) *redeliver.Sweeper {
	sweeper := h.sweeper()
	sweeper.Holder = holder
	return sweeper
}

// Two sweepers of one hook over one bucket, as two replicas of the listener or two listener
// Deployments run, send GitHub what one sweeper sends: the first to sweep takes the hook's lease,
// and the other finds it held at each of its sweeps and asks GitHub nothing. Here a control run, in
// a subtest of its own so that it has its own NATS account and bucket, has one sweeper (holder
// lone-sweeper, a name the pair never uses) sweep three times two minutes apart; then this test's
// own harness, with the same two failed deliveries on the same clock, has two sweepers sweep at
// each of those times. The two send as many listing requests and redelivery requests as the one,
// which sent some of each (checkpoint one-sweeper's-requests), and the waiting sweeper counts each
// of its sweeps standby and logs no pass line (checkpoint standby). Each logs one INFO line for the
// lease, not one a sweep: the first that it took it, the other that another holds it (checkpoint
// lines-once). Then the first dies without stopping, so nothing releases its lease (a stopping
// holder's release is TestAHolderThatStopsHandsTheLeaseOnAtTheNextSweep): a sweep of the other a
// second before the first's lease lapses, LeaseFor after its last sweep, sends nothing (checkpoint
// lease-held), and its sweep at the lapse takes the lease, logs so and lists (checkpoint
// takes-over).
//
// Without the lease each sweeper lists GitHub's failed attempts at each sweep, so the pair sends
// twice the control's listing requests and checkpoint one-sweeper's-requests fails.
func TestTwoSweepersOfOneHookSendWhatOneSends(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 15, 10, 0, 30, 0, time.UTC)
	passes := []time.Duration{0, redeliver.Interval, 2 * redeliver.Interval}
	failing := func(t *testing.T) *harness {
		h := newHarness(t)
		h.clock.Set(start)
		h.fail("guid-lease-first", http.StatusServiceUnavailable, time.Minute)
		h.fail("guid-lease-second", http.StatusBadGateway, 30*time.Second)
		return h
	}

	var listings, requests int
	t.Run("control", func(t *testing.T) {
		control := failing(t)
		alone := control.holding("lone-sweeper")
		for _, at := range passes {
			control.clock.Set(start.Add(at))
			alone.SweepAndReport(context.Background())
		}
		listings, requests = control.webhook.Listings(), len(control.requests())
		if listings == 0 || requests == 0 {
			t.Fatalf("UNKNOWN: the control's one sweeper sent %d listing requests and %d redelivery requests; it must send some of each for the pair to be compared with it:\n%s",
				listings, requests, control.logs)
		}
	})
	if t.Failed() {
		return
	}

	pair := failing(t)
	first, second := pair.holding("replica-a"), pair.holding("replica-b")
	for _, at := range passes {
		pair.clock.Set(start.Add(at))
		first.SweepAndReport(context.Background())
		second.SweepAndReport(context.Background())
	}
	if got, asked := pair.webhook.Listings(), len(pair.requests()); got != listings || asked != requests {
		t.Fatalf("checkpoint one-sweeper's-requests: two sweepers sent %d listing requests and %d redelivery requests, want the %d and %d one sweeper sent:\n%s",
			got, asked, listings, requests, pair.logs)
	}
	if standby, passLines := pair.sweepCount("standby"), pair.logs.count("webhook redelivery sweep"); standby != int64(len(passes)) || passLines != len(passes) {
		t.Fatalf("checkpoint standby: the waiting sweeper counted %d sweeps standby and the pair logged %d pass lines, want %d and %d, the holder's alone:\n%s",
			standby, passLines, len(passes), len(passes), pair.logs)
	}
	if taken, held := pair.logs.count(leaseTakenLine, " holder=replica-a"), pair.logs.count(leaseHeldLine, " holder=replica-b", "lease_holder=replica-a"); taken != 1 || held != 1 {
		t.Fatalf("checkpoint lines-once: the holder logged the lease taken %d times and the waiting sweeper logged it held %d times over %d sweeps each, want once each:\n%s",
			taken, held, len(passes), pair.logs)
	}

	last := start.Add(passes[len(passes)-1])
	pair.clock.Set(last.Add(redeliver.LeaseFor - time.Second))
	before := pair.webhook.Listings()
	second.SweepAndReport(context.Background())
	if got := pair.webhook.Listings(); got != before {
		t.Fatalf("checkpoint lease-held: a sweep a second before the stopped holder's lease lapses sent %d listing requests, want none", got-before)
	}
	pair.clock.Set(last.Add(redeliver.LeaseFor))
	second.SweepAndReport(context.Background())
	if got, taken := pair.webhook.Listings(), pair.logs.count(leaseTakenLine, " holder=replica-b", "previous_holder=replica-a"); got == before || taken != 1 {
		t.Fatalf("checkpoint takes-over: the sweep at the lapse sent %d listing requests and logged the lease taken %d times, want some and once:\n%s",
			got-before, taken, pair.logs)
	}
}

// A holder whose lease another sweeper took sends GitHub no request after it learns so: it reads
// the lease again before each request (limitHeld), and the sweep stops there, with the claim it
// had written for that request undone, its report marked LeaseLost and one INFO line that it lost
// the lease. Here the sweeper lists two failed deliveries, and right after that page another
// sweeper's lease is written over its own; the control row writes nothing and the sweeper asks
// GitHub for both deliveries. Fails if the sweeper sends a request under a lease that is not its
// own, or leaves a delivery claimed for a request it never sent.
func TestAHolderThatLosesTheLeaseMidSweepSendsNoMoreRequests(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		taken    bool
		requests int
	}{
		{name: "control: the lease stays the sweeper's", requests: 2},
		{name: "another sweeper's lease is written after the first page", taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.fail("guid-mid-sweep-first", http.StatusServiceUnavailable, time.Minute)
			h.fail("guid-mid-sweep-second", http.StatusServiceUnavailable, 30*time.Second)
			sweeper := h.holding("replica-a")
			sweeper.GitHub = &afterFirstPage{GitHub: h.client, then: func() {
				if !row.taken {
					return
				}
				taken := fmt.Sprintf(`{"holder":"replica-b","until":%q}`, h.clock.Now().Add(redeliver.LeaseFor).Format(time.RFC3339Nano))
				if _, err := h.state.Put("lease", []byte(taken)); err != nil {
					t.Errorf("write the other sweeper's lease: %v", err)
				}
			}}
			report, err := sweeper.Sweep(context.Background())
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if got := len(h.requests()); got != row.requests || report.LeaseLost != row.taken {
				t.Fatalf("the sweep sent %d redelivery requests and reported lease_lost=%t, want %d and %t:\n%s",
					got, report.LeaseLost, row.requests, row.taken, h.logs)
			}
			if !row.taken {
				return
			}
			for _, guid := range []string{"guid-mid-sweep-first", "guid-mid-sweep-second"} {
				if claimed := h.record("", guid)["in_flight"]; claimed != nil {
					t.Errorf("the record of %s holds in_flight %v after the sweep that lost the lease, want its claim undone", guid, claimed)
				}
			}
			if lost := h.logs.count(leaseLostLine, " holder=replica-a", "lease_holder=replica-b"); lost != 1 {
				t.Errorf("the sweeper logged the lease lost %d times, want once:\n%s", lost, h.logs)
			}
		})
	}
}

// A holder that loses the lease before its request for the one due delivery has not finished the
// pass: main returned errLeaseLost as an error, so its finish did not run. The delivery stays due,
// with no decision in the report, the pass writes no finished moment, and the sweeper that holds
// the lease next asks GitHub for the delivery. Here replica-a lists one failed delivery, and right
// after that page replica-b's lease is written over its own. Fails with the controls that finish
// the pass after the lease is lost (controls/fd1/fd1-m6-finish-after-lost-lease.patch, whose pass
// writes finished) and that report the stop with no outcome as a decision
// (controls/fd1/fd1-m6-report-unsent.patch).
func TestAPassThatLosesTheLeaseBeforeItsRequestDoesNotFinish(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-sole-due", http.StatusServiceUnavailable, time.Minute)
	sweeper := h.holding("replica-a")
	sweeper.GitHub = &afterFirstPage{GitHub: h.client, then: func() {
		taken := fmt.Sprintf(`{"holder":"replica-b","until":%q}`, h.clock.Now().Add(redeliver.LeaseFor).Format(time.RFC3339Nano))
		if _, err := h.state.Put("lease", []byte(taken)); err != nil {
			t.Errorf("write the other sweeper's lease: %v", err)
		}
	}}
	report, err := sweeper.Sweep(context.Background())
	if err != nil || !report.LeaseLost {
		t.Fatalf("UNKNOWN: the sweep answered %v and lease_lost=%t, want its lease lost", err, report.LeaseLost)
	}
	if got := len(h.requests()); got != 0 {
		t.Fatalf("the sweep that lost its lease sent %d redelivery requests, want none", got)
	}
	if slices.Contains(h.keys(), "finished") {
		t.Fatalf("the pass that lost its lease before its request wrote finished, want no finished moment: %v", h.keys())
	}
	for _, decision := range report.Decisions {
		if decision.GUID == failed.GUID {
			t.Fatalf("the report names a decision %+v for the delivery the lost lease left unsent, want none", decision)
		}
	}
	if claimed := h.record("", failed.GUID)["in_flight"]; claimed != nil {
		t.Fatalf("the record of the unsent delivery holds in_flight %v, want its claim given back", claimed)
	}
	if _, err := h.holding("replica-b").Sweep(context.Background()); err != nil {
		t.Fatalf("replica-b's sweep: %v", err)
	}
	if got := h.requests(); !slices.Equal(got, []int64{failed.ID}) {
		t.Fatalf("after replica-b's sweep GitHub got redelivery requests %v, want the one due delivery %d", got, failed.ID)
	}
}

// A holder whose loop stops, as a listener's does at a restart or a rollout, releases the hook's
// lease as it returns, so another sweeper takes the lease at its next sweep rather than LeaseFor
// after the holder's last write. Here the holder runs its loop (Run) for one sweep and stops; the
// other sweeper's sweep one interval later takes the lease, logs so naming the holder before it,
// and lists (checkpoint handed-on), and the holder logs one line that it released the lease. In
// the control row the holder sweeps once and dies without stopping, so nothing releases its lease:
// the other's sweep one interval later finds it live and counts standby (checkpoint control-waits).
// Without the release the stopping row behaves as the control does, and checkpoint handed-on
// fails.
func TestAHolderThatStopsHandsTheLeaseOnAtTheNextSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stops bool
	}{
		{name: "the holder's loop stops", stops: true},
		{name: "control: the holder dies without stopping"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.fail("guid-handed-on", http.StatusServiceUnavailable, time.Minute)
			holder, waiting := h.holding("replica-a"), h.holding("replica-b")
			if row.stops {
				ctx, cancel := context.WithCancel(t.Context())
				stopped := make(chan struct{})
				go func() {
					defer close(stopped)
					holder.Run(ctx, redeliver.Interval)
				}()
				testwait.Until(t, "the holder's first sweep to log its pass line", func() (string, bool) {
					return h.logs.String(), h.logs.count("webhook redelivery sweep") == 1
				})
				cancel()
				testwait.Receive(t, "the holder's loop to stop", stopped)
			} else {
				holder.SweepAndReport(context.Background())
			}
			h.clock.Advance(redeliver.Interval)
			before := h.webhook.Listings()
			waiting.SweepAndReport(context.Background())
			listed := h.webhook.Listings() - before
			if !row.stops {
				if listed != 0 || h.sweepCount("standby") != 1 {
					t.Fatalf("checkpoint control-waits: with the holder dead, the other sweeper's sweep one interval later sent %d listing requests and counted standby %d times, want none and once:\n%s",
						listed, h.sweepCount("standby"), h.logs)
				}
				return
			}
			taken := h.logs.count(leaseTakenLine, " holder=replica-b", "previous_holder=replica-a")
			freed := h.logs.count(leaseFreedLine, " holder=replica-a")
			if listed == 0 || taken != 1 || freed != 1 {
				t.Fatalf("checkpoint handed-on: after the holder stopped, the other sweeper's sweep one interval later sent %d listing requests and logged the lease taken %d times, and the holder logged its release %d times; want some, once and once:\n%s",
					listed, taken, freed, h.logs)
			}
		})
	}
}
