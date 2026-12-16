package topology

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/topology"
)

// CreateOnly makes, through conn, store's stream when the hub lacks it, and each consumer the row
// declares that the hub lacks under its declared name, each with exactly its row's configuration,
// and returns a change for each it made. A stream or a consumer the hub holds it reads and compares
// with its row as Check does, returns the differences, and leaves as it is: it sends no update and
// no delete, so a store some operator changed keeps that change. It sends the info request of each,
// and the create of each it found missing; a request the server refuses, or answers with an error,
// ends it with that error and the changes it made so far.
func CreateOnly(ctx context.Context, conn Requester, store topology.Store) ([]Change, []Difference, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	var changes []Change
	var differences []Difference
	replicas := store.Config().Replicas
	if found {
		compared, err := compareStream(store, held)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		differences = compared.differences(name, "")
		replicas = compared.deployed.Replicas
	} else {
		if err := makeStream(ctx, conn, store.Config()); err != nil {
			return nil, nil, err
		}
		changes = append(changes, Change{Stream: name})
	}
	for _, consumer := range store.Consumers {
		durable := consumer.Config.Durable
		held, found, err := readConfig(ctx, conn, consumerInfoSubject(name, durable), errCodeConsumerNotFound)
		if err != nil {
			return changes, differences, fmt.Errorf("read %s: %w", named(name, durable), err)
		}
		if !found {
			change, err := makeConsumer(ctx, conn, name, consumer)
			if err != nil {
				return changes, differences, err
			}
			changes = append(changes, change)
			continue
		}
		compared, err := compareConsumer(consumer, held, replicas)
		if err != nil {
			return changes, differences, fmt.Errorf("read %s: %w", named(name, durable), err)
		}
		differences = append(differences, compared.differences(name, durable)...)
	}
	return changes, differences, nil
}
