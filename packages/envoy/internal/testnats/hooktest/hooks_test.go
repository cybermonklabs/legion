//go:build odatrace

package hooktest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each test below holds the hooked server at one hold point and shows the hold is real: the
// point is reached, what the server was about to do there does not happen while it is held, and
// it happens once the hold is released. Each runs its control first, the same action unheld, so
// the reading that sees nothing while the hold parks the server is one that does see the action
// land. Removing the point from the hooked server (forced-order.sh -drop <point>) fails the test,
// at the wait for the hold to be reached.

// held is how long a test watches for what a hold keeps from happening, and reachWithin how long
// it waits for a call or a receive the release lets happen.
const (
	held        = 500 * time.Millisecond
	reachWithin = 30 * time.Second
)

// heldConsumer is a lone server's stream HOLD with three messages, and C, a durable pull consumer
// of it whose acks a test holds on their way to C's state file.
type heldConsumer struct {
	srv   *testnats.Server
	hooks *testnats.Hooks
	sub   *natsgo.Subscription
}

func newHeldConsumer(t *testing.T) *heldConsumer {
	t.Helper()
	srv, uri := testnats.Start(t)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "HOLD", Subjects: []string{"hold.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for i := range 3 {
		if _, err := js.Publish(fmt.Sprintf("hold.%d", i+1), nil); err != nil {
			t.Fatalf("publish message %d: %v", i+1, err)
		}
	}
	if _, err := js.AddConsumer("HOLD", &natsgo.ConsumerConfig{Durable: "C", AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Minute}); err != nil {
		t.Fatalf("create the consumer: %v", err)
	}
	sub, err := js.PullSubscribe("", "C", natsgo.Bind("HOLD", "C"))
	if err != nil {
		t.Fatalf("bind the consumer: %v", err)
	}
	return &heldConsumer{srv: srv, hooks: hooks, sub: sub}
}

// ackNext fetches C's next message and acks it, waiting for the server to take the ack.
func (c *heldConsumer) ackNext(t *testing.T) {
	t.Helper()
	msgs, err := c.sub.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch C's next message: %d messages, %v", len(msgs), err)
	}
	if err := msgs[0].AckSync(natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("ack C's message: %v", err)
	}
}

// state is C's state as the file named file in its directory holds it, or nil while there is no
// such file or it does not decode (v2.10.29 writes o.dat in place, so a read can meet it half
// written).
func (c *heldConsumer) state(t *testing.T, file string) *natsserver.ConsumerState {
	t.Helper()
	buf, err := os.ReadFile(filepath.Join(c.srv.StoreDir(), "jetstream", "$G", "streams", "HOLD", "obs", "C", file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read C's %s: %v", file, err)
	}
	state, err := natsserver.MeasureDecodeConsumerState(buf)
	if err != nil {
		return nil
	}
	return state
}

// awaitFloor waits for C's file to hold the ack floor floor. The wait ends on that state, through
// the shared wait with no bound of its own (testwait.Until): the server's flusher writes the file
// after the ack lands, which a loaded machine delays without anything being wrong, so a fixed span
// (reachWithin, before) failed the row when the write came late.
func (c *heldConsumer) awaitFloor(t *testing.T, file string, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("C's %s to reach ack floor %d", file, floor), func() (string, bool) {
		state := c.state(t, file)
		return fmt.Sprintf("%+v", state), state != nil && state.AckFloor.Stream == floor
	})
}

// staysBelow watches C's file for held, and fails when it reaches the ack floor floor.
func (c *heldConsumer) staysBelow(t *testing.T, file string, floor uint64) {
	t.Helper()
	// A hold that holds leaves the file as it was. No read tells that from a write still to come,
	// and the held write runs on the server's own goroutine, which no other connection orders.
	for end := time.Now().Add(held); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if state := c.state(t, file); state != nil && state.AckFloor.Stream >= floor {
			t.Fatalf("C's %s reached ack floor %d while the write was held: %+v", file, state.AckFloor.Stream, state)
		}
	}
}

