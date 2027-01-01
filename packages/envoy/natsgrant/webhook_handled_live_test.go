package natsgrant_test

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestOnlyTheWebhookListenerCanRecordHandledWebhooks(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_webhook_handled"
	const record = "github.e9f0c2"
	webhookSeed, webhookPublic := testnats.User(t)
	sessionSeed, sessionPublic := testnats.User(t)
	session, err := natsgrant.Session("ses_example")
	require.NoError(t, err)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: webhookPublic, Grant: streamNamesServerGrant(natsgrant.WebhookListener("queue-listener", nil))},
		testnats.GrantedUser{Public: sessionPublic, Grant: streamNamesServerGrant(session)})
	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = adminJS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, TTL: 72 * time.Hour})
	require.NoError(t, err)

	webhookConn, err := testnats.ConnectSeed(t, server.URL(), webhookSeed)
	require.NoError(t, err)
	webhookJS, err := webhookConn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(t.Context(), webhookConn, webhookJS, bucket)
	require.NoError(t, err)
	_, err = kv.UpdateWithin(t.Context(), record, []byte("handled"), 0)
	require.NoError(t, err)
	entry, err := kv.GetFromLeader(t.Context(), record)
	require.NoError(t, err)
	require.Equal(t, "handled", string(entry.Value()))

	refused := make(chan error, 1)
	sessionConn, err := testnats.ConnectSeed(t, server.URL(), sessionSeed, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		select {
		case refused <- err:
		default:
		}
	}))
	require.NoError(t, err)
	subject := "$KV." + bucket + "." + record
	require.NoError(t, sessionConn.Publish(subject, []byte("changed")))
	wantRefusal, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	select {
	case err := <-refused:
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.ErrorContains(t, err, subject)
	case <-wantRefusal.Done():
		t.Fatalf("the hub did not refuse the session write to %s", subject)
	}
	entry, err = kv.GetFromLeader(t.Context(), record)
	require.NoError(t, err)
	require.Equal(t, "handled", string(entry.Value()))
}
