package delivery

// held_durable_takeover.go is how an intake comes to deliver from its durable: attempt, which
// takes the durable's hold and then the durable, and the take-over under that hold
// (heldDurable.takeOver): how an intake that holds its durable's hold makes the durable deliver to
// it, the bounds on the steps that finish it, and the JetStream requests it sends on the client's
// connection. Where it creates the durable is takeover_start.go's (takeOverStart, createStart);
// whether it keeps it is decided by takeOver, takeOverStart and keptConfig.

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// consumerInfo is the request for the durable's state, on the context call.
func (d *heldDurable) consumerInfo(call context.Context) (*natsgo.ConsumerInfo, error) {
	return d.nats.JS().ConsumerInfo(bus.Stream, d.name, natsgo.Context(call))
}

// onConnection makes request, a JetStream request, on the client's connection
// (bus.RequestOnConnection, which says how a request lost with its connection ends).
func onConnection[T any](ctx context.Context, client *bus.Client, request func(context.Context) (T, error)) (T, error) {
	return bus.RequestOnConnection(ctx, client, request)
}

// readDurable is the take-over's read of the durable's state, under its consumer lease (readHeld).
func (d *heldDurable) readDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	return readHeld(ctx, d, d.consumerInfo)
}

// readHeld makes one take-over read under its consumer lease, with a pre-send connection watch but
// no admission wait or retry (bus.RequestOnConnectionWithoutWait). A refusal or connection loss
// ends the take-over, so attempt releases the lease before its next lookup waits for a reconnect.
// It is bounded by takeOverCallTimeout and the hold's loss deadline on the hold's clock
// (withinHoldShown), as lookupDurable is by its own bound, so a read the server never answers holds
// the lease no longer than that.
func readHeld[T any](ctx context.Context, d *heldDurable, read func(context.Context) (T, error)) (T, error) {
	shown, cancel := d.withinHoldShown(ctx, takeOverCallTimeout)
	defer cancel()
	return bus.RequestOnConnectionWithoutWait(shown, d.nats, read)
}

// attempt tries to make this intake the one delivering from the durable: it takes the hold when
// no other process holds it live, then takes the durable over under it (takeOver). A durable
// bound to a subject no hold recorded is read first outside the consumer lease, so a holder that
// waits for a process of the build before holds to let go takes no lease on every poll. A
// take-over that keeps the durable and loses its update with the connection ends with the lease
// given up (keepDurable); attempt then waits for that connection holding no lease (reconnected),
// and the moment it is back tries again from its lookup. It answers what takeHold answers while
// this intake does not hold the hold, and zero once it does. Which of a take-over's steps run
// outside the consumer lease, and why, endTakeOver says.
func (d *heldDurable) attempt(ctx context.Context) (left time.Duration) {
	if d.hold == nil {
		if left = d.takeHold(ctx); d.hold == nil {
			return left
		}
	}
	for {
		info, err := d.lookupDurable(ctx)
		if err == nil && d.boundElsewhere(info) {
			return 0
		}
		wanted := d.config(d.tuning)
		fresh, err := d.subscribe(wanted.DeliverSubject)
		if err != nil {
			d.tuning.log.Error("dispatch delivery: bind NATS consumer", "name", d.name, "subject", filterOf(wanted), "error", err)
			return 0
		}
		// The take-over asked for mutual exclusion and nothing else, and no tick is due (the zero
		// time). The lease's lines are the intake's, so they go to its logger.
		var end takeOverEnd
		duty.Exclusive(ctx, d.tuning.log, d.leases, consumerLease(d.name), time.Time{}, 0, func(leased context.Context) {
			end = d.takeOver(leased, wanted, fresh)
		})
		d.endTakeOver(fresh, end)
		if end.lost == nil || !d.reconnected(ctx, end.lost) {
			return 0
		}
	}
}

