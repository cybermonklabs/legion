package delivery

// held_durable_takeover.go is the held durable's take-over (heldDurable.takeOver): how an intake
// that holds its durable's hold makes the durable deliver to it, the bounds on the steps that
// finish it, and the JetStream requests it sends on the client's connection. Where it creates the
// durable, and whether it keeps it instead, is takeover_start.go's (takeOverStart, createStart,
// keptConfig).

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// consumerInfo is the take-over's request for the durable's state, on the context call: the
// request onConnection makes for lookupDurable and readDurable.
func (d *heldDurable) consumerInfo(call context.Context) (*natsgo.ConsumerInfo, error) {
	return d.nats.JS().ConsumerInfo(bus.Stream, d.name, natsgo.Context(call))
}

// onConnection makes request, a JetStream request of the take-over on the client's connection,
// ending it with bus.ErrRequestLostWithConnection as soon as that connection is lost before the
// answer comes (bus.RequestOnConnection). nats.go fails no request its connection drops, so one
// whose reply died with the old socket would otherwise wait out its whole deadline, and the
// take-over with it, for an answer nothing will send. The take-over's reads of the durable
// (readDurable) and of the stream's ends (readStreamEnds), through readHeld, and each step of
// finishTakeOver (retryHeld) send such a request again at once. lookupDurable sends it once, and
// its callers treat the error as any failed lookup: attempt goes on to the take-over under the
// consumer lease, whose own read (readDurable) asks again, and check changes nothing and looks
// again intakeHoldRenew later, at run's next check.
func onConnection[T any](ctx context.Context, client *bus.Client, request func(context.Context) (T, error)) (T, error) {
	return bus.RequestOnConnection(ctx, client, request)
}

// readDurable is the take-over's read of the durable's state, under its consumer lease (readHeld).
func (d *heldDurable) readDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	return readHeld(ctx, d, "NATS consumer read", d.consumerInfo)
}

// readHeld makes read, one of the take-over's reads under its consumer lease, on the client's
// connection (onConnection). A read lost with its connection is sent again at once on the
// connection that came back, while this intake holds its hold: the loss says nothing about what it
// reads. what names the read in the INFO line that says so.
func readHeld[T any](ctx context.Context, d *heldDurable, what string, read func(context.Context) (T, error)) (T, error) {
	for {
		answer, err := onConnection(ctx, d.nats, read)
		if !errors.Is(err, bus.ErrRequestLostWithConnection) || !d.holds() {
			return answer, err
		}
		d.tuning.log.Info("dispatch delivery: the "+what+" was lost with its connection; reading it again", "name", d.name)
	}
}

