package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// leaseLossRig is the delivery intake of a row that loses the answer of a take-over step with its
// connection, on a client that connects through a hold (testnats.ReplyHold). The intake holds its
// durable's hold on a fake hold clock the row never moves, so no bound of the take-over and no wait
// for the connection ends while the connection is down: only the row's Restore ends the outage.
// other is a second process's lease pool, from which the row tries the durable's consumer lease.
type leaseLossRig struct {
	hold  *testnats.ReplyHold
	conn  *natsgo.Conn
	pool  *store.Pool
	d     *heldDurable
	other DurableLeases
	logs  func() []map[string]any
}

// newLeaseLossRig builds the rig, its client connected with options beside the rig's own.
func newLeaseLossRig(t *testing.T, options ...bus.ConnectOption) *leaseLossRig {
	t.Helper()
	return newLeaseLossRigOn(t, deliveryTestLeases, options...)
}

// newLeaseLossRigOn is newLeaseLossRig whose intake takes its hold and its consumer lease on the
// pool leases makes over the test's database.
func newLeaseLossRigOn(t *testing.T, leases func(*testing.T, *store.Pool) DurableLeases, options ...bus.ConnectOption) *leaseLossRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()},
		append([]bus.ConnectOption{bus.WithReplicas(1), bus.WithReconnectWait(10 * time.Millisecond)}, options...)...)
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	intake := newIntake(tuningFor(t), client, pool, leases(t, pool), nil, events.NewBroker(), nil, NewAttributor())
	d := &intake.heldDurable
	d.holdClock = fakeIntakeClock()
	t.Cleanup(func() {
		stopping, cancel := context.WithTimeout(context.Background(), intakeStopBudget)
		defer cancel()
		d.stop(stopping)
	})
	if d.takeHold(ctx); !d.holds() {
		t.Fatal("take the intake's hold, though the test's database is its own")
	}
	other := deliveryTestLeases(t, storetest.SecondProcess(t, &store.Store{Pool: pool}).Pool)
	return &leaseLossRig{hold: hold, conn: client.Connection(), pool: pool, d: d, other: other, logs: logs}
}

// cutAt holds the replies to the requests whose subject starts with prefix and starts an attempt
// on a goroutine of its own, as the intake's poll does (heldDurable.run). Once the hold has
// withheld a reply, it cuts the connection, refusing every reconnect until Restore, and waits for
// nats.go to read the connection down. It answers a channel the attempt closes as it returns.
func (r *leaseLossRig) cutAt(t *testing.T, ctx context.Context, prefix string) <-chan struct{} {
	t.Helper()
	held := r.hold.Hold(prefix)
	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case <-attempted:
			t.Fatalf("the attempt returned before the hold withheld a reply on %s; its lines: %v", prefix, loggedMessages(r.logs()))
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
		return r.conn.Status().String(), !r.conn.IsConnected()
	})
	return attempted
}

// tryLease makes the second process's try of the durable's consumer lease (duty.Exclusive), whose
// lines go to logger, and reports whether it took the lease.
func (r *leaseLossRig) tryLease(ctx context.Context, logger *slog.Logger) bool {
	return duty.Exclusive(ctx, logger, r.other, consumerLease(r.d.name), time.Time{}, 0, func(context.Context) {})
}

// keptDurable leaves the delivery durable as takeOver keeps it (takeOverStart, keptConfig):
// unbound, with this build's config at an explicit start, and delivered more than
// intakeMaxAckPending stream sequences past its ack floor, which its first message, never
// acknowledged, holds below the start. The messages are on a subject the intake does not want
// (intakeKey), so the intake acknowledges each one it is handed rather than handle it.
func (r *leaseLossRig) keptDurable(t *testing.T) {
	t.Helper()
	js := r.d.nats.JS()
	const messages = 2*intakeMaxAckPending + 1
	for range messages {
		if _, err := js.Publish("notifications.github.acme.widgets.issue", []byte("{}")); err != nil {
			t.Fatalf("publish a message for the durable to deliver: %v", err)
		}
	}
	deployed := startingAt(r.d.config(r.d.tuning), 1)
	if _, err := js.AddConsumer(bus.Stream, &deployed); err != nil {
		t.Fatalf("create the durable the take-over keeps: %v", err)
	}
	holder, err := r.conn.Subscribe(deployed.DeliverSubject, func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil && meta.Sequence.Stream > 1 {
			_ = msg.Ack()
		}
	})
	if err != nil {
		t.Fatalf("subscribe as the durable's holder: %v", err)
	}
	var (
		info *natsgo.ConsumerInfo
		read error
	)
	waitFor(t, func() bool {
		info, read = js.ConsumerInfo(bus.Stream, r.d.name)
		return read == nil && info.Delivered.Stream == messages && info.AckFloor.Stream == 0 && info.NumAckPending == 1
	}, func() string {
		return fmt.Sprintf("the holder was not delivered every message with only the first unacknowledged: %+v, %v", info, read)
	})
	if err := holder.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the durable's holder: %v", err)
	}
	waitFor(t, func() bool {
		info, read = js.ConsumerInfo(bus.Stream, r.d.name)
		return read == nil && !info.PushBound
	}, func() string {
		return fmt.Sprintf("the durable still reads bound once its holder unsubscribed: %+v, %v", info, read)
	})
}

