package server

import (
	"context"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRoleConnectionRenewalEndsPhysicalConnection(t *testing.T) {
	firstServer, first := testnats.Start(t)
	secondServer, second := testnats.Start(t)
	ended := make(chan struct{})
	end := sync.OnceFunc(func() { close(ended) })
	conn, err := bus.Dial("role-renewal-lifetime", []string{first, second}, testnats.SeedOnly(""),
		bus.WithCredential(roleConnOption(nil, end), nil))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	beforeFirst, beforeSecond := len(firstServer.Connections(t)), len(secondServer.Connections(t))
	changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(changed)
	if err := conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	select {
	case status := <-changed:
		if status != nats.CLOSED {
			t.Fatalf("credential renewal reused its physical connection: status=%s reconnects=%d", status, conn.Stats().Reconnects)
		}
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	testwait.Receive(t, "renewal to end the serving attempt", ended)
	if count := conn.Stats().Reconnects; count != 0 {
		t.Fatalf("ended physical connection reconnected %d times", count)
	}
	if gotFirst, gotSecond := len(firstServer.Connections(t)), len(secondServer.Connections(t)); gotFirst != beforeFirst || gotSecond != beforeSecond {
		t.Fatalf("renewal dialed a server: connections (%d, %d) -> (%d, %d)", beforeFirst, beforeSecond, gotFirst, gotSecond)
	}
	fresh, err := bus.Dial("role-renewal-fresh", []string{first, second}, testnats.SeedOnly(""),
		bus.WithCredential(roleConnOption(nil, nil), nil))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if fresh == conn || !fresh.IsConnected() {
		t.Fatal("a fresh physical attempt did not connect after renewal ended the old one")
	}
	if err := fresh.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
}
