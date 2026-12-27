package delivery

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryPushIntakeUsesItsConnectionsInboxAndKeepsAnOldDurable(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: envoybus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	previous, err := publishertest.Dial([]string{hub.AdminURL})
	require.NoError(t, err)
	t.Cleanup(func() { publishertest.Close(t, previous) })
	environment := testnats.SeedOnly(seed)
	client, err := publishertest.Dial([]string{hub.URL()}, publishertest.WithName(t.Name()), publishertest.WithEnvironment(environment), publishertest.WithInboxPrefix(prefix))
	require.NoError(t, err)
	t.Cleanup(func() { publishertest.Close(t, client) })
	legionConfig := func(*intakeTuning) envoybus.ConsumerConfig {
		return envoybus.ConsumerConfig{Durable: envoybus.DispatchLegionStateDurable, AckPolicy: envoybus.AckExplicitPolicy}
	}
	for _, row := range []struct {
		label      string
		factory    func(*intakeTuning) envoybus.ConsumerConfig
		consumer   *envoybus.PushConsumer
		generation string
	}{
		{label: "delivery", factory: deliveryConsumerConfig, consumer: client.DeliveryConsumer()},
		{label: "jobs", factory: jobConsumerConfig, consumer: client.JobConsumer()},
		{label: "legion", factory: legionConfig, consumer: client.LegionStateConsumer()},
		{label: "newer", factory: deliveryConsumerConfig, consumer: client.DeliveryConsumer(), generation: strconv.Itoa(consumerConfigGeneration + 1)},
	} {
		name := row.factory(tuningFor(t)).Durable
		t.Run(row.label, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			config := row.factory(tuningFor(t))
			config.FilterSubject = "notifications.proof." + row.label
			config.FilterSubjects = nil
			config.DeliverPolicy, config.DeliverSubject, config.MaxAckPending = envoybus.DeliverAllPolicy, admin.NewInbox(), 64
			deployed := config
			if row.generation != "" {
				deployed.Metadata = map[string]string{consumerGenerationKey: row.generation}
			}
			info, err := publishertest.AddConsumer(previous, deployed)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, publishertest.DeleteConsumer(previous, name)) })
			old, err := js.SubscribeSync(config.FilterSubject, nats.Bind(envoybus.Stream, name), nats.ManualAck())
			require.NoError(t, err)
			for i := range 8 {
				_, err = js.Publish(config.FilterSubject, []byte(strconv.Itoa(i)))
				require.NoError(t, err)
			}
			var pending []*nats.Msg
			for i := range 8 {
				msg, err := old.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				if i == 0 {
					require.NoError(t, msg.AckSync())
				} else {
					pending = append(pending, msg)
				}
			}
			require.NoError(t, old.Unsubscribe())
			before, err := publishertest.ConsumerInfo(previous, name)
			require.NoError(t, err)
			require.Equal(t, uint64(1), before.AckFloor.Consumer)
			received := make(chan string, 8)
			d := newHeldDurable(tuningFor(t), client, row.consumer, deliveryTestLeases(t, pool), func(*intakeTuning) envoybus.ConsumerConfig { return config },
				func(*envoybus.DurableMessage) (string, *contracts.Envelope, bool) { return "proof", nil, true },
				func(delivery *intakeDelivery, message intakeMessage) {
					received <- string(message.msg.Data)
					delivery.acknowledge(message.msg)
				})
			d.takeHold(ctx)
			require.True(t, d.holds())
			defer d.stop(context.Background())
			d.takeOver(ctx)
			after, err := publishertest.ConsumerInfo(previous, name)
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(after.Config.DeliverSubject, prefix+"."), after.Config.DeliverSubject)
			require.Equal(t, info.Created, after.Created)
			require.Equal(t, deployed.Metadata[consumerGenerationKey], after.Config.Metadata[consumerGenerationKey])
			require.GreaterOrEqual(t, after.AckFloor.Stream, before.AckFloor.Stream)
			token, left, err := duty.HoldToken(ctx, deliveryTestLeases(t, pool), intakeHoldName(name))
			require.NoError(t, err)
			require.Positive(t, left)
			require.Equal(t, after.Config.DeliverSubject, parseIntakeHoldToken(token).subject)
			for _, msg := range pending {
				require.NoError(t, msg.Nak())
			}
			var delivered []string
			for range pending {
				delivered = append(delivered, testwait.Receive(t, "the unacknowledged copy", received))
			}
			require.ElementsMatch(t, []string{"1", "2", "3", "4", "5", "6", "7"}, delivered)
		})
	}
	control, err := publishertest.Dial([]string{hub.URL()}, publishertest.WithEnvironment(environment), publishertest.WithConnectInBackground())
	require.NoError(t, err)
	defer control.Close()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer cancel()
	_, err = control.NotificationStreamInfo(ctx)
	require.Error(t, err)
}
