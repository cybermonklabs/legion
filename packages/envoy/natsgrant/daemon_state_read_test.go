package natsgrant_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestScopedDaemonCannotOpenTheRetiredStateReadConsumer(t *testing.T) {
	t.Parallel()
	const (
		account     = "system:serviceaccount:example:daemon-acme"
		create      = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."
		pull        = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."
		ownName     = "legion-go-ACME-state-requests"
		peerName    = "legion-go-PEER-state-requests"
		ownSubject  = "notifications.dispatch.project.ACME.legion_state.requested"
		peerSubject = "notifications.dispatch.project.PEER.legion_state.requested"
	)
	protected, err := natsgrant.NewProtectedConsumers([]string{"ACME", "PEER"}, []string{"hub-a"})
	require.NoError(t, err)
	broad := natsgrant.Daemon()
	scoped, err := natsgrant.WithinProjects(broad, []string{"ACME"}, account)
	require.NoError(t, err)
	broadSeed, broadKey := testnats.User(t)
	scopedSeed, scopedKey := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: broadKey, Grant: intakeTestGrant(protected.Deny(broad, natsgrant.DaemonOwner()))},
		testnats.GrantedUser{Public: scopedKey, Grant: intakeTestGrant(protected.Deny(scoped, natsgrant.DaemonOwner()))},
	)
	ctx := testnats.Context(t)
	admin, err := jetstream.New(testnats.Connect(t, server.AdminURL))
	require.NoError(t, err)
	_, err = admin.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
	require.NoError(t, err)
	own := jetstream.ConsumerConfig{Durable: ownName, FilterSubject: ownSubject, AckPolicy: jetstream.AckExplicitPolicy}
	peer := jetstream.ConsumerConfig{Durable: peerName, FilterSubject: peerSubject, AckPolicy: jetstream.AckExplicitPolicy}

	broadConn, _ := intakeSeedConnection(t, server.URL(), broadSeed)
	broadJS, err := jetstream.New(broadConn)
	require.NoError(t, err)
	_, err = broadJS.CreateConsumer(ctx, bus.Stream, peer)
	require.NoError(t, err)
	_, err = admin.Publish(ctx, peerSubject, []byte("broad grant control"))
	require.NoError(t, err)
	m := protectedServerPull(t, broadConn, peerName)
	require.Equal(t, peerSubject, m.Subject)
	protectedServerAck(t, broadConn, m)
	_, err = admin.Publish(ctx, peerSubject, []byte("kept for the foreign pull control"))
	require.NoError(t, err)

	scopedConn, denied := intakeSeedConnection(t, server.URL(), scopedSeed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
	wrongFilter := own
	wrongFilter.FilterSubject = peerSubject
	for _, row := range []struct {
		subject string
		config  jetstream.ConsumerConfig
	}{
		{create + peerName + "." + peerSubject, peer},
		{create + ownName + "." + peerSubject, wrongFilter},
		{create + ownName, own},
		{create + ownName + "." + ownSubject, own},
	} {
		protectedServerRefused(t, scopedConn, denied, row.subject, map[string]any{"stream_name": bus.Stream, "config": row.config})
	}
	protectedServerRefused(t, scopedConn, denied, pull+peerName, map[string]any{"batch": 1, "no_wait": true})
	m = protectedServerPull(t, broadConn, peerName)
	require.Equal(t, "kept for the foreign pull control", string(m.Data))
	protectedServerAck(t, broadConn, m)

	scopedJS, err := jetstream.New(scopedConn)
	require.NoError(t, err)
	const wake = "notifications.legion.acme.wake"
	consumer, err := scopedJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: "legion-go-ACME-wake-project", FilterSubject: wake, AckPolicy: jetstream.AckExplicitPolicy,
	})
	require.NoError(t, err)
	_, err = admin.Publish(ctx, wake, []byte("supported wake grant"))
	require.NoError(t, err)
	msg, err := consumer.Next(jetstream.FetchMaxWait(10 * time.Second))
	require.NoError(t, err)
	require.Equal(t, wake, msg.Subject())
	require.NoError(t, msg.DoubleAck(ctx))
}
