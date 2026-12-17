//go:build odatrace

package hooktest

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ackProcess is the hooked server's point the row below holds (testdata/hooked/v<version>/
// server.patch): a consumer's processInboundAcks with one acknowledgement taken off the consumer's
// ack queue, before the consumer applies it (nats-server v2.15.1 server/consumer.go:5328, v2.15.3
// consumer.go:5496, v2.10.29 consumer.go:3924). The goroutine holds no lock there: it let go of the
// consumer's lock once it had read its server and stream (v2.15.1 :5297-5301, v2.15.3 :5465-5469,
// v2.10.29 :3900-3904), and the queue's pop
// lets go of the queue's own before it returns (ipqueue.go). So while it is held the server still
// stores publishes, delivers messages and answers ConsumerInfo, and only the consumer's
// acknowledgements wait.
const ackProcess = testnats.Point("ack.process")

// ackStream is the stream the row uses, heldStream's, ackSubject the one subject of it the row
// publishes on, and ackDurable the push durable it reads.
const (
	ackStream  = "HOLD"
	ackSubject = "hold.ack"
	ackDurable = "ACKED"
)

// An acknowledgement is applied after it has reached the server. nats-server v2.15.1 hands an
// acknowledgement, a publish to the reply subject the consumer delivered its message with, to one of
// the consumer's ack subscriptions (server/consumer.go:1828-1835) in the read loop of the connection
// that sent it (client.go:4014). Their pushAck only queues it (consumer.go:2833-2835); the
// consumer's processInboundAcks (:5295), a goroutine of its own, takes it off the queue later
// (:5326) and applies it (:5328, processAck), which moves the consumer's ack floor. So a flush of
// the connection that acknowledged, whose PONG the server sends once that read loop has read the
// acknowledgement, can answer before the acknowledgement is applied, and a ConsumerInfo read right
// after that flush then shows the message outstanding and the ack floor below it. nats-server
// v2.10.29, which the package's second forced-order step hooks, orders them the same way
// (consumer.go:1230, client.go:3514, consumer.go:2088-2090, 3898, 3922 and 3924), and so does
// v2.15.3, which the third hooks (consumer.go:1851, client.go:4045, consumer.go:2878-2880, 5463, 5494
// and 5496). The graceful-stop
// row of internal/dispatch/delivery, TestAGracefulStopHandsTheBufferedMessagesToTheStandby, rests
// on this: the holder's stop waits for its hand-backs to reach the server, which makes the
// holder's acknowledgement of the message its handler held reach it too, but not for the server to
// apply that acknowledgement, and the standby's take-over starts right after the old durable's ack
// floor (takeOverStart), so the row waits for that floor to reach the message before the standby's
// first try.
//
// The row reads a push durable of heldStream's stream, with explicit acks, an ack wait of an hour
// and a subscriber of its own on the row's connection, made before anything is published. The
// control first: a message delivered, acknowledged (msg.Ack, a publish with no reply) and the
// connection flushed; the durable then reads it acknowledged, its ack floor at the message's stream
// sequence. Then the acknowledgement of a second message held at ackProcess: the flush answers
// while the hold holds, so the acknowledgement has reached the server, and the durable reads the
// message still outstanding and its ack floor below it, so a read right after the flush sees the
// acknowledgement not applied, and the condition the graceful-stop row waits for does not hold.
// Released, the durable reads the message acknowledged.
func TestForcedOrderAnAcknowledgementIsAppliedAfterItReachesTheServer(t *testing.T) {
	srv, hooks, conn, js := heldStream(t)
	sub, err := conn.SubscribeSync(natsgo.NewInbox())
	if err != nil {
		t.Fatalf("subscribe the durable's deliver subject: %v", err)
	}
	if _, err := js.AddConsumer(ackStream, &natsgo.ConsumerConfig{
		Durable: ackDurable, DeliverSubject: sub.Subject, FilterSubject: ackSubject,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour,
	}); err != nil {
		t.Fatalf("create the durable %s: %v", ackDurable, err)
	}

	// Control: no hold, so the acknowledgement that reached the server is applied.
	msg, seq := publishAndDeliver(t, js, sub, "the unheld message")
	ackAndFlush(t, conn, msg, "the unheld acknowledgement")
	awaitAcknowledged(t, js, seq)

	// Held: the acknowledgement of the second message parked before the consumer applies it.
	msg, seq = publishAndDeliver(t, js, sub, "the message whose acknowledgement is held")
	hold := hooks.Hold(ackProcess, testnats.OnServer(srv), testnats.Stream(ackStream), testnats.Subject(msg.Reply))
	// The flush returns with the hold unreleased: the server reads the acknowledgement in the
	// connection's read loop and only queues it there, before the PONG.
	ackAndFlush(t, conn, msg, "the held acknowledgement")
	reached := hold.Reached(t)
	t.Logf("held %s", reached)
	if reached.Seq != seq {
		t.Fatalf("held %s, want the acknowledgement of the message at stream sequence %d", reached, seq)
	}
	info, err := js.ConsumerInfo(ackStream, ackDurable)
	if err != nil {
		t.Fatalf("read the durable %s while its acknowledgement is held: %v", ackDurable, err)
	}
	if info.NumAckPending != 1 || info.Delivered.Stream != seq {
		t.Fatalf("while the acknowledgement is held, durable %s reads %s, want delivered stream sequence %d and one outstanding message",
			ackDurable, position(info), seq)
	}
	if ackFloorReaches(info, seq) {
		t.Fatalf("while the acknowledgement of the message at stream sequence %d is held, durable %s's ack floor reaches it (%s): the graceful-stop row's wait would pass before the acknowledgement is applied",
			seq, ackDurable, position(info))
	}
	hold.Release()
	awaitAcknowledged(t, js, seq)
}

