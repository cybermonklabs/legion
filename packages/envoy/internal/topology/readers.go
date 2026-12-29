package topology

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// ApplyReaders reconciles named consumers without changing their streams' configurations.
func ApplyReaders(ctx context.Context, conn Requester, readers []topology.OwnerReader) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, reader := range readers {
		replicas, err := readerStreamReplicas(ctx, conn, reader.Stream)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
		made, refused, err := applyConsumer(ctx, conn, reader.Stream, replicas, reader.Consumer)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

// CheckReaders compares only the named consumers; the streams belong to their own declarations.
func CheckReaders(ctx context.Context, conn Requester, readers []topology.OwnerReader) ([]Difference, error) {
	var differences []Difference
	for _, reader := range readers {
		replicas, err := readerStreamReplicas(ctx, conn, reader.Stream)
		if err != nil {
			return differences, err
		}
		durable := reader.Consumer.Config.Durable
		held, found, err := readConfig(ctx, conn, consumerInfoSubject(reader.Stream, durable), errCodeConsumerNotFound)
		if err != nil {
			return differences, fmt.Errorf("read %s: %w", named(reader.Stream, durable), err)
		}
		if !found {
			differences = append(differences, Difference{Stream: reader.Stream, Consumer: durable})
			continue
		}
		compared, err := compareConsumer(reader.Consumer, held, replicas)
		if err != nil {
			return differences, err
		}
		differences = append(differences, compared.differences(reader.Stream, durable)...)
	}
	return differences, nil
}

func readerStreamReplicas(ctx context.Context, conn Requester, stream string) (int, error) {
	held, found, err := readConfig(ctx, conn, streamInfoSubject(stream), errCodeStreamNotFound)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("read %s: stream is missing", stream)
	}
	config, err := legacyConfig[nats.StreamConfig](held)
	return config.Replicas, err
}
