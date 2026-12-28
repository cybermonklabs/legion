package natsconn_test

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

func TestConnectEndsATLSHandshakeTheServerNeverAnswersAtItsTimeout(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ended := make(chan error, 1)
	go func() {
		_, err := natsconn.Connect("wss://"+listener.Addr().String(), nats.Timeout(100*time.Millisecond))
		ended <- err
	}()
	if err := testwait.Receive(t, "the connect to end at its timeout", ended); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the connect ended with %v, want its timeout", err)
	}
}
