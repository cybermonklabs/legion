package mergebot_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// lossRigs are lossRigsVia's rigs with the reader's connection through hold (testnats.ReplyHold).
func lossRigs(t *testing.T, wrap func(natsgo.JetStreamContext) natsgo.JetStreamContext) (reader, admin *runnerConsumerRig, hold *testnats.ReplyHold) {
	t.Helper()
	reader, admin = lossRigsVia(t, wrap, func(url string) string {
		hold = testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		return hold.URL()
	})
	return reader, admin, hold
}

// lossRigsVia are a rig whose reader's JetStream context is on a connection a bus client owns,
// dialled at the URL via gives for the server's, and an admin rig on the same stream and database
// straight on the server, which publishes the events. The reader's context is bus.JetStreamOn's on
// that connection with testnats.MaxWait, so a lookup nats.go makes on no context of the caller's
// ends at the loss or at the give-up, and under -timeout 0 at no bound a test can reach; the
// client's own requests wait to the give-up (bustest.Answered), and it reads the stream's subjects
// once an hour at most, so a hold of the stream's info holds the reader's own read alone.
func lossRigsVia(t *testing.T, wrap func(natsgo.JetStreamContext) natsgo.JetStreamContext, via func(url string) string) (reader, admin *runnerConsumerRig) {
	t.Helper()
	pool := runnerConsumerPool(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	adminConn := testnats.Connect(t, url)
	t.Cleanup(adminConn.Close)
	adminJS, err := adminConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	readerURL := via(url)
	client, err := bus.Connect([]string{readerURL}, bustest.Answered(t, bus.WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the reader's bus client: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := bus.JetStreamOn(client.Connection(), testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		js = wrap(js)
	}
	return &runnerConsumerRig{pool: pool, conn: client.Connection(), js: js, url: readerURL},
		&runnerConsumerRig{pool: pool, conn: adminConn, js: adminJS, url: url}
}

// readArms is a context whose ConsumerInfo calls arm once it has answered: Bind's read of the
// durable, which comes before the bind's own lookup (PullSubscribe), so a hold armed there holds
// that lookup alone.
type readArms struct {
	natsgo.JetStreamContext
	arm func()
}

func (r readArms) ConsumerInfo(stream, consumer string, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
	info, err := r.JetStreamContext.ConsumerInfo(stream, consumer, opts...)
	r.arm()
	return info, err
}

// A bind of the runner durable whose request a drop of its connection lost answers that loss
// while the connection is still down, and the reader binds again once the connection is back and
// applies the event the stream holds. Each row loses one request of Bind, whose reply the hold
// withholds once the server has answered it:
//   - the read of the durable;
//   - the bind's own lookup of it (PullSubscribe with natsgo.Bind sends a CONSUMER.INFO of its
//     own), held once the read has answered (readArms). The durable is bound once before, so the
//     read finds it as Bind would keep it and the lookup is the next CONSUMER.INFO the bind sends:
//     a durable the read finds absent is created first, and that create's own reads would meet the
//     hold;
//   - the create of the absent durable, which lands: the bind once the connection is back reads
//     the durable it made and writes nothing;
//   - the update in place of a durable the admin made with another acknowledgement wait, which
//     lands: the bind once back finds it as Bind keeps it and writes nothing;
//   - the read of the stream's identity after the bind.
//
// The create and update rows read the durable's creation time once the write has landed and once
// the reader applied the event, and count the creates and updates of the durable the reader sent:
// a monitor straight on the server sees every message, and once the event is applied the
// reader's connection publishes a marker, so every write it sent before is counted when the
// monitor reaches it. The reader's context is on a connection a bus client owns
// (bus.JetStreamOn), whose requests end their wait at the loss of that connection; every call the
// row makes takes the test's give-up (testwait.Context) shown with a deadline
// (clock.WithShownDeadline), so under -timeout 0, where it has none, no default bound of nats.go's
// applies either.
//
// The controls are still waiting at the give-up, where the row fails naming the bind whose request
// the drop lost: the read row on a context the bus did not build (conn.JetStream), whose
// ConsumerInfo nothing ends at the drop; the lookup row with PullSubscribe left to nats.go's
// context (no namedRequests.PullSubscribe), whose lookup nothing ends at the drop and which binds
// with no consumer read once that lookup has run out (nats.go@v1.55.0 js.go:1851), after which the
// stream read fails instead. The create row has two: Bind deleting the durable its read finds and
// creating it again fails it at "the bind made it again", and Bind writing the durable its read
// finds whatever its settings fails it at "creates and updates of the durable". A create made again
// with the same settings is no such control: nats.go's AddConsumer reads the durable first and
// sends nothing for one that matches (nats.go@v1.55.0 jsm.go:455-468).
func TestARunnerBindLostWithItsConnectionBindsAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	const bindStep = "bind runner durable"
	durable := bus.DispatchMergeBotRunnerDurable
	lookup := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + durable
	for _, row := range []struct {
		name, step, prefix string
		// afterRead holds prefix only once Bind's read of the durable has answered, on a durable
		// the reader bound once before.
		afterRead bool
		// other has the admin make the durable before with an acknowledgement wait of its own,
		// which Bind updates in place.
		other bool
		// writes has the row read the durable's creation time and count the reader's creates and
		// updates of it.
		writes bool
	}{
		{name: "the durable's read", step: bindStep, prefix: lookup},
		{name: "the bind's lookup", step: "subscribe to runner durable", prefix: lookup, afterRead: true},
		{name: "the durable's create", step: bindStep, prefix: create, writes: true},
		{name: "the durable's update", step: bindStep, prefix: create, other: true, writes: true},
		{name: "the stream's identity read after the bind", step: "read the runner durable's stream identity", prefix: "$JS.API.STREAM.INFO." + bus.Stream},
	} {
		t.Run(row.name, func(t *testing.T) {
			var hold *testnats.ReplyHold
			ctx, _ := envoyclock.WithShownDeadline(testwait.Context(t))
			armed := make(chan *testnats.HeldReplies, 1)
			var arm sync.Once
			var armOn atomic.Bool
			holdRow := func() {
				if armOn.Load() {
					arm.Do(func() { armed <- hold.Hold(row.prefix) })
				}
			}
			var wrap func(natsgo.JetStreamContext) natsgo.JetStreamContext
			if row.afterRead {
				wrap = func(js natsgo.JetStreamContext) natsgo.JetStreamContext {
					return readArms{JetStreamContext: js, arm: holdRow}
				}
			}
			reader, admin, h := lossRigs(t, wrap)
			hold = h
			admin.publish(t, "started", "run-lost-bind")
			c := reader.consumer(t, "acme/widgets")
			if row.afterRead {
				if err := c.Bind(ctx); err != nil {
					t.Fatalf("control: the bind that makes the durable, with nothing held: %v", err)
				}
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if row.other {
				if _, err := admin.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
					Durable: durable, FilterSubjects: []string{contracts.MergeBotRunSubject("infra", ">")},
					AckPolicy: natsgo.AckExplicitPolicy, AckWait: 2 * time.Second, MaxAckPending: 1, MaxDeliver: -1,
				}, natsgo.Context(testnats.Context(t))); err != nil {
					t.Fatalf("control: the admin's durable with an acknowledgement wait of its own: %v", err)
				}
			}
			var seen *natsgo.Subscription
			if row.writes {
				monitor := testnats.Connect(t, admin.url)
				t.Cleanup(monitor.Close)
				var err error
				if seen, err = monitor.SubscribeSync(">"); err != nil {
					t.Fatalf("subscribe the monitor: %v", err)
				}
				if err := monitor.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the monitor's subscription: %v", err)
				}
			}
			armOn.Store(true)
			if !row.afterRead {
				holdRow()
			}
			bound := make(chan error, 1)
			go func() { bound <- c.Bind(ctx) }()
			held := testwait.Receive(t, "the hold to be armed", armed)
			testwait.Receive(t, "the hold to withhold the reply to "+row.name, held.Withheld())
			hold.Cut()
			err := testwait.Receive(t, "the bind whose request the drop lost to answer", bound)
			if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), row.step) {
				t.Fatalf("the bind whose request the drop lost answered %v, want %q failing with the loss (bus.ErrRequestLostWithConnection)", err, row.step)
			}
			var landed *natsgo.ConsumerInfo
			if row.writes {
				landed = durableInfo(t, admin)
				if landed.Config.AckWait != 500*time.Millisecond {
					t.Fatalf("%s: the durable's acknowledgement wait is %s once the write the drop lost an answer of was made, want the reader's 500ms: the write did not land", row.name, landed.Config.AckWait)
				}
			}

			hold.Restore()
			running := reader.run(t, c)
			awaitWrittenOnceBack(t, reader, running)
			if !row.writes {
				return
			}
			if after := durableInfo(t, admin); !after.Created.Equal(landed.Created) {
				t.Fatalf("%s: the durable was created at %s once the connection was back, want %s: the bind made it again", row.name, after.Created, landed.Created)
			}
			const marker = "runner.loss.marker"
			if err := reader.conn.Publish(marker, nil); err != nil {
				t.Fatalf("publish the marker: %v", err)
			}
			if err := reader.conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the marker: %v", err)
			}
			writes := 0
			for {
				msg, err := seen.NextMsgWithContext(testnats.Context(t))
				if err != nil {
					t.Fatalf("the monitor read no marker: %v", err)
				}
				if strings.HasPrefix(msg.Subject, create) {
					writes++
				}
				if msg.Subject == marker {
					break
				}
			}
			if writes != 1 {
				t.Fatalf("%s: the reader sent %d creates and updates of the durable, want the one the drop lost an answer of: the bind once the connection was back must read the durable and write nothing", row.name, writes)
			}
		})
	}
}

