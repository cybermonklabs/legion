package testgrpc_test

import (
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/sjawhar/envoy/internal/testgrpc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheEndOfATestWaitsOnNoSilentPeer(t *testing.T) {
	t.Parallel()
	testwait.Returns(t, "a stand-in's test to end with a silent peer in its handshake", func() {
		t.Run("stand-in", func(t *testing.T) {
			addr := testgrpc.Serve(t, grpc.NewServer(grpc.ConnectionTimeout(time.Hour)))
			peer, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
				t.Fatalf("the stand-in never began its handshake with the silent peer: %v", err)
			}
		})
	})
}
