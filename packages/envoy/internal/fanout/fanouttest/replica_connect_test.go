package fanouttest

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// TestAReplicaEndsItsConnectAtAWSSServerThatNeverAnswersTheTLSHandshake runs a replica against a wss://
// server that takes each socket and never answers its TLS handshake. RunReplica must end at the connect
// timeout. It catches a replica whose connections dial as nats.Connect does, which waits for that
// handshake without end, at the first connect and at each reconnect of the log's connection, where a
// failed Open's delete would wait on it past Open's caller.
func TestAReplicaEndsItsConnectAtAWSSServerThatNeverAnswersTheTLSHandshake(t *testing.T) {
	t.Parallel()
	silent := tlstimeouttest.Silent(t)
	ended := make(chan error, 1)
	go func() {
		_, err := RunReplica(context.Background(), ReplicaConfig{URLs: []string{"wss://" + silent}, Process: "silent"})
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the replica ended with %v, want its connect timeout", err)
		}
	case <-time.After(nats.DefaultTimeout + 10*time.Second):
		t.Fatalf("the replica's connect to a wss:// server that never answers its TLS handshake went on past %s", nats.DefaultTimeout+10*time.Second)
	}
}