// ackFloor takes the events carrying a consumer state whose ack floor is floor.
func ackFloor(floor uint64) testnats.Match {
	return testnats.Where(fmt.Sprintf("ack floor %d", floor), func(e testnats.Event) bool {
		return e.State != nil && e.State.AckFloor.Stream == floor
	})
}

func TestForcedOrderHoldsAStateWriteBeforeItsIO(t *testing.T) {
	c := newHeldConsumer(t)
	// Control: an unheld ack reaches o.dat, so the reading below sees a write land.
	c.ackNext(t)
	c.awaitFloor(t, "o.dat", 1)

	hold := c.hooks.Hold(testnats.WritePreIO, testnats.OnServer(c.srv), testnats.Consumer("C"), ackFloor(2))
	c.ackNext(t)
	t.Logf("held %s", hold.Reached(t))
	c.staysBelow(t, "o.dat", 2)
	hold.Release()
	c.awaitFloor(t, "o.dat", 2)
}

func TestForcedOrderHoldsAStateWriteBeforeItsRename(t *testing.T) {
	c := newHeldConsumer(t)
	c.ackNext(t)
	c.awaitFloor(t, "o.dat", 1)

	if ok, why := testnats.WritePreRename.Exists(); !ok {
		// nats-server v2.10.29 has no rename to hold before: it writes o.dat itself. Show that,
		// so a later version that brings the rename back fails here until its point is added.
		mark := c.hooks.Mark()
		c.ackNext(t)
		c.awaitFloor(t, "o.dat", 2)
		c.hooks.Await(t, testnats.Point("write.written"), testnats.OnServer(c.srv), testnats.Consumer("C"), ackFloor(2), testnats.After(mark))
		if state := c.state(t, "o.dat.tmp"); state != nil {
			t.Fatalf("nats-server %s left o.dat.tmp, holding %+v: it writes through a temporary file after all", natsserver.VERSION, state)
		}
		t.Logf("nats-server %s has no %s: %s", natsserver.VERSION, testnats.WritePreRename, why)
		return
	}
	hold := c.hooks.Hold(testnats.WritePreRename, testnats.OnServer(c.srv), testnats.Consumer("C"), ackFloor(2))
	c.ackNext(t)
	t.Logf("held %s", hold.Reached(t))
	if state := c.state(t, "o.dat.tmp"); state == nil || state.AckFloor.Stream != 2 {
		t.Fatalf("o.dat.tmp holds %+v while the rename is held, want the new state, ack floor 2", state)
	}
	c.staysBelow(t, "o.dat", 2)
	hold.Release()
	c.awaitFloor(t, "o.dat", 2)
}

// answer runs request on a goroutine of its own and hands back its error. A held request carries
// no timer of its own but the test's deadline (testwait.Context, testnats.MaxWait): a request
// bounded by a span of its own times out at the client while its hold still holds once the test
// runs late, and that timeout comes back here like an answer.
func answer(request func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- request() }()
	return done
}

// timedOut reports whether err is the client giving up on its request, not the server answering
// it: a held request's one bound is the test's deadline, so this is the test running out of time
// while the hold held, and a row says so rather than call it an answer.
func timedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout)
}

// answeredWhileHeld fails t for err, which a held request's channel gave while the row required
// no answer: as an answer, or as the client giving up with no answer (timedOut), which with the
// request bounded by the test's deadline means the test ran out of time while the hold held.
func answeredWhileHeld(t *testing.T, what string, err error) {
	t.Helper()
	if timedOut(err) {
		t.Fatalf("%s: the client gave up on it while held, with no answer from the server (%v)", what, err)
	}
	t.Fatalf("%s answered while held (%v)", what, err)
}

