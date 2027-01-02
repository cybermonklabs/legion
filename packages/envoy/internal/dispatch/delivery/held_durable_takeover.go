package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func (d *heldDurable) consumerInfo(call context.Context) (*natsgo.ConsumerInfo, error) {
	info, err := d.nats.JS().ConsumerInfo(bus.Stream, d.name, natsgo.Context(call))
	eventline.APIError("heldDurable.consumerInfo", "CONSUMER.INFO", err)
	return info, err
}

func onConnection[T any](ctx context.Context, client *bus.Client, request func(context.Context) (T, error)) (T, error) {
	return bus.RequestOnConnection(ctx, client, request)
}

func (d *heldDurable) readDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	return readHeld(ctx, d, d.consumerInfo)
}

func readHeld[T any](ctx context.Context, d *heldDurable, read func(context.Context) (T, error)) (T, error) {
	return bus.RequestOnConnectionWithoutWait(ctx, d.nats, read)
}

func (d *heldDurable) takeOver(ctx context.Context) {
	wanted := d.config(d.tuning)
	if d.refusalFresh() {
		wanted = d.fallback(wanted)
	}
	info, err := d.readDurable(ctx)
	found := err == nil
	if d.reportIntakeGrantDenial(err) {
		return
	}
	if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		d.tuning.log.Error("dispatch delivery: look up NATS consumer", "name", d.name, "error", err)
		return
	}
	if found && d.boundElsewhere(info) {
		return
	}
	if d.blocksAuthorityScopeChange(info) {
		d.reportStandby(d.name, authorityScopeNotDrained)
		d.endWorkUnderHold()
		hold := d.hold
		d.hold, d.settled = nil, nil
		d.releaseHold(hold, true)
		return
	}
	stream, read := d.readStreamEnds(ctx)
	if !read {
		return
	}
	plan := createStart(d.recorded.start, stream.LastSeq)
	switch {
	case found && info.Config.Metadata[authorityScopeKey] != wanted.Metadata[authorityScopeKey] &&
		bus.MetadataGeneration(info.Config.Metadata, consumerGenerationKey) <= consumerConfigGeneration:
		plan = createStart(max(stream.FirstSeq, 1), stream.LastSeq)
	case found:
		plan = takeOverStart(info, d.recorded.start, stream.LastSeq)
	case d.startWhenMissing != nil:
		start, err := d.startWhenMissing(ctx, stream)
		if err != nil {
			d.tuning.log.Error("dispatch delivery: find the consumer's initial position", "name", d.name, "error", err)
			return
		}
		plan = createStart(start, stream.LastSeq)
	case d.recorded.start == 0 && d.startAtFirstRetained:
		plan = createStart(max(stream.FirstSeq, 1), stream.LastSeq)
	}
	start, wentBack, settled := d.settleStart(ctx, plan, stream)
	if !settled {
		return
	}
	passedOver := d.recorded.start < stream.FirstSeq
	if d.recorded.start == 0 {
		passedOver = !found
	}
	if d.createdPast != nil && passedOver {
		if err := d.createdPast(ctx, d.recorded.start); err != nil {
			d.tuning.log.Error("dispatch delivery: record that the durable has no saved start or its saved start precedes retained history", "name", d.name, "error", err)
			return
		}
	}
	create := startingAt(wanted, start)
	if found {
		create = takeOverConfig(info, wanted, start)
		if plan.keep && !wentBack && !info.PushBound {
			if kept, ok := keptConfig(info, wanted); ok {
				d.keepDurable(kept, info, start)
				return
			}
		}
	}
	if d.recordStart(ctx, start) {
		d.finishTakeOver(create, found)
	}
}