// ackProcessed is the hooked server's point the row below holds (testdata/hooked/v<version>/
// server.patch): the acknowledgement ackProcess reports, once processAck has returned (nats-server
// v2.15.1 server/consumer.go:5328, v2.15.3 consumer.go:5496, v2.10.29 consumer.go:3924) and before
// processInboundAcks takes the next one. The goroutine holds no lock there either: processAck's
// handlers take the consumer's lock to apply the acknowledgement and let go of it before
// processAck returns. So while it is held the server still stores publishes, delivers messages
// again and answers ConsumerInfo, and only the consumer's later acknowledgements wait.
const ackProcessed = testnats.Point("ack.processed")

// A nak is applied by the time the hooked server reports it processed (ackProcessed). nats-server
// v2.15.1's processInboundAcks applies each acknowledgement it takes off the consumer's ack queue
// through processAck (server/consumer.go:5328), which hands a nak to processNak (:2863-2864);
// processNak puts the message on the consumer's redelivery queue and signals the consumer's
// delivery loop (:3320-3323), whose own goroutine (loopAndGatherMsgs, :5389) delivers it again,
// and returns before the hook reports ackProcessed. nats-server v2.10.29 orders them the same way
// (consumer.go:3924, 2118-2119, 2466-2469 and 3984), and so does v2.15.3 (consumer.go:5496,
// 2913-2914, 3418-3421 and 5557). The forced-order hand-over row of cmd/listener,
// TestForcedOrderAHandOverBeforeTheRestartedNextOwnersPullReturnsFramesInStreamOrder, rests on
// this: it releases the next owner's pull request once the server reports every hand-over nak
// processed, so no nak is still on its way to the consumer then.
//
// The row reads a push durable of heldStream's stream, made as the row above makes it. The control
// first: a message delivered and naked, delivered again, and that delivery acknowledged; the
// durable then reads the message acknowledged. Then the nak of a second message, whose report is
// held at ackProcessed: the server delivers the message again while the hold holds, so the nak was
// applied before the report. The acknowledgement of that delivery reaches the server (the flush
// answers) and the durable reads the message still outstanding and its ack floor below it, so the
// consumer applies no later acknowledgement while the report is held. Released, the durable reads
// the message acknowledged.
func TestForcedOrderANakIsAppliedWhenTheServerReportsItProcessed(t *testing.T) {
	srv, hooks, conn, js := heldStream(t)
	sub, err := conn.SubscribeSync(natsgo.NewInbox())
	if err != nil {
		t.Fatalf("subscribe the durable's deliver subject: %v", err)
	}
	if _, err := js.AddConsumer(ackStream, &natsgo.ConsumerConfig{
		Durable: ackDurable, DeliverSubject: sub.Subject, FilterSubject: ackSubject,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour,
	}); err != nil {
		t.Fatalf("create the durable %s: %v", ackDurable, err)
	}

	// Control: no hold, so the naked message is delivered again and the acknowledgement of that
	// delivery is applied.
	msg, seq := publishAndDeliver(t, js, sub, "the unheld message")
	nak(t, msg, "the unheld nak")
	ackAndFlush(t, conn, redelivered(t, sub, seq, "the unheld message"), "the acknowledgement of the unheld redelivery")
	awaitAcknowledged(t, js, seq)

	// Held: the report of the second message's nak, parked once the consumer has applied the nak.
	msg, seq = publishAndDeliver(t, js, sub, "the message whose nak's report is held")
	hold := hooks.Hold(ackProcessed, testnats.OnServer(srv), testnats.Stream(ackStream), testnats.Subject(msg.Reply))
	nak(t, msg, "the nak whose report is held")
	reached := hold.Reached(t)
	t.Logf("held %s", reached)
	if reached.Seq != seq {
		t.Fatalf("held %s, want the nak of the message at stream sequence %d", reached, seq)
	}
	// The nak was applied before its report: the server delivers the message again while the
	// hold holds.
	again := redelivered(t, sub, seq, "the message whose nak's report is held")
	// The flush returns with the hold unreleased: the acknowledgement of that delivery reaches the
	// server and waits on the consumer's ack queue behind the held report.
	ackAndFlush(t, conn, again, "the acknowledgement of the held nak's redelivery")
	info, err := js.ConsumerInfo(ackStream, ackDurable)
	if err != nil {
		t.Fatalf("read the durable %s while the nak's report is held: %v", ackDurable, err)
	}
	if info.NumAckPending != 1 || info.AckFloor.Stream >= seq {
		t.Fatalf("while the report of the nak of the message at stream sequence %d is held, durable %s reads %s, want that message outstanding and its ack floor below it: the consumer applied an acknowledgement behind the held report",
			seq, ackDurable, position(info))
	}
	hold.Release()
	awaitAcknowledged(t, js, seq)
}