// answered fails t unless done answers nil. It waits for the answer until the test binary's
// deadline (testwait.Receive).
func answered(t *testing.T, done <-chan error, what string) {
	t.Helper()
	if err := testwait.Receive(t, what, done); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// unanswered fails t when done answers within held. The window is this package's subject, that a
// hold holds: a held request answers, if at all, on the server goroutine the hold parks, which no
// request on another connection orders, and one on the same path waits behind the held one.
func unanswered(t *testing.T, done <-chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		answeredWhileHeld(t, what, err)
	case <-time.After(held):
	}
}

// heldStream is a lone server with the stream HOLD, and a JetStream client of it whose requests
// wait until the test's deadline (testnats.MaxWait), so a held one never times out short of it.
func heldStream(t *testing.T) (*testnats.Server, *testnats.Hooks, *natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	srv, uri := testnats.Start(t)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "HOLD", Subjects: []string{"hold.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	return srv, hooks, conn, js
}

func TestForcedOrderHoldsAnAPIRequestBeforeItIsServed(t *testing.T) {
	srv, hooks, conn, _ := heldStream(t)
	const subject = "$JS.API.STREAM.INFO.HOLD"
	info := func() <-chan error {
		ctx := testwait.Context(t)
		return answer(func() error {
			_, err := conn.RequestWithContext(ctx, subject, nil)
			return err
		})
	}
	answered(t, info(), "the unheld stream info")

	// A lone server's clients are in $G; the request reaches the API in the system account, so
	// the account matched here is the one the request's own header names.
	hold := hooks.Hold(testnats.APIWorker, testnats.OnServer(srv), testnats.InAccount("$G"), testnats.Subject(subject))
	done := info()
	t.Logf("held %s", hold.Reached(t))
	unanswered(t, done, "the stream info")
	hold.Release()
	answered(t, done, "the stream info")
}

func TestForcedOrderHoldsAPublishBeforeItIsMatched(t *testing.T) {
	srv, uri := testnats.Start(t)
	hooks := testnats.Hook(t)
	publisher, err := testnats.ConnectSeed(t, uri, "", natsgo.Name("publisher"))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	subscriber := testnats.Connect(t, uri)
	t.Cleanup(subscriber.Close)
	sub, err := subscriber.SubscribeSync("hold.pub")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	receive := func(within time.Duration) (string, error) {
		msg, err := sub.NextMsg(within)
		if err != nil {
			return "", err
		}
		return string(msg.Data), nil
	}
	if err := publisher.Publish("hold.pub", []byte("first")); err != nil {
		t.Fatalf("publish the unheld message: %v", err)
	}
	if got, err := receive(5 * time.Second); err != nil || got != "first" {
		t.Fatalf("the unheld publish delivered %q, %v; want first", got, err)
	}

	hold := hooks.Hold(testnats.ClientPublish, testnats.OnServer(srv), testnats.Subject("hold.pub"), testnats.ClientNamed("publisher"))
	// No flush: the publisher's read loop is the goroutine the hold parks, so a PING after the
	// publish would wait for the release too.
	if err := publisher.Publish("hold.pub", []byte("second")); err != nil {
		t.Fatalf("publish the held message: %v", err)
	}
	t.Logf("held %s", hold.Reached(t))
	// The held publish escapes, if at all, on the publisher's client goroutine, which no round trip
	// on another connection orders, so the window held is the proof that the hold holds it.
	if got, err := receive(held); err == nil {
		t.Fatalf("the held publish was delivered (%q) while held", got)
	}
	hold.Release()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(msg.Data) != "second" {
		t.Fatalf("the released publish delivered %v, %v; want second, by the test's deadline", msg, err)
	}
}

// Every member of an R3 cluster applies a consumer's assignment from the meta layer before it
// creates the consumer. Held on all three, the create gets no answer; released, it is answered.
func TestForcedOrderHoldsAConsumerAssignmentBeforeItsServersApplyIt(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "META", Subjects: []string{"meta.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	create := func(name string) <-chan error {
		return answer(func() error {
			_, err := js.AddConsumer("META", &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy})
			return err
		})
	}
	answered(t, create("M"), "the unheld create of M")

	holds := make([]*testnats.Hold, len(cluster.Servers))
	for i, srv := range cluster.Servers {
		holds[i] = hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream("META"), testnats.Consumer("N"))
	}
	done := create("N")
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	// No member may answer the create while each is parked before it applies the assignment. No
	// fact orders that answer against a read here: each member applies the meta layer's entries in
	// order, so a later request on the same path (another consumer's create) waits behind the held
	// one and cannot serve as a barrier. So the row gives the answer a window it must not win,
	// assignedWindow. A hold that holds answers never, and the create's one bound is the test's
	// deadline (testnats.MaxWait above), so a correct run fails here only when that deadline comes
	// inside the window, and then as the client's timeout, not as an answer (answeredWhileHeld).
	// The window's cost is to miss a broken hold that answers later than it. A read of the channel
	// once, with no window, missed such a hold every time: a hook that reports each point reached
	// and parks nothing let the answer through after the read.
	select {
	case err := <-done:
		answeredWhileHeld(t, "the create of N", err)
	case <-time.After(assignedWindow):
	}
	for _, hold := range holds {
		hold.Release()
	}
	answered(t, done, "the create of N")
}

