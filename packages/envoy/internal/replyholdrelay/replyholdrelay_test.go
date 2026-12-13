//go:build unix

package replyholdrelay_test

import (
	"net"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/replyholdrelay"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheReplyHoldRelayHoldsOnlyTheAnswerToItsPublish(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "HELD", Subjects: []string{"held.publish"}})
	require.NoError(t, err)
	relay, err := replyholdrelay.Start(t.Context(), net.JoinHostPort(testport.LoopbackIP().String(), "0"), uri, "held.publish")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, relay.Close()) })
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	answer, err := conn.SubscribeSync("held.answer")
	require.NoError(t, err)
	other, err := conn.SubscribeSync("other.traffic")
	require.NoError(t, err)
	require.NoError(t, conn.PublishRequest("held.publish", "held.answer", []byte("stored before its answer")))
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	testwait.Eventually(t, "the relay to hold the committed publish's answer", relay.Held)
	stored, err := js.GetMsg("HELD", 1, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Equal(t, []byte("stored before its answer"), stored.Data)
	pending, _, err := answer.Pending()
	require.NoError(t, err)
	require.Zero(t, pending)
	require.NoError(t, conn.Publish("other.traffic", []byte("still passes")))
	passing, err := other.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, []byte("still passes"), passing.Data)
	require.NoError(t, conn.PublishMsg(&nats.Msg{
		Subject: "other.traffic", Header: nats.Header{"Example": {"kept"}},
		Data: []byte("payload\r\nPING\r\nMSG not.a.frame"),
	}))
	withHeaders, err := other.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, "kept", withHeaders.Header.Get("Example"))
	require.Equal(t, []byte("payload\r\nPING\r\nMSG not.a.frame"), withHeaders.Data)
	require.NoError(t, relay.Release())
	released, err := answer.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.JSONEq(t, `{"stream":"HELD","seq":1}`, string(released.Data))

	// A dropped answer stays absent even once later replies cross the same connection.
	require.NoError(t, conn.PublishMsg(&nats.Msg{
		Subject: "held.publish", Reply: "held.answer",
		Header: nats.Header{"Example": {"stored"}}, Data: []byte("second"),
	}))
	testwait.Eventually(t, "the relay to hold the second answer", relay.Held)
	relay.Drop()
	_, err = conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
	require.NoError(t, err)
	pending, _, err = answer.Pending()
	require.NoError(t, err)
	require.Zero(t, pending)
}

func TestTheReplyHoldRelaySelectsRequestsWhenHoldingIsEnabled(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	server := testnats.Connect(t, uri)
	t.Cleanup(server.Close)
	requests, err := server.SubscribeSync("selected.request")
	require.NoError(t, err)
	require.NoError(t, server.FlushWithContext(testwait.Context(t)))
	relay, err := replyholdrelay.Start(t.Context(), net.JoinHostPort(testport.LoopbackIP().String(), "0"), uri, "selected.request")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, relay.Close()) })
	relay.SetHolding(false)
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	answers, err := conn.SubscribeSync("selected.answers")
	require.NoError(t, err)
	other, err := conn.SubscribeSync("other.traffic")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))

	require.NoError(t, conn.PublishRequest("selected.request", "selected.answers", []byte("before enable")))
	first, err := requests.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	relay.SetHolding(true)
	require.NoError(t, first.Respond([]byte("not selected")))
	got, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, "not selected", string(got.Data))

	require.NoError(t, conn.PublishRequest("selected.request", "selected.answers", []byte("while enabled")))
	second, err := requests.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.NoError(t, second.Respond([]byte("selected")))
	testwait.Eventually(t, "the enabled window's answer to be held", relay.Held)
	relay.SetHolding(false)
	require.True(t, relay.Held(), "disabling must keep answers already held")
	require.NoError(t, conn.Publish("other.traffic", []byte("passes while held")))
	passed, err := other.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, "passes while held", string(passed.Data))

	require.NoError(t, conn.PublishRequest("selected.request", "selected.answers", []byte("while disabled")))
	third, err := requests.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.NoError(t, third.Respond([]byte("passes disabled")))
	got, err = answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, "passes disabled", string(got.Data))
	require.NoError(t, relay.Release())
	got, err = answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, "selected", string(got.Data))
}
