//go:build unix

package admin

import (
	"net"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStopClosesTheAdminListenerBeforeServeStarts(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	s := NewServer(listener.Addr().String(), struct{ Processor }{})
	// Open owns the listener before its Serve goroutine registers it with net/http.
	s.listener = listener

	require.NoError(t, s.Stop(testwait.Context(t)))
	connection, dialErr := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", listener.Addr().String())
	if connection != nil {
		_ = connection.Close()
	}
	require.Error(t, dialErr, "Stop left its owned admin listener open before Serve started")
	require.ErrorIs(t, listener.Close(), net.ErrClosed, "Stop did not close the original admin listener")
}
