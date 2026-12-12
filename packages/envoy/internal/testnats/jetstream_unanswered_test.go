package testnats

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestWithNoJetStreamFindsNoResponder(t *testing.T) {
	t.Parallel()
	server := StartWithoutJetStream(t)
	conn, err := nats.Connect(server.URL())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	_, err = conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
	require.ErrorIs(t, err, nats.ErrNoResponders)
	require.Equal(t, nats.ErrNoResponders, err)
}

func TestARequestToASubscriberThatAnswersNothingTimesOut(t *testing.T) {
	t.Parallel()
	server := StartWithoutJetStream(t)
	conn, err := nats.Connect(server.URL())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	AnswerNothingOn(t, conn, "$JS.API.>")
	_, err = conn.Request("$JS.API.INFO", nil, 10*time.Millisecond)
	require.Equal(t, nats.ErrTimeout, err)
}
