package receiver_test

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest // it distinguishes a 300 ms first-byte deadline from 500 ms at the handler.
func TestTheReceiverBoundsTheRequestFromItsFirstByte(t *testing.T) {
	server, address := openReceiverServer(t, clock.Real())
	served := newRouteRig(t, func(c *receiver.Config) { c.GitHubBound = 300 * time.Millisecond })
	server.Ready(served.handler, served.receiver.RefusedByServer, func() bool { return true }, nil)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		require.NoError(t, server.Stop(ctx))
	}()
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer conn.Close()
	start := time.Now()
	_, err = fmt.Fprint(conn, "POST /webhook/github HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n")
	require.NoError(t, err)
	time.Sleep(200 * time.Millisecond)
	_, err = fmt.Fprint(conn, "\r\n{")
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(start.Add(time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
	require.Less(t, time.Since(start), 450*time.Millisecond, "the handler reset the sender's time budget after reading its headers")
}