func durableInfo(t *testing.T, admin *runnerConsumerRig) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := admin.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable, natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the runner durable straight on the server: %v", err)
	}
	return info
}

// A message whose stream's identity read (ReadOne's StreamInfo) a drop of the reader's connection
// lost is not applied: ReadOne answers that loss while the connection is still down, and once the
// connection is back the reader binds again and applies the message the durable delivers again.
// The reader's context is on a connection a bus client owns (bus.JetStreamOn), whose StreamInfo
// ends its wait at the loss of that connection; ReadOne takes the test's give-up shown with a
// deadline (clock.WithShownDeadline).
//
// The control is a reader on a context the bus did not build (conn.JetStream): nothing ends its
// StreamInfo at the drop, so it is still waiting at the give-up, where the row fails naming the
// read whose identity read the drop lost.
func TestARunnerIdentityReadLostWithItsConnectionNaksAndBindsAgain(t *testing.T) {
	t.Parallel()
	reader, admin, hold := lossRigs(t, nil)
	ctx, _ := envoyclock.WithShownDeadline(testwait.Context(t))
	admin.publish(t, "started", "run-lost-identity")
	c := reader.consumer(t, "acme/widgets")
	if err := c.Bind(ctx); err != nil {
		t.Fatalf("control: the bind with nothing held: %v", err)
	}
	held := hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
	read := make(chan error, 1)
	go func() { read <- c.ReadOne(ctx) }()
	testwait.Receive(t, "the hold to withhold the reply to the message's stream identity read", held.Withheld())
	hold.Cut()
	err := testwait.Receive(t, "the read whose identity read the drop lost to answer", read)
	if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "the runner durable's stream") {
		t.Fatalf("the read whose identity read the drop lost answered %v, want the stream identity's read failing with the loss (bus.ErrRequestLostWithConnection)", err)
	}
	if writes, _ := admin.counts(t); writes != 0 {
		t.Fatalf("the message was applied %d times before its stream's identity was read", writes)
	}

	hold.Restore()
	running := reader.run(t, c)
	awaitWrittenOnceBack(t, reader, running)
}

