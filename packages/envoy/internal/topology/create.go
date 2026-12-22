package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

// UnansweredCreate is CreateOnly's error for a create that may have reached JetStream's meta leader
// and drew no answer from it: no answer, one that could not be decoded, or "temporarily
// unavailable". The leader may have carried the create out, so a later read can find what Change
// names on the hub.
type UnansweredCreate struct {
	Change Change
	err    error
}

func (e *UnansweredCreate) Error() string { return e.err.Error() }

func (e *UnansweredCreate) Unwrap() error { return e.err }

// unanswered is err, the failure of change's create, as an UnansweredCreate unless the create
// cannot have reached JetStream (a request the bus never sent, bus.RequestUnsent; a publish the
// grant denied, bus.ErrPublishDenied; or one no responder received, nats.ErrNoResponders), or the
// server answered it with an error answer other than "temporarily unavailable". nats-server's
// create handlers give that answer (ErrCodeTemporarilyUnavailable) at once from each member that
// sees no meta leader, and only the leader carries a create out, so a member whose view of the
// leader is stale answers first while a leader it cannot see makes the store.
func unanswered(change Change, err error) error {
	var answer *APIError
	if errors.As(err, &answer) && answer.ErrCode != ErrCodeTemporarilyUnavailable ||
		bus.RequestUnsent(err) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrNoResponders) {
		return err
	}
	return &UnansweredCreate{Change: change, err: err}
}

// CreateOnly makes, through conn, store's stream when the hub lacks it, and each consumer the row
// declares that the hub lacks under its declared name, each with exactly its row's configuration,
// and returns a change for each it made. A stream or a consumer the hub holds it reads and compares
// with its row as Check does, returns the differences, and leaves as it is: it sends no update and
// no delete, so a store some operator changed keeps that change. It sends the info request of each,
// and the create of each it found missing; a request the server refuses, or answers with an error,
// ends it with that error and the changes it made so far, and a create that may have reached
// JetStream's meta leader with no answer from it ends it with an *UnansweredCreate (unanswered
// says which). It takes no consumer-name mode, so a row whose consumer its creator names afresh
// (topology.Consumer.FreshlyNamed) must not be given to it: it would make that consumer under its
// declared name, which that creator never uses.
//
// A "not found" answer is not taken as final: a member that has not applied the store's create
// gives it for a store the hub holds (nats-server answers a create of a stream or a consumer that
// exists at other settings with JSStreamNameExistErr or JSConsumerAlreadyExists). A create the
// server refuses with either is followed by a second read, and the store that read finds is
// compared as any held store.
func CreateOnly(ctx context.Context, conn Requester, store topology.Store) ([]Change, []Difference, error) {
	name := store.Name()
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	eventline.APIErrorCode("CreateOnly", "STREAM.INFO", code)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	var changes []Change
	if !found {
		err := makeStream(ctx, conn, store.Config())
		switch {
		case err == nil:
			changes = append(changes, Change{Stream: name})
		case isAPIError(err, errCodeStreamNameExists):
			held, found, code, err = heldAfterCreate(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound, named(name, ""), err)
			eventline.APIErrorCode("CreateOnly", "STREAM.INFO", code)
			if err != nil {
				return nil, nil, err
			}
		default:
			return nil, nil, unanswered(Change{Stream: name}, err)
		}
	}
	var differences []Difference
	replicas := store.Config().Replicas
	if found {
		compared, err := compareStream(store, held)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		differences = compared.differences(name, "")
		replicas = compared.deployed.Replicas
	}
	for _, consumer := range store.Consumers {
		durable := consumer.Config.Durable
		subject := consumerInfoSubject(name, durable)
		held, found, code, err := readConfig(ctx, conn, subject, errCodeConsumerNotFound)
		eventline.APIErrorCode("CreateOnly", "CONSUMER.INFO", code)
		if err != nil {
			return changes, differences, fmt.Errorf("read %s: %w", named(name, durable), err)
		}
		if !found {
			change, err := makeConsumer(ctx, conn, name, consumer)
			switch {
			case err == nil:
				changes = append(changes, change)
				continue
			case isAPIError(err, errCodeConsumerExists):
				held, _, code, err = heldAfterCreate(ctx, conn, subject, errCodeConsumerNotFound, named(name, durable), err)
				eventline.APIErrorCode("CreateOnly", "CONSUMER.INFO", code)
				if err != nil {
					return changes, differences, err
				}
			default:
				return changes, differences, unanswered(Change{Stream: name, Consumer: durable}, err)
			}
		}
		compared, err := compareConsumer(consumer, held, replicas)
		if err != nil {
			return changes, differences, fmt.Errorf("read %s: %w", named(name, durable), err)
		}
		differences = append(differences, compared.differences(name, durable)...)
	}
	return changes, differences, nil
}

// heldAfterCreate reads on subject, a second time, the store what names, whose create the server
// refused because the hub holds it, and returns what that read found with its answer's error code
// (readConfig), which the caller's line carries: missing where the read still finds none.
func heldAfterCreate(ctx context.Context, conn Requester, subject string, missing uint16, what string, refused error) (rawConfig, bool, int, error) {
	held, found, code, err := readConfig(ctx, conn, subject, missing)
	if err != nil {
		return nil, false, code, fmt.Errorf("read %s again after its create: %w", what, err)
	}
	if !found {
		// Not the server's refusal, so not wrapped as one: the hub holds the store, and a member
		// that still lags answers a later read.
		return nil, false, code, fmt.Errorf("%s exists (its create answered %q) and a second read still found none", what, refused.Error())
	}
	return held, true, code, nil
}
