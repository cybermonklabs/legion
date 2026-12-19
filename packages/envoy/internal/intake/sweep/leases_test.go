//go:build unix

package sweep_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

// otherProcess is the rig as a second process sees it: its stores opened on a NATS connection of
// its own, beside the same fake GitHub, clock and lines.
func (r *sweepRig) otherProcess(t *testing.T) *sweepRig {
	t.Helper()
	conn := testnats.Connect(t, r.base.URL)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	other := *r
	other.base = &intaketest.Rig{URL: r.base.URL, Conn: conn, JS: js, Logs: r.base.Logs}
	other.state, other.records = openBucket(t, other.base, bus.IntakeStateBucket), openBucket(t, other.base, bus.WebhookRedeliveryBucket)
	return &other
}

// leaseValue is a lease's value in envoy_intake_state, as internal/intake/lease writes it.
type leaseValue struct {
	Holder   string    `json:"holder"`
	Deadline time.Time `json:"deadline"`
}

// leaseOf is the rig's hook's lease as envoy_intake_state holds it.
func (r *sweepRig) leaseOf(t *testing.T) leaseValue {
	t.Helper()
	entry, err := r.state.Get(lease.Key(sweep.LeaseName(r.hook)))
	require.NoError(t, err, "read the sweep's lease")
	var held leaseValue
	require.NoError(t, json.Unmarshal(entry.Value(), &held))
	return held
}

// overlap is the GitHub calls of several processes in flight at once: a call that starts while
// another process's is in flight is an overlap.
type overlap struct {
	mu       sync.Mutex
	inFlight map[string]int
	overlaps []string
}

// through is next, each call of holder's counted.
func (o *overlap) through(holder string, next http.RoundTripper) http.RoundTripper {
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		o.mu.Lock()
		for other, n := range o.inFlight {
			if other != holder && n > 0 {
				o.overlaps = append(o.overlaps, holder+" called "+r.URL.Path+" while "+other+" had a call in flight")
			}
		}
		o.inFlight[holder]++
		o.mu.Unlock()
		defer func() {
			o.mu.Lock()
			o.inFlight[holder]--
			o.mu.Unlock()
		}()
		return next.RoundTrip(r)
	})
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// cuttable is a process's handle of envoy_intake_state whose writes fail once its connection is
// cut, as a process cut from NATS meets them: its lease's renewal fails.
type cuttable struct {
	jetstream.KeyValue
	cut atomic.Bool
}

func (c *cuttable) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if c.cut.Load() {
		return 0, errors.New("the process's NATS connection is cut")
	}
	return c.KeyValue.Update(ctx, key, value, last)
}

