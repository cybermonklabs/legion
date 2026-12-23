package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type stopRow struct {
	server      *testnats.Server
	uri         string
	hold        *testnats.HandshakeHold
	client      *bus.Client
	conn        *natsgo.Conn
	durable     *heldDurable
	clock       *clocktest.Fake
	callClock   *clocktest.Fake
	sub         *natsgo.Subscription
	subject     string
	reconnected chan struct{}
	decided     chan struct{}
}

func startStopRow(t *testing.T, key func(*natsgo.Msg) (string, *contracts.Envelope, bool), handle func(*intakeDelivery, intakeMessage), createDurable bool) *stopRow {
	t.Helper()
	server, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	hold := testnats.StartHandshakeHold(t, uri)
	client := reconnectTestClient(t, hold.URL(), bus.WithPromptReconnect())
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	reconnected := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case reconnected <- struct{}{}:
		default:
		}
		return nil
	})
	wanted := deliveryConsumerConfig(tuningFor(t))
	if createDurable {
		if _, err := client.JS().AddConsumer(bus.Stream, &wanted); err != nil {
			t.Fatalf("create the delivery durable: %v", err)
		}
	}
	durable := newHeldDurable(tuningFor(t), client, nil, func(*intakeTuning) natsgo.ConsumerConfig { return wanted }, key, handle)
	clock := fakeIntakeClock()
	durable.clock = clock
	sub, err := durable.subscribe(wanted.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe at %s: %v", wanted.DeliverSubject, err)
	}
	row := &stopRow{server: server, uri: uri, hold: hold, client: client, conn: client.Connection(), durable: &durable, clock: clock, sub: sub, subject: wanted.DeliverSubject, reconnected: reconnected}
	row.callClock, _ = tuningFor(t).callClock.(*clocktest.Fake)
	waitFor(t, func() bool { return row.subscribers(t) == 1 }, func() string {
		return fmt.Sprintf("control: the server reports %d subscriber(s) on the deliver subject before the hold, want 1", row.subscribers(t))
	})
	return row
}

func (r *stopRow) subscribers(t *testing.T) int {
	return deliverSubjectSubscribers(t, r.server, r.subject)
}

func (r *stopRow) delivery() *intakeDelivery {
	r.durable.mu.Lock()
	defer r.durable.mu.Unlock()
	return r.durable.delivering
}

func (r *stopRow) publishPullRequestSeven(t *testing.T) {
	t.Helper()
	for range 2 {
		publishPullRequestEnvelope(t, r.client, "acme", "widgets", 7, map[string]string{
			"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
		})
	}
}

func (r *stopRow) stopUnder(ctx context.Context) func() error {
	return returned(r.startStop(ctx))
}

func returned(stopped <-chan struct{}) func() error {
	return func() error {
		<-stopped
		return nil
	}
}

func (r *stopRow) stopPassingWaits(ctx context.Context) func() error {
	if r.callClock == nil {
		return func() error {
			return errors.New("stopRow.stopPassingWaits: the row's calls wait for NATS on the real clock, so it has no wait to move; the row sets its own call clock (fakeCallClock) before it starts")
		}
	}
	stopped := r.startStop(ctx)
	return func() error {
		return testwait.InHelper("stopRow.stopPassingWaits", "the stop to return, its clocks moved past each wait for NATS it armed", func() bool {
			if closedChannel(stopped) {
				return true
			}
			wait := time.Duration(r.durable.tuning.callWait.Load())
			passNextWait(r.callClock, wait)
			passNextWait(r.clock, wait)
			return false
		})
	}
}

func (r *stopRow) startStop(ctx context.Context) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		r.durable.StopDelivering(ctx)
		close(stopped)
	}()
	return stopped
}

func (r *stopRow) startTracedStop(t *testing.T, ctx context.Context) (stopped <-chan struct{}, stopping uint64) {
	t.Helper()
	ids := make(chan uint64, 1)
	done := make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		r.durable.StopDelivering(ctx)
		close(done)
	}()
	return done, testwait.Receive(t, "the stop's goroutine to start (control)", ids)
}

