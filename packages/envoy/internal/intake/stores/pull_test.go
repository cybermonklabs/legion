//go:build unix

package stores_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFetchPullReplicatedClusterHandlesEarly409BatchCompletedAndMaxBytes(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	_, err = js.AddStream(&natsgo.StreamConfig{
		Name:      "PULL_REPL",
		Subjects:  []string{"pull.repl.>"},
		Storage:   natsgo.FileStorage,
		Replicas:  3,
		Retention: natsgo.InterestPolicy,
	})
	require.NoError(t, err)
	testnats.AwaitSettledStream(t, js, "PULL_REPL")

	_, err = js.AddConsumer("PULL_REPL", &natsgo.ConsumerConfig{
		Durable:       "pull-repl-durable",
		FilterSubject: "pull.repl.>",
		AckPolicy:     natsgo.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxAckPending: 1000,
		Replicas:      3,
	})
	require.NoError(t, err)
	cluster.AwaitStream(t, "PULL_REPL", "pull.repl.probe")

	// Publish 5 full batches of small messages so every batch fulfills batch=32 with remaining
	// max_bytes, causing nats-server to send 409 Batch Completed ahead of Raft-replicated messages.
	const (
		batch    = 32
		batches  = 5
		total    = batch * batches
		maxBytes = 8 * (stores.LargestMessage + (8 << 10))
	)
	for i := range total {
		_, err := js.Publish(fmt.Sprintf("pull.repl.small.%04d", i), []byte(`{"ok":true}`))
		require.NoError(t, err)
	}
	seen := make(map[string]struct{}, total)
	for round := range batches {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		msgs, err := stores.FetchPull(ctx, conn, "PULL_REPL", "pull-repl-durable", batch, maxBytes)
		cancel()
		require.NoError(t, err, "replicated batch %d failed on early 409 Batch Completed", round)
		require.Len(t, msgs, batch, "replicated batch %d dropped messages behind early 409", round)
		for _, msg := range msgs {
			seen[msg.Subject] = struct{}{}
			require.NoError(t, msg.AckSync())
		}
	}
	require.Len(t, seen, total)

	// Publish 5 large messages and pull with a byte budget fitting only 2, so nats-server sends
	// 409 Message Size Exceeds MaxBytes (Nats-Pending-Msgs: 3) ahead of the 2 replicated deliveries.
	large := []byte(`{"pad":"` + strings.Repeat("x", 64<<10) + `"}`)
	for i := range 5 {
		_, err := js.Publish(fmt.Sprintf("pull.repl.large.%02d", i), large)
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	got, err := stores.FetchPull(ctx, conn, "PULL_REPL", "pull-repl-durable", 5, 160<<10)
	cancel()
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, msg := range got {
		require.NoError(t, msg.AckSync())
	}
	ctx, cancel = context.WithTimeout(testwait.Context(t), 5*time.Second)
	rest, err := stores.FetchPull(ctx, conn, "PULL_REPL", "pull-repl-durable", 5, 1<<20)
	cancel()
	require.NoError(t, err)
	require.Len(t, rest, 3)
	for _, msg := range rest {
		require.NoError(t, msg.AckSync())
	}
}

func TestFetchPullHonorsMaxBytesAndConsumerDeleted(t *testing.T) {
	t.Parallel()
	a := newAccount(t)
	payload := []byte(`{"pad":"` + strings.Repeat("x", 64<<10) + `"}`)
	for i := range 5 {
		d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("max-bytes-%02d", i), payload)
		msg, err := d.Message()
		require.NoError(t, err)
		_, err = a.js.PublishMsg(msg)
		require.NoError(t, err)
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	msgs, err := stores.FetchPull(ctx, a.conn, bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, 5, 160<<10)
	cancel()
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	for _, msg := range msgs {
		require.NoError(t, msg.AckSync())
	}

	ctx, cancel = context.WithTimeout(testwait.Context(t), 5*time.Second)
	rest, err := stores.FetchPull(ctx, a.conn, bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, 5, 1<<20)
	cancel()
	require.NoError(t, err)
	require.Len(t, rest, 3)
	for _, msg := range rest {
		require.NoError(t, msg.AckSync())
	}

	done := make(chan error, 1)
	waitCtx, waitCancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer waitCancel()
	go func() {
		_, err := stores.FetchPull(waitCtx, a.conn, bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable, 1, 1<<20)
		done <- err
	}()
	testwait.Until(t, "fetch to wait on durable", func() (int, bool) {
		info, err := a.js.ConsumerInfo(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable)
		if err != nil {
			return 0, false
		}
		return info.NumWaiting, info.NumWaiting == 1
	})
	require.NoError(t, a.js.DeleteConsumer(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable))
	require.ErrorIs(t, testwait.Receive(t, "deleted consumer error", done), natsgo.ErrConsumerDeleted)
}