// takeOver makes the durable deliver to this intake on wanted's deliver subject, which fresh
// subscribes to, under the hold and the durable's consumer lease. A durable that does not exist is
// created with this build's config (wanted) at createStart's start, an explicit one (takeOverStart
// says why the start is explicit). A durable bound to a subject no hold recorded is left as it is
// (boundElsewhere). Any other -- unbound, or bound to the subject the hold records, which is a
// holder that died or was cut off -- is taken over as takeOverStart reads it. One takeOverStart
// asks to keep, that no subscriber is bound to and whose config an update can move (keptConfig), is
// updated to keptConfig's config on wanted's deliver subject and keeps its acknowledgement state
// (keepDurable). Any other is deleted and created again on wanted's deliver subject at the start
// takeOverStart reads off it, and that start is recorded as the hold's token before the delete. A
// durable still bound is never kept: nats-server refuses to move a deliver subject that still has
// interest, and a delete has no such check. The durable's state is read again here, under the
// lease, since a process of the build before holds can bind it between attempt's read and this
// one. The stream's ends are read once, after the durable (readStreamEnds, which says why one read
// is enough).
//
// This intake subscribed to wanted's deliver subject before it took the lease (attempt), so the
// durable is push-bound from the moment it exists or delivers there. A process of the build before
// holds binds by looking the durable up and binding it when the lookup reports it unbound; a
// durable created or moved before its subscriber would leave a moment in which that lookup finds it
// unbound, and both processes would then be handed every message on one subject. The subscribe
// sent its SUB on the client's connection before the create's or the update's request goes out on
// the same connection, and the server handles one connection's protocol in order, so the subject
// has interest before the create or the update is even read
// (TestATakeOverCreatesTheDurableAlreadyBound holds it for the create). The take-over adopts fresh
// as the intake's delivery (adopt) right before that request, and then records the subject alone as
// the hold's token, still under the lease.
//
// Before it changes the durable -- before keepDurable's update, and before finishTakeOver -- it
// runs beforeTakeOver (runBeforeTakeOver), and a failure ends the take-over with the durable as it
// was, for the next attempt to take over again. The delivery intake marks there the check states
// of every issue with an open head owed (markOpenHeadsOwed): this intake holds the durable's hold,
// so the holder before it has stopped delivering, and a settlement of a pull request's checks that
// holder acknowledged with no mark, as a build before the settlements' marks does, is read again by
// the settle each mark starts. A mark the take-over could not write would leave such a settlement
// unread, so the take-over waits for one rather than go on without it.
//
// From the delete on -- or from the lookup, when it finds no durable -- the take-over runs to its
// end inside this one lease (finishTakeOver, which says what a lease given up with the durable
// absent leaves behind). A take-over that keeps the durable never leaves it absent, so it gives the
// lease up when its update is lost with the connection rather than wait for the connection under it
// (keepDurable). takeOver answers how it ended (takeOverEnd), for attempt to drop or stop fresh and
// to wait for the connection holding no lease (endTakeOver).
//
// While the connection's grant refuses this build's config (refusalFresh), a take-over uses the
// fallback's in its place, as wanted: it keeps a durable that already has it, and otherwise creates
// the durable with it at the start it would create this build's at.
func (d *heldDurable) takeOver(ctx context.Context, wanted natsgo.ConsumerConfig, fresh *intakeDelivery) takeOverEnd {
	// The fallback's state is the intake's own: fallback, the config to fall back to; refusedAt,
	// when the grant last refused this build's config (refused); and onFallback, whether the bound
	// durable has the fallback's config (recordBound), which check reads to try this build's again.
	if d.refusalFresh() {
		wanted = d.fallback(wanted)
	}
	name := wanted.Durable
	create := wanted
	deleteFirst := false
	var plan startPlan
	info, err := d.readDurable(ctx)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return takeOverEnd{}
		}
		plan = createStart(d.recorded.start, ends)
		create = startingAt(wanted, plan.start)
	case err != nil:
		d.tuning.log.Error("dispatch delivery: look up NATS consumer", "name", name, "error", err)
		return takeOverEnd{}
	case d.boundElsewhere(info):
		return takeOverEnd{}
	default:
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return takeOverEnd{}
		}
		plan = takeOverStart(info, ends)
		if plan.keep && !info.PushBound {
			if kept, ok := keptConfig(info, wanted); ok {
				if d.runBeforeTakeOver(ctx) {
					return d.keepDurable(kept, info, plan.start, fresh)
				}
				return takeOverEnd{}
			}
		}
		create = takeOverConfig(info, wanted, plan.start)
		if !d.holds() {
			return takeOverEnd{}
		}
		pending := intakeHoldToken{subject: d.recorded.subject, start: create.OptStartSeq}
		if err := d.setToken(ctx, pending.String(), takeOverCallTimeout); err != nil {
			d.tuning.log.Error("dispatch delivery: record the take-over's start before deleting NATS consumer", "name", name, "start_seq", create.OptStartSeq, "error", err)
			return takeOverEnd{}
		}
		d.recorded = pending
		deleteFirst = true
	}
	if !d.runBeforeTakeOver(ctx) {
		return takeOverEnd{}
	}
	return d.finishTakeOver(create, deleteFirst, plan.pastEnd, fresh)
}

