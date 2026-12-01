//go:build odatrace

package hooktest

import (
	"fmt"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// streamSignal is the hooked server's point the row below holds (testdata/hooked/v<version>/
// server.patch): a stream's signalConsumersLoop with the signal of one stored message taken off the
// stream's queue, before it signals the stream's consumers (nats-server v2.15.1 server/stream.go:8433,
// v2.10.29 stream.go:4826). The goroutine holds no lock there, so while it is held the stream still
// stores and answers publishes.
const streamSignal = testnats.Point("stream.signal")

// signalStream is the row's stream, and signalSubject the one subject it publishes on.
const (
	signalStream  = "SIGNAL"
	signalSubject = "signal.one"
)

// A publish to a stream is answered before the stream's consumers count its message. nats-server
// v2.15.1 stores the message (server/stream.go:7380), which makes it the stream's last sequence, the
// one StreamInfo reports; then it answers the publish (:7517), and only after that does it queue the
// signal to the stream's consumers (:7522). The stream's signalConsumersLoop (:8416) hands that
// signal on from a goroutine of its own (:8433), and only the signal counts the message pending
// (consumer.go:7096, processStreamSignal). nats-server v2.10.29, which the package's second
// forced-order step hooks, orders them the same way (stream.go:4656, 4761, 4766 and 4826;
// consumer.go:5469). So a ConsumerInfo read after the publish has returned and before that signal
// shows the message neither pending nor delivered: a durable that had acknowledged everything
// before it reads as having nothing left. The waits awaitEverythingAcknowledged and
// awaitAcknowledged in internal/dispatch/delivery rest on this: each reads the stream's last
// sequence first and waits for the durable's ack floor to reach it, which a read in that gap does
// not show, rather than for the durable's counts alone, which a read in that gap does show.
//
// Each case reads a push durable of its own, with explicit acks and no subscriber, so the server
// delivers nothing and a message it counts stays pending. Each is made with DeliverNew just before
// its case's publish, so it has nothing pending from before and its ack floor is the stream's last
// sequence at its making. The control first: a publish, answered, and the durable then counts its
// message pending, the stream's last sequence the answered one. Then the signal of a second publish
// held at streamSignal: the publish is answered while the hold holds, and the durable reads nothing
// pending, nothing outstanding and its ack floor level with what it delivered, the condition
// awaitEverythingAcknowledged read alone before it read the stream first; the stream's last
// sequence is the answered one and the durable's ack floor is below it, so the condition that wait
// reads now does not hold. Released, the durable counts the message pending.
func TestForcedOrderAPublishIsAnsweredBeforeItsConsumersCountIt(t *testing.T) {
	srv, uri := testnats.Start(t)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: signalStream, Subjects: []string{"signal.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}

	// Control: no hold, so the signal of the answered publish counts the message pending.
	signalDurable(t, js, "CONTROL")
	ack, err := js.Publish(signalSubject, nil)
	if err != nil {
		t.Fatalf("the unheld publish: %v", err)
	}
	awaitPending(t, js, "CONTROL", 1)
	if last := lastSequence(t, js); last != ack.Sequence {
		t.Fatalf("control: the stream's last sequence is %d after the unheld publish, want its answered sequence %d", last, ack.Sequence)
	}

	// Held: the signal of the second publish parked before the stream's consumers count it.
	signalDurable(t, js, "HELD")
	hold := hooks.Hold(streamSignal, testnats.OnServer(srv), testnats.Stream(signalStream), testnats.Subject(signalSubject))
	// The publish returns with the hold unreleased: the stream answers it before it queues the
	// signal the hold parks.
	ack, err = js.Publish(signalSubject, nil)
	if err != nil {
		t.Fatalf("the publish whose signal is held: %v", err)
	}
	reached := hold.Reached(t)
	t.Logf("held %s", reached)
	if reached.Seq != ack.Sequence {
		t.Fatalf("held %s, want the signal of the answered publish, stream sequence %d", reached, ack.Sequence)
	}
	info := consumerInfo(t, js, "HELD")
	if !everythingAcknowledged(info, 0) {
		t.Fatalf("while the signal of the answered publish is held, durable HELD reads %s: nats-server %s counts a message before its signal, so the reason awaitEverythingAcknowledged and awaitAcknowledged give for reading the stream first should be read again",
			durableState(info), natsserver.VERSION)
	}
	last := lastSequence(t, js)
	if last != ack.Sequence {
		t.Fatalf("while the signal is held, the stream's last sequence is %d, want the answered publish's %d", last, ack.Sequence)
	}
	if everythingAcknowledged(info, last) {
		t.Fatalf("while the signal of the message at stream sequence %d is held, durable HELD meets awaitEverythingAcknowledged's condition through that sequence (%s): the wait would pass before the message is delivered",
			last, durableState(info))
	}
	hold.Release()
	awaitPending(t, js, "HELD", 1)
}

// signalDurable makes the push durable name on signalStream: explicit acks, a deliver subject no
// one subscribes to, so the server delivers nothing and a message it counts stays pending, and
// DeliverNew, so it starts past every message the stream holds.
func signalDurable(t *testing.T, js natsgo.JetStreamContext, name string) {
	t.Helper()
	if _, err := js.AddConsumer(signalStream, &natsgo.ConsumerConfig{
		Durable:        name,
		DeliverSubject: natsgo.NewInbox(),
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the durable %s: %v", name, err)
	}
}

// everythingAcknowledged is awaitEverythingAcknowledged's condition (internal/dispatch/delivery)
// on info: nothing outstanding, nothing pending, the ack floor level with what the durable has
// delivered, and that floor at or past stream sequence last, the stream's last sequence the wait
// read first. With last 0 it is the condition that wait read before it read the stream.
func everythingAcknowledged(info *natsgo.ConsumerInfo, last uint64) bool {
	return info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0 && info.AckFloor.Consumer == info.Delivered.Consumer
}

// consumerInfo reads durable's state on signalStream.
func consumerInfo(t *testing.T, js natsgo.JetStreamContext, durable string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := js.ConsumerInfo(signalStream, durable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", durable, err)
	}
	return info
}

// lastSequence reads signalStream's last sequence, as StreamInfo reports it.
func lastSequence(t *testing.T, js natsgo.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(signalStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.LastSeq
}

// awaitPending waits for durable to count want messages pending (testwait.Until).
func awaitPending(t *testing.T, js natsgo.JetStreamContext, durable string, want uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("durable %s to count %d message(s) pending", durable, want), func() (string, bool) {
		info, err := js.ConsumerInfo(signalStream, durable)
		if err != nil {
			return err.Error(), false
		}
		return durableState(info), info.NumPending == want
	})
}

// durableState is a durable's numbering and counts, for a log line or a failure.
func durableState(info *natsgo.ConsumerInfo) string {
	return fmt.Sprintf("delivered %d (stream %d), ack floor %d (stream %d), %d outstanding, %d pending",
		info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Consumer, info.AckFloor.Stream, info.NumAckPending, info.NumPending)
}
