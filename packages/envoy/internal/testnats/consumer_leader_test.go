//go:build unix

package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStepDownConsumerMovesItsLeader(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	conn := Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "MOVE", Subjects: []string{"move"}, Replicas: 3}, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	_, err = js.AddConsumer("MOVE", &nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy, Replicas: 3}, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	for range 3 {
		_, err := js.Publish("move", []byte("pending"), nats.Context(testwait.Context(t)))
		require.NoError(t, err)
	}
	sub, err := js.PullSubscribe("move", "reader", nats.Bind("MOVE", "reader"))
	require.NoError(t, err)
	messages, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Len(t, messages, 1)
	var before *nats.ConsumerInfo
	testwait.Eventually(t, "the consumer's leader and pending state", func() bool {
		before, err = js.ConsumerInfo("MOVE", "reader", nats.Context(testwait.Context(t)))
		return err == nil && before.Cluster != nil && before.Cluster.Leader != "" && before.NumPending == 2 && before.NumAckPending == 1
	})
	cluster.StepDownConsumer(t, conn, "MOVE", "reader")
	after, err := js.ConsumerInfo("MOVE", "reader", nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.NotEmpty(t, after.Cluster.Leader)
	require.NotEqual(t, before.Cluster.Leader, after.Cluster.Leader)
	require.Equal(t, before.NumPending, after.NumPending)
	require.Equal(t, before.NumAckPending, after.NumAckPending)
	messages, err = sub.Fetch(2, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Len(t, messages, 2)
	for _, message := range messages {
		require.Equal(t, []byte("pending"), message.Data)
	}
}
