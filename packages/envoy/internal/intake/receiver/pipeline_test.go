package receiver_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

func TestABufferedPipelinedRequestKeepsItsOriginalTimeBudget(t *testing.T) {
	t.Parallel()
	// The server's connection stamps the first byte and the handler bounds each request from its
	// stamp, both on one fake clock. Each store takes 200 ms of that clock, so the two requests
	// exceed their shared 300 ms first-byte bound.
	fake := clocktest.New(time.Now())
	server, address := openReceiverServer(t, clocktest.WithNow(clock.Real(), fake.Now))
	rig := newRouteRig(t, func(c *receiver.Config) {
		c.Clock = fake
		c.GitHubBound = 300 * time.Millisecond
		c.Store = &recordingStore{publish: func(context.Context, *nats.Msg) (bool, error) {
			fake.Advance(200 * time.Millisecond)
			return false, nil
		}}
	})
	server.Ready(rig.handler, rig.receiver.RefusedByServer, func() bool { return true }, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	var wire bytes.Buffer
	for _, id := range []string{"pipeline-one", "pipeline-two"} {
		require.NoError(t, intaketest.GitHubRequest(t, "http://"+address+"/webhook/github", "push", id, []byte(`{}`), nil).Write(&wire))
	}
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(2*time.Second)))
	_, err = conn.Write(wire.Bytes())
	require.NoError(t, err)
	reader := bufio.NewReader(conn)
	first, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, first.Body)
	require.NoError(t, err)
	require.NoError(t, first.Body.Close())
	require.Equal(t, 200, first.StatusCode)
	second, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	defer second.Body.Close()
	require.Equal(t, 503, second.StatusCode, "a request buffered behind the previous response got a fresh deadline")
}
