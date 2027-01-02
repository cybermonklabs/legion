package delivery

import (
	"maps"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A build that used nats.go's legacy client made the delivery durable, acknowledged some of its
// messages, gave one back unacknowledged and left others waiting. The intake goes on from there: it
// handles each message that was not acknowledged once, and none that was.
func TestAnIntakeGoesOnWhereTheDurableOfALegacyClientStood(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		delivered, open int
		kept            bool
	}{
		{name: "a durable the take-over makes again at its floor", delivered: 3, open: 3},
		{name: "a durable the take-over keeps", delivered: 6, open: 1, kept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			natsURL := testnats.URL(t)
			publisher := intakeTestClient(t)

			old := testnats.Connect(t, natsURL)
			legacy, err := old.JetStream()
			if err != nil {
				t.Fatalf("open the legacy client: %v", err)
			}
			config := natsgo.ConsumerConfig{
				Durable:        consumernames.DispatchDeliveryDurable,
				DeliverSubject: old.NewInbox(),
				FilterSubjects: githubIntakeSubjects,
				DeliverPolicy:  natsgo.DeliverNewPolicy,
				AckPolicy:      natsgo.AckExplicitPolicy,
				AckWait:        tuningFor(t).ackWait(),
				MaxAckPending:  intakeMaxAckPending,
				Metadata:       consumerGenerationMetadata(),
			}
			delivered, err := old.SubscribeSync(config.DeliverSubject)
			if err != nil {
				t.Fatalf("subscribe to the durable's deliveries: %v", err)
			}
			made, err := legacy.AddConsumer(testnatsstream.NotificationsStream, &config)
			if err != nil {
				t.Fatalf("make the durable with the legacy client: %v", err)
			}

			want := map[int]int{}
			stored := map[int]uint64{}
			publish := func(through int) {
				t.Helper()
				for number := len(stored) + 1; number <= through; number++ {
					stored[number] = publishMergedPullRequest(t, publisher, number)
					want[number] = 1
				}
			}
			publish(row.delivered)
			var open *natsgo.Msg
			for number := 1; number <= row.delivered; number++ {
				msg, err := delivered.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("delivery %d of the durable: %v", number, err)
				}
				if number == row.open {
					open = msg
					continue
				}
				if err := msg.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
					t.Fatalf("acknowledge delivery %d: %v", number, err)
				}
				want[number] = 0
			}
			if err := delivered.Unsubscribe(); err != nil {
				t.Fatalf("end the old build's subscription: %v", err)
			}
			waitFor(t, func() bool { return !deliveryDurable(t, publisher).PushBound }, func() string {
				return "the durable kept the old build's subscription: " + consumerState(publisher)
			})
			if err := open.Nak(); err != nil {
				t.Fatalf("give delivery %d back: %v", row.open, err)
			}
			publish(row.delivered + 2)
			before := deliveryDurable(t, publisher)
			if before.Delivered.Stream != stored[row.delivered] || before.NumAckPending != 1 || before.NumPending != 2 {
				t.Fatalf("control: the durable of the old build stands at %s, want %d delivered, one unacknowledged and two waiting", consumerState(publisher), stored[row.delivered])
			}

			process := startIntakeProcess(t, pool, natsURL, nil)
			taken := awaitPushBound(t, publisher, config.DeliverSubject, "the intake never took the durable over")
			publish(row.delivered + 4)
			awaitEverythingAcknowledged(t, publisher)

			if kept := taken.Created.Equal(made.Created); kept != row.kept {
				t.Errorf("the take-over kept the durable = %t, want %t", kept, row.kept)
			}
			if got := fetchesOf(process, pullRequests(len(stored))); !maps.Equal(got, want) {
				t.Errorf("the intake handled each pull request this many times: %v, want %v", got, want)
			}
		})
	}
}
