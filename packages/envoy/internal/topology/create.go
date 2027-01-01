package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type UnansweredCreate struct {
	Change Change
	err    error
}

func (e *UnansweredCreate) Error() string { return e.err.Error() }

func (e *UnansweredCreate) Unwrap() error { return e.err }

func unanswered(change Change, err error) error {
	var answer *APIError
	if errors.As(err, &answer) && !answer.momentary() ||
		bus.RequestUnsent(err) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrNoResponders) {
		return err
	}
	return &UnansweredCreate{Change: change, err: err}
}

func CreateOnly(ctx context.Context, conn Requester, store topology.Store) ([]Change, []Difference, error) {
	name := store.Name()
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	eventline.APIErrorCode("CreateOnly", "STREAM.INFO", code)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	var changes []Change
	if !found {
		err := makeStream(ctx, conn, newStream(store))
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

func heldAfterCreate(ctx context.Context, conn Requester, subject string, missing uint16, what string, refused error) (heldConfig, bool, int, error) {
	held, found, code, err := readConfig(ctx, conn, subject, missing)
	if err != nil {
		return heldConfig{}, false, code, fmt.Errorf("read %s again after its create: %w", what, err)
	}
	if !found {
		return heldConfig{}, false, code, fmt.Errorf("%s exists (its create answered %q) and a second read still found none", what, refused.Error())
	}
	return held, true, code, nil
}
