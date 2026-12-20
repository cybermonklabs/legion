package legion

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/pgstore"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestAFixedLegionStateIntakeRefusesAConvertedStoreAtItsTakeOver: the Legion state intake's durable
// is named as the delivery intakes' are (delivery.IntakeNaming). In the fixed mode, the default,
// its take-over reads the cutover marker before it deletes or creates anything, and over a store
// the cutover converted, Dispatch's sentinel envoy.sentinel/dispatch reading done, it refuses,
// tells the process (IntakeNaming.Converted, naming the setting), and never creates
// legion-state-events: the cutover's convert deleted that fixed name, and creating it again would
// be the same-name re-creation the fresh names end. Two more attempts create nothing either.
func TestAFixedLegionStateIntakeRefusesAConvertedStoreAtItsTakeOver(t *testing.T) {
	rig := newIntakeRig(t)
	writeCutoverDone(t, rig)
	spy := spyConsumerCreates(t, rig)
	converted := make(chan error, 16)
	var refusals atomic.Int64
	startIntakeNamed(t, rig, delivery.IntakeNaming{Mode: consumernames.ModeFixed, Converted: func(err error) {
		refusals.Add(1)
		select {
		case converted <- err:
		default:
		}
	}})
	rig.waitFor(30*time.Second, func() bool {
		return len(converted) > 0 || len(spy.of(bus.DispatchLegionStateDurable)) > 0
	}, func() string { return "the intake neither refused the converted store nor created anything" })
	if created := spy.of(bus.DispatchLegionStateDurable); len(created) > 0 {
		t.Fatalf("the fixed Legion state intake created %v over a store the cutover converted", created)
	}
	if err := <-converted; !strings.Contains(err.Error(), "ENVOY_CONSUMER_NAMES=fixed") {
		t.Fatalf("told %v, want the refusal naming ENVOY_CONSUMER_NAMES=fixed", err)
	}
	// Each take-over that reads the store converted tells Converted, so two more refusals after the
	// one under way are two more attempts.
	seen := refusals.Load()
	rig.waitFor(30*time.Second, func() bool { return refusals.Load() > seen+2 }, func() string {
		return fmt.Sprintf("%d take-overs refused after the first %d, want 3", refusals.Load()-seen, seen)
	})
	requireNoDurableCreated(t, rig, spy)
}

// TestAFreshLegionStateIntakeCreatesNothingBeforeTheCutover: in the fresh mode the Legion state
// intake's take-over goes through Dispatch's selection store (the row dispatch/legion-state-events
// of intake_consumers), and before the cutover has written its sentinel the store refuses every
// call: the take-over stops before it creates anything and says so at ERROR, naming the durable.
// It creates neither the fixed legion-state-events nor any generation legion-state-events~<gen>,
// and two more attempts create nothing either.
func TestAFreshLegionStateIntakeCreatesNothingBeforeTheCutover(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	rig := newIntakeRig(t)
	spy := spyConsumerCreates(t, rig)
	registry := metrics.New()
	steps := registry.NewCounter(durableNamesTotal, "the fresh names' steps")
	startIntakeNamed(t, rig, delivery.IntakeNaming{Mode: consumernames.ModeFresh, Steps: steps})
	refused := func() bool {
		for _, record := range logtest.JSONLines(t, logs.String()) {
			message, _ := record["msg"].(string)
			if record["level"] == "ERROR" && record["name"] == bus.DispatchLegionStateDurable && strings.Contains(message, consumernames.ErrNoSentinel.Error()) {
				return true
			}
		}
		return false
	}
	rig.waitFor(30*time.Second, func() bool {
		return refused() || len(spy.of(bus.DispatchLegionStateDurable)) > 0
	}, func() string {
		return fmt.Sprintf("no ERROR names %s and %q, and nothing was created; logged:\n%s", bus.DispatchLegionStateDurable, consumernames.ErrNoSentinel, logs.String())
	})
	if created := spy.of(bus.DispatchLegionStateDurable); len(created) > 0 {
		t.Fatalf("the fresh Legion state intake created %v before the cutover", created)
	}
	// Each take-over the missing sentinel refuses counts one refused step, so two more refused
	// steps after the one under way are two more attempts.
	seen := refusedSteps(registry)
	rig.waitFor(30*time.Second, func() bool { return refusedSteps(registry) > seen+2 }, func() string {
		return fmt.Sprintf("%d refused steps after the first %d, want 3", refusedSteps(registry)-seen, seen)
	})
	requireNoDurableCreated(t, rig, spy)
}

