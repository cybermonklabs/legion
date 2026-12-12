//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// healthAnswer is the server's answer to GET path: its status and its listenerwire.Health body.
func healthAnswer(t *testing.T, s *processor.Server, path string) (int, listenerwire.Health) {
	t.Helper()
	answer := httptest.NewRecorder()
	s.HealthHandler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
	var health listenerwire.Health
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &health), "the answer to %s: %s", path, answer.Body.String())
	return answer.Code, health
}

// requireHealth requires the server's answers to GET /healthz and GET /readyz: status with an
// Error that holds each of errs, /healthz answered healthz and /readyz readyz.
func requireHealth(t *testing.T, s *processor.Server, status string, healthz, readyz int, errs ...string) {
	t.Helper()
	for path, want := range map[string]int{"/healthz": healthz, "/readyz": readyz} {
		code, body := healthAnswer(t, s, path)
		require.Equal(t, want, code, "%s answered %d with %+v", path, code, body)
		require.Equal(t, status, body.Status, "%s answered %+v", path, body)
		for _, err := range errs {
			require.Contains(t, body.Error, err, "%s answered %+v", path, body)
		}
		if len(errs) == 0 {
			require.Empty(t, body.Error, "%s answered %+v", path, body)
		}
	}
}

func newServer(logs *logtest.Buffer) *processor.Server {
	return processor.NewServer("127.0.0.1:0", metrics.New(), slog.New(slog.NewJSONHandler(logs, nil)))
}

// The processor answers GET /healthz and GET /readyz on its metrics port with listenerwire.Health
// and INFRA-8590's route policy, by its state (R19): starting, with an Error naming what it waits
// for (200, 503), and naming each wait as the start moves on; healthy once ready (200, 200);
// degraded with its required gate nats failing while its NATS connection is down (200, 503);
// degraded naming why the hand-over's reader cannot read while it stalls, and healthy again once it
// reads (R11); degraded with its required gate accepting failing from the first signal (200, 503),
// which a start that ends after the signal does not make ready. The processor never answers
// unhealthy, which the policy answers 503 on both routes. A request other than GET is refused.
func TestTheProcessorAnswersHealthByItsState(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newServer(&logtest.Buffer{})
		requireHealth(t, s, listenerwire.HealthStarting, 200, 503, "NATS", "stores", "durables")
		s.Waiting("waiting for the hook list")
		requireHealth(t, s, listenerwire.HealthStarting, 200, 503, "waiting for the hook list")

		var state sync.Mutex
		up := true
		var stall error
		s.Ready(func() bool { state.Lock(); defer state.Unlock(); return up },
			func() error { state.Lock(); defer state.Unlock(); return stall }, nil)
		requireHealth(t, s, listenerwire.HealthHealthy, 200, 200)
		state.Lock()
		up = false
		state.Unlock()
		requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "required gate nats failing")
		state.Lock()
		up = true
		state.Unlock()
		requireHealth(t, s, listenerwire.HealthHealthy, 200, 200)
		state.Lock()
		stall = errors.New("read envoy_ci_state: nats: stream not found")
		state.Unlock()
		requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "the hand-over's reader cannot read", "read envoy_ci_state: nats: stream not found")
		state.Lock()
		stall = nil
		state.Unlock()
		requireHealth(t, s, listenerwire.HealthHealthy, 200, 200)

		answer := httptest.NewRecorder()
		s.HealthHandler().ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/readyz", nil))
		require.Equal(t, http.StatusMethodNotAllowed, answer.Code)

		signalled, cancel := context.WithCancel(context.Background())
		cancel()
		require.NoError(t, serviceboot.Run(signalled, processor.DrainLimit, s.Stop))
		requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "required gate accepting failing")
		s.Waiting("waiting for something else")
		s.Ready(func() bool { return true }, nil, nil)
		requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "required gate accepting failing")
	})
}

// holdingPublisher publishes as the processor's own publisher does, but holds the first publish
// until release closes: the delivery whose envelope it is stays in hand.
type holdingPublisher struct {
	under   processor.Publisher
	once    sync.Once
	taken   chan struct{}
	release chan struct{}
}

func (p *holdingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	p.once.Do(func() {
		close(p.taken)
		<-p.release
	})
	return p.under.PublishEachWithin(ctx, item, published)
}

// heldLease is the held records' timer's lease as envoy_intake_state holds it, and whether the
// bucket holds it.
func heldLease(t *testing.T, rig *proctest.Rig) (holder string, deadline time.Time, written bool) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeStateBucket)
	require.NoError(t, err)
	entry, err := kv.Get(lease.Key(held.LeaseName))
	if err != nil {
		return "", time.Time{}, false
	}
	var value struct {
		Holder   string    `json:"holder"`
		Deadline time.Time `json:"deadline"`
	}
	require.NoError(t, json.Unmarshal(entry.Value(), &value))
	return value.Holder, value.Deadline, true
}

