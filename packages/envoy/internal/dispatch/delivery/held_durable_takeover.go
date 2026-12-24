//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7349
package delivery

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

func (d *heldDurable) consumerInfo(call context.Context) (*natsgo.ConsumerInfo, error) {
	return d.nats.JS().ConsumerInfo(bus.Stream, d.name, natsgo.Context(call))
}

func onConnection[T any](ctx context.Context, client *bus.Client, request func(context.Context) (T, error)) (T, error) {
	return bus.RequestOnConnection(ctx, client, request)
}

func (d *heldDurable) readDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	return readHeld(ctx, d, d.consumerInfo)
}

func readHeld[T any](ctx context.Context, d *heldDurable, read func(context.Context) (T, error)) (T, error) {
	shown, cancel := d.withinHoldShown(ctx, takeOverCallTimeout)
	defer cancel()
	return bus.RequestOnConnectionWithoutWait(shown, d.nats, read)
}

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

func (d *heldDurable) takeOver(ctx context.Context, wanted natsgo.ConsumerConfig, fresh *intakeDelivery) takeOverEnd {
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
		if d.recorded.start == 0 && d.createdAtTip != nil {
			if err := d.createdAtTip(ctx); err != nil {
				d.tuning.log.Error("dispatch delivery: record that the durable is created at the stream's next message", "name", name, "error", err)
				return takeOverEnd{}
			}
		}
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

const (
	takeOverFinishWithin = 10 * time.Second
	takeOverCallTimeout  = 3 * time.Second
	takeOverFirstRetry   = 250 * time.Millisecond
	takeOverLastRetry    = 2 * time.Second
)

func (d *heldDurable) finishTakeOver(create natsgo.ConsumerConfig, deleteFirst bool, pastEnd uint64, fresh *intakeDelivery) takeOverEnd {
	deleteDurable := func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (struct{}, error) {
			return struct{}{}, d.nats.JS().DeleteConsumer(bus.Stream, d.name, natsgo.Context(request))
		})
		if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			return err
		}
		return nil
	}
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

func (d *heldDurable) updateDurable(call context.Context, config natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return d.nats.UpdateExistingConsumer(call, bus.Stream, config)
}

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

func (d *heldDurable) createOn(call context.Context, config *natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return onConnection(call, d.nats, func(request context.Context) (*natsgo.ConsumerInfo, error) {
		return d.tuning.createDurable(d.nats.JS(), config, natsgo.Context(request))
	})
}

const grantRefusesConfig = "dispatch delivery: the NATS grant refuses this config of the consumer; the intake uses the fallback config until retry_in has passed"

const fallbackRetried = "dispatch delivery: the NATS consumer has the fallback config; the next take-over tries this build's config again"

func (d *heldDurable) refused(err error, config natsgo.ConsumerConfig) {
	d.refusedAt = d.holdClock.Now()
	d.tuning.log.Warn(grantRefusesConfig, "name", d.name,
		"generation", bus.MetadataGeneration(config.Metadata, consumerGenerationKey),
		"fallback_generation", bus.MetadataGeneration(d.fallback(config).Metadata, consumerGenerationKey),
		"retry_in", d.tuning.fallbackRetry, "error", err)
}

func (d *heldDurable) refusalFresh() bool {
	return d.fallback != nil && !d.refusedAt.IsZero() && d.holdClock.Now().Before(d.refusedAt.Add(d.tuning.fallbackRetry))
}

func isFallbackConfig(config natsgo.ConsumerConfig) bool {
	return bus.MetadataGeneration(config.Metadata, consumerGenerationKey) < consumerConfigGeneration
}

var errHoldNotHeld = errors.New("the intake no longer holds its hold")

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

func (d *heldDurable) reconnected(finish context.Context, lost error) bool {
	wait, cancel := d.holdClock.WithDeadline(finish, d.hold.Deadline())
	defer cancel()
	return bus.Reconnected(wait, lost)
}

func (d *heldDurable) failedStep(doing string, err error, attributes []any) error {
	d.tuning.log.Error("dispatch delivery: "+doing, append(append([]any{"name", d.name}, attributes...), "error", err)...)
	return err
}
