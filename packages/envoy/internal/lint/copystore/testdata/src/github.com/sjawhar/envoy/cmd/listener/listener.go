package main

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type keptRolePublish func(ctx context.Context, subject string, item bus.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error)

type roleForwardStart func(ctx context.Context, subject string, item bus.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error)

type listenerDeliveryHandlerConfig struct {
	client            *bus.Client
	keepPublish       keptRolePublish
	forwardRole       roleForwardStart
	publishDeadLetter func(ctx context.Context, subject string, item bus.Envelope, msgID string) error
}

func (cfg listenerDeliveryHandlerConfig) forwardAndWait(ctx context.Context, subject string, item bus.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
	wait, err := cfg.forwardRole(ctx, subject, item, msgID, time.Second, keep)
	if err != nil {
		return bus.StoredAck{}, err
	}
	return wait()
}

type sessionRelays struct{ cfg listenerDeliveryHandlerConfig }

type roleForwarder struct{ cfg listenerDeliveryHandlerConfig }

type roleSend struct{ cfg listenerDeliveryHandlerConfig }

type endingCopy struct{}

func ciRepairsWritten(err error) bool {
	return errors.Is(err, bus.ErrTooLarge)
}

func routeBound(cfg listenerDeliveryHandlerConfig, err error) (bus.StoredAck, bool) {
	ack, _ := cfg.forwardAndWait(context.Background(), "s", bus.Envelope{}, "m", bus.Keep{})
	return ack, errors.Is(err, bus.ErrTooLarge)
}

func runTakeoverPass() {}

func (m *sessionRelays) takeOverFrame() {}

func relayCopyFrame() {}

func keepTakenCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.keepPublish(ctx, "s", bus.Envelope{}, "m", bus.Keep{}) // want `copystore: keepTakenCopy calls a store field of type keptRolePublish directly`
}

func storeTakenCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.client.PublishStoredAckKeptFor(ctx, "s", bus.Envelope{}, "m", bus.Keep{}) // want `copystore: storeTakenCopy calls bus.Client.PublishStoredAckKeptFor`
}

func handOverDirectFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig) error {
	return cfg.client.PublishStoredAs(ctx, "s", bus.Envelope{}, "m") // want `copystore: handOverDirectFrame calls bus.Client.PublishStoredAs`
}

func (f *roleForwarder) publish(ctx context.Context) {
	_, _ = f.cfg.client.StartCopy(ctx, "s", bus.Envelope{}, "m", bus.Keep{}, time.Second, f.cfg.forwardRole)
	_, _ = f.cfg.forwardRole(ctx, "s", bus.Envelope{}, "m", time.Second, bus.Keep{}) // want `copystore: roleForwarder.publish calls a store field of type roleForwardStart directly`
}

func (f *roleForwarder) finish(err error) bool {
	var refusal *bus.CopyTooLargeError
	return errors.As(err, &refusal) // want `copystore: roleForwarder.finish reads errors.As to \*bus.CopyTooLargeError`
}

func forwardCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bus.StoredAck, error) {
	wait, err := cfg.client.StartCopy(ctx, "s", bus.Envelope{}, "m", bus.Keep{}, time.Second, cfg.forwardRole)
	if err != nil {
		return bus.StoredAck{}, err
	}
	return wait()
}

func refreshStaleRoleForward(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.client.PublishAckWithinKeptFor(ctx, bus.Envelope{}, bus.Keep{}) // want `copystore: refreshStaleRoleForward calls bus.Client.PublishAckWithinKeptFor`
}

func keepRoleLaneMessage(err error) bool {
	var refusal *bus.MessageTooLargeError
	return errors.As(err, &refusal) // want `copystore: keepRoleLaneMessage reads errors.As to \*bus.MessageTooLargeError`
}

func keepRoleMessage() {}

func storeKeptRoleCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bus.StoredAck, error) {
	return cfg.client.StoreCopy(ctx, "s", bus.Envelope{}, "m", bus.Keep{}, cfg.keepPublish)
}

func (s *roleSend) answeredLateForward() {}

func (s *roleSend) standing(err error) bool {
	return errors.Is(err, bus.ErrTooLarge) // want `copystore: roleSend.standing reads errors.Is\(err, bus.ErrTooLarge\)`
}

func lateFrameWithdrawn() {}

func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.forwardAndWait(ctx, "s", bus.Envelope{}, "m", bus.Keep{}) // want `copystore: walkKeptRole calls forwardAndWait`
	_ = cfg.publishDeadLetter(ctx, "s", bus.Envelope{}, "m")
}

func forwardPastLateFrame() {}

func copyTooLargeReason(err error) bool {
	var refusal *bus.CopyTooLargeError
	return errors.As(err, &refusal)
}

func (c endingCopy) tooLarge() {}

func endCopyTooLarge() {}

func endLaneCopyTooLarge() {}

func markTooLargeFrame() {}

func endUnkeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.client.PublishStoredAck(ctx, "s", bus.Envelope{}, "m") // want `copystore: endUnkeptCopy calls bus.Client.PublishStoredAck`
}

func keptCopyEnding(cfg listenerDeliveryHandlerConfig) {
	_, _ = cfg.client.JS().PublishMsg(&nats.Msg{Subject: "s"}) // want `copystore: keptCopyEnding calls a raw NATS publish \(PublishMsg\)`
}

type supersededCopies struct{}

func (s *supersededCopies) take(conn *nats.Conn) {
	_ = conn.Publish("s", nil) // want `copystore: supersededCopies.take calls a raw NATS publish \(Publish\)`
}

func keptEndVerdict() {}
