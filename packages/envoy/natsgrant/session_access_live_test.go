//go:build unix

package natsgrant_test

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestOnlyListenerAccountsCanReportSessionUseAndOnlyDispatchCanAnswer(t *testing.T) {
	t.Parallel()
	listenerSeed, listenerKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	edgeSeed, edgeKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	sessionGrant, err := natsgrant.Session("access-session")
	require.NoError(t, err)
	edgeGrant, err := natsgrant.Edge("access-edge", []string{"PRIV"})
	require.NoError(t, err)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener("access-listener"))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch("access-dispatch"))},
		testnats.GrantedUser{Public: sessionKey, Grant: streamNamesServerGrant(sessionGrant)},
		testnats.GrantedUser{Public: edgeKey, Grant: streamNamesServerGrant(edgeGrant)},
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.Host("access-host"))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	listener := privateProjectsClient(t, server.URL(), listenerSeed, "listener")
	dispatch := privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch")
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), dispatch, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: request.Credential != nil && request.Credential.Person == "alice@example.com", Settled: true}, nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, dispatch.Connection().Flush())
	answer, err := bus.NewDispatchSessionAccess(listener).Request(testnats.Context(t), bus.DispatchSessionAccessRequest{Session: "access-session", Credential: &listenerwire.SessionCredential{Person: "alice@example.com"}})
	require.NoError(t, err)
	require.True(t, answer.Allowed)
	intruder, refusals := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	require.NoError(t, intruder.Publish(bus.DispatchSessionAccessSubject, []byte(`{"session":"forged"}`)))
	require.NoError(t, intruder.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the session's denied report", refusals), "Permissions Violation")
	listenerConn, listenerRefusals := streamNamesConnection(t, server.URL(), listenerSeed, "forged-answer")
	require.NoError(t, listenerConn.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
	require.NoError(t, listenerConn.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the listener's denied answer", listenerRefusals), "Permissions Violation")
	require.NoError(t, intruder.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
	require.NoError(t, intruder.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the session's denied answer", refusals), "Permissions Violation")

	edge, edgeRefusals := streamNamesConnection(t, server.URL(), edgeSeed, "edge")
	host, hostRefusals := streamNamesConnection(t, server.URL(), hostSeed, "host")
	var statusSubscriptions [4]*natsgo.Subscription
	for i, receiver := range []struct {
		name string
		conn *natsgo.Conn
	}{
		{"listener", listenerConn},
		{"edge", edge},
		{"dispatch", dispatch.Connection()},
		{"host", host},
	} {
		sub, err := receiver.conn.SubscribeSync(bus.DispatchSessionAccessStatusSubject)
		require.NoError(t, err, "%s subscribes to status", receiver.name)
		require.NoError(t, receiver.conn.Flush())
		statusSubscriptions[i] = sub
	}
	marker := []byte("session-access-status-control")
	require.NoError(t, dispatch.Connection().Publish(bus.DispatchSessionAccessStatusSubject, marker))
	require.NoError(t, dispatch.Connection().Flush())
	for _, sub := range statusSubscriptions {
		msg, err := sub.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err, "%s receives Dispatch status", sub.Subject)
		require.Equal(t, bus.DispatchSessionAccessStatusSubject, msg.Subject)
		require.Equal(t, marker, msg.Data)
	}
	for _, publisher := range []struct {
		name     string
		conn     *natsgo.Conn
		refusals <-chan error
	}{
		{"listener", listenerConn, listenerRefusals},
		{"edge", edge, edgeRefusals},
		{"session", intruder, refusals},
		{"host", host, hostRefusals},
	} {
		t.Run(publisher.name+" cannot publish status", func(t *testing.T) {
			require.NoError(t, publisher.conn.Publish(bus.DispatchSessionAccessStatusSubject, marker))
			require.NoError(t, publisher.conn.Flush())
			denied := testwait.Receive(t, "the denied status publication", publisher.refusals)
			require.ErrorContains(t, denied, "Permissions Violation")
			require.ErrorContains(t, denied, bus.DispatchSessionAccessStatusSubject)
		})
	}
	_, err = intruder.SubscribeSync(bus.DispatchSessionAccessStatusSubject)
	require.NoError(t, err)
	require.NoError(t, intruder.Flush())
	denied := testwait.Receive(t, "the session's denied status subscription", refusals)
	require.ErrorContains(t, denied, "Permissions Violation")
	require.ErrorContains(t, denied, bus.DispatchSessionAccessStatusSubject)
}
