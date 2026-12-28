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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

func TestTheReceiverBoundsTheRequestFromItsFirstByte(t *testing.T) {
	t.Parallel()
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
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "the handler reset the sender's time budget after reading its headers")
	defer response.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}
