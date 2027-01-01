package fanouttest

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsconn"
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

func greetAndStopReading(conn net.Conn) {
	if _, err := conn.Write([]byte(`INFO {"server_id":"stalled","version":"2.15.4","proto":1,"max_payload":1048576,"headers":true}` + "\r\n")); err != nil {
		return
	}
	lines := bufio.NewReader(conn)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		if line == "PING\r\n" {
			_, _ = conn.Write([]byte("PONG\r\n"))
			return
		}
	}
}

// TestAReplicaConnectionLetsGoOfItsLockAtItsWriteTimeoutWhereTheServerStopsReading connects with a
// replica's connection settings to a server that stops reading once the client is connected, and
// publishes until a write of the connection blocks with nats.go's connection lock held. A subscribe, which
// takes that lock, must return within the replica's write timeout. It catches replica connections that
// keep nats.go's default write timeout of a minute, for which a failed Open's delete on the log's
// connection waits as long past Open's caller.
func TestAReplicaConnectionLetsGoOfItsLockAtItsWriteTimeoutWhereTheServerStopsReading(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var taken []net.Conn
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range taken {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			taken = append(taken, conn)
			mu.Unlock()
			go greetAndStopReading(conn)
		}
	}()
	nc, err := natsconn.Connect("nats://"+listener.Addr().String(), replicaOptions("stalled", "log")...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	var sent atomic.Int64
	payload := make([]byte, 512<<10)
	go func() {
		for range 1024 {
			if nc.Publish("stalled.fill", payload) != nil {
				return
			}
			sent.Add(1)
		}
	}()
	for seen, still := int64(-1), time.Now(); time.Since(still) < time.Second; time.Sleep(10 * time.Millisecond) {
		if now := sent.Load(); now != seen {
			seen, still = now, time.Now()
		}
	}
	testnats.RequireLockHeld(t, nc)
	subscribed := make(chan time.Duration, 1)
	began := time.Now()
	go func() {
		_, _ = nc.SubscribeSync("stalled.after")
		subscribed <- time.Since(began)
	}()
	select {
	case took := <-subscribed:
		if took > replicaWriteTimeout {
			t.Fatalf("the subscribe waited %s for the connection's lock, want at most the replica's write timeout of %s", took, replicaWriteTimeout)
		}
	case <-time.After(replicaWriteTimeout + 5*time.Second):
		t.Fatalf("the subscribe waited more than %s for the lock of a connection whose write the server stopped reading", replicaWriteTimeout+5*time.Second)
	}
}
