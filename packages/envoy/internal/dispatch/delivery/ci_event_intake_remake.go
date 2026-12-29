package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	ciDurableMadeAgain            = "dispatch ci intake: made the lost durable again from its topology row"
	ciDurableFoundAfterUnanswered = "dispatch ci intake: found the durable after its create went unanswered"
	ciDurableMoved                = "dispatch ci intake: moved a durable this lane never bound to its stored position"
)

const dedicatedCIAPI = "$JS.API."

var errCIRequestRefused = errors.New("the CI intake sends no such request")

func (c *CIIntake) ensureDedicatedCIDurable(ctx context.Context, state bus.CIConsumerState) error {
	stream, err := c.dedicatedCIStreamInfo(ctx)
	if err != nil {
		return err
	}
	row, err := dedicatedCIRow(c.stream, c.durable)
	if err != nil {
		return err
	}
	config := row.Consumers[0].Config
	requests := newDedicatedCIRequests(c.nats.APIRequester(), c.stream, config)
	var message string
	var next uint64
	var atStoredPosition bool
	defer func() {
		if message == "" {
			return
		}
		c.tuning.log.Info(message, "lane", ciLaneName(c.stream), "durable", c.durable, "stream", c.stream,
			"start_seq", next, "at_stored_position", atStoredPosition, "reason", ciRecreateReasons[message])
	}()
	if !state.Exists {
		accepted, createErr := c.makeDedicatedCIDurable(ctx, requests, row)
		if accepted {
			message = ciDurableMadeAgain
		}
		var unanswered *reconcile.UnansweredCreate
		if createErr != nil && (!errors.As(createErr, &unanswered) ||
			unanswered.Change.Stream != c.stream || unanswered.Change.Consumer != c.durable) {
			return createErr
		}
		if state, err = c.presentDedicatedCIDurable(ctx); err != nil {
			return errors.Join(createErr, err)
		}
		if createErr != nil {
			message = ciDurableFoundAfterUnanswered
		}
	}
	if err := requireCIFilter(state.Config, config.FilterSubject); err != nil {
		return err
	}
	position, err := readCIPosition(ctx, c.pool, c.positionKey, false)
	if err != nil {
		return fmt.Errorf("%w: %w", errCIPositionRead, err)
	}
	start, stored := dedicatedCIStart(c.stream, position, stream, state)
	if message != "" || stored && state.DeliveredStreamSeq < start-1 {
		if state, err = c.presentDedicatedCIDurable(ctx); err != nil {
			return err
		}
		if err := requireCIFilter(state.Config, config.FilterSubject); err != nil {
			return err
		}
		stream, err = c.dedicatedCIStreamAtEpoch(ctx, stream.Epoch)
		if err != nil {
			return err
		}
		start, stored = dedicatedCIStart(c.stream, position, stream, state)
	}
	if stored && state.DeliveredStreamSeq < start-1 {
		if err := resetCIDurable(ctx, requests, c.stream, c.durable, start, state.Created); err != nil {
			return fmt.Errorf("move %s on %s to its stored position %d: %w", c.durable, c.stream, start, err)
		}
		if message == "" {
			message = ciDurableMoved
		}
		if _, err := c.dedicatedCIStreamAtEpoch(ctx, stream.Epoch); err != nil {
			return err
		}
		next, atStoredPosition = start, true
		return nil
	}
	if state.NumAckPending == 0 {
		next = max(stream.FirstSeq, state.DeliveredStreamSeq+1, 1)
		atStoredPosition = stored && start == next
	}
	return nil
}

func (c *CIIntake) makeDedicatedCIDurable(ctx context.Context, requests reconcile.Requester, row topology.Store) (bool, error) {
	changes, differences, err := reconcile.CreateOnly(ctx, requests, row)
	if err != nil {
		return false, fmt.Errorf("make %s on %s again from its topology row: %w", c.durable, c.stream, err)
	}
	for _, difference := range differences {
		if difference.Consumer == c.durable {
			c.tuning.log.Warn("dispatch ci intake: durable differs from declaration", "durable", c.durable, "difference", difference.String())
		}
	}
	return slices.ContainsFunc(changes, func(change reconcile.Change) bool { return change.Consumer == c.durable }), nil
}

