package delivery

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func olderBuildsJobConsumer() natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchJobDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  "notifications.github.*.*.job.>",
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        30 * time.Second,
		MaxAckPending:  64,
	}
}

func makeJobConsumer(t *testing.T, client *envoybustest.Client) {
	t.Helper()
	config := olderBuildsJobConsumer()
	if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &config); err != nil {
		t.Fatalf("make the job consumer as an older build does: %v", err)
	}
}

func TestAPassDeletesTheJobConsumerNobodyHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs, logger := captureTestLogs(t)
	client := intakeTestClient(t)
	leases := deliveryTestLeases(t, pool)
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).RetireJobConsumer(client)
	reconcile.log = logger

	exists := func(t *testing.T) bool {
		t.Helper()
		_, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchJobDurable)
		if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("read the job consumer: %v", err)
		}
		return err == nil
	}
	pass := func(t *testing.T, wantLevels ...string) {
		t.Helper()
		before := len(logs())
		reconcile.runOnce(ctx)
		var levels []string
		for _, record := range logs()[before:] {
			if record["name"] == consumernames.DispatchJobDurable {
				levels = append(levels, record["level"].(string))
			}
		}
		if !slices.Equal(levels, wantLevels) {
			t.Errorf("the pass wrote lines of the levels %v about the job consumer, want %v", levels, wantLevels)
		}
	}
	hold := func(t *testing.T) *duty.Hold {
		t.Helper()
		held, err := duty.TryHold(ctx, leases, intakeHoldName(consumernames.DispatchJobDurable), uuid.New(),
			duty.HoldOptions{TTL: time.Hour, Renew: 30 * time.Minute, Margin: intakeHoldMargin, Logger: logger})
		if err != nil || held == nil {
			t.Fatalf("take the job consumer's hold as an older build does = %v, %v", held, err)
		}
		return held
	}

	t.Run("held", func(t *testing.T) {
		makeJobConsumer(t, client)
		held := hold(t)
		pass(t)
		if !exists(t) {
			t.Error("the pass deleted the job consumer that a process holds")
		}
		if err := held.Release(ctx); err != nil {
			t.Fatalf("release the hold: %v", err)
		}
	})
	t.Run("not held", func(t *testing.T) {
		makeJobConsumer(t, client)
		if err := hold(t).Lapse(ctx); err != nil {
			t.Fatalf("lapse the hold: %v", err)
		}
		pass(t, "INFO")
		if exists(t) {
			t.Error("the pass left the job consumer whose hold had lapsed")
		}
	})
	t.Run("already gone", func(t *testing.T) {
		if exists(t) {
			t.Fatal("the job consumer is there before the pass")
		}
		pass(t)
	})
	t.Run("made again after a deletion", func(t *testing.T) {
		makeJobConsumer(t, client)
		pass(t, "INFO")
		makeJobConsumer(t, client)
		pass(t, "INFO")
		if exists(t) {
			t.Error("the next pass left the job consumer that was made again")
		}
	})
	t.Run("a deletion that fails is tried again", func(t *testing.T) {
		makeJobConsumer(t, client)
		closed, err := envoybustest.Connect([]string{testnats.URL(t)})
		if err != nil {
			t.Fatalf("connect the client that the test closes: %v", err)
		}
		closed.Close()
		step := reconcile.jobConsumer
		step.nats = closed
		pass(t, "WARN")
		step.nats = client
		pass(t, "INFO")
		if exists(t) {
			t.Error("the pass after the failed one left the job consumer")
		}
	})
}

func TestTheStartedIntakesLeaveNoJobConsumer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	client := intakeTestClient(t)
	github := newFakeGitHub(t).newTestClient()
	makeJobConsumer(t, client)

	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuningFor(t), IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     github,
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	awaitBoundDurable(t, client)
	NewReconcile(pool, github, events.NewBroker(), NewAttributor()).RetireJobConsumer(client).runOnce(ctx)

	var consumers []string
	for name := range client.JS().ConsumerNames(testnatsstream.NotificationsStream, natsgo.Context(testnats.Context(t))) {
		consumers = append(consumers, name)
	}
	if !slices.Contains(consumers, consumernames.DispatchDeliveryDurable) || slices.Contains(consumers, consumernames.DispatchJobDurable) {
		t.Errorf("the stream lists the consumers %v, want %s and not %s", consumers, consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable)
	}
}