// Two processes never sweep one hook at once (R12): each sweeper runs in a process of its own, on
// a NATS connection of its own and through a stand-in of its own, against one delivery log. Two
// passes at one moment: one takes the lease and calls GitHub, the other calls it not at all. Then
// a holder whose lease's renewal fails while its redelivery request is in flight: the lost lease
// ends that request, and the holder writes no outcome; the other process, refused the lease while
// the holder's stands, takes it at the holder's deadline and sends the redelivery itself. No call
// of either process starts while the other's is in flight.
func TestTwoProcessesNeverSweepOneHookAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("two passes at one moment", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
		log := newHookLog(t, rig.clock, unreachable)
		log.send("b1d2c3e4-0000-4000-8000-000000000601", sentEvent, false)
		rig.clock.Advance(time.Minute)
		calls := &overlap{inFlight: map[string]int{}}
		standIns := map[string]*standIn{}
		var reports sync.Map
		var passes sync.WaitGroup
		for _, holder := range []string{"processor-a", "processor-b"} {
			process := rig.otherProcess(t)
			standIns[holder] = process.serve(log)
			swept := process.sweeperThrough(t, holder, calls.through(holder, standIns[holder]), process.lease(t, holder))
			passes.Go(func() {
				report, err := swept.Pass(t.Context())
				if err != nil {
					t.Errorf("%s's pass: %v", holder, err)
				}
				reports.Store(holder, report)
			})
		}
		passes.Wait()
		var leased []string
		for holder, proxy := range standIns {
			report, _ := reports.Load(holder)
			if report.(sweep.Report).Leased {
				leased = append(leased, holder)
				require.NotEmpty(t, proxy.Calls(), "%s held the lease and called GitHub not at all", holder)
				continue
			}
			require.Empty(t, proxy.Calls(), "%s called GitHub without the lease", holder)
		}
		require.Len(t, leased, 1, "the passes that took the lease")
		require.Empty(t, calls.overlaps)
	})

	t.Run("a lease lost ends the call in flight, and the other process takes it at its deadline", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, proctest.SecondApp.Hook, withinTheKeep)
		log := newHookLog(t, rig.clock, unreachable)
		const guid = "b1d2c3e4-0000-4000-8000-000000000602"
		failed := log.send(guid, sentEvent, false)
		rig.clock.Advance(time.Minute)
		calls := &overlap{inFlight: map[string]int{}}

		holder := rig.otherProcess(t)
		holderProxy := holder.serve(log)
		holderProxy.holdRedelivery = make(chan struct{})
		state := &cuttable{KeyValue: holder.state.WatchHandle()}
		held, err := lease.New(lease.Config{State: bus.NewKeyValue(holder.state.Legacy(), state, holder.state.Streams()), Name: sweep.LeaseName(rig.hook), Holder: "processor-a", Term: sweep.LeaseTerm, Clock: rig.clock})
		require.NoError(t, err)
		holding := holder.sweeperThrough(t, "processor-a", calls.through("processor-a", holderProxy), held)

		other := rig.otherProcess(t)
		otherProxy := other.serve(log)
		taking := other.sweeperThrough(t, "processor-b", calls.through("processor-b", otherProxy), other.lease(t, "processor-b"))

		ended := make(chan passOutcome, 1)
		go func() {
			report, err := holding.Pass(t.Context())
			ended <- passOutcome{report: report, err: err}
		}()
		testwait.Receive(t, "the holder's redelivery request in flight", holderProxy.held)
		deadline := rig.leaseOf(t).Deadline
		report := pass(t, taking)
		require.False(t, report.Leased, "the other process took the lease the live holder holds")
		require.Empty(t, otherProxy.Calls(), "the other process called GitHub while the holder's lease stood")

		state.cut.Store(true)
		rig.clock.AwaitArmedAt(t, "the holder's renewal of its lease", deadline.Add(-sweep.LeaseTerm).Add(sweep.LeaseTerm/3))
		rig.clock.Advance(sweep.LeaseTerm / 3)
		outcome := testwait.Receive(t, "the holder's pass to end with its lease", ended)
		require.True(t, outcome.report.Leased)
		require.Error(t, outcome.err, "the holder's pass went on past its lost lease")
		holderCalls := holderProxy.Redeliveries()
		require.Len(t, holderCalls, 1)
		require.True(t, holderCalls[0].Canceled, "the lost lease did not end the holder's redelivery request in flight")
		require.Len(t, log.Attempts(guid), 1, "the holder's ended request reached GitHub")
		_, err = rig.records.Get("guid." + guid)
		require.ErrorIs(t, err, natsgo.ErrKeyNotFound, "the holder wrote an outcome after its lease was lost")

		rig.clock.Set(deadline)
		report = pass(t, taking)
		require.True(t, report.Leased, "the other process did not take the lease at the holder's deadline")
		require.Equal(t, []string{attemptsPath(failed.ID)}, callsOf(otherProxy.Redeliveries()), "the new holder did not send the redelivery")
		require.Len(t, log.Attempts(guid), 2, "GitHub did not send the delivery again")
		require.Equal(t, 1, rig.recordOf(t, guid).Attempts)
		require.Empty(t, calls.overlaps)
	})
}

// A lease whose holder died ends at its deadline (R12): a process takes the lease with a pass and
// is never heard from again. Another process's pass a second before the lease's deadline takes no
// lease and calls GitHub not at all; its pass at the deadline takes the lease, by compare-and-swap
// over the dead holder's value, and sweeps.
func TestALeaseWhoseHolderDiedEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
	log := newHookLog(t, rig.clock, unreachable)
	log.send("b1d2c3e4-0000-4000-8000-000000000701", sentEvent, false)
	rig.clock.Advance(time.Minute)
	died := rig.otherProcess(t)
	died.serve(log)
	require.True(t, pass(t, died.sweeper(t, "processor-died")).Leased)
	held := rig.leaseOf(t)
	require.Equal(t, "processor-died", held.Holder)

	survivor := rig.otherProcess(t)
	proxy := survivor.serve(log)
	swept := survivor.sweeper(t, "processor-b")
	rig.clock.Set(held.Deadline.Add(-time.Second))
	require.False(t, pass(t, swept).Leased, "the lease of a holder that died ended before its deadline")
	require.Empty(t, proxy.Calls(), "a pass without the lease called GitHub")

	rig.clock.Set(held.Deadline)
	require.True(t, pass(t, swept).Leased, "the lease of a holder that died did not end at its deadline")
	require.Equal(t, "processor-b", rig.leaseOf(t).Holder)
	require.NotEmpty(t, proxy.Calls(), "the pass that took the lease did not sweep")
}