func callWait(t *testing.T) time.Duration {
	return time.Duration(tuningFor(t).callWait.Load())
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func answersWhileWriteHeld(t *testing.T, conn *natsgo.Conn, what string, calls ...func() error) {
	t.Helper()
	requireAnswered(t, what, testnats.Answers(t, what, calls...))
	testnats.RequireLockHeld(t, conn)
}

func requireAnswered(t *testing.T, what string, answers []error) {
	t.Helper()
	failed := false
	for i, err := range answers {
		if err != nil {
			t.Errorf("%s %d of %d did not answer: %v", what, i+1, len(answers), err)
			failed = true
		}
	}
	if failed {
		t.FailNow()
	}
}

func watchHandBacks(t *testing.T, uri string) func() int64 {
	t.Helper()
	var naks atomic.Int64
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	if _, err := observer.Subscribe("$JS.ACK.>", func(msg *natsgo.Msg) {
		if strings.HasPrefix(string(msg.Data), "-NAK") {
			naks.Add(1)
		}
	}); err != nil {
		t.Fatalf("subscribe to the stream's acknowledgements: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the acknowledgement watch: %v", err)
	}
	return func() int64 {
		if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the acknowledgement watch: %v", err)
		}
		done := make(chan struct{})
		if err := observer.Barrier(func() { close(done) }); err != nil {
			t.Fatalf("barrier the acknowledgement watch: %v", err)
		}
		testwait.Receive(t, "the acknowledgement watch's barrier to run", done)
		return naks.Load()
	}
}

func startGivenUpRow(t *testing.T) *stopRow {
	t.Helper()
	handling := make(chan struct{}, 2)
	decided := make(chan struct{}, 2)
	row := startStopRow(t, intakeKeyWithoutWindow, func(delivery *intakeDelivery, message intakeMessage) {
		handling <- struct{}{}
		<-delivery.handling.Done()
		delivery.handBack(message.msg)
		select {
		case decided <- struct{}{}:
		default:
		}
	}, true)
	row.decided = decided
	row.publishPullRequestSeven(t)
	testwait.Receive(t, "the first message to reach its handler (control)", handling)
	waitFor(t, func() bool { return queuedBehindKeys(row.delivery()) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind their key's handler, want the second message", queuedBehindKeys(row.delivery()))
	})
	return row
}

func (r *stopRow) requireNoHandBack(t *testing.T, delivery *intakeDelivery, naks func() int64) {
	t.Helper()
	testwait.Receive(t, "every hand-back publish the delivery left running to return once the link came back", delivery.handBacksLanded())
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the intake's client once its link was back: %v", err)
	}
	if n := naks(); n != 0 {
		t.Fatalf("the server was sent %d hand-back(s) of the messages the stop withheld, want none", n)
	}
}

func (r *stopRow) reconnect(t *testing.T) {
	t.Helper()
	for len(r.reconnected) > 0 {
		<-r.reconnected
	}
	r.hold.Restore()
	r.hold.Release()
	testwait.Receive(t, "the client to reconnect through the released hold (control)", r.reconnected)
}