// The processor's stop, one row for each of its states (R19), the drain limit 30 seconds
// (processor.DrainLimit), on a fake clock (testing/synctest) where a row reads its times: the first
// signal while starting answers degraded with the gate accepting failing and ends at once; the
// first signal once ready answers degraded at once and runs the processor's drain to its end
// within the limit; and the row "drain held past its limit", a NATS connection whose drain never
// returns, ends at 30 seconds and within 1 second after it with the deadline error that the
// program exits nonzero on, never later. On a real NATS server, the row of a ready processor with
// a delivery in hand: at the first signal its pulls stop, so a delivery stored after it waits in
// its durable, the delivery in hand is processed and acknowledged, the summary loop, the timer and
// the fold stop, the held records' timer's lease reads free, and the stop ends within the limit.
// A second signal, during the start or the drain, ends the process at once
// (serviceboot.SignalContext): the built program's tests read it (cmd/intake-processor).
func TestTheProcessorStopStateTable(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30*time.Second, processor.DrainLimit)
	for _, row := range []struct {
		name  string
		ready bool
		drain time.Duration
		stuck bool
	}{
		{name: "starting: the first signal ends the start at once"},
		{name: "ready: the drain runs to its end within the limit", ready: true, drain: 12 * time.Second},
		{name: "drain held past its limit: a NATS connection whose drain never returns", ready: true, stuck: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &logtest.Buffer{}
				s := newServer(logs)
				release := make(chan struct{})
				defer close(release)
				drained := false
				if row.ready {
					s.Ready(func() bool { return true }, nil, func(ctx context.Context) error {
						if row.stuck {
							<-release
							return nil
						}
						time.Sleep(row.drain)
						drained = true
						return nil
					})
				}
				signalled, cancel := context.WithCancel(context.Background())
				cancel()
				before := time.Now()
				done := make(chan error, 1)
				go func() { done <- serviceboot.Run(signalled, processor.DrainLimit, s.Stop) }()
				synctest.Wait()
				requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "required gate accepting failing")
				err := <-done
				switch {
				case row.stuck:
					require.ErrorIs(t, err, context.DeadlineExceeded, "the drain held past its limit ended without the deadline error the program exits nonzero on")
					require.Equal(t, processor.DrainLimit, time.Since(before), "the drain held past its limit did not end at 30 seconds")
				case row.ready:
					require.NoError(t, err)
					require.True(t, drained, "the stop ended before the processor's drain")
					require.Equal(t, row.drain, time.Since(before))
					require.Len(t, intaketest.LinesOf(t, logs, processor.StoppedLine), 1)
				default:
					require.NoError(t, err)
					require.Zero(t, time.Since(before), "a stop while starting waited")
				}
			})
		})
	}

	t.Run("ready, a delivery in hand: the pulls stop, the delivery is acknowledged, the loops stop and the lease is free", func(t *testing.T) {
		t.Parallel()
		rig := proctest.NewRig(t)
		receiver := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		hold := &holdingPublisher{taken: make(chan struct{}), release: make(chan struct{})}
		p := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "draining", Publisher: func(under processor.Publisher) processor.Publisher {
			hold.under = under
			return hold
		}})
		s := processor.NewServer("127.0.0.1:0", p.Metrics, rig.Logger())
		s.Ready(func() bool { return true }, p.Stalled, p.Drain)
		requireHealth(t, s, listenerwire.HealthHealthy, 200, 200)
		testwait.Until(t, "the held records' timer to take its lease", func() (string, bool) {
			holder, _, written := heldLease(t, rig)
			return holder, written && holder == "draining"
		})

		inHand := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000000901")
		requireStored(t, send(t, receiver, inHand), "the delivery in hand")
		testwait.Receive(t, "the delivery in hand", hold.taken)
		signalled, cancel := context.WithCancel(context.Background())
		cancel()
		before := time.Now()
		done := make(chan error, 1)
		go func() { done <- serviceboot.Run(signalled, processor.DrainLimit, s.Stop) }()
		testwait.Until(t, "the first signal to answer degraded", func() (int, bool) {
			code, body := healthAnswer(t, s, "/readyz")
			return code, code == 503 && body.Status == listenerwire.HealthDegraded
		})
		requireHealth(t, s, listenerwire.HealthDegraded, 200, 503, "required gate accepting failing")
		require.Equal(t, 200, sendSlack(t, receiver, slackBody(t, "Ev-after-the-first-signal"), time.Now()), "the Slack event stored after the first signal")
		select {
		case err := <-done:
			t.Fatalf("the stop ended (%v) while a delivery was in hand", err)
		default:
		}
		close(hold.release)
		require.NoError(t, testwait.Receive(t, "the processor's stop", done))
		require.Less(t, time.Since(before), processor.DrainLimit)

		for _, id := range inHand.publicationIDs(t) {
			require.Equal(t, 1, rig.PublicationIDs(t)[id], "the envelope %s of the delivery in hand", id)
		}
		require.Equal(t, int64(1), intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(delivery.GitHub), "outcome": processor.Processed}),
			"the delivery in hand was not acknowledged before the stop ended")
		require.Zero(t, intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"route": string(delivery.Slack)}),
			"the Slack event stored after the first signal was taken")
		require.Equal(t, uint64(1), rig.Stored(t), "the delivery stream holds other than the Slack event stored after the first signal")
		require.False(t, slackPublished(t, rig, "Ev-after-the-first-signal"), "the Slack event stored after the first signal was published")
		holder, deadline, written := heldLease(t, rig)
		require.True(t, written)
		require.Empty(t, holder, "the held records' timer's lease is still held")
		require.False(t, deadline.After(time.Now()), "the held records' timer's lease runs on to %s", deadline)
		require.Len(t, intaketest.LinesOf(t, rig.Logs, processor.StoppedLine), 1)
	})
}