// takeOverEnd is how a take-over ended, which attempt acts on once the consumer lease is given up
// (endTakeOver).
type takeOverEnd struct {
	// adopted is set once the take-over made its fresh subscription the intake's delivery (adopt),
	// before it created or updated the durable to deliver there.
	adopted bool
	// failed is set when a step after the adoption failed, so the durable may deliver to the
	// subscription while the hold does not record it.
	failed bool
	// lost is the loss of a keep's update with its connection (keepDurable).
	lost error
}

// endTakeOver acts on end, a take-over's on fresh, once attempt has given the consumer lease up.
// The steps of a take-over that change only this intake run outside the lease: before it takes the
// lease, attempt subscribes fresh to the take-over's deliver subject (subscribe), a try that takes
// no context and so has no bound of its own, and endTakeOver runs after it, before attempt waits
// for the connection and before the next attempt. A subscription the take-over did not adopt --
// one that skipped, failed before it created or updated the durable, or found the durable bound
// elsewhere -- is dropped (dropFresh), and one adopted by a take-over a later step of which failed
// is stopped (stopDeliveringWithin), giving its handlers intakeHoldRenew and handing back what they
// did not finish. Nothing that deletes, creates or updates the durable, or writes the hold's token,
// runs outside the lease: while this intake holds its hold, the one other taker of the lease is a
// process of the build before holds (keepDurable).
func (d *heldDurable) endTakeOver(fresh *intakeDelivery, end takeOverEnd) {
	switch {
	case !end.adopted:
		d.dropFresh(fresh)
	case end.failed:
		d.stopDeliveringWithin(intakeHoldRenew)
	}
}

// runBeforeTakeOver runs the owner's step before a take-over changes the durable
// (beforeTakeOver), when it names one, bounded by takeOverCallTimeout on the hold's clock
// (holdClock), or by a test process's deadline in its place (intakeTuning.takeDeadline), and reports
// whether the take-over may go on: it may not once the step fails.
func (d *heldDurable) runBeforeTakeOver(ctx context.Context) bool {
	if d.beforeTakeOver == nil {
		return true
	}
	before, cancel := d.tuning.takeDeadline.WithTimeout(d.holdClock, ctx, takeOverCallTimeout)
	err := d.beforeTakeOver(before)
	cancel()
	if err != nil {
		d.tuning.log.Error("dispatch delivery: the step before the take-over failed; the next attempt takes the durable over", "name", d.name, "error", err)
		return false
	}
	return true
}

// The bounds on finishTakeOver and keepDurable, the steps of a take-over that make the durable
// deliver to this intake under its consumer lease.
//
// takeOverFinishWithin ends the context each of them runs its steps on (retryHeld), on the hold's
// clock (heldDurable.holdClock). It is under intakeHoldTTL - intakeHoldMargin, how long a hold lasts
// from its taking or its last renewal, and retryHeld starts no try once the hold's loss deadline has
// passed. It is also inside intakeStopBudget, and so inside stopGrace (cmd/dispatch), since a stop
// that comes meanwhile waits for it to end.
//
// takeOverCallTimeout is the longest a try's context lasts on that clock (retryHeld), so that a call
// that draws no answer leaves room for the tries after it, and the budget the statements of a token
// write share (setToken), the write of a take-over's start before its delete (takeOver) and the
// record of its subject (recordBound) among them: each runs under a statement_timeout of what is
// left of it on that clock, and the write's context ends duty.SetTokenMargin past it, 4 s after
// the write began, or at the hold's loss deadline, so a write the database does not answer gives
// the consumer lease up and cannot land after it. The steps with no such bound run outside the
// lease (endTakeOver).
//
// takeOverFirstRetry and takeOverLastRetry are the waits between tries, on the hold's clock, that
// retryHeld reads from takeOverBackoff, starting at the first and doubling up to the last.
const (
	takeOverFinishWithin = 10 * time.Second
	takeOverCallTimeout  = 3 * time.Second
	takeOverFirstRetry   = 250 * time.Millisecond
	takeOverLastRetry    = 2 * time.Second
)

