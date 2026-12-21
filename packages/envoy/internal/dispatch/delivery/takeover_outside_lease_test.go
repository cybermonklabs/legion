package delivery

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over whose step after its bind fails stops delivering only once it has given its consumer
// lease up (endTakeOver): another process's try of the lease takes it while the stop still waits for
// a handler.
//
// The durable is missing, so the take-over creates it and then records the subject it bound
// (recordBound) as its first token write, which the pool holds as it begins
// (refusedDials.holdFirstWrite). Meanwhile the row publishes a message, which the durable delivers
// to the take-over's subscription, and holds its handler. The row then gives the hold's row to
// another holder, so the record, let go, finds the hold lost; the row moves the hold clock past the
// wait before the record's next try, which the lost hold ends. The stop then begins, and once it has
// armed its give-up (intakeTuning.stopArmed) the row tries the lease from another process while the
// handler is still held, and lets the handler go only after that try.
//
// The control is the code of c88e5ff8, where the take-over stopped delivering inside the lease: the
// other process's try finds the lease held and the row fails there.
func TestATakeOverWhoseRecordFailsStopsDeliveringOutsideItsLease(t *testing.T) {
	t.Parallel()
	dials := &refusedDials{holdFirstWrite: make(chan struct{}), writeHeld: make(chan context.Context, 1)}
	var letGo sync.Once
	letWriteGo := func() { letGo.Do(func() { close(dials.holdFirstWrite) }) }
	r := newLeaseLossRigOn(t, dials.leases)
	t.Cleanup(letWriteGo)
	ctx := testwait.Context(t)
	holdClock := r.d.holdClock.(*clocktest.Fake)
	began := holdClock.Now()

	handling := make(chan struct{}, 1)
	release := make(chan struct{})
	var releasing sync.Once
	letHandlerGo := func() { releasing.Do(func() { close(release) }) }
	t.Cleanup(letHandlerGo)
	r.d.key = intakeKeyWithoutWindow
	r.d.handle = func(delivery *intakeDelivery, message intakeMessage) {
		select {
		case handling <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-delivery.handling.Done():
		}
		delivery.handBack(message.msg)
	}
	stopping := make(chan struct{})
	var stopped sync.Once
	armed := func() { stopped.Do(func() { close(stopping) }) }
	r.d.tuning.stopArmed.Store(&armed)

	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
	testwait.Receive(t, "the record's token write to begin its first statement", dials.writeHeld)
	publishPullRequestEnvelope(t, r.d.nats, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	testwait.Receive(t, "the message published once the durable was created to reach its handler", handling)
	if _, err := r.pool.Exec(ctx, `update duty_holds set holder = gen_random_uuid() where name = $1`, intakeHoldName(r.d.name)); err != nil {
		t.Fatalf("give the hold's row to another holder: %v", err)
	}
	letWriteGo()
	retry := began.Add(takeOverFirstRetry)
	holdClock.AwaitArmedAt(t, "the wait before the record's next try", retry)
	holdClock.Set(retry)
	testwait.Receive(t, "the take-over's stop to arm its give-up once its record failed (intakeTuning.stopArmed)", stopping)

	var lines lockedBuffer
	if !r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) {
		t.Fatalf("another process's try of the consumer lease did not take it while the take-over's stop waited for its handler: %v", loggedMessages(loggedRecords(&lines)))
	}
	select {
	case <-attempted:
		t.Fatal("control: the attempt returned before its handler was let go, so the try ran after the stop")
	default:
	}
	letHandlerGo()
	testwait.Receive(t, "the attempt to return once its handler was let go", attempted)
	if written, ok := r.loggedError("dispatch delivery: record the intake's deliver subject"); !ok || !strings.Contains(written, errHoldNotHeld.Error()) {
		t.Fatalf("the take-over logged its record's failure %q (%v), want it given up with the hold lost", written, ok)
	}
	if r.d.subject != "" {
		t.Fatalf("the intake delivers at %s after its record failed, want nothing", r.d.subject)
	}
}

