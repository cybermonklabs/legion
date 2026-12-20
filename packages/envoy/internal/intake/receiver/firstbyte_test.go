package receiver_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestTheReceiverBoundsTheRequestFromItsFirstByte(t *testing.T) {
	t.Parallel()
	// The server's connection stamps the request's first byte, and the handler bounds the request
	// from that stamp, both on one fake clock. The sender spends its whole bound between its first
	// byte and its headers' end, so the handler finds the bound spent; a handler that bounded the
	// request from its own start would give it a fresh hour.
	fake := clocktest.New(time.Now())
	stamped := make(chan struct{})
	stamp := sync.OnceFunc(func() { close(stamped) })
	server, address := openReceiverServer(t, clocktest.WithNow(clock.Real(), func() time.Time {
		now := fake.Now()
		stamp()
		return now
	}))
	served := newRouteRig(t, func(c *receiver.Config) {
		c.Clock = fake
		c.GitHubBound = time.Hour
	})
	server.Ready(served.handler, served.receiver.RefusedByServer, func() bool { return true }, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	_, err = fmt.Fprint(conn, "POST /webhook/github HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n")
	require.NoError(t, err)
	testwait.Receive(t, "the server to stamp the request's first byte", stamped)
	fake.Advance(time.Hour)
	_, err = fmt.Fprint(conn, "\r\n{")
	require.NoError(t, err)
	// The spent bound refuses the request as its handler starts; a fresh hour would hold it far past
	// this read's deadline.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "the handler reset the sender's time budget after reading its headers")
	defer response.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}