// identityGate is a context whose StreamInfo, when it fails, answers only once gate is closed, so a
// row can have Bind's cleanup after the failed read meet a reconnect that holds the connection's
// lock.
type identityGate struct {
	natsgo.JetStreamContext
	gate <-chan struct{}
}

func (g identityGate) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	info, err := g.JetStreamContext.StreamInfo(stream, opts...)
	if err != nil {
		<-g.gate
	}
	return info, err
}

// A bind whose read of the stream's identity a drop of its connection lost answers that loss while
// a reconnect's handshake holds nats.go's connection lock (testnats.HandshakeHold,
// HoldReconnectUntilEnded), and once the handshake is let through the reader binds again and
// applies the event. The proxy withholds the read's request, the hold drops the connection and
// holds the reconnect's handshake, and only then does the read's failure reach Bind
// (identityGate); the lock is still held when Bind has answered (testnats.RequireLockHeld). The
// subscription Bind made goes on a goroutine of its own, since nats.go's Unsubscribe waits for that
// lock.
//
// The control is Bind unsubscribing before it answers: it waits for the lock the held handshake
// keeps, so the row fails at the give-up, naming the bind whose identity read the drop lost.
func TestARunnerBindWhoseIdentityReadTheDropLostAnswersWhileAReconnectHoldsTheLock(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(open)
	var hold *testnats.HandshakeHold
	reader, admin := lossRigsVia(t, func(js natsgo.JetStreamContext) natsgo.JetStreamContext {
		return identityGate{JetStreamContext: js, gate: gate}
	}, func(url string) string {
		hold = testnats.StartHandshakeHold(t, url)
		return hold.URL()
	})
	ctx, _ := envoyclock.WithShownDeadline(testwait.Context(t))
	admin.publish(t, "started", "run-lost-identity-held")
	c := reader.consumer(t, "acme/widgets")
	withheld := hold.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
	bound := make(chan error, 1)
	go func() { bound <- c.Bind(ctx) }()
	testwait.Receive(t, "the proxy to withhold the bind's read of the stream's identity", withheld.Held())
	hold.HoldReconnectUntilEnded(t, reader.conn)
	open()
	err := testwait.Receive(t, "the bind whose identity read the drop lost to answer while a reconnect holds the connection's lock", bound)
	testnats.RequireLockHeld(t, reader.conn)
	if !errors.Is(err, bus.ErrRequestLostWithConnection) || !strings.Contains(err.Error(), "read the runner durable's stream identity") {
		t.Fatalf("the bind whose identity read the drop lost answered %v, want the stream identity's read failing with the loss (bus.ErrRequestLostWithConnection)", err)
	}

	withheld.Release()
	hold.Release()
	running := reader.run(t, c)
	awaitWrittenOnceBack(t, reader, running)
}

// awaitWrittenOnceBack waits until the handlers wrote once, with the reader running, until the
// test's give-up (testwait.Until) and not within awaitWrites' minute: the reader binds again only
// once its connection is back, and no bound of the row's own may decide how long that takes.
func awaitWrittenOnceBack(t *testing.T, rig *runnerConsumerRig, running func()) {
	t.Helper()
	testwait.Until(t, "the handlers to write once, the reader bound again once its connection is back (the last read is the count)", func() (int, bool) {
		running()
		writes, _ := rig.counts(t)
		return writes, writes == 1
	})
}