// A take-over that skips, its consumer lease held by another process, leaves no subscription to
// the fresh deliver subject it subscribed to before the lease (attempt, endTakeOver): the server
// lists no subscription on any deliver subject the intake minted, once the intake's connection has
// made a round trip after the attempt.
//
// The control is the same code without the drop of a subscription the take-over did not adopt
// (endTakeOver): the fresh subscription stays, and the row fails at the server's list. The code of
// c88e5ff8 cannot show it: it subscribed only under the lease, and minted no subject on a skip.
func TestATakeOverThatSkipsLeavesNoFreshSubscription(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	observer := testnats.Connect(t, testnats.URL(t))
	minted := mintedSubjects(r.d)
	var lines lockedBuffer
	held := duty.Exclusive(ctx, slog.New(slog.NewJSONHandler(&lines, nil)), r.other, consumerLease(r.d.name), time.Time{}, 0, func(context.Context) {
		r.d.attempt(ctx)
	})
	if !held {
		t.Fatalf("control: another process did not hold the consumer lease across the attempt: %v", loggedMessages(loggedRecords(&lines)))
	}
	if _, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("control: the durable after the attempt answered %v, want it still missing: the take-over ran rather than skipped", err)
	}
	r.requireNoFreshSubscription(t, ctx, observer, minted())
}

// A take-over whose read under its consumer lease finds the durable bound to a subject no hold
// records (boundElsewhere) leaves no subscription to the fresh deliver subject it subscribed to
// before the lease, and the durable as that process bound it.
//
// The attempt's read before the lease finds no durable; as the attempt subscribes, a process of
// the build before holds creates the durable and binds it on a connection of its own (subscribing),
// so only the take-over's read under the lease finds it bound elsewhere. The control is the same as
// TestATakeOverThatSkipsLeavesNoFreshSubscription's.
func TestATakeOverThatFindsTheDurableBoundElsewhereLeavesNoFreshSubscription(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	observer := testnats.Connect(t, testnats.URL(t))
	js, err := observer.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the other process's JetStream context: %v", err)
	}
	elsewhere := startingAt(r.d.config(r.d.tuning), 1)
	minted := mintedSubjects(r.d)
	bound := make(chan error, 1)
	var binding sync.Once
	r.d.subscribing = func() {
		binding.Do(func() {
			_, err := js.AddConsumer(bus.Stream, &elsewhere)
			if err == nil {
				_, err = observer.SubscribeSync(elsewhere.DeliverSubject)
			}
			if err == nil {
				err = observer.FlushWithContext(ctx)
			}
			bound <- err
		})
	}
	r.d.attempt(ctx)
	if err := testwait.Receive(t, "the other process to bind the durable as the attempt subscribed", bound); err != nil {
		t.Fatalf("bind the durable from the other process: %v", err)
	}
	if !loggedMessage(r.logs(), "dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go") {
		t.Fatalf("control: the take-over's read under the lease did not find the durable bound elsewhere; it logged %q", loggedMessages(r.logs()))
	}
	info, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name)
	if err != nil || !info.PushBound || info.Config.DeliverSubject != elsewhere.DeliverSubject {
		t.Fatalf("the durable after the take-over found it bound elsewhere = %+v (%v), want it bound at %s as the other process left it", info, err, elsewhere.DeliverSubject)
	}
	r.requireNoFreshSubscription(t, ctx, observer, minted())
}

// mintedSubjects wraps d's config so that each deliver subject it mints is noted, and answers the
// subjects minted so far.
func mintedSubjects(d *heldDurable) func() []string {
	var mu sync.Mutex
	var minted []string
	config := d.config
	d.config = func(tuning *intakeTuning) natsgo.ConsumerConfig {
		wanted := config(tuning)
		mu.Lock()
		defer mu.Unlock()
		minted = append(minted, wanted.DeliverSubject)
		return wanted
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(minted)
	}
}

// requireNoFreshSubscription fails the test unless the intake delivers nothing and the server, once
// the intake's connection has made a round trip, lists no subscription on any of minted, the deliver
// subjects the intake minted, of which the attempt must have minted one.
func (r *leaseLossRig) requireNoFreshSubscription(t *testing.T, ctx context.Context, observer *natsgo.Conn, minted []string) {
	t.Helper()
	if len(minted) == 0 {
		t.Fatal("control: the attempt minted no deliver subject, so it subscribed to none before the lease")
	}
	if r.d.subject != "" {
		t.Fatalf("the intake delivers at %s after a take-over that bound nothing", r.d.subject)
	}
	if err := r.conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the intake's connection after the attempt: %v", err)
	}
	for _, subject := range minted {
		if subs := testnats.Subscriptions(t, observer, subject); len(subs) != 0 {
			t.Fatalf("the take-over that bound nothing left its fresh subscription on %s: %v", subject, subs)
		}
	}
}