// finishTakeOver makes the durable deliver to this intake at create's start, under the consumer
// lease its caller (takeOver) holds: it deletes the durable when deleteFirst is set, adopts fresh,
// the subscription to create's deliver subject (adopt), creates the durable with create, and ends
// as every take-over that binds the durable ends (recordBound). pastEnd is the start the rules
// moved back from past the stream's end to create's, 0 when none was (startPlan); it is logged at
// ERROR once the create has succeeded, since the stream was cut or created again (withinStream).
// Each step runs under retryHeld. It runs on a context of its own rather than the run's, so a stop
// that comes while the durable is deleted does not leave it so. A create or a token write that
// fails ends it failed (takeOverEnd), so attempt stops delivering once the lease is given up.
// Every step is safe to try again: a delete of a durable already gone succeeds, and a create of
// a durable that a timed-out try did create, with this same config, returns that durable (made
// again when it has delivered already, below).
//
// When it gives up with the durable absent, the hold's token keeps the start it records
// (intakeHoldToken), and the next take-over of this build reads it there (createStart,
// TestATakeOverWhoseCreateFailsLeavesTheFloorToTheNextHolder).
//
// A create whose answer reports a delivery made a durable with state this take-over did not give
// it, and the create step makes that durable again. nats-server v2.15.1 takes the answer of a
// durable it makes afresh before the durable's delivery loop starts (consumer.go:1910, :1921), so
// that answer reports nothing delivered. But a delete takes the consumer out of the stream under
// the stream's lock (consumer.go:6852) and removes its store directory only later, outside that
// lock (consumer.go:6887, filestore.go:14609); the server answers the delete once the directory is
// gone (jetstream_api.go:5835-5841). A create of the same name in between reuses the directory
// (filestore.go:13523), loads the deleted consumer's state from it (filestore.go:13625) and applies
// it (consumer.go:1350-1353): the durable resumes the deleted one's delivered and ack-floor
// sequences, ignores create's start (OptStartSeq), and holds each message the deleted one had
// pending until its ack wait. The delete step lets a create into that gap when a try gives up
// waiting for its delete's answer and the next try answers ErrConsumerNotFound while the first
// delete still runs. So the create step deletes a durable whose answer reports a delivery
// (deliveredNothing), waits for that delete's answer within the try, and fails, naming what the
// durable resumed, and retryHeld's next try creates it again. The one edge: a durable that an
// earlier try of this same take-over made, whose answer that try did not get, and that has
// delivered since, is made again too, and redelivers from create's start what it had delivered:
// at least once, as every take-over is
// (TestATakeOverWhoseCreateResumesADeletedDurablesStateCreatesItAgain). A take-over that keeps the
// durable (keepDurable) creates nothing, so this does not reach it.
//
// A create the connection's grant refuses (bus.ErrPublishDenied), of any config but the fallback's,
// is made again within the same try with the fallback's config (fallback), when this intake has one,
// on the same deliver subject and at the same start, so the durable is absent no longer than one
// create and no message is skipped: the refusal is said once, at WARN (refused), and retryHeld
// sees no failure. A grant from before generation 3 refuses the delivery durable's create, since a
// consumer of several filter subjects is created on a subject that names no filter
// (natsgrant.Dispatch), and admits the fallback's, which names its one filter; the deploy order
// (packages/envoy/deploy/README.md) still moves the grant first, as the way to get the narrowed
// filter. A fallback the grant refuses too ends the step as any refusal does.
func (d *heldDurable) finishTakeOver(create natsgo.ConsumerConfig, deleteFirst bool, pastEnd uint64, fresh *intakeDelivery) takeOverEnd {
	// deleteDurable is the delete the delete step and the create step share, on the client's
	// connection: a durable already gone (ErrConsumerNotFound) counts as deleted.
	deleteDurable := func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (struct{}, error) {
			return struct{}{}, d.nats.JS().DeleteConsumer(bus.Stream, d.name, natsgo.Context(request))
		})
		if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			return err
		}
		return nil
	}
	// nats.go is shown a deadline it can read: a fake's is its own (clock.WithShownTimeout).
	finish, cancel := clock.WithShownTimeout(d.holdClock, context.Background(), takeOverFinishWithin)
	defer cancel()
	if deleteFirst {
		if d.retryHeld(finish, "delete NATS consumer to take it over", deleteDurable) != nil {
			return takeOverEnd{}
		}
	}
	d.adopt(fresh)
	if d.retryHeld(finish, "create NATS consumer", func(call context.Context) error {
		created, err := d.createOn(call, &create)
		if errors.Is(err, bus.ErrPublishDenied) && d.fallback != nil && !isFallbackConfig(create) {
			d.refused(err, create)
			create = d.fallback(create)
			created, err = d.createOn(call, &create)
		}
		if err != nil || deliveredNothing(created) {
			return err
		}
		resumed := fmt.Sprintf("the NATS consumer created resumed state the take-over did not give it: delivered %d (stream sequence %d), ack floor %d (stream sequence %d), ack pending %d",
			created.Delivered.Consumer, created.Delivered.Stream, created.AckFloor.Consumer, created.AckFloor.Stream, created.NumAckPending)
		// The next try's create is read here again. A delete that fails leaves the durable, which
		// that create answers as it stands (nats.go's AddConsumer returns a durable of the same
		// config). One that answers ErrConsumerNotFound found the durable already out of the stream,
		// which a delete under way does before it removes the directory (consumer.go:6852, :6887),
		// so that create can resume the same state again. Either way a durable that create resumes
		// answers its delivery, and is deleted again.
		if err := deleteDurable(call); err != nil {
			return fmt.Errorf("%s; its delete failed: %w", resumed, err)
		}
		return errors.New(resumed + "; it was deleted to be created again")
	}, "subject", filterOf(create), "start_seq", create.OptStartSeq) != nil {
		return takeOverEnd{adopted: true, failed: true}
	}
	if pastEnd != 0 {
		d.tuning.log.Error("dispatch delivery: a NATS consumer's start lay past the stream's end; it was created at created_at instead",
			"name", d.name, "start_seq", pastEnd, "created_at", create.OptStartSeq)
	}
	return takeOverEnd{adopted: true, failed: !d.recordBound(finish, create, create.OptStartSeq, "start_seq", create.OptStartSeq)}
}

