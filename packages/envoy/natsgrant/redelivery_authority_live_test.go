//go:build unix

package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestWebhookRedeliveryControlIsPrivateToTheClusterAndDispatch(t *testing.T) {
	t.Parallel()
	const subject = "dispatch.webhook-redelivery.v1"
	const queue = "dispatch-webhook-redelivery"
	const reply = "_INBOX_envoy._webhook_redelivery.control"
	const replyGrant = "_INBOX_envoy._webhook_redelivery.>"
	listenerGrant := natsgrant.WebhookListener("redelivery-listener", storeWords)
	for name, grant := range map[string]natsgrant.Permissions{
		"listener":      natsgrant.Listener("redelivery-plain-listener", storeWords),
		"listener host": natsgrant.ListenerHost("redelivery-listener-host", storeWords),
	} {
		require.False(t, admits(grant.Publish, subject), "%s may ask Dispatch about redelivery", name)
		require.False(t, admits(grant.Subscribe, reply), "%s may read Dispatch's redelivery reply", name)
	}
	dispatchGrant := natsgrant.Dispatch("redelivery-dispatch", storeWords)
	require.Contains(t, listenerGrant.Publish, subject, "the cluster listener must be able to ask for permission before it calls GitHub")
	require.Contains(t, listenerGrant.Subscribe, replyGrant, "the listener must be able to receive Dispatch's answer")
	webhookHost := natsgrant.WebhookListenerHost("redelivery-webhook-listener-host", storeWords)
	require.Contains(t, webhookHost.Publish, subject)
	require.Contains(t, webhookHost.Subscribe, replyGrant)
	require.Contains(t, dispatchGrant.Subscribe, subject+" "+queue, "Dispatch replicas must share requests")
	require.Contains(t, dispatchGrant.Publish, replyGrant, "Dispatch must be able to answer")

	sessionGrant, err := natsgrant.Session("redelivery-session")
	require.NoError(t, err)
	seeds := make(map[string]string)
	var users []testnats.GrantedUser
	add := func(name string, grant natsgrant.Permissions) {
		seed, key := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: key, Grant: streamNamesServerGrant(grant)})
	}
	add("cluster listener", listenerGrant)
	add("Dispatch", dispatchGrant)
	add("listener", natsgrant.Listener("redelivery-plain-listener", storeWords))
	add("listener host", natsgrant.ListenerHost("redelivery-listener-host", storeWords))
	add("session", sessionGrant)
	add("host", natsgrant.Host("redelivery-host"))
	add("edge listener", edge(t, "redelivery-edge", "PRIV"))
	server := testnats.StartGranted(t, users...)
	listener, listenerRefusals := streamNamesConnection(t, server.URL(), seeds["cluster listener"], "cluster listener")
	dispatch, _ := streamNamesConnection(t, server.URL(), seeds["Dispatch"], "Dispatch")
	asks, err := dispatch.QueueSubscribeSync(subject, queue)
	require.NoError(t, err)
	require.NoError(t, dispatch.Flush())
	answers, err := listener.SubscribeSync(reply)
	require.NoError(t, err)
	require.NoError(t, listener.Flush())
	require.NoError(t, listener.PublishRequest(subject, reply, []byte("request")))
	ask, err := asks.NextMsgWithContext(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, "request", string(ask.Data))
	require.NoError(t, ask.Respond([]byte("answer")))
	answer, err := answers.NextMsgWithContext(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, "answer", string(answer.Data))

	require.NoError(t, listener.Publish(reply, []byte("forged answer")))
	require.NoError(t, listener.Flush())
	require.ErrorContains(t, testwait.Receive(t, "refusal of a listener's forged answer", listenerRefusals), reply)
	for _, name := range []string{"listener", "listener host", "session", "host", "edge listener"} {
		conn, refusals := streamNamesConnection(t, server.URL(), seeds[name], name)
		denied := func(what, address string) {
			t.Helper()
			require.NoError(t, conn.Flush())
			err := testwait.Receive(t, "refusal of a "+name+" attempting "+what, refusals)
			require.ErrorContains(t, err, "Permissions Violation")
			require.ErrorContains(t, err, address)
		}
		require.NoError(t, conn.PublishRequest(subject, reply, []byte("forged request")))
		denied("a request", subject)
		require.NoError(t, conn.Publish(reply, []byte("forged answer")))
		denied("an answer", reply)
		_, err := conn.SubscribeSync(replyGrant)
		require.NoError(t, err)
		denied("a subscription for answers", replyGrant)
	}
}