func (c *CIIntake) dedicatedCIStreamInfo(ctx context.Context) (bus.NotificationStreamState, error) {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	return c.nats.CIStreamInfo(bounded, c.stream)
}

func (c *CIIntake) dedicatedCIStreamAtEpoch(ctx context.Context, epoch int64) (bus.NotificationStreamState, error) {
	stream, err := c.dedicatedCIStreamInfo(ctx)
	if err == nil && stream.Epoch != epoch {
		err = fmt.Errorf("stream %s changed during durable recovery", c.stream)
	}
	return stream, err
}

func (c *CIIntake) presentDedicatedCIDurable(ctx context.Context) (bus.CIConsumerState, error) {
	state, err := c.consumerInfo(ctx)
	if err == nil && !state.Exists {
		err = errCIDurableGone
	}
	return state, err
}

func dedicatedCIStart(streamName string, position ciPosition, stream bus.NotificationStreamState, state bus.CIConsumerState) (uint64, bool) {
	if !position.stored || position.epoch != stream.Epoch || stream.LastSeq < position.fetchedSeq ||
		state.Created == position.consumerCreated || state.NumAckPending != 0 {
		return 0, false
	}
	resumeAfter := position.fetchedSeq
	if streamName == cievidence.ReceiptsStream {
		resumeAfter = position.lastAppliedSeq
	}
	return max(resumeAfter+1, stream.FirstSeq), true
}

func dedicatedCIRow(stream, durable string) (topology.Store, error) {
	for _, store := range topology.Declared() {
		if store.Stream == nil || store.Name() != stream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == durable {
				store.Consumers = []topology.Consumer{consumer}
				return store, nil
			}
		}
	}
	return topology.Store{}, fmt.Errorf("the topology declares no %s on %s", durable, stream)
}

func resetCIDurable(ctx context.Context, requests reconcile.Requester, stream, durable string, seq uint64, created int64) error {
	body, err := json.Marshal(struct {
		Seq uint64 `json:"seq"`
	}{seq})
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	msg, err := requests.RequestWithContext(bounded, dedicatedCIAPI+"CONSUMER.RESET."+stream+"."+durable, body)
	if err != nil {
		return err
	}
	var answer struct {
		Type     string              `json:"type"`
		Error    *reconcile.APIError `json:"error"`
		ResetSeq uint64              `json:"reset_seq"`
		Created  time.Time           `json:"created"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return fmt.Errorf("decode the reset's answer: %w", err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	if answer.Type != "io.nats.jetstream.api.v1.consumer_reset_response" {
		return fmt.Errorf("the reset answered with type %q", answer.Type)
	}
	if answer.ResetSeq != seq {
		return fmt.Errorf("the reset answered sequence %d, want %d", answer.ResetSeq, seq)
	}
	if answer.Created.UnixMicro() != created {
		return fmt.Errorf("the reset answered for a different generation of durable %s", durable)
	}
	return nil
}

type dedicatedCIRequests struct {
	next   reconcile.Requester
	admits []string
}

func newDedicatedCIRequests(next reconcile.Requester, stream string, consumer nats.ConsumerConfig) dedicatedCIRequests {
	durable := stream + "." + consumer.Durable
	return dedicatedCIRequests{next: next, admits: []string{
		dedicatedCIAPI + "STREAM.INFO." + stream,
		dedicatedCIAPI + "CONSUMER.INFO." + durable,
		reconcile.ConsumerCreateSubject(stream, consumer.Durable, consumer),
		dedicatedCIAPI + "CONSUMER.RESET." + durable,
	}}
}

func (r dedicatedCIRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if !slices.Contains(r.admits, subject) {
		return nil, fmt.Errorf("%w: %s: %w", errCIRequestRefused, subject, bus.ErrPublishDenied)
	}
	return r.next.RequestWithContext(ctx, subject, data)
}