// keepDurable makes the durable takeOver keeps deliver to this intake on kept's deliver
// subject, under the consumer lease its caller (takeOver) holds and the bounds finishTakeOver runs
// under (takeOverFinishWithin, retryHeld): it adopts fresh, the subscription to that subject
// (adopt), updates the durable to kept (updateDurable), and ends as every take-over that binds the
// durable ends (recordBound). deployed is the durable as takeOver read it, and resumeAt the
// sequence after its ack floor: where the durable is created again if it is lost outside a
// take-over, until check reads its floor again (heldDurable.resumeAt). Nothing is recorded in the
// hold's token before the update, since a keep deletes nothing, so it leaves no start for a next
// holder to read.
//
// The update changes the durable's config to kept and keeps its acknowledgement state. nats-server
// keeps every acknowledgement the durable had, its floor and those above it, and moves every
// message still awaiting an ack onto the new subject at once (updateDeliverSubjectLocked, which
// force-expires the durable's pending set: server/consumer.go v2.15.1), so a dead holder's messages
// and a stopped one's hand-backs reach this intake at the take-over, and a message the durable had
// acknowledged is not delivered again. A subscription the holder before this one sends again after
// a reconnect is on the old subject, which the durable no longer delivers to.
//
// The update is sent with action update, so the server refuses it when the durable no longer
// exists rather than creating it again at its old start, as the create-or-update that nats.go's
// legacy JetStreamContext.UpdateConsumer sends would. A durable lost between takeOver's read and
// the update is then created by the next take-over at createStart's start, as one lost before
// that read is. A failed update ends the take-over failed, as a failed create does, so attempt
// stops delivering, and the next attempt takes the durable over again. An update the connection's
// grant refuses, of any config but the fallback's when this intake has one (fallback), is said at
// WARN as well (refused), so that next attempt creates the durable again with the fallback's config
// at its floor: an update cannot change a durable's filters (keptConfig).
//
// An update lost with its connection is not tried again under the consumer lease. Its steps run
// on a context marked as made under a lock (bus.WithLockHeld), so an update made while the
// connection is down sends nothing and answers the loss at once (bus.RequestOnConnection), and a
// loss ends the step at once (retryHeld). keepDurable then answers the loss, so attempt gives the
// lease up, acts on the take-over's end outside it (endTakeOver), waits for the connection, and
// takes the durable over again from a read of its own. A keep may give the lease up where
// finishTakeOver may not because it deletes nothing: while this intake holds its hold, the one
// other taker of the lease is a process of the build before holds (consumerLease), which then finds
// the durable present, as it may between any two attempts. After finishTakeOver's delete, such a
// process would create the durable at its own start
// (TestATakeOverWhoseCreateFailsCreatesTheDurableBeforeAPreviousBuildReconciles).
func (d *heldDurable) keepDurable(kept natsgo.ConsumerConfig, deployed *natsgo.ConsumerInfo, resumeAt uint64, fresh *intakeDelivery) takeOverEnd {
	// nats.go is shown a deadline it can read: a fake's is its own (clock.WithShownTimeout).
	finish, cancel := clock.WithShownTimeout(d.holdClock, bus.WithLockHeld(context.Background()), takeOverFinishWithin)
	defer cancel()
	d.adopt(fresh)
	floor := resumeAt - 1
	if err := d.retryHeld(finish, "update NATS consumer to take it over", func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (*natsgo.ConsumerInfo, error) {
			return d.updateDurable(request, kept)
		})
		if errors.Is(err, bus.ErrPublishDenied) && d.fallback != nil && !isFallbackConfig(kept) {
			d.refused(err, kept)
		}
		return err
	}, "subject", filterOf(kept), "ack_floor", floor); err != nil {
		end := takeOverEnd{adopted: true, failed: true}
		if errors.Is(err, bus.ErrRequestLostWithConnection) {
			end.lost = err
		}
		return end
	}
	return takeOverEnd{adopted: true, failed: !d.recordBound(finish, kept, resumeAt, "kept", true, "ack_floor", floor, "delivered_stream", deployed.Delivered.Stream)}
}

