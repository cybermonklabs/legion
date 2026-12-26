package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

type UnansweredCreate struct {
	Change Change
	err    error
}

func (e *UnansweredCreate) Error() string { return e.err.Error() }

func (e *UnansweredCreate) Unwrap() error { return e.err }

func unanswered(change Change, err error) error {
	var answer *APIError
	if errors.As(err, &answer) && answer.ErrCode != ErrCodeTemporarilyUnavailable ||
		bus.RequestUnsent(err) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrNoResponders) {
		return err
	}
	return &UnansweredCreate{Change: change, err: err}
}

func CreateOnly(ctx context.Context, conn Requester, store topology.Store) ([]Change, []Difference, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	var changes []Change
	if !found {
		err := makeStream(ctx, conn, createConfig{StreamConfig: store.Config(), AllowAtomicPublish: store.AllowAtomic})
		switch {
		case err == nil:
			changes = append(changes, Change{Stream: name})
		case isAPIError(err, errCodeStreamNameExists):
			if held, found, err = heldAfterCreate(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound, named(name, ""), err); err != nil {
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
		held, found, err := readConfig(ctx, conn, subject, errCodeConsumerNotFound)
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
				if held, _, err = heldAfterCreate(ctx, conn, subject, errCodeConsumerNotFound, named(name, durable), err); err != nil {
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

func heldAfterCreate(ctx context.Context, conn Requester, subject string, missing uint16, what string, refused error) (rawConfig, bool, error) {
	held, found, err := readConfig(ctx, conn, subject, missing)
	if err != nil {
		return nil, false, fmt.Errorf("read %s again after its create: %w", what, err)
	}
	if !found {
		return nil, false, fmt.Errorf("%s exists (its create answered %q) and a second read still found none", what, refused.Error())
	}
	return held, true, nil
}