// takeOver makes the durable deliver to this intake, under the hold and the durable's consumer
// lease. A durable that does not exist is created with this build's config, at the start a
// take-over before this one, or a check that found the durable gone (check), recorded and did not
// create it again (intakeHoldToken), moved back to the first message the stream holds when it
// lies past the stream's end (withinStream). With no start recorded, it is created at the stream's
// next sequence, as an explicit start (takeOverStart says why the start is explicit). A durable
// bound to a subject no hold recorded is left as it is (boundElsewhere). Any other -- unbound, or
// bound to the subject the hold records, which is a holder that died or was cut off -- is taken
// over as takeOverStart reads it. One it keeps, that no subscriber is bound to and whose config an
// update can move (keptConfig), is moved to a fresh deliver subject with the rest of its state as
// it is (keepDurable). Any other is deleted and created again on a fresh deliver subject at the
// start takeOverStart reads off it, and that start is recorded as the hold's token before the
// delete. A durable still bound is never kept: nats-server refuses to move a deliver subject that
// still has interest, which a cut-off holder's dead connection keeps for minutes, and a delete has
// no such check. The durable's state is read again here, under the lease, since a process of the
// build before holds can bind it between attempt's read and this one. The stream's ends are read
// once, after the durable (readStreamEnds, which says why one read is enough).
//
// This intake subscribes to the fresh deliver subject before it creates or updates the durable,
// so the durable is push-bound from the moment it exists or delivers there. A process of the build
// before holds binds by looking the durable up and binding it when the lookup reports it unbound; a
// durable created or moved before its subscriber would leave a moment in which that lookup finds it
// unbound, and both processes would then be handed every message on one subject. The subscribe
// sends its SUB on the client's connection before the create's or the update's request goes out on
// the same connection, and the server handles one connection's protocol in order, so the subject
// has interest before the create or the update is even read
// (TestATakeOverCreatesTheDurableAlreadyBound). Then this intake records the subject alone as the
// hold's token, still under the lease.
//
// From the delete on -- or from the lookup, when it finds no durable -- the take-over runs to its
// end inside this one lease (finishTakeOver, which says what a lease given up with the durable
// absent leaves behind). A take-over that keeps the durable never leaves it absent.
func (d *heldDurable) takeOver(ctx context.Context) {
	wanted := d.config(d.tuning)
	name := wanted.Durable
	create := wanted
	deleteFirst := false
	var plan startPlan
	info, err := d.readDurable(ctx)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return
		}
		plan = createStart(d.recorded.start, ends)
		create = startingAt(wanted, plan.start)
	case err != nil:
		d.tuning.log.Error("dispatch delivery: look up NATS consumer", "name", name, "error", err)
		return
	case d.boundElsewhere(info):
		return
	default:
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return
		}
		plan = takeOverStart(info, ends)
		if plan.keep && !info.PushBound {
			if kept, ok := keptConfig(info, wanted); ok {
				d.keepDurable(kept, info, plan.start)
				return
			}
		}
		create = takeOverConfig(info, wanted, plan.start)
		if !d.holds() {
			return
		}
		pending := intakeHoldToken{subject: d.recorded.subject, start: create.OptStartSeq}
		if err := d.hold.SetToken(ctx, pending.String()); err != nil {
			d.tuning.log.Error("dispatch delivery: record the take-over's start before deleting NATS consumer", "name", name, "start_seq", create.OptStartSeq, "error", err)
			return
		}
		d.recorded = pending
		deleteFirst = true
	}
	d.finishTakeOver(create, deleteFirst, plan.pastEnd)
}

// The bounds on finishTakeOver, the part of a take-over that runs after it has recorded the
// durable's start, and that must not give up the consumer lease with the durable deleted, and on
// keepDurable, the part of a take-over that keeps the durable.
//
// takeOverFinishWithin bounds the whole of it, from its first step to its last try. It is under
// intakeHoldTTL - intakeHoldMargin (13 s), how long a hold lasts from its taking or its last
// renewal. A hold takeHold just took has at most 13 s left when attempt reaches these steps, less
// the lookup of the durable (lookupDurable, up to 5 s), the consumer lease (duty.Exclusive) and
// takeOver's reads of the durable and of the stream's ends before them: with every renewal after
// the taking failing, the hold covers most of the 10 s of the steps, not always all of them. A
// take-over that runs again after a check found the durable delivering elsewhere (check) begins at
// any point in the renewal cycle of a hold this intake already held, so up to intakeHoldRenew (5 s)
// after its last renewal: with the renewals from there on failing, about 8 s of the hold are left
// against the 10 s bound.
// In both cases retryHeld stops at the hold's deadline. That exit is the safe one -- no step acts
// once another process can take the hold, and the next attempt takes the durable over again.
// takeOverFinishWithin is also inside intakeStopBudget, and so inside stopGrace (cmd/dispatch),
// since a stop that comes meanwhile waits for it to end.
//
// takeOverCallTimeout bounds each try of each step, so that one call that draws no answer -- a
// JetStream request during a leader change -- leaves room for the tries after it. A JetStream
// leader election ordinarily ends within it.
//
// A failed try waits takeOverFirstRetry before the next one, doubling after each try up to
// takeOverLastRetry: with calls that fail at once, that is eight tries within takeOverFinishWithin.
// A try the connection's grant refuses (bus.ErrPublishDenied) is not tried again: the server
// refuses it again however often it is sent, so the step gives up at once and the consumer lease
// is released, rather than held for the rest of takeOverFinishWithin. keepDurable's update is the
// one step whose refusal is not read so: it goes out on a jetstream handle, which reads no refusal
// of the server's, so a grant that refuses it draws no answer, each try waits out
// takeOverCallTimeout, and the step holds the lease until takeOverFinishWithin. The grant that
// refuses that update refuses a create too, which goes to the same subject, so such a take-over
// cannot succeed either way.
const (
	takeOverFinishWithin = 10 * time.Second
	takeOverCallTimeout  = 3 * time.Second
	takeOverFirstRetry   = 250 * time.Millisecond
	takeOverLastRetry    = 2 * time.Second
)