// requireBoundOnce requires the durable to deliver to this intake after the take-over, with this
// build's config (wanted's filter, ack policy, ack wait, max ack pending and generation), as the
// stream's one consumer, bound once: the intake logged one bind.
//
// The bind may keep the durable or create it again. An update the drop cut off may have reached
// the server, which then moved the message still pending onto this intake's subject, and the
// intake may have acknowledged it before the cut; the attempt after the reconnect then reads a
// durable with nothing past its floor, which takeOverStart creates again there rather than keep.
func (r *leaseLossRig) requireBoundOnce(t *testing.T, wanted natsgo.ConsumerConfig) {
	t.Helper()
	r.requireBoundOnceTo(t, r.d.subject, wanted)
}

// requireBoundOnceTo is requireBoundOnce for the intake that delivers at subject, empty while it
// delivers nothing, which need not be the rig's: the intakes a test builds log to one tuning.
func (r *leaseLossRig) requireBoundOnceTo(t *testing.T, subject string, wanted natsgo.ConsumerConfig) {
	t.Helper()
	if subject == "" {
		t.Fatalf("the intake delivers nothing after the attempt, want it bound; its lines: %v", loggedMessages(r.logs()))
	}
	js := r.d.nats.JS()
	var (
		info *natsgo.ConsumerInfo
		read error
	)
	waitFor(t, func() bool {
		info, read = js.ConsumerInfo(bus.Stream, r.d.name)
		return read == nil && info.PushBound
	}, func() string {
		return fmt.Sprintf("the durable is not push-bound after the take-over: %+v, %v", info, read)
	})
	got := info.Config
	if got.DeliverSubject != subject {
		t.Fatalf("the durable delivers on %q, want the intake's subject %q", got.DeliverSubject, subject)
	}
	if got.FilterSubject != wanted.FilterSubject || got.AckPolicy != wanted.AckPolicy || got.AckWait != wanted.AckWait ||
		got.MaxAckPending != wanted.MaxAckPending || got.Metadata[consumerGenerationKey] != wanted.Metadata[consumerGenerationKey] {
		t.Fatalf("the durable's config after the take-over = %+v, want this build's %+v", got, wanted)
	}
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if stream.State.Consumers != 1 {
		t.Fatalf("the stream holds %d consumers after the take-over, want the one durable", stream.State.Consumers)
	}
	var binds []map[string]any
	for _, record := range r.logs() {
		if record["msg"] == "dispatch delivery: NATS consumer bound" {
			binds = append(binds, record)
		}
	}
	if len(binds) != 1 {
		t.Fatalf("the intake logged the binds %v, want one", binds)
	}
}

// A take-over that keeps the durable (keepDurable) and loses its update with the connection gives
// its consumer lease up before it waits for the connection: while the connection is down, another
// process's try of the lease (duty.Exclusive) takes it. Once the connection is back, the attempt,
// which waited holding no lease, takes the lease again and takes the durable over from a read of
// its own, so the durable delivers to this intake, with this build's config, bound once. The hold
// withholds the update's answer, then cuts the connection and refuses every reconnect until the
// other process has taken the lease; the intake's hold clock, a fake the row never moves, ends no
// wait meanwhile.
//
// The control is the update tried again in place under the lease (retryHeld waiting for the
// reconnect): the other process's try finds the lease held for as long as the connection is down,
// and the row gives up waiting for it to take the lease.
func TestAKeptDurablesUpdateLostWithItsConnectionLeavesItsLeaseFreeDuringTheOutage(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	r.keptDurable(t)
	wanted := r.d.config(r.d.tuning)
	attempted := r.cutAt(t, ctx, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+r.d.name)
	r.requireLeaseFreeUntilRestored(t, ctx, attempted, wanted)
}

