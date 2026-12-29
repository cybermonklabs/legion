package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const (
	ciDurableMadeAgain = "dispatch ci intake: made the lost durable again from its topology row"
	ciDurableMoved     = "dispatch ci intake: moved a durable this lane never bound to its stored position"
)

// errCIRequestRefused answers a request a dedicated lane never sends (dedicatedCIRequests).
var errCIRequestRefused = errors.New("the CI intake sends no such request")

// ensureDedicatedCIDurable binds the durable of a dedicated CI lane, which the topology declares
// and its Job makes. While the lane holds its hold and its stream exists, a durable the hub lost is
// made again from the lane's topology row, as the row declares it, and the lane makes no stream.
// A durable the lane has not bound since its stored position (one made here, or made again by the
// Job or an operator) is then reset to the sequence after the last one the lane fetched, so the
// lane neither delivers again what it applied nor skips what came after. The bind's watch records
// the change of durable as the copy lane's gap.
func (c *CIIntake) ensureDedicatedCIDurable(ctx context.Context, state bus.CIConsumerState) error {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	stream, err := c.nats.CIStreamInfo(bounded, c.stream)
	cancel()
	if err != nil {
		return err
	}
	row, err := dedicatedCIRow(c.stream, c.durable)
	if err != nil {
		return err
	}
	requests := newDedicatedCIRequests(c.nats.APIRequester(), c.stream, row.Consumers[0].Config)
	made := false
	if !state.Exists {
		if made, err = c.makeDedicatedCIDurable(ctx, requests, row); err != nil {
			return err
		}
		if state, err = c.consumerInfo(ctx); err != nil {
			return err
		}
		if !state.Exists {
			return errCIDurableGone
		}
	}
	want := cievidence.CopiesSubjects
	if c.stream == cievidence.ReceiptsStream {
		want = cievidence.ReceiptsSubjects
	}
	if err := requireCIFilter(state.Config, want); err != nil {
		return err
	}
	return c.moveDedicatedCIDurable(ctx, requests, state, stream, made)
}

// makeDedicatedCIDurable makes the lane's durable from its row, and reports whether this call made
// it: another creator can make it first.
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

func (c *CIIntake) moveDedicatedCIDurable(ctx context.Context, requests reconcile.Requester, state bus.CIConsumerState,
	stream bus.NotificationStreamState, made bool) error {
	position, err := readCIPosition(ctx, c.pool, c.positionKey, false)
	if err != nil {
		return err
	}
	start, stored := dedicatedCIStart(position, stream, state)
	if !stored {
		if made {
			c.tuning.log.Info(ciDurableMadeAgain, "durable", c.durable, "stream", c.stream,
				"start_seq", max(stream.FirstSeq, 1), "at_stored_position", false)
		}
		return nil
	}
	if state.DeliveredStreamSeq+1 < start {
		if err := resetCIDurable(ctx, requests, c.stream, c.durable, start); err != nil {
			return fmt.Errorf("move %s on %s to its stored position %d: %w", c.durable, c.stream, start, err)
		}
	} else if !made {
		return nil
	}
	message := ciDurableMoved
	if made {
		message = ciDurableMadeAgain
	}
	c.tuning.log.Info(message, "durable", c.durable, "stream", c.stream, "start_seq", start, "at_stored_position", true)
	return nil
}

// dedicatedCIStart is the sequence a durable this lane has not bound starts at: the one after the
// last the lane fetched, bounded below by the stream's first. It applies only when the lane stored
// a position on this stream that the stream still holds, the durable is not the one the position
// names, and none of its messages waits for an acknowledgement.
func dedicatedCIStart(position ciPosition, stream bus.NotificationStreamState, state bus.CIConsumerState) (uint64, bool) {
	if !position.stored || position.epoch != stream.Epoch || stream.LastSeq < position.fetchedSeq ||
		state.Created == position.consumerCreated || state.NumAckPending != 0 {
		return 0, false
	}
	return max(position.fetchedSeq+1, stream.FirstSeq), true
}

// dedicatedCIRow is the topology row of stream with only durable's consumer.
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

func resetCIDurable(ctx context.Context, requests reconcile.Requester, stream, durable string, seq uint64) error {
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
		Error    *reconcile.APIError `json:"error"`
		ResetSeq uint64              `json:"reset_seq"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return fmt.Errorf("decode the reset's answer %q: %w", msg.Data, err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	if answer.ResetSeq != seq {
		return fmt.Errorf("the reset answered sequence %d, want %d", answer.ResetSeq, seq)
	}
	return nil
}

const dedicatedCIAPI = "$JS.API."

// dedicatedCIRequests passes a dedicated lane's own requests and refuses every other one: the info
// of its stream and of its durable, the create of its durable in the form internal/topology sends
// for its row, and the reset of its durable. It refuses a stream's create above all, so a stream
// that went between the lane's read and its create is not made here.
type dedicatedCIRequests struct {
	next   reconcile.Requester
	admits []string
}

func newDedicatedCIRequests(next reconcile.Requester, stream string, consumer nats.ConsumerConfig) dedicatedCIRequests {
	durable := stream + "." + consumer.Durable
	create := dedicatedCIAPI + "CONSUMER.CREATE." + durable
	if len(consumer.FilterSubjects) == 0 && consumer.FilterSubject != "" && consumer.FilterSubject != ">" {
		create += "." + consumer.FilterSubject
	}
	return dedicatedCIRequests{next: next, admits: []string{
		dedicatedCIAPI + "STREAM.INFO." + stream,
		dedicatedCIAPI + "CONSUMER.INFO." + durable,
		create,
		dedicatedCIAPI + "CONSUMER.RESET." + durable,
	}}
}

func (r dedicatedCIRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if !slices.Contains(r.admits, subject) {
		return nil, fmt.Errorf("%w: %s", errCIRequestRefused, subject)
	}
	return r.next.RequestWithContext(ctx, subject, data)
}