// assignedWindow is how long TestForcedOrderHoldsAConsumerAssignmentBeforeItsServersApplyIt watches
// for an answer to the held create. Timed on a build Job of six CPUs, five runs each, the create is
// answered 57 to 59 ms after the holds are released, and, with a hook that parks nothing, 57 to
// 62 ms after the third hold is reached, so 5 s is about 80 times the longest; a CI runner is
// slower than that Job.
const assignedWindow = 5 * time.Second

func TestForcedOrderHoldsACommittedEntryBeforeItsLeaderStoresIt(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	hooks := testnats.Hook(t)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "APPLY", Subjects: []string{"apply.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	// Control: an unheld publish is acknowledged, once the stream's leader has stored it.
	if _, err := js.Publish("apply.first", nil); err != nil {
		t.Fatalf("the unheld publish: %v", err)
	}
	info, err := js.StreamInfo("APPLY")
	if err != nil || info.Cluster == nil || cluster.Member(info.Cluster.Leader) < 0 {
		t.Fatalf("the stream's leader: %+v, %v", info, err)
	}
	leader := cluster.Servers[cluster.Member(info.Cluster.Leader)]

	hold := hooks.Hold(testnats.StreamApply, testnats.OnServer(leader), testnats.Stream("APPLY"), testnats.Subject("apply.second"))
	ack, err := js.PublishAsync("apply.second", nil)
	if err != nil {
		t.Fatalf("publish the held message: %v", err)
	}
	reached := hold.Reached(t)
	t.Logf("held %s", reached)
	if reached.Server != leader.Name() || reached.Seq != 2 {
		t.Fatalf("held %s, want stream sequence 2 on the leader, %s", reached, leader.Name())
	}
	// The acknowledgement comes, if at all, from the leader's apply the hold parks, which no request
	// on another connection orders, so the window held is the proof that the hold holds it.
	select {
	case got := <-ack.Ok():
		t.Fatalf("the publish was acknowledged (sequence %d) while its leader's apply was held", got.Sequence)
	case err := <-ack.Err():
		t.Fatalf("the held publish failed: %v", err)
	case <-time.After(held):
	}
	hold.Release()
	select {
	case got := <-ack.Ok():
		if got.Sequence != 2 {
			t.Fatalf("the released publish was acknowledged at sequence %d, want 2", got.Sequence)
		}
	case err := <-ack.Err():
		t.Fatalf("the released publish failed: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the released publish was not acknowledged by the test's deadline")
	}
}