// finishTakeOver makes the durable deliver to this intake at create's start, under the consumer
// lease its caller (takeOver) holds: it deletes the durable when deleteFirst is set, subscribes
// to create's deliver subject (subscribeHeld), creates the durable with create, and ends as every
// take-over that binds the durable ends (recordBound). pastEnd is the start the rules moved back
// from past the stream's end to create's, 0 when none was (startPlan); once the create has
// succeeded it is logged at ERROR, as the session consumers log the start they clamp, since the
// stream was cut or created again and what it held between the two is gone. Each step that fails
// is tried again (retryHeld) until it succeeds, this intake no longer holds its hold, the grant
// refuses it, or takeOverFinishWithin has passed. It runs on a context of its own rather than the
// run's, so a stop that comes while the durable is deleted does not leave it so.
// Every step is safe to try again: a delete of a durable already gone succeeds, and a create of
// a durable that a timed-out try did create, with this same config, returns that durable.
//
// A create that fails after the delete is therefore tried again inside the one consumer lease, so
// among builds that take holds such a create loses neither the durable nor its start. The lease is
// given up with the durable absent only when this process is killed between the delete and the
// create, when it loses its hold, when the grant refuses the create, or when every try fails
// within takeOverFinishWithin. The start then stays in the hold's token (intakeHoldToken), and the
// next take-over of this build -- by
// this intake, or by the process that takes the hold next -- creates the durable at that old ack
// floor rather than at the stream's next sequence (takeOver). A process of the build before holds
// reconciles the durable under the same lease and never reads the token: finding the durable
// absent, it creates it at its own default start, the stream's first message for the events
// durable and the next new message for the jobs durable
// (TestATakeOverWhoseCreateFailsCreatesTheDurableBeforeAPreviousBuildReconciles).
func (d *heldDurable) finishTakeOver(create natsgo.ConsumerConfig, deleteFirst bool, pastEnd uint64) {
	finish, cancel := context.WithTimeout(context.Background(), takeOverFinishWithin)
	defer cancel()
	if deleteFirst {
		if d.retryHeld(finish, "delete NATS consumer to take it over", func(call context.Context) error {
			_, err := onConnection(call, d.nats, func(request context.Context) (struct{}, error) {
				return struct{}{}, d.nats.JS().DeleteConsumer(bus.Stream, d.name, natsgo.Context(request))
			})
			if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
				return err
			}
			return nil
		}) != nil {
			return
		}
	}
	if !d.subscribeHeld(finish, create) {
		return
	}
	if d.retryHeld(finish, "create NATS consumer", func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (*natsgo.ConsumerInfo, error) {
			return d.tuning.createDurable(d.nats.JS(), &create, natsgo.Context(request))
		})
		return err
	}, "subject", create.FilterSubject, "start_seq", create.OptStartSeq) != nil {
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	if pastEnd != 0 {
		d.tuning.log.Error("dispatch delivery: a NATS consumer's start lay past the stream's end; it was created at the first message the stream holds",
			"name", d.name, "start_seq", pastEnd, "created_at", create.OptStartSeq)
	}
	d.recordBound(finish, create, create.OptStartSeq, "start_seq", create.OptStartSeq)
}