// updateDurable sends the update of the durable to config on the intake client's connection, on
// the context call: the request with action update (bus.Client.UpdateExistingConsumer).
func (d *heldDurable) updateDurable(call context.Context, config natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return d.nats.UpdateExistingConsumer(call, bus.Stream, config)
}

// recordBound is how every take-over that made the durable deliver on config's deliver subject
// ends: it records that subject alone as the hold's token, takes it as this intake's subject with
// resumeAt as where the durable is created again if it is lost (heldDurable.resumeAt), notes
// whether config is the fallback's (onFallback), says at INFO that the durable is bound, with
// attributes, and runs the owner's take-over callback (bound), if it names one, and the test's
// hook (boundHook). It reports whether the token write landed: one that fails leaves the durable
// delivering here while the hold does not say so, and the next holder would take the binding for a
// process that holds nothing and wait for it, so the take-over ends failed and attempt stops
// delivering (endTakeOver), for the next attempt to take the durable over.
func (d *heldDurable) recordBound(finish context.Context, config natsgo.ConsumerConfig, resumeAt uint64, attributes ...any) bool {
	bound := intakeHoldToken{subject: config.DeliverSubject}
	// The write runs on finish rather than the try's context, which would end it at
	// takeOverCallTimeout, before the guard past its budget (setToken).
	if d.retryHeld(finish, "record the intake's deliver subject", func(context.Context) error {
		return d.setToken(finish, bound.String(), takeOverCallTimeout)
	}) != nil {
		return false
	}
	d.recorded, d.subject, d.resumeAt = bound, config.DeliverSubject, resumeAt
	d.onFallback = d.fallback != nil && isFallbackConfig(config)
	d.tuning.log.Info("dispatch delivery: NATS consumer bound", append(append([]any{"name", d.name, "subject", filterOf(config)}, attributes...),
		"generation", bus.MetadataGeneration(config.Metadata, consumerGenerationKey))...)
	if d.bound != nil {
		d.bound()
	}
	if d.boundHook != nil {
		d.boundHook()
	}
	return true
}