// publishAndDeliver publishes one message on ackSubject and receives it on sub, the durable's
// subscriber, and answers it with its stream sequence, the one the publish was answered with.
func publishAndDeliver(t *testing.T, js natsgo.JetStreamContext, sub *natsgo.Subscription, what string) (*natsgo.Msg, uint64) {
	t.Helper()
	ack, err := js.Publish(ackSubject, nil)
	if err != nil {
		t.Fatalf("publish %s: %v", what, err)
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s never reached the durable's subscriber: %v", what, err)
	}
	if meta, err := msg.Metadata(); err != nil || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("durable %s delivered %+v (%v) as %s, want the message the stream stored at sequence %d", ackDurable, meta, err, what, ack.Sequence)
	}
	return msg, ack.Sequence
}

// ackAndFlush acknowledges msg, a publish to its reply subject that asks for no answer, and
// flushes conn, the connection it was delivered on, so the server has read the acknowledgement.
func ackAndFlush(t *testing.T, conn *natsgo.Conn, msg *natsgo.Msg, what string) {
	t.Helper()
	if err := msg.Ack(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", what, err)
	}
}

// ackFloorReaches is the condition TestAGracefulStopHandsTheBufferedMessagesToTheStandby
// (internal/dispatch/delivery) waits for before the standby's first try: the durable's ack floor at
// or past stream sequence seq.
func ackFloorReaches(info *natsgo.ConsumerInfo, seq uint64) bool {
	return info.AckFloor.Stream >= seq
}

// awaitAcknowledged waits for ackDurable to read the message at stream sequence seq acknowledged:
// its ack floor there and nothing outstanding (testwait.Until).
func awaitAcknowledged(t *testing.T, js natsgo.JetStreamContext, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("durable %s to read the message at stream sequence %d acknowledged", ackDurable, seq), func() (string, bool) {
		info, err := js.ConsumerInfo(ackStream, ackDurable)
		if err != nil {
			return err.Error(), false
		}
		return position(info), info.AckFloor.Stream == seq && info.NumAckPending == 0
	})
}

// nak gives msg back to the durable that delivered it, a publish of a nak to its reply subject
// that asks for no answer.
func nak(t *testing.T, msg *natsgo.Msg, what string) {
	t.Helper()
	if err := msg.Nak(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// redelivered receives the durable's next delivery on sub and answers it, failing t unless it is
// the second delivery of the message at stream sequence seq, which what names.
func redelivered(t *testing.T, sub *natsgo.Subscription, seq uint64, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s was not delivered again after its nak: %v", what, err)
	}
	if meta, err := msg.Metadata(); err != nil || meta.Sequence.Stream != seq || meta.NumDelivered != 2 {
		t.Fatalf("durable %s delivered %+v (%v) after the nak of %s, want its second delivery of the message at stream sequence %d", ackDurable, meta, err, what, seq)
	}
	return msg
}
