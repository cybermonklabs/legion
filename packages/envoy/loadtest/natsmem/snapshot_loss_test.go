package main

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A snapshot (snapshot, as the rig's backup reads one), on a connection that reconnects, whose
// $JS.API.STREAM.SNAPSHOT request reaches the server while the proxy freezes the server's replies,
// so its answer is withheld, and whose connection the proxy then cuts, answers
// bus.ErrRequestLostWithConnection within 100 ms of nats.go's report of the drop, read from a
// status listener registered before the cut, while the connection is still down. The time from the
// cut is logged for diagnosis alone.
//
// At the base, snapshot's nats.go request (RequestWithContext) waits through the drop, since
// nats.go fails no request that waits for its reply when its connection drops: the snapshot waits
// out the test's give-up, and the test fails there.
//
//nolint:paralleltest // the row bounds the answer to 100 ms after nats.go reports the drop.
func TestASnapshotWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	const stream = "SNAPSHOT_LOST"
	_, uri := testnats.Start(t)
	// The admin, straight on the server, sees the snapshot request arrive.
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	arrived := make(chan struct{}, 1)
	if _, err := admin.Subscribe("$JS.API.STREAM.SNAPSHOT."+stream, func(*nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatalf("watch the snapshot requests: %v", err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the snapshot requests: %v", err)
	}

	proxy := testnats.StartProxy(t, uri)
	t.Cleanup(proxy.Restore)
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	dropped := make(chan time.Time, 1)
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	go func() {
		if _, open := <-reports; open {
			dropped <- time.Now()
		}
	}()

	proxy.FreezeServerReplies()
	type answer struct {
		err error
		at  time.Time
	}
	answered := make(chan answer, 1)
	go func() {
		_, err := snapshot(testwait.Context(t), conn, stream)
		answered <- answer{err, time.Now()}
	}()
	select {
	case <-arrived:
	case got := <-answered:
		t.Fatalf("the snapshot answered %v before its request reached the server", got.err)
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the snapshot's request to reach the server while its reply is frozen")
	}
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the snapshot's answer after the cut", answered)
	afterReport := got.at.Sub(testwait.Receive(t, "nats.go's report of the connection's drop", dropped))
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the snapshot answered %v, want bus.ErrRequestLostWithConnection", got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if conn.IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