// setToken records token as the hold's token within a budget of within on the hold's clock, cut
// to the hold's loss deadline, which the write's statements share as their statement_timeouts, on
// a context that ends duty.SetTokenMargin past it (duty.Hold.SetToken) or at the hold's loss
// deadline, whichever comes first. A caller hands it no shorter context, such as a retryHeld try's,
// which would end the write before that margin. Every token write of this intake goes through it,
// since they all write one row under one holder: a write this intake gave up on that the database
// committed later would put an older start or subject over the one a later write recorded, and
// the next holder reads the row (takeHold).
func (d *heldDurable) setToken(ctx context.Context, token string, within time.Duration) error {
	held, cancel := d.holdClock.WithDeadline(ctx, d.hold.Deadline())
	defer cancel()
	return d.hold.SetToken(held, d.leases, token, within)
}

// createOn sends the create of the durable with config on the intake client's connection, on the
// context call (intakeTuning.createDurable).
func (d *heldDurable) createOn(call context.Context, config *natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return onConnection(call, d.nats, func(request context.Context) (*natsgo.ConsumerInfo, error) {
		return d.tuning.createDurable(d.nats.JS(), config, natsgo.Context(request))
	})
}

// grantRefusesConfig is the WARN line of an intake whose connection's grant refused the create or
// the update of its durable with config (refused): it delivers from the fallback's config
// (fallback) until tuning.fallbackRetry has passed, retry_in. error names the subject the grant
// refused, the grant the intake's user lacks.
const grantRefusesConfig = "dispatch delivery: the NATS grant refuses this config of the consumer; the intake uses the fallback config until retry_in has passed"

// fallbackRetried is the INFO line of a check that lets go of a durable of the fallback's config,
// so the next attempt takes it over with this build's config, generation (heldDurable.check).
const fallbackRetried = "dispatch delivery: the NATS consumer has the fallback config; the next take-over tries this build's config again"

// refused notes that the connection's grant refused err's request, the create or the update of the
// durable with config: it says so at WARN (grantRefusesConfig), naming the generations of config
// and of the fallback's config, and each take-over until tuning.fallbackRetry from now on the
// hold's clock uses the fallback's config (refusalFresh).
func (d *heldDurable) refused(err error, config natsgo.ConsumerConfig) {
	d.refusedAt = d.holdClock.Now()
	d.tuning.log.Warn(grantRefusesConfig, "name", d.name,
		"generation", bus.MetadataGeneration(config.Metadata, consumerGenerationKey),
		"fallback_generation", bus.MetadataGeneration(d.fallback(config).Metadata, consumerGenerationKey),
		"retry_in", d.tuning.fallbackRetry, "error", err)
}

// refusalFresh reports whether a take-over uses the fallback's config (fallback): this intake has
// one, and the connection's grant refused its own config less than tuning.fallbackRetry ago on the
// hold's clock (refused).
func (d *heldDurable) refusalFresh() bool {
	return d.fallback != nil && !d.refusedAt.IsZero() && d.holdClock.Now().Before(d.refusedAt.Add(d.tuning.fallbackRetry))
}

// isFallbackConfig reports whether config is of a generation below this build's
// (consumerConfigGeneration), which only a fallback's config is (heldDurable.fallback): a take-over
// otherwise creates or keeps the durable with this build's config or a newer build's
// (takeOverConfig).
func isFallbackConfig(config natsgo.ConsumerConfig) bool {
	return bus.MetadataGeneration(config.Metadata, consumerGenerationKey) < consumerConfigGeneration
}

// errHoldNotHeld is retryHeld finding that this intake no longer holds its hold.
var errHoldNotHeld = errors.New("the intake no longer holds its hold")