// Reconnecting connections do not keep a stop waiting for nats.go's lock. A live write
// does not count as a lost connection: an accepted drain keeps waiting until it ends,
// its deadline passes, the stop's context ends, or NATS reports a reconnect.
// The live-write drain rows require another check with the lock still held before ending the wait.
func TestAnIntakesStopDoesNotWaitOutAHeldHandshake(t *testing.T) {
	t.Parallel()
	t.Run("a drain NATS has not taken", func(t *testing.T) {
		fakeCallClock(t)
		row := startStopRow(t, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {}, false)
		row.hold.HoldReconnectUntilEnded(t, row.conn)
		first, second := row.stopPassingWaits(context.Background()), row.stopPassingWaits(context.Background())
		passCallWait(t, row.callClock, callWait(t), "the stop's drain")
		requireAnswered(t, "StopDelivering", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", first, second))
		row.reconnect(t)
		waitFor(t, func() bool { return !row.sub.IsValid() && row.subscribers(t) == 0 }, func() string {
			return fmt.Sprintf("after the reconnect the stopped subscription is still valid = %t and the server reports %d subscriber(s) on its deliver subject, want neither: the stop left it subscribed",
				row.sub.IsValid(), row.subscribers(t))
		})
	})

	t.Run("a given-up handler during a held handshake", func(t *testing.T) {
		fakeCallClock(t)
		row := startGivenUpRow(t)
		naks := watchHandBacks(t, row.uri)
		delivery := row.delivery()
		row.hold.HoldReconnectUntilEnded(t, row.conn)
		first, second := row.stopPassingWaits(cancelled()), row.stopPassingWaits(cancelled())
		passCallWait(t, row.callClock, callWait(t), "the stop's drain")
		requireAnswered(t, "StopDelivering", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", first, second))
		row.reconnect(t)
		row.requireNoHandBack(t, delivery, naks)
	})

	t.Run("a stop between reconnect attempts", func(t *testing.T) {
		row := startGivenUpRow(t)
		naks := watchHandBacks(t, row.uri)
		delivery := row.delivery()
		row.hold.HoldReconnectUntilEnded(t, row.conn)
		row.hold.Cut()
		testnats.AwaitLockFree(t, row.conn)
		between := row.hold.Attempts()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first, second := row.stopUnder(ctx), row.stopUnder(ctx)
		waitFor(t, func() bool { return !row.sub.IsValid() }, func() string {
			return "control: the stops' drain did not end the subscription on the down link between attempts"
		})
		row.hold.Restore()
		row.hold.AwaitAttempt(t, row.conn, between)
		cancel()
		requireAnswered(t, "StopDelivering", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", first, second))
		row.reconnect(t)
		row.requireNoHandBack(t, delivery, naks)
	})

	t.Run("a drain on a link that is down", func(t *testing.T) {
		row := startGivenUpRow(t)
		naks := watchHandBacks(t, row.uri)
		delivery := row.delivery()
		row.hold.HoldReconnectUntilEnded(t, row.conn)
		row.hold.Cut()
		testnats.AwaitLockFree(t, row.conn)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stopped := row.stopUnder(ctx)
		waitFor(t, func() bool { return !row.sub.IsValid() }, func() string {
			return "control: the stop's drain did not end the subscription on the down link between attempts"
		})
		row.reconnect(t)
		cancel()
		requireAnswered(t, "StopDelivering", testnats.Answers(t, "StopDelivering", stopped))
		row.requireNoHandBack(t, delivery, naks)
	})

	for _, answer := range []struct {
		name string
		make func(*intakeDelivery, intakeMessage)
	}{
		{"an acknowledgement begun before the stop", func(d *intakeDelivery, m intakeMessage) { d.acknowledge(m.msg) }},
		{"a head-write hand-back begun before the stop", func(d *intakeDelivery, m intakeMessage) { d.handBackOwn(m.msg, headWriteRedeliverAfter) }},
		{"a job acknowledgement begun before the stop", func(d *intakeDelivery, m intakeMessage) {
			(&JobIntake{ctx: context.Background()}).deliver(d, m)
		}},
	} {
		t.Run(answer.name, func(t *testing.T) {
			entered := make(chan struct{}, 2)
			answering := make(chan struct{}, 2)
			proceed := make(chan struct{})
			var proceeding sync.Once
			goOn := func() { proceeding.Do(func() { close(proceed) }) }
			t.Cleanup(goOn)
			fakeCallClock(t)
			row := startStopRow(t, intakeKeyWithoutWindow, func(d *intakeDelivery, m intakeMessage) {
				entered <- struct{}{}
				<-proceed
				answering <- struct{}{}
				answer.make(d, m)
			}, true)
			row.publishPullRequestSeven(t)
			testwait.Receive(t, "the first message to reach its handler (control)", entered)
			row.hold.HoldReconnectUntilEnded(t, row.conn)
			goOn()
			testwait.Receive(t, "the handler to begin its answer (control)", answering)
			first, second := row.stopPassingWaits(cancelled()), row.stopPassingWaits(cancelled())
			passCallWait(t, row.callClock, callWait(t), "the handler's answer or the stop's drain")
			requireAnswered(t, "StopDelivering", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", first, second))
		})
	}

	t.Run("a live write leaves the drain waiting until the stop context ends", func(t *testing.T) {
		tuningFor(t).callWait.Store(int64(bus.ConnLockWait))
		tuningFor(t).drainWait.Store(int64(time.Hour))
		row, release := startBufferedDrainRow(t)
		defer release()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stopped := row.startStop(ctx)
		awaitDrainWait(t, row)
		next := row.clock.Now().Add(drainCheckEvery)
		row.clock.AwaitArmedAt(t, "the drain wait's first connection check", next)
		row.hold.HoldWriteLock(t, row.conn)
		row.clock.Set(next)
		awaitLiveDrainRecheck(t, row, stopped)
		cancel()
		answersWhileWriteHeld(t, row.conn, "StopDelivering after its context ended", returned(stopped))
	})

	t.Run("hand-backs during a stop pass a live write and reach the server", func(t *testing.T) {
		row := startGivenUpRow(t)
		delivery := row.delivery()
		naks := watchHandBacks(t, row.uri)
		var holding sync.Once
		var publishes atomic.Int64
		taken := make(chan error, 1)
		releases := make(chan func(), 1)
		hook := func() {
			publishes.Add(1)
			holding.Do(func() {
				release, err := row.hold.TakeWriteLock(row.conn)
				if err == nil {
					t.Cleanup(release)
					releases <- release
				}
				tuningFor(t).callWait.Store(int64(bus.ConnLockWait))
				taken <- err
			})
		}
		delivery.beforeHandBackPublish.Store(&hook)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stopped := row.startStop(ctx)
		testwait.Until(t, "the stop's drain to be taken before the handler is given up", func() (bool, bool) {
			delivery.mu.Lock()
			defer delivery.mu.Unlock()
			return delivery.handBackAllowed, delivery.handBackAllowed
		})
		cancel()
		if err := testwait.Receive(t, "the first hand-back to reach its publish", taken); err != nil {
			t.Fatalf("the hook could not hold the write before the hand-back's publish: %v", err)
		}
		testwait.Until(t, "both hand-backs to pass the connection check while the live write is held", func() (int64, bool) {
			delivery.mu.Lock()
			allowed := delivery.handBackAllowed
			delivery.mu.Unlock()
			if !allowed {
				t.Fatal("the second hand-back was withheld because a write held the lock on a live connection")
			}
			n := publishes.Load()
			return n, n == 2
		})
		answersWhileWriteHeld(t, row.conn, "StopDelivering", returned(stopped))
		testwait.Receive(t, "the hook's write release", releases)()
		testwait.Receive(t, "both hand-backs to finish publishing", delivery.handBacksLanded())
		if err := row.conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the intake's hand-backs: %v", err)
		}
		if n := naks(); n != 2 {
			t.Fatalf("the server received %d hand-backs after the live write was let go, want 2", n)
		}
	})

	for _, ending := range []string{"the drain ends", "the drain deadline passes", "NATS reports a reconnect"} {
		t.Run("a live write leaves the drain waiting until "+ending, func(t *testing.T) {
			tuningFor(t).callWait.Store(int64(bus.ConnLockWait))
			tuningFor(t).drainWait.Store(int64(time.Hour))
			row, release := startBufferedDrainRow(t)
			defer release()
			deadline := row.clock.Now().Add(time.Hour)
			stopped := row.startStop(context.Background())
			awaitDrainWait(t, row)
			next := row.clock.Now().Add(drainCheckEvery)
			row.clock.AwaitArmedAt(t, "the drain wait's first connection check", next)
			releaseWrite := row.hold.HoldWriteLock(t, row.conn)
			second := row.stopUnder(context.Background())
			row.clock.Set(next)
			awaitLiveDrainRecheck(t, row, stopped)
			switch ending {
			case "the drain ends":
				releaseWrite()
				release()
				requireAnswered(t, "StopDelivering after its drain ended", testnats.Answers(t, "StopDelivering", returned(stopped), second))
			case "the drain deadline passes":
				row.clock.Set(deadline)
				answersWhileWriteHeld(t, row.conn, "StopDelivering after its drain deadline", returned(stopped), second)
			case "NATS reports a reconnect":
				releaseWrite()
				row.hold.HoldReconnectUntilEnded(t, row.conn)
				requireAnswered(t, "StopDelivering after NATS reported the reconnect", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", returned(stopped), second))
			}
		})
	}

	t.Run("a given-up handler woken as the give-up is armed", func(t *testing.T) {
		fakeCallClock(t)
		row := startGivenUpRow(t)
		naks := watchHandBacks(t, row.uri)
		delivery := row.delivery()
		reached := make(chan struct{})
		proceed := make(chan struct{})
		ended := make(chan struct{})
		t.Cleanup(func() { close(ended) })
		var arming sync.Once
		armed := func() {
			arming.Do(func() { close(reached) })
			select {
			case <-proceed:
			case <-ended:
			}
		}
		tuning := tuningFor(t)
		tuning.stopArmed.Store(&armed)
		row.hold.HoldReconnectUntilEnded(t, row.conn)
		stopped := row.stopPassingWaits(cancelled())
		testwait.Receive(t, "the stop to arm its give-up (control)", reached)
		testwait.Receive(t, "the given-up handler to decide its hand-back once the give-up ran (control)", row.decided)
		close(proceed)
		passCallWait(t, row.callClock, callWait(t), "the stop's drain")
		requireAnswered(t, "StopDelivering", row.hold.AnswersWithinAttempt(t, row.conn, "StopDelivering", stopped))
		tuning.stopArmed.Store(nil)
		row.reconnect(t)
		row.requireNoHandBack(t, delivery, naks)
	})

	t.Run("a drain wait the reconnect callback holds", func(t *testing.T) {
		fakeCallClock(t)
		reconnecting := make(chan uint64, 1)
		goOnReconnecting := make(chan struct{})
		var parking, goingOn sync.Once
		letReconnectGoOn := func() { goingOn.Do(func() { close(goOnReconnecting) }) }
		handling := make(chan struct{}, 1)
		keyed := make(chan struct{}, 1)
		finish, keyHeld := make(chan struct{}), make(chan struct{})
		var finishing, keying sync.Once
		finishHandler := func() { finishing.Do(func() { close(finish) }) }
		releaseKey := func() { keying.Do(func() { close(keyHeld) }) }
		t.Cleanup(releaseKey)
		t.Cleanup(finishHandler)
		var keyings atomic.Int64
		row := startStopRow(t, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
			if keyings.Add(1) == 2 {
				keyed <- struct{}{}
				<-keyHeld
			}
			return intakeKeyWithoutWindow(msg)
		}, func(*intakeDelivery, intakeMessage) {
			select {
			case handling <- struct{}{}:
			default:
			}
			<-finish
		}, true)
		t.Cleanup(letReconnectGoOn)
		disconnected := make(chan struct{}, 1)
		goOnDisconnected := make(chan struct{})
		var holding, reporting sync.Once
		letDisconnectGoOn := func() { reporting.Do(func() { close(goOnDisconnected) }) }
		t.Cleanup(letDisconnectGoOn)
		busDisconnected := row.conn.DisconnectErrHandler()
		row.conn.SetDisconnectErrHandler(func(nc *natsgo.Conn, err error) {
			holding.Do(func() {
				disconnected <- struct{}{}
				<-goOnDisconnected
			})
			if busDisconnected != nil {
				busDisconnected(nc, err)
			}
		})
		busReconnected := row.conn.ReconnectHandler()
		row.conn.SetReconnectHandler(func(nc *natsgo.Conn) {
			parking.Do(func() {
				reconnecting <- goroutinetest.ID()
				<-goOnReconnecting
			})
			if busReconnected != nil {
				busReconnected(nc)
			}
		})
		row.publishPullRequestSeven(t)
		testwait.Receive(t, "the first message to reach its handler (control)", handling)
		testwait.Receive(t, "the second message to stay in the subscription's callback (control)", keyed)
		before := row.conn.Stats().Reconnects
		row.hold.Cut()
		row.hold.Restore()
		testwait.Receive(t, "nats.go to call the client's disconnect callback (control)", disconnected)
		waitFor(t, func() bool { return row.conn.Stats().Reconnects > before && row.conn.IsConnected() }, func() string {
			return fmt.Sprintf("control: the client's connection did not reconnect in place: reconnects %d, from %d before the cut; the connection reads %s",
				row.conn.Stats().Reconnects, before, row.conn.Status())
		})
		stopped, stopping := row.startTracedStop(t, context.Background())
		delivery := row.delivery()
		waitFor(t, func() bool {
			delivery.mu.Lock()
			defer delivery.mu.Unlock()
			return delivery.handBackAllowed
		}, func() string { return "control: the stop's drain was not taken on a moving link" })
		letDisconnectGoOn()
		callback := testwait.Receive(t, "the client's reconnect callback to start (control)", reconnecting)
		var resent chan error
		t.Cleanup(func() {
			if resent == nil {
				return
			}
			if err := testwait.Receive(t, "the client's ResendRefusedCore to return once the write was let go", resent); err != nil {
				t.Errorf("the client's ResendRefusedCore: %v", err)
			}
		})
		row.hold.HoldWriteLock(t, row.conn)
		letReconnectGoOn()
		testwait.Until(t, "the reconnect callback to wait for nats.go's lock in the bus's handler at the connection's payload limit, which it reads before it reports the reconnect (bus.Client.noteConnection, nats.Conn.MaxPayload, control)", func() (string, bool) {
			trace := goroutineTrace(callback)
			return trace, parkedOnALock(trace) && strings.Contains(trace, ".(*Conn).MaxPayload(") && strings.Contains(trace, "envoy/internal/bus.(*Client).noteConnection(")
		})
		testwait.Returns(t, "the client's Connection to answer while its reconnect callback waits for nats.go's lock (bus.Client.Connection): a callback that waits for nats.go's lock with the client's lock held keeps every call that takes the client's lock waiting until the write is let go", func() {
			row.client.Connection()
		})
		if !row.sub.IsValid() {
			t.Fatal("control: the stop's drain ended before its wait for it began: the drain's watch gave it up at the client's reports of the disconnect and the reconnect")
		}
		resent = make(chan error, 1)
		resendIDs := make(chan uint64, 1)
		go func() {
			resendIDs <- goroutinetest.ID()
			resent <- row.client.ResendRefusedCore()
		}()
		resending := testwait.Receive(t, "the client's ResendRefusedCore to start (control)", resendIDs)
		testwait.Until(t, "the client's ResendRefusedCore to wait for nats.go's lock with the client's lock held, as it reads the connection's status (bus.Client.ResendRefusedCore, nats.Conn.Status, control)", func() (string, bool) {
			trace := goroutineTrace(resending)
			return trace, parkedOnALock(trace) && strings.Contains(trace, ".(*Conn).Status(") && strings.Contains(trace, "envoy/internal/bus.(*Client).ResendRefusedCore(")
		})
		finishHandler()
		readAt := row.callClock.Now().Add(callWait(t))
		testwait.Until(t, "the stop's wait for its drain to read the connection within callNATS, its wait armed on the clock of the intake's calls", func() (string, bool) {
			if slices.ContainsFunc(row.callClock.Armed(), readAt.Equal) {
				return "armed", true
			}
			trace := goroutineTrace(stopping)
			if trace == "" {
				t.Fatal("control: the stop returned before its wait for its drain read the connection")
			}
			if parkedOnALock(trace) && strings.Contains(trace, "envoy/internal/bus.(*Client).") {
				t.Fatalf("the stop's wait for its drain waits outside callNATS for the client's lock, which the client's ResendRefusedCore holds while it waits for nats.go's: the stop has no bound and waits until the write is let go. The stop's goroutine:\n%s", trace)
			}
			return trace, false
		})
		passCallWait(t, row.callClock, callWait(t), "the drain wait's read of the connection")
		passCallWaitOnceParked(t, row.callClock, stopping, "the unsubscribe that ends the drain wait", drainUnsubscribe...)
		testwait.Returns(t, "the stop to return once the call clock passed its drain wait's read and unsubscribe", func() { <-stopped })
		testnats.RequireLockHeld(t, row.conn)
	})
}

// A hand-back outside any stop is sent and reaches the server, even while a write holds nats.go's
// lock past the intake's callWait. The handler waits until the write is held, then calls handBack.
// The connected read that follows the hand-back rule runs only during a stop (mayHandBack), so it
// never blocks the hand-back here, and the publish is left running: the row moves the clock of the
// intake's calls, a fake of its own (fakeCallClock), past the publish's wait once it is armed
// (callNATS, passCallWait). Once the lock is released
// the hand-back reaches the server. The negative control is a mayHandBack that makes the connected
// read outside any stop.
func TestAHandBackOutsideAStopReachesTheServerWhileAWriteHoldsTheLock(t *testing.T) {
	t.Parallel()
	handlerReady := make(chan struct{}, 1)
	fakeCallClock(t)
	writeHeld := make(chan struct{})
	row := startStopRow(t, intakeKeyWithoutWindow, func(delivery *intakeDelivery, message intakeMessage) {
		select {
		case handlerReady <- struct{}{}:
		default:
		}
		<-writeHeld
		delivery.handBack(message.msg)
	}, true)
	nakCount := watchHandBacks(t, row.uri)
	publishPullRequestEnvelope(t, row.client, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	testwait.Receive(t, "the handler to reach its wait (control)", handlerReady)
	releaseWrite := row.hold.HoldWriteLock(t, row.conn)
	close(writeHeld)
	delivery := row.delivery()
	waitFor(t, func() bool { return delivery.handedBack() }, func() string {
		return "the hand-back was withheld while a write held nats.go's lock: a connected read outside any stop blocked it"
	})
	passCallWait(t, row.callClock, callWait(t), "the hand-back's publish")
	testnats.RequireLockHeld(t, row.conn)
	releaseWrite()
	testwait.Receive(t, "the hand-back to land once the lock was let go", delivery.handBacksLanded())
	if err := row.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the intake's client: %v", err)
	}
	if n := nakCount(); n == 0 {
		t.Fatal("the hand-back outside any stop did not reach the server after the lock was released: a connected read outside any stop withheld it")
	}
}

// A hand-back outside any stop on a reconnecting link logs at INFO, not ERROR. The bus sets
// ReconnectBufSize -1 (internal/bus/connect.go, options), which disables the reconnect buffer:
// nats.go returns ErrReconnectBufExceeded at once for every publish during a reconnect. The
// message stays outstanding for its ack wait. The negative control is a callNATS without the INFO
// case for ErrReconnectBufExceeded.
func TestAHandBackOnAReconnectingLinkLogsAtInfo(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	handlerReady := make(chan struct{}, 1)
	linkCut := make(chan struct{})
	row := startStopRow(t, intakeKeyWithoutWindow, func(delivery *intakeDelivery, message intakeMessage) {
		select {
		case handlerReady <- struct{}{}:
		default:
		}
		<-linkCut
		delivery.handBack(message.msg)
	}, true)
	publishPullRequestEnvelope(t, row.client, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	testwait.Receive(t, "the handler to reach its wait (control)", handlerReady)
	row.hold.Cut()
	testwait.Until(t, "the connection to read RECONNECTING once its link is cut (control)", func() (natsgo.Status, bool) {
		status := row.conn.Status()
		return status, status == natsgo.RECONNECTING
	})
	close(linkCut)
	delivery := row.delivery()
	waitFor(t, func() bool { return delivery.handedBack() }, func() string {
		return "the handler's hand-back on the reconnecting link was never published"
	})
	testwait.Receive(t, "the hand-back to land on the reconnecting link", delivery.handBacksLanded())
	waitFor(t, func() bool {
		for _, record := range logs() {
			msg, _ := record["msg"].(string)
			if strings.Contains(msg, "hand a message back for redelivery") {
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("no log record for the hand-back on a reconnecting link; logged: %v", loggedMessages(logs()))
	})
	for _, record := range logs() {
		msg, _ := record["msg"].(string)
		if !strings.Contains(msg, "hand a message back for redelivery") {
			continue
		}
		level, _ := record["level"].(string)
		if level == "ERROR" {
			t.Fatalf("the hand-back on a reconnecting link logged at ERROR: %v; want INFO for ErrReconnectBufExceeded", record)
		}
		if level != "INFO" {
			t.Fatalf("the hand-back on a reconnecting link logged at %s: %v; want INFO", level, record)
		}
	}
}

// A hand-back's publish count returns to zero even when every callNATS outlives its wait. A
// callNATS that runs its call inside bus.Bounded skips the call when its context has already
// ended; the decrement inside the call never runs, handBacksLanded never closes, and the
// finalizer waits forever. With the intake's callWait set to 0, callNATS's timer is ready at once, so
// a call may outlive its wait (select picks between the timer and a fast answer), and the row checks
// that handBacksLanded closes either way. The wait runs on a fake call clock of the row's
// (intakeTuning.callClock), which nothing moves: a wait of 0 fires as it is armed there, as on the
// real clock, and no real timer is left in the row. The negative control is such a callNATS
// (bus.Bounded with a context.WithTimeout of the intake's callWait).
func TestACallNATSThatOutlivesItsWaitStillCompletesItsBookkeeping(t *testing.T) {
	t.Parallel()
	var first sync.Once
	tuningFor(t).callClock = fakeIntakeClock()
	row := startStopRow(t, intakeKeyWithoutWindow, func(delivery *intakeDelivery, message intakeMessage) {
		first.Do(func() { delivery.handBack(message.msg) })
	}, true)
	tuning := tuningFor(t)
	saved := tuning.callWait.Swap(0)
	t.Cleanup(func() { tuning.callWait.Store(saved) })
	publishPullRequestEnvelope(t, row.client, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	delivery := row.delivery()
	waitFor(t, func() bool { return delivery.handedBack() }, func() string {
		return "the hand-back was never published"
	})
	testwait.Receive(t, "handBacksLanded to close: a lost publish count means callNATS skipped the call", delivery.handBacksLanded())
}

func startBufferedDrainRow(t *testing.T) (*stopRow, func()) {
	t.Helper()
	keyed := make(chan struct{}, 2)
	hold := make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(hold) }) }
	t.Cleanup(release)
	row := startStopRow(t, func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
		select {
		case keyed <- struct{}{}:
		default:
		}
		<-hold
		return intakeKeyWithoutWindow(msg)
	}, func(*intakeDelivery, intakeMessage) {}, true)
	row.publishPullRequestSeven(t)
	testwait.Receive(t, "the first message to reach the subscription's callback (control)", keyed)
	return row, release
}

func awaitDrainWait(t *testing.T, row *stopRow) {
	t.Helper()
	waitFor(t, func() bool { return stopReleased(row.delivery()) }, func() string {
		return "control: the stop never reached its wait for the drain to end"
	})
}

func queuedBehindKeys(delivery *intakeDelivery) int {
	delivery.keys.mu.Lock()
	defer delivery.keys.mu.Unlock()
	queued := 0
	for _, items := range delivery.keys.queued {
		queued += len(items)
	}
	return queued
}

func keysIdle(delivery *intakeDelivery) bool {
	delivery.keys.mu.Lock()
	defer delivery.keys.mu.Unlock()
	return len(delivery.keys.queued) == 0
}

func stopReleased(delivery *intakeDelivery) bool {
	delivery.mu.Lock()
	defer delivery.mu.Unlock()
	return delivery.released
}

func goroutineTrace(id uint64) string {
	header := fmt.Sprintf("goroutine %d ", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}

func parkedOnALock(trace string) bool {
	header, _, _ := strings.Cut(trace, "\n")
	return strings.Contains(header, "[sync.Mutex.Lock") || strings.Contains(header, "[sync.RWMutex.")
}

var (
	drainUnsubscribe = []string{"(*intakeDelivery).awaitDrain.", ".(*Subscription).Unsubscribe("}
	handBackPublish  = []string{"(*intakeDelivery).publishHandBack."}
)

func parkedCall(caller uint64, frames ...string) (string, bool) {
	header := fmt.Sprintf("goroutine %d ", caller)
	createdBy := fmt.Sprintf("\ncreated by github.com/sjawhar/envoy/internal/dispatch/delivery.callNATS[...] in goroutine %d\n", caller)
	var reading []string
	for _, trace := range goroutinetest.Traces() {
		switch {
		case strings.HasPrefix(trace, header):
			reading = append(reading, trace)
		case strings.Contains(trace, createdBy):
			named := !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(trace, frame) })
			if named && parkedOnALock(trace) {
				return trace, true
			}
			reading = append(reading, trace)
		}
	}
	if len(reading) == 0 {
		return fmt.Sprintf("goroutine %d has returned, and no call to NATS it made still runs", caller), false
	}
	return strings.Join(reading, "\n\n"), false
}

func passCallWaitOnceParked(t *testing.T, c *clocktest.Fake, caller uint64, what string, frames ...string) {
	t.Helper()
	testwait.Until(t, what+" to wait for a lock on the goroutine callNATS started for it", func() (string, bool) {
		return parkedCall(caller, frames...)
	})
	passCallWait(t, c, callWait(t), what)
}

func awaitLiveDrainRecheck(t *testing.T, row *stopRow, stopped <-chan struct{}) {
	t.Helper()
	next := row.clock.Now().Add(drainCheckEvery)
	testwait.Until(t, "a live write to leave the drain waiting after its connection read", func() (string, bool) {
		if closedChannel(stopped) {
			t.Fatal("a write holding the lock on a live connection cut the drain wait short")
		}
		armed := row.clock.Armed()
		return fmt.Sprint(armed), slices.ContainsFunc(armed, next.Equal)
	})
	testnats.RequireLockHeld(t, row.conn)
}