func (d *heldDurable) recordStart(ctx context.Context, start uint64) bool {
	if !d.holds() {
		return false
	}
	d.recorded.start = start
	if err := d.hold.SetToken(ctx, d.recorded.String()); err != nil {
		d.tuning.log.Error("dispatch delivery: record the take-over's start before creating NATS consumer", "name", d.name, "start_seq", start, "error", err)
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

func (d *heldDurable) finishTakeOver(create natsgo.ConsumerConfig, deleteFirst bool) {
	deleteDurable := func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (struct{}, error) {
			err := d.nats.JS().DeleteConsumer(bus.Stream, d.name, natsgo.Context(request))
			eventline.APIError("heldDurable.finishTakeOver", "CONSUMER.DELETE", err)
			return struct{}{}, err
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
			return
		}
	}
	if !d.subscribeHeld(finish, create) {
		return
	}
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
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recordBound(finish, create, create.OptStartSeq, "start_seq", create.OptStartSeq)
}

func (d *heldDurable) keepDurable(kept natsgo.ConsumerConfig, deployed *natsgo.ConsumerInfo, resumeAt uint64) {
	finish, cancel := clock.WithShownTimeout(d.holdClock, context.Background(), takeOverFinishWithin)
	defer cancel()
	if !d.subscribeHeld(finish, kept) {
		return
	}
	floor := resumeAt - 1
	if d.retryHeld(finish, "update NATS consumer to take it over", func(call context.Context) error {
		_, err := onConnection(call, d.nats, func(request context.Context) (*natsgo.ConsumerInfo, error) {
			return d.updateDurable(request, kept)
		})
		if errors.Is(err, bus.ErrPublishDenied) && d.fallback != nil && !isFallbackConfig(kept) {
			d.refused(err, kept)
		}
		return err
	}, "subject", filterOf(kept), "ack_floor", floor) != nil {
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recordBound(finish, kept, resumeAt, "kept", true, "ack_floor", floor, "delivered_stream", deployed.Delivered.Stream)
}

func (d *heldDurable) updateDurable(call context.Context, config natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return d.nats.UpdateExistingConsumer(call, bus.Stream, config)
}

func (d *heldDurable) subscribeHeld(finish context.Context, config natsgo.ConsumerConfig) bool {
	if d.refreshPeer != nil {
		d.refreshPeer(finish)
	}
	return d.retryHeld(finish, "bind NATS consumer", func(call context.Context) error {
		handling, abandon, err := d.handlingContext(call)
		if err != nil {
			return err
		}
		_, err = d.subscribeWith(handling, abandon, config.DeliverSubject)
		return err
	}, "subject", filterOf(config)) == nil
}

func (d *heldDurable) handlingContext(call context.Context) (context.Context, context.CancelFunc, error) {
	if d.holdWork != nil {
		handling, abandon := context.WithCancel(d.holdWork)
		return handling, abandon, nil
	}
	if !d.fencedHold {
		handling, abandon := context.WithCancel(context.Background())
		return handling, abandon, nil
	}
	fence, err := duty.AdvanceGeneration(call, d.leases, intakeHoldName(d.name))
	if err != nil {
		return nil, nil, err
	}
	handling, abandon := duty.WithFence(context.Background(), fence)
	return handling, abandon, nil
}

func (d *heldDurable) recordBound(finish context.Context, config natsgo.ConsumerConfig, resumeAt uint64, attributes ...any) {
	bound := intakeHoldToken{subject: config.DeliverSubject, start: resumeAt}
	if d.name == bus.DispatchAuthorityDurable {
		bound.scope = authorityScope(d.tuning)
	}
	d.recorded.start = resumeAt
	d.oldEnd.Forget()
	if d.retryHeld(finish, "record the intake's deliver subject", func(call context.Context) error {
		return d.hold.SetToken(call, bound.String())
	}) != nil {
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recorded, d.subject, d.resumeAt = bound, config.DeliverSubject, resumeAt
	d.reportedGrantDenial = false
	d.onFallback = d.fallback != nil && isFallbackConfig(config)
	d.tuning.log.Info("dispatch delivery: NATS consumer bound", append(append([]any{"name", d.name, "subject", filterOf(config)}, attributes...),
		"generation", bus.MetadataGeneration(config.Metadata, consumerGenerationKey))...)
	if d.bound != nil {
		d.bound()
	}
	d.runAfterBound()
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
	for {
		if !d.holds() {
			return d.failedStep(doing, errHoldNotHeld, attributes)
		}
		call, cancel := d.withinHold(finish, takeOverCallTimeout)
		err := step(call)
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, bus.ErrPublishDenied) {
			return d.failedStep(doing, err, attributes)
		}
		if errors.Is(err, bus.ErrRequestLostWithConnection) {
			d.tuning.log.Warn(takeOverStepRetried, "name", d.name, "step", doing, "retry_at", "reconnect", "error", err)
			if d.reconnected(finish, err) {
				continue
			}
		} else {
			d.tuning.log.Warn(takeOverStepRetried, "name", d.name, "step", doing, "retry_in", wait, "error", err)
		}
		d.tuning.runBeforeRetryWait(d, wait)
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
	if d.reportIntakeGrantDenial(err) {
		return err
	}
	d.tuning.log.Error("dispatch delivery: "+doing, append(append([]any{"name", d.name}, attributes...), "error", err)...)
	return err
}

func (d *heldDurable) reportIntakeGrantDenial(err error) bool {
	if !errors.Is(err, bus.ErrPublishDenied) {
		return false
	}
	var intake string
	switch d.name {
	case bus.DispatchPullRequestDurable:
		intake = "pull request"
	case bus.DispatchAuthorityDurable:
		intake = "GitHub authority"
	default:
		return false
	}
	if !d.reportedGrantDenial {
		d.tuning.log.Warn("dispatch delivery: the "+intake+" intake is waiting for the NATS grant", "name", d.name, "error", err)
		d.reportedGrantDenial = true
	}
	return true
}
