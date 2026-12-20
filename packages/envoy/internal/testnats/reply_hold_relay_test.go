package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheReplyHoldRelayHoldsOnlyTheAnswerToItsPublish(t *testing.T) {
	t.Parallel()
	_, uri := Start(t)
	admin := Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "HELD", Subjects: []string{"held.publish"}})
	require.NoError(t, err)
	relay := StartReplyHoldRelay(t, uri, "held.publish")
	conn := Connect(t, relay.URL())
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

func TestAReplyHoldRelayHoldsTheSubjectItIsGivenOnlyFromThenOn(t *testing.T) {
	t.Parallel()
	_, uri := Start(t)
	admin := Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "ARMED", Subjects: []string{"armed.held", "armed.other"}})
	require.NoError(t, err)
	relay := StartReplyHoldRelay(t, uri, "")
	conn := Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	answer, err := conn.SubscribeSync("armed.answer")
	require.NoError(t, err)
	_, err = conn.RequestWithContext(testwait.Context(t), "armed.held", []byte("answered before the subject is held"))
	require.NoError(t, err)
	require.False(t, relay.Held())
	relay.HoldSubject("armed.held")
	require.NoError(t, conn.PublishRequest("armed.held", "armed.answer", []byte("held")))
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	testwait.Eventually(t, "the relay to hold the answer to the publish on the subject it was given", relay.Held)
	pending, _, err := answer.Pending()
	require.NoError(t, err)
	require.Zero(t, pending)
	_, err = conn.RequestWithContext(testwait.Context(t), "armed.other", []byte("another subject passes"))
	require.NoError(t, err)
	relay.HoldSubject("")
	require.NoError(t, relay.Release())
	released, err := answer.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	require.JSONEq(t, `{"stream":"ARMED","seq":2}`, string(released.Data))
	_, err = conn.RequestWithContext(testwait.Context(t), "armed.held", []byte("answered once the relay holds no subject"))
	require.NoError(t, err)
	require.False(t, relay.Held())
}
