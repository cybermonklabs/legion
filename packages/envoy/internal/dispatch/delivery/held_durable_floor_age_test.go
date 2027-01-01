package delivery

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const floorAgeGauge = "dispatch_delivery_ack_floor_age_seconds"

// waitingDurable creates the delivery durable on the stream, then stores a message of a subject
// outside the durable's filters and, at least two seconds later by the stream's clock, a GitHub
// message the durable takes. The durable delivers that message to a subscription that never
// acknowledges it, so its ack floor stands just below the other subject's message. It returns a
// heldDurable that reads through reader and holds that subscription, and the durable's config.
func waitingDurable(t *testing.T, client, reader *bus.Client, age time.Duration) (*heldDurable, natsgo.ConsumerConfig) {
	t.Helper()
	config := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	foreign, err := client.JS().Publish(bus.DispatchTopicPrefix+"floor.probe", []byte(`{}`))
	if err != nil {
		t.Fatalf("publish a message of a subject outside the durable's filters: %v", err)
	}
	foreignAt := storedAt(t, client, foreign.Sequence)
	testwait.Eventually(t, "two seconds to pass since the stream stored the message of another subject", func() bool {
		return time.Since(foreignAt) >= 2*time.Second
	})
	subject := contracts.GithubSubject("acme", "widgets", "pr")
	waiting, err := client.JS().Publish(subject, []byte(`{}`))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	waitingAt := storedAt(t, client, waiting.Sequence)
	if gap := waitingAt.Sub(foreignAt); gap < 2*time.Second {
		t.Fatalf("control: the stream stored the message the durable waits on %s after the other subject's, want at least 2s", gap)
	}
	subscription, err := client.Conn.SubscribeSync(config.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe to the durable's deliveries: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	info := testwait.Until(t, "the durable to deliver the message it then waits on", func() (*natsgo.ConsumerInfo, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, config.Durable)
		return info, err == nil && info.NumAckPending == 1
	})
	if info.AckFloor.Stream+1 != foreign.Sequence {
		t.Fatalf("control: the durable's ack floor stands at %d, want it just below the other subject's message %d, so that the sequence after the floor is not the message the durable waits on",
			info.AckFloor.Stream, foreign.Sequence)
	}
	pool, ctx := deliveryTestPool(t)
	held := newHeldDurable(tuningFor(t), reader, deliveryTestLeases(t, pool), func(*intakeTuning) natsgo.ConsumerConfig { return config }, nil, nil)
	if age > 0 {
		held.holdClock = clocktest.New(waitingAt.Add(age))
	}
	if held.takeHold(ctx); !held.holds() {
		t.Fatal("take the hold for the waiting durable")
	}
	t.Cleanup(func() {
		release, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
		defer cancel()
		if err := held.hold.Release(release); err != nil {
			t.Errorf("release the waiting durable's hold: %v", err)
		}
	})
	held.subject = config.DeliverSubject
	held.recorded.subject = config.DeliverSubject
	return &held, config
}

// The floor-age gauge of a held durable reads the time since the stream stored the oldest message
// the durable waits on, from the first check of a subscription: a durable this process has just
// taken over reports the age of the message its floor holds, not 0 and not the time since the
// take-over. The message after the floor in the stream is of another subject and was stored two
// seconds before the one the durable waits on, so a read of the sequence after the floor would add
// those two seconds.
//
// Fails at 12dce21d, where the first check of a subscription reads 0: the age counts from the first
// check that saw a message wait.
func TestTheAckFloorAgeOfANewSubscriptionIsTheStreamAgeOfTheMessageItsDurableWaitsOn(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	d, config := waitingDurable(t, client, client, 90*time.Second)

	d.check(testwait.Context(t))
	if d.subject != config.DeliverSubject {
		t.Fatalf("control: the check let go of the subscription the durable delivers to: %q, want %q", d.subject, config.DeliverSubject)
	}
	if got := registryValue(registry, floorAgeGauge, `name="`+config.Durable+`"`); got != "90" {
		t.Fatalf("the first check of the subscription reads a floor age of %q, want 90, the seconds since the stream stored the message the durable waits on:\n%s",
			got, registry.Text(floorAgeGauge))
	}
}