// durableNamesTotal is the counter of the fresh names' steps, as cmd/dispatch names it.
const durableNamesTotal = "envoy_dispatch_durable_names_total"

// refusedSteps is how many steps of the Legion state intake's durable the counter of the fresh
// names' steps in registry (IntakeNaming.Steps, durableNamesTotal) holds as refused, whatever their
// operation.
func refusedSteps(registry *metrics.Registry) int64 {
	var refused int64
	for _, line := range strings.Split(string(registry.Text(durableNamesTotal)), "\n") {
		labels, value, ok := strings.Cut(line, "} ")
		if !ok || !strings.Contains(labels, `durable="`+bus.DispatchLegionStateDurable+`"`) || !strings.Contains(labels, `outcome="refused"`) {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err == nil {
			refused += n
		}
	}
	return refused
}

// startIntakeNamed runs the intake as cmd/dispatch does (StartIntake), its durable named by
// naming, on connections of the rig's NATS account, until the test ends.
func startIntakeNamed(t *testing.T, rig *intakeRig, naming delivery.IntakeNaming) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := StartIntake(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{testnats.URL(t)}, bus.WithName(name))
	}, rig.database.Pool, rig.leases, nil, StateReaders{}, naming)
	if err != nil {
		cancel()
		t.Fatalf("start the intake: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
}

// writeCutoverDone writes Dispatch's sentinel row with the cutover marker done, as the cutover's
// convert writes it.
func writeCutoverDone(t *testing.T, rig *intakeRig) {
	t.Helper()
	records, err := pgstore.New(consumernames.DispatchFamily, rig.database.Pool)
	if err != nil {
		t.Fatalf("make Dispatch's selection store: %v", err)
	}
	state := consumernames.StoreState{Family: consumernames.DispatchFamily, Cutover: consumernames.CutoverDone}
	if _, err := records.WriteSentinel(t.Context(), state, 0); err != nil {
		t.Fatalf("write the sentinel done: %v", err)
	}
}

// consumerCreates records the name of every consumer create a connection of the rig's account
// sends the stream, as the server is sent it ($JS.API.CONSUMER.CREATE.<stream>.<name>[.<filter>]).
type consumerCreates struct {
	mu    sync.Mutex
	names []string
}

// spyConsumerCreates subscribes the spy on the rig's publisher until the test ends.
func spyConsumerCreates(t *testing.T, rig *intakeRig) *consumerCreates {
	t.Helper()
	spy := &consumerCreates{}
	sub, err := rig.publisher.Conn.Subscribe("$JS.API.CONSUMER.CREATE."+bus.Stream+".>", func(msg *natsgo.Msg) {
		if tokens := strings.Split(msg.Subject, "."); len(tokens) > 5 {
			spy.mu.Lock()
			spy.names = append(spy.names, tokens[5])
			spy.mu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("spy on the consumer creates: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.publisher.Conn.Flush(); err != nil {
		t.Fatalf("flush the spy: %v", err)
	}
	return spy
}

// of are the names sent to a create that are durable's: its fixed name, or one of its
// generations, <durable>~<generation>.
func (s *consumerCreates) of(durable string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var of []string
	for _, name := range s.names {
		if name == durable || strings.HasPrefix(name, durable+"~") {
			of = append(of, name)
		}
	}
	return of
}

// requireNoDurableCreated fails t when a create of the intake's durable, fixed or fresh, was sent
// or the stream holds one; then it sends a create of its own and fails t unless the spy sees it:
// the control that the spy's empty answer is no blind spot.
func requireNoDurableCreated(t *testing.T, rig *intakeRig, spy *consumerCreates) {
	t.Helper()
	durable := bus.DispatchLegionStateDurable
	if created := spy.of(durable); len(created) > 0 {
		t.Fatalf("a later take-over created %v", created)
	}
	if _, err := rig.publisher.JS().ConsumerInfo(bus.Stream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the stream holds %s: %v", durable, err)
	}
	for name := range rig.publisher.JS().ConsumerNames(bus.Stream) {
		if name == durable || strings.HasPrefix(name, durable+"~") {
			t.Fatalf("the stream holds %s", name)
		}
	}
	control := "control-" + durable
	if _, err := rig.publisher.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: control, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the control consumer: %v", err)
	}
	rig.waitFor(10*time.Second, func() bool {
		spy.mu.Lock()
		defer spy.mu.Unlock()
		return slices.Contains(spy.names, control)
	}, func() string { return "the spy never saw the control consumer's create" })
}
