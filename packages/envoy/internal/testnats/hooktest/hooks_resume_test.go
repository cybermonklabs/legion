//go:build odatrace

package hooktest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The hooked server's points the row below reads (testdata/hooked/v<version>/server.patch):
// deleteClosed is a consumer store's delete with the store marked closed, after the consumer left
// its stream and before the store removes the consumer's directory (consumerFileStore.delete,
// nats-server v2.15.4 filestore.go:14989-14995); storeLoaded is a consumer store made, carrying the
// state it loaded from that directory (fileStore.ConsumerStore, filestore.go:14000).
const (
	deleteClosed = testnats.Point("delete.closed")
	storeLoaded  = testnats.Point("store.loaded")
)

// resumedName is the durable the row deletes and creates again by its name.
const resumedName = "D"

// A create of a durable while a delete of its name still runs resumes the deleted durable: the
// durable it makes carries the deleted one's delivered and ack-floor sequences and its pending
// message, and ignores the create's start. In nats-server v2.15.4 a delete takes the consumer out
// of its stream under the stream's lock (consumer.go:7041) and removes the consumer's store
// directory only later, outside that lock (consumer.go:7076, filestore.go:14995), and the server
// answers the delete once the directory is gone (jetstream_api.go:5855-5861). A create of the same
// name in between makes its store in the same directory (filestore.go:13884), loads the deleted
// durable's o.dat (filestore.go:14000) and applies it (consumer.go:1374-1377). nats-server
// v2.10.29, which the package's second forced-order step hooks, orders its delete and create the
// same way (consumer.go:5248 and 5283, filestore.go:10515, consumer.go:962-965). The take-over's
// create step rests on this (heldDurable.finishTakeOver,
// internal/dispatch/delivery/held_durable_takeover.go): it makes again a durable whose create
// answers a delivery, and this row fails once a nats-server stops resuming, which is when that
// step's reason should be read again.
//
// Each case makes a stream with two messages and a push durable that has delivered both, had the
// first acknowledged and holds the second pending, that state in its o.dat
// (testnats.AwaitConsumerStored), and then deletes the durable and creates it again as a take-over
// does: the same config on a new deliver subject, subscribed first, at the ack floor's next
// sequence, 2. The control first: the delete awaited, the create's answer and the state its store
// loaded are fresh, and message 2 reaches the new subscriber. Then the delete held at deleteClosed
// and the create sent into that gap: its answer and the state its store loaded are the deleted
// durable's, and once the hold is released and the delete answered, message 2 does not reach the
// new subscriber within held, the durable holding it pending until its ack wait, an hour.
func TestForcedOrderACreateDuringADeleteOfItsNameResumesTheDeletedDurable(t *testing.T) {
	// heldStream's stream HOLD goes unused: each case takes a stream of its own, which its hold and
	// its reads of the store's events name.
	srv, hooks, conn, js := heldStream(t)

	// Control: the delete answered before the create, so the create makes a fresh durable.
	create, sub := durableWithState(t, conn, js, "FRESH")
	if err := js.DeleteConsumer("FRESH", resumedName); err != nil {
		t.Fatalf("the unheld delete: %v", err)
	}
	mark := hooks.Mark()
	info, err := js.AddConsumer("FRESH", create)
	if err != nil {
		t.Fatalf("the create after the unheld delete: %v", err)
	}
	loaded := hooks.Await(t, storeLoaded, testnats.OnServer(srv), testnats.Stream("FRESH"), testnats.Consumer(resumedName), testnats.After(mark))
	t.Logf("the create after the unheld delete answered %s; its store loaded %s", position(info), loaded)
	if resumes(info) {
		t.Fatalf("control: the create after the unheld delete answered the deleted durable's numbering: %s", position(info))
	}
	if loaded.State == nil || loaded.State.Delivered.Consumer != 0 || loaded.State.Delivered.Stream != 0 || loaded.State.AckFloor.Consumer != 0 {
		t.Fatalf("control: the store of the create after the unheld delete loaded %s, want nothing delivered", loaded)
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("control: message 2 never reached the subscriber of the durable created after the unheld delete: %v", err)
	}
	if meta, err := msg.Metadata(); err != nil || meta.Sequence.Stream != 2 {
		t.Fatalf("control: the durable created after the unheld delete delivered %+v (%v), want stream sequence 2", meta, err)
	}

	// Held: the delete parked after the durable left its stream and before its directory is removed.
	create, sub = durableWithState(t, conn, js, "RESUMED")
	hold := hooks.Hold(deleteClosed, testnats.OnServer(srv), testnats.Stream("RESUMED"), testnats.Consumer(resumedName))
	deleted := deleteAnswer(t, srv, "RESUMED")
	t.Logf("held %s", hold.Reached(t))
	mark = hooks.Mark()
	if info, err = js.AddConsumer("RESUMED", create); err != nil {
		t.Fatalf("the create during the held delete: %v", err)
	}
	loaded = hooks.Await(t, storeLoaded, testnats.OnServer(srv), testnats.Stream("RESUMED"), testnats.Consumer(resumedName), testnats.After(mark))
	t.Logf("the create during the held delete answered %s; its store loaded %s", position(info), loaded)
	select {
	case err := <-deleted:
		answeredWhileHeld(t, "the delete the create followed", err)
	default:
	}
	if !resumes(info) {
		t.Fatalf("the create during the held delete answered %s, a fresh durable: nats-server %s no longer resumes the deleted durable, and heldDurable.finishTakeOver's create step rests on that",
			position(info), natsserver.VERSION)
	}
	if state := loaded.State; state == nil || state.Delivered.Consumer != 2 || state.Delivered.Stream != 2 ||
		state.AckFloor.Consumer != 1 || state.AckFloor.Stream != 1 || len(state.Pending) != 1 {
		t.Fatalf("the store of the create during the held delete loaded %s, want the deleted durable's delivered=2/2 ackfloor=1/1 pending=1", loaded)
	}
	hold.Release()
	answered(t, deleted, "the released delete")
	// The resumed durable delivers, if at all, on its consumer's goroutine, which no round trip on
	// another connection orders, so the window held is the proof that message 2 stays pending.
	if msg, err := sub.NextMsg(held); err == nil {
		meta, _ := msg.Metadata()
		t.Fatalf("the resumed durable delivered %+v to the new subscriber within %s, want message 2 held pending until its ack wait", meta, held)
	} else if !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("the new subscriber's read for message 2: %v, want none within %s", err, held)
	}
}