// keepDurable makes the durable takeOverStart keeps deliver to this intake on kept's deliver
// subject, under the consumer lease its caller (takeOver) holds and the bounds finishTakeOver runs
// under (takeOverFinishWithin, retryHeld): it subscribes to that subject (subscribeHeld), updates
// the durable to kept (updateDurable), and ends as every take-over that binds the durable ends
// (recordBound). deployed is the durable as takeOver read it, and resumeAt the sequence after its
// ack floor: where the durable is created again if it is lost outside a take-over, until check
// reads its floor again (heldDurable.resumeAt). Nothing is recorded in the hold's token before the
// update, since the durable is never absent meanwhile and there is no start for a next holder to
// read.
//
// The update moves the durable's delivery and nothing else of its state. nats-server keeps every
// acknowledgement the durable had, its floor and those above it, and moves every message still
// awaiting an ack onto the new subject at once (updateDeliverSubjectLocked, which force-expires the
// durable's pending set: server/consumer.go v2.15.1), so a dead holder's messages and a stopped
// one's hand-backs reach this intake at the take-over, and a message the durable had acknowledged
// is not delivered again. A subscription the holder before this one sends again after a reconnect
// is on the old subject, which the durable no longer delivers to.
//
// The update is sent with action update, so the server refuses it when the durable no longer
// exists rather than creating it again at its old start, as the create-or-update that nats.go's
// legacy JetStreamContext.UpdateConsumer sends would. A durable lost between takeOver's read and
// the update is then created by the next take-over at the start the hold's token records, and
// after the stream's last message when it records none, as one lost before that read is
// (createStart). A failed update stops delivering, as a failed create does, and the next attempt
// takes the durable over again.
func (d *heldDurable) keepDurable(kept natsgo.ConsumerConfig, deployed *natsgo.ConsumerInfo, resumeAt uint64) {
	update, err := jetstreamConfig(kept)
	if err != nil {
		d.tuning.log.Error("dispatch delivery: convert the kept NATS consumer's config", "name", d.name, "error", err)
		return
	}
	finish, cancel := context.WithTimeout(context.Background(), takeOverFinishWithin)
	defer cancel()
	if !d.subscribeHeld(finish, kept) {
		return
	}
	floor := resumeAt - 1
	if d.retryHeld(finish, "update NATS consumer to take it over", func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (struct{}, error) {
			return struct{}{}, d.updateDurable(request, update)
		})
		return err
	}, "subject", kept.FilterSubject, "ack_floor", floor) != nil {
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recordBound(finish, kept, resumeAt, "kept", true, "ack_floor", floor, "delivered_stream", deployed.Delivered.Stream)
}

// errNoConnection is an update of the durable tried while the intake's NATS client has no
// connection to send it on (updateDurable).
var errNoConnection = errors.New("the intake's NATS client has no connection")

// jetstreamConfig is config as the jetstream package's type, which the update takes
// (updateDurable), through its JSON: both types carry the JetStream API's own names.
func jetstreamConfig(config natsgo.ConsumerConfig) (jetstream.ConsumerConfig, error) {
	var converted jetstream.ConsumerConfig
	encoded, err := json.Marshal(config)
	if err != nil {
		return converted, err
	}
	err = json.Unmarshal(encoded, &converted)
	return converted, err
}