// A check of a held durable that cannot read the age of its floor gives no sample, so the gauge
// shows no series for the durable rather than the sample of the check before: when the read of the
// message the durable waits on finds no message, and when the read of the durable itself fails.
//
// Fails at 12dce21d, where a check reads no message, so it still sets the time counted from the
// first check that saw the message wait, and where a check whose read of the durable fails keeps
// the last sample.
func TestACheckOfAHeldDurableThatCannotReadItsFloorAgeGivesNoSample(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	reader, err := bus.Connect([]string{reads.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	closeReader := sync.OnceFunc(func() { bustest.Close(t, reader) })
	t.Cleanup(closeReader)
	d, config := waitingDurable(t, client, reader, 0)
	ctx := testwait.Context(t)
	sample := func() string { return registryValue(registry, floorAgeGauge, `name="`+config.Durable+`"`) }

	d.check(ctx)
	if got := sample(); got == "" {
		t.Fatalf("control: a check that read the durable and the message it waits on gave no floor age:\n%s", registry.Text(floorAgeGauge))
	}
	reads.Fail(bustest.SequenceRead, "", -1)
	for _, filter := range config.FilterSubjects {
		reads.Fail(bustest.NextRead, filter, -1)
	}
	d.check(ctx)
	if got := sample(); got != "" {
		t.Fatalf("after a check whose read of the message the durable waits on found none, the floor age reads %q, want no sample", got)
	}
	reads.Heal()
	d.check(ctx)
	if got := sample(); got == "" {
		t.Fatalf("control: once the message reads again, a check gave no floor age:\n%s", registry.Text(floorAgeGauge))
	}
	closeReader()
	d.check(ctx)
	if d.subject != config.DeliverSubject {
		t.Fatalf("control: the check let go of the subscription after a failed read of the durable: %q, want %q", d.subject, config.DeliverSubject)
	}
	if got := sample(); got != "" {
		t.Fatalf("after a check whose read of the durable failed, the floor age reads %q, want no sample", got)
	}
}

// A check of a held durable that finds the durable delivering to another subscription than the one
// this process holds lets go of its subscription and drops the durable's floor-age series: this
// process no longer delivers the durable, so the sample of a check before names a wait it no longer
// reads.
//
// Fails at 12dce21d, where such a check lets go of the subscription and leaves the sample of the
// check before.
func TestACheckOfAHeldDurableThatDeliversToAnotherSubscriptionGivesNoSample(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	config := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	d := newHeldDurable(tuningFor(t), client, nil, deliveryConsumerConfig, nil, nil)
	d.subject = "_INBOX.another-process"
	sample := func() string { return registryValue(registry, floorAgeGauge, `name="`+config.Durable+`"`) }
	d.tuning.metrics.ackFloorAge(d.name, time.Minute)
	if got := sample(); got != "60" {
		t.Fatalf("control: before the check the floor age reads %q, want the 60 set", got)
	}
	d.check(testwait.Context(t))
	if d.subject != "" {
		t.Fatalf("control: the check kept the subscription %q, which the durable does not deliver to", d.subject)
	}
	if got := sample(); got != "" {
		t.Fatalf("after a check that found the durable delivering to another subscription, the floor age reads %q, want no sample", got)
	}
}

// storedAt is the time the stream stored its message seq.
func storedAt(t *testing.T, client *bus.Client, seq uint64) time.Time {
	t.Helper()
	stored, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read message %d of the stream: %v", seq, err)
	}
	return stored.Time
}

// registryValue is the value registry shows for the series of metric name whose labels hold each of
// labels, or "" where it shows none.
func registryValue(registry *metrics.Registry, name string, labels ...string) string {
	for _, line := range strings.Split(string(registry.Text(name)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[0], name) {
			continue
		}
		matches := true
		for _, label := range labels {
			matches = matches && strings.Contains(fields[0], label)
		}
		if matches {
			return fields[1]
		}
	}
	return ""
}