// requireLeaseFreeUntilRestored requires another process's try of the consumer lease to take it
// while the connection is down and the attempt, attempted until it returns, still waits for the
// connection. It then restores the connection and requires the attempt to end with the durable
// bound once (requireBoundOnce).
func (r *leaseLossRig) requireLeaseFreeUntilRestored(t *testing.T, ctx context.Context, attempted <-chan struct{}, wanted natsgo.ConsumerConfig) {
	t.Helper()
	var lines lockedBuffer
	other := slog.New(slog.NewJSONHandler(&lines, nil))
	tries := 0
	testwait.Until(t, "another process's try of the consumer lease to take it while the connection is down", func() (string, bool) {
		select {
		case <-attempted:
			t.Fatalf("the attempt returned while the connection was down, want it waiting for the connection; its lines: %v", loggedMessages(r.logs()))
		default:
		}
		tries++
		return fmt.Sprintf("%d tries, the other process's lines: %v", tries, loggedMessages(loggedRecords(&lines))), r.tryLease(ctx, other)
	})
	if r.conn.IsConnected() {
		t.Fatal("control: the connection came back before the row restored it")
	}
	r.hold.Restore()
	testwait.Receive(t, "the attempt to end once the connection was back", attempted)
	r.requireBoundOnce(t, wanted)
}

// A take-over that keeps the durable (keepDurable) gives its consumer lease up when the connection
// drops after its update's connection watch is taken and before the update goes out. The update's
// read of the connection just before the send finds it down, so it sends nothing
// (bus.RequestOnConnectionWithoutWait), and bus.RequestOnConnection's admission, under the lock mark
// keepDurable makes, answers the loss at once rather than wait for the connection (connForRequest),
// so another process's try of the lease takes it while the connection is down. The row cuts the
// connection in that moment from the client's hook before a request's send
// (bus.WithBeforeRequestSend), which runs after the watch is taken and before that read, armed once
// the take-over has adopted its subscription, since the update is the request the take-over makes
// next. The loss the take-over logs for its update is the bus's, not the update's own answer (bus:
// update consumer ...), which only an update that went out gives. Once restored, the durable is
// bound once with this build's config (requireBoundOnce).
//
// The control is the admission not reading the mark: it waits under the lease for the connection,
// within a try's bound that the fake hold clock never ends, and the row gives up waiting for the
// other process to take the lease.
func TestAKeptDurablesUpdateWhoseConnectionDropsBeforeItsWatchLeavesItsLeaseFree(t *testing.T) {
	t.Parallel()
	var hook atomic.Pointer[func()]
	r := newLeaseLossRig(t, bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour),
		bus.WithBeforeRequestSend(func() {
			if before := hook.Load(); before != nil {
				(*before)()
			}
		}))
	ctx := testwait.Context(t)
	r.keptDurable(t)
	wanted := r.d.config(r.d.tuning)
	var cut sync.Once
	down := make(chan error, 1)
	before := func() {
		r.d.mu.Lock()
		subscribed := r.d.delivering != nil
		r.d.mu.Unlock()
		if !subscribed {
			return
		}
		cut.Do(func() {
			r.hold.Cut()
			down <- testwait.InHelper("the update's send hook", "nats.go to read the connection down through the cut", func() bool {
				return !r.conn.IsConnected()
			})
		})
	}
	hook.Store(&before)
	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
	if err := testwait.Receive(t, "the cut inside the kept durable's update", down); err != nil {
		t.Fatal(err)
	}
	r.requireLeaseFreeUntilRestored(t, ctx, attempted, wanted)
	var lost []string
	for _, record := range r.logs() {
		if record["msg"] == takeOverStepRetried && record["step"] == "update NATS consumer to take it over" && record["retry_at"] == "reconnect" {
			lost = append(lost, fmt.Sprint(record["error"]))
		}
	}
	if len(lost) != 1 || !strings.Contains(lost[0], bus.ErrRequestLostWithConnection.Error()) || strings.Contains(lost[0], "update consumer") {
		t.Fatalf("the take-over logged the update's losses %q, want one, the bus's answer to an update that sent nothing (%v), not the update's own", lost, bus.ErrRequestLostWithConnection)
	}
}
