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
	hostSeed, hostKey := testnats.User(t)
	fixtureSeed, fixtureKey := testnats.User(t)
	sessionGrant, err := natsgrant.Session("access-session")
	require.NoError(t, err)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener("access-listener"))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch("access-dispatch"))},
		testnats.GrantedUser{Public: sessionKey, Grant: streamNamesServerGrant(sessionGrant)},
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.Host("access-host"))},
		testnats.GrantedUser{Public: fixtureKey, Grant: testnats.ListenerGrant(t, "access-fixture")},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	dispatch := privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch")
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), dispatch, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: request.Credential != nil && request.Credential.Person == "alice@example.com", Settled: true}, nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, dispatch.Connection().Flush())
	for _, reporter := range []struct{ name, seed string }{{"listener", listenerSeed}, {"static-listener-fixture", fixtureSeed}} {
		listener := privateProjectsClient(t, server.URL(), reporter.seed, reporter.name)
		answer, err := bus.NewDispatchSessionAccess(listener).Request(testnats.Context(t), bus.DispatchSessionAccessRequest{Session: "access-session", Credential: &listenerwire.SessionCredential{Person: "alice@example.com"}})
		require.NoError(t, err, reporter.name)
		require.True(t, answer.Allowed, reporter.name)
	}
	intruder, refusals := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	require.NoError(t, intruder.Publish(bus.DispatchSessionAccessSubject, []byte(`{"session":"forged"}`)))
	require.NoError(t, intruder.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the session's denied report", refusals), "Permissions Violation")
	listenerConn, listenerRefusals := streamNamesConnection(t, server.URL(), listenerSeed, "forged-answer")
	require.NoError(t, listenerConn.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
	require.NoError(t, listenerConn.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the listener's denied answer", listenerRefusals), "Permissions Violation")
	host, hostRefusals := streamNamesConnection(t, server.URL(), hostSeed, "host")
	for _, outsider := range []struct {
		name     string
		conn     *natsgo.Conn
		refusals <-chan error
	}{{"session", intruder, refusals}, {"host", host, hostRefusals}} {
		refused := func(what string) {
			t.Helper()
			require.NoError(t, outsider.conn.Flush())
			denied := testwait.Receive(t, "the "+outsider.name+"'s denied "+what, outsider.refusals)
			require.ErrorContains(t, denied, "Permissions Violation")
			require.ErrorContains(t, denied, bus.DispatchSessionAccessReplyPrefix)
		}
		require.NoError(t, outsider.conn.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
		refused("answer")
		_, err := outsider.conn.SubscribeSync(bus.DispatchSessionAccessReplyPrefix + ">")
		require.NoError(t, err)
		refused("subscription")
	}
}