// retryHeld calls step until it succeeds, while this intake holds its hold and finish has not
// ended, waiting takeOverFirstRetry on the hold's clock (holdClock) after the first failed try and
// twice as long after each one after it, up to takeOverLastRetry. A try lost with its connection
// (bus.ErrRequestLostWithConnection) waits for that connection instead (reconnected), and is tried
// again the moment it is back, on the connection that came back, with the wait left where it was:
// the loss says nothing about the step, and a try started while nats.go reconnects is refused at
// once, so a wait that only backed off would send the step into the outage again and again. A
// reconnect wait that ends with the connection still not back, finish or the hold's loss deadline
// passed, goes on to the backoff as any other failure does. Under a finish its caller marks as made
// under a lock (bus.WithLockHeld), keepDurable's, a try lost with its connection ends the step at
// once instead, and retryHeld answers the loss: that caller gives its consumer lease up before it
// waits (attempt). A try the connection's grant refuses (bus.ErrPublishDenied) ends the step at
// once, since no later try gets past it. Each try runs on a context that ends takeOverCallTimeout
// after it starts on that clock, at the hold's loss deadline, or when finish ends, whichever comes
// first, and no try starts once the loss deadline has passed or finish has ended, so a try lost
// just before finish ends is not tried again on the connection that came back after it.
// A failed try the grant does not refuse is logged at WARN as doing what names
// (takeOverStepRetried), with retry_at reconnect for a try lost with its connection and retry_in
// for every other, and the failure retryHeld gives up on at ERROR by failedStep, so a caller writes
// no step's text a second time and keeps only what it does next. A test's hook on the tuning
// (retrying), when one is set, runs with the wait before the next try, for a try that waits out the
// backoff: a try tried again once its connection is back, or one whose loss ends a marked step,
// runs no hook, since a hook's report with no wait reads as a try that has ended (holdTries,
// intake_hold_test.go).
// It returns nil once step succeeds, and otherwise the last try's error, the loss that ended a
// marked step, errHoldNotHeld, or, where finish ended before the first try, finish's error.
// attributes are the caller's own on that ERROR line.
func (d *heldDurable) retryHeld(finish context.Context, doing string, step func(context.Context) error, attributes ...any) error {
	wait := takeOverBackoff.Next(0)
	var last error
	for {
		if !d.holds() {
			return d.failedStep(doing, errHoldNotHeld, attributes)
		}
		if ended := finish.Err(); ended != nil {
			if last == nil {
				last = ended
			}
			return d.failedStep(doing, last, attributes)
		}
		call, cancel := d.withinHold(finish, takeOverCallTimeout)
		err := step(call)
		cancel()
		last = err
		if err == nil {
			return nil
		}
		if errors.Is(err, bus.ErrPublishDenied) {
			return d.failedStep(doing, err, attributes)
		}
		if errors.Is(err, bus.ErrRequestLostWithConnection) {
			d.tuning.log.Warn(takeOverStepRetried, "name", d.name, "step", doing, "retry_at", "reconnect", "error", err)
			if bus.LockHeld(finish) {
				return err
			}
			if d.reconnected(finish, err) {
				continue
			}
		} else {
			d.tuning.log.Warn(takeOverStepRetried, "name", d.name, "step", doing, "retry_in", wait, "error", err)
		}
		if hook := d.tuning.retrying.Load(); hook != nil {
			(*hook)(d, wait)
		}
		if d.holdClock.Sleep(finish, wait) != nil {
			return d.failedStep(doing, err, attributes)
		}
		wait = takeOverBackoff.Next(wait)
	}
}

// reconnected waits for the connection a take-over step's try lost (bus.ErrRequestLostWithConnection)
// to be back (bus.Reconnected), within finish and the hold's loss deadline, so the try after it
// sends nothing before the reconnect and nothing once another process can hold the hold. It
// reports whether the connection is back.
func (d *heldDurable) reconnected(finish context.Context, lost error) bool {
	wait, cancel := d.holdClock.WithDeadline(finish, d.hold.Deadline())
	defer cancel()
	return bus.Reconnected(wait, lost)
}

// failedStep logs the take-over step retryHeld gave up on at ERROR, as "dispatch delivery: " and
// doing, with the durable's name, the caller's own attributes and err, and answers err.
func (d *heldDurable) failedStep(doing string, err error, attributes []any) error {
	d.tuning.log.Error("dispatch delivery: "+doing, append(append([]any{"name", d.name}, attributes...), "error", err)...)
	return err
}