// updateDurable sends the update of the durable to config on the intake client's connection, on
// the context call: the request with action update (jetstream's UpdatePushConsumer), which nats.go's
// legacy JetStreamContext cannot send. It goes out on the connection this intake subscribed on, after
// that subscribe (keepDurable). A client with no connection is a failed try.
func (d *heldDurable) updateDurable(call context.Context, config jetstream.ConsumerConfig) error {
	conn := d.nats.Connection()
	if conn == nil {
		return errNoConnection
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	_, err = js.UpdatePushConsumer(call, bus.Stream, config)
	return err
}

// subscribeHeld subscribes this intake to config's deliver subject (subscribe), tried again as each
// step of a take-over is (retryHeld), and reports whether it did.
func (d *heldDurable) subscribeHeld(finish context.Context, config natsgo.ConsumerConfig) bool {
	return d.retryHeld(finish, "bind NATS consumer", func(context.Context) error {
		_, err := d.subscribe(config.DeliverSubject)
		return err
	}, "subject", config.FilterSubject) == nil
}

// recordBound is how every take-over that made the durable deliver on config's deliver subject
// ends: it records that subject alone as the hold's token, takes it as this intake's subject with
// resumeAt as where the durable is created again if it is lost (heldDurable.resumeAt), says at INFO
// that the durable is bound, with attributes, and runs the owner's take-over callback (bound), if it
// names one, and the test's hook (boundHook). A token write that fails stops delivering.
func (d *heldDurable) recordBound(finish context.Context, config natsgo.ConsumerConfig, resumeAt uint64, attributes ...any) {
	bound := intakeHoldToken{subject: config.DeliverSubject}
	if d.retryHeld(finish, "record the intake's deliver subject", func(call context.Context) error {
		return d.hold.SetToken(call, bound.String())
	}) != nil {
		// The durable delivers here, but the hold does not say so: the next holder would take
		// the binding for a process that holds nothing and wait for it. Stop, and take the
		// durable over again on the next attempt.
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recorded, d.subject, d.resumeAt = bound, config.DeliverSubject, resumeAt
	d.tuning.log.Info("dispatch delivery: NATS consumer bound", append(append([]any{"name", d.name, "subject", config.FilterSubject}, attributes...),
		"generation", bus.MetadataGeneration(config.Metadata, consumerGenerationKey))...)
	if d.bound != nil {
		d.bound()
	}
	if d.boundHook != nil {
		d.boundHook()
	}
}

// errHoldNotHeld is retryHeld finding that this intake no longer holds its hold.
var errHoldNotHeld = errors.New("the intake no longer holds its hold")

// retryHeld calls step until it succeeds, while this intake holds its hold and finish has not
// ended, waiting takeOverFirstRetry after the first failed try and twice as long after each one
// after it, up to takeOverLastRetry. A try lost with its connection
// (bus.ErrRequestLostWithConnection) is tried again at once, on the connection that came back,
// and leaves the wait where it was: the loss says nothing about the step. A try the connection's
// grant refuses (bus.ErrPublishDenied) ends the step at once, since no later try gets past it.
// Each try runs on a context that ends takeOverCallTimeout after it starts, or at the hold's loss
// deadline if that comes first, so no step acts once another process can hold the hold. A failed
// try is logged at WARN as doing what names, and the failure it gives up on at ERROR by
// failedStep, so a caller writes no step's text a second time and keeps only what it does next.
// It returns nil once step succeeds, and otherwise the last try's error, or errHoldNotHeld.
// attributes are the caller's own on that ERROR line.
func (d *heldDurable) retryHeld(finish context.Context, doing string, step func(context.Context) error, attributes ...any) error {
	wait := takeOverFirstRetry
	for {
		if !d.holds() {
			return d.failedStep(doing, errHoldNotHeld, attributes)
		}
		deadline := time.Now().Add(takeOverCallTimeout)
		if lost := d.hold.Deadline(); lost.Before(deadline) {
			deadline = lost
		}
		call, cancel := context.WithDeadline(finish, deadline)
		err := step(call)
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, bus.ErrPublishDenied) {
			return d.failedStep(doing, err, attributes)
		}
		retryIn := wait
		if errors.Is(err, bus.ErrRequestLostWithConnection) {
			retryIn = 0
		}
		d.tuning.log.Warn("dispatch delivery: take-over step failed; trying it again", "name", d.name, "step", doing, "retry_in", retryIn, "error", err)
		timer := time.NewTimer(retryIn)
		select {
		case <-finish.Done():
			timer.Stop()
			return d.failedStep(doing, err, attributes)
		case <-timer.C:
		}
		if retryIn > 0 {
			wait = min(2*wait, takeOverLastRetry)
		}
	}
}

// failedStep logs the take-over step retryHeld gave up on at ERROR, as "dispatch delivery: " and
// doing, with the durable's name, the caller's own attributes and err, and answers err.
func (d *heldDurable) failedStep(doing string, err error, attributes []any) error {
	d.tuning.log.Error("dispatch delivery: "+doing, append(append([]any{"name", d.name}, attributes...), "error", err)...)
	return err
}