// durableWithState makes stream, with two messages on a subject of its own, and on it the push
// durable resumedName, explicit ack, an ack wait of an hour, started at stream sequence 1: it has
// delivered both, message 1 is acknowledged and message 2 pending, that state is in its o.dat
// (testnats.AwaitConsumerStored), and its subscription is gone. It returns the take-over's create
// of the durable, the same config on a new deliver subject at the ack floor's next sequence, 2, and
// the subscription to that subject, made and flushed before the create.
func durableWithState(t *testing.T, conn *natsgo.Conn, js natsgo.JetStreamContext, stream string) (*natsgo.ConsumerConfig, *natsgo.Subscription) {
	t.Helper()
	subject := "resume." + stream
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create the stream %s: %v", stream, err)
	}
	for i := 1; i <= 2; i++ {
		if _, err := js.Publish(subject, []byte(fmt.Sprint(i))); err != nil {
			t.Fatalf("publish message %d to %s: %v", i, stream, err)
		}
	}
	old, err := conn.SubscribeSync(natsgo.NewInbox())
	if err != nil {
		t.Fatalf("subscribe the old durable's deliver subject: %v", err)
	}
	config := natsgo.ConsumerConfig{
		Durable: resumedName, DeliverSubject: old.Subject, DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: 1,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour, MaxAckPending: 4, FilterSubject: subject,
	}
	if _, err := js.AddConsumer(stream, &config); err != nil {
		t.Fatalf("create the old durable on %s: %v", stream, err)
	}
	first, err := old.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the old durable's delivery of message 1: %v", err)
	}
	if _, err := old.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the old durable's delivery of message 2: %v", err)
	}
	if err := first.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("acknowledge message 1: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the old durable on %s to have delivered 2, acknowledged 1 and hold 1 pending", stream), func() (string, bool) {
		info, err := js.ConsumerInfo(stream, resumedName)
		if err != nil {
			return err.Error(), false
		}
		return position(info), info.Delivered.Consumer == 2 && info.Delivered.Stream == 2 && info.AckFloor.Consumer == 1 && info.NumAckPending == 1
	})
	testnats.AwaitConsumerStored(t, conn, stream, resumedName)
	if err := old.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the old durable's deliver subject: %v", err)
	}
	create := config
	create.DeliverSubject = natsgo.NewInbox()
	create.OptStartSeq = 2
	sub, err := conn.SubscribeSync(create.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe the new deliver subject: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the new subscription: %v", err)
	}
	return &create, sub
}

// deleteAnswer sends the delete of stream's durable resumedName to srv on a goroutine of its own
// (answer) and hands back its answer there: nil for the server's success, its error otherwise. The
// answer's one bound is the test's deadline (testwait.Context, testnats.MaxWait), as every held
// request's is. The request goes on a connection of its own: nats-server v2.10.29 serves a
// client's JetStream API request in that client's read loop (jetstream_api.go:815-822), so a
// delete held at deleteClosed parks the reads of the connection that sent it, and a create sent on
// that connection would wait behind the hold.
func deleteAnswer(t *testing.T, srv *testnats.Server, stream string) <-chan error {
	t.Helper()
	conn := testnats.Connect(t, srv.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream for the delete: %v", err)
	}
	return answer(func() error {
		return js.DeleteConsumer(stream, resumedName, natsgo.Context(testwait.Context(t)))
	})
}

// resumes reports whether info, the answer of a create, reports a delivery or an acknowledgement:
// the deleted durable's numbering. nats-server takes the answer of a durable it makes afresh before
// that durable's delivery loop starts (v2.15.4 consumer.go:1941, the loop at :1952; v2.10.29
// consumer.go:1299), so a fresh durable's answer reports neither, and the take-over's create step
// (heldDurable.finishTakeOver) treats any delivery an answer reports as resumed.
func resumes(info *natsgo.ConsumerInfo) bool {
	return info.Delivered.Consumer != 0 || info.AckFloor.Consumer != 0
}

// position is a durable's numbering, for a log line or a failure.
func position(info *natsgo.ConsumerInfo) string {
	return fmt.Sprintf("delivered=%d/%d ackfloor=%d/%d num_ack_pending=%d num_pending=%d",
		info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Consumer, info.AckFloor.Stream, info.NumAckPending, info.NumPending)
}
