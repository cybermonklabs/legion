package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const jobConsumerRemovalTimeout = 5 * time.Second

type jobConsumerRemoval struct{ nats *bus.Client }

// RetireJobConsumer makes each pass delete the job durable that an older build made, once no process
// holds it. A nil client leaves the step off.
func (r *Reconcile) RetireJobConsumer(client *bus.Client) *Reconcile {
	if client != nil {
		r.jobConsumer = &jobConsumerRemoval{nats: client}
	}
	return r
}

func (r *Reconcile) retireJobConsumer(ctx context.Context) {
	if r.jobConsumer == nil {
		return
	}
	deleted, err := r.deleteJobConsumerNobodyHolds(ctx)
	if err != nil {
		r.logger().Warn("dispatch delivery: the job consumer of an older build is not deleted; the next pass tries again", "name", bus.DispatchJobDurable, "error", err)
	} else if deleted {
		r.logger().Info("dispatch delivery: deleted the job consumer of an older build", "name", bus.DispatchJobDurable)
	}
}

func (r *Reconcile) deleteJobConsumerNobodyHolds(ctx context.Context) (deleted bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, jobConsumerRemovalTimeout)
	defer cancel()
	left, _, err := duty.Expiry(ctx, r.pool, intakeHoldName(bus.DispatchJobDurable))
	if err != nil || left > 0 {
		return false, err
	}
	client := r.jobConsumer.nats
	return bus.RequestOnConnection(ctx, client, func(request context.Context) (bool, error) {
		_, err := bus.JetStreamRequest(request, client, func(request context.Context, js jetstream.JetStream) (struct{}, error) {
			return struct{}{}, js.DeleteConsumer(request, bus.Stream, bus.DispatchJobDurable)
		})
		eventline.APIError("Reconcile.deleteJobConsumerNobodyHolds", "CONSUMER.DELETE", err)
		if errors.Is(err, jetstream.ErrConsumerNotFound) {
			return false, nil
		}
		return err == nil, err
	})
}
